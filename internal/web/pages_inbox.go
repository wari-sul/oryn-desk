package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/wari-sul/oryn-desk/internal/workflow"
)

func (s *Server) requirePrincipal(w http.ResponseWriter, r *http.Request) *Principal {
	p := PrincipalFromContext(r.Context())
	if p == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return nil
	}
	return p
}

func parsePathUUID(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return uuid.Nil, false
	}
	return id, true
}

func validLanguage(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "es", "fr":
		return strings.ToLower(strings.TrimSpace(v))
	default:
		return "en"
	}
}

func (s *Server) inboxPage(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	data := dashboardData{Title: "Inbox", Principal: p}
	convs, err := s.inbox.ListConversations(r.Context(), p.TenantID)
	if err != nil {
		data.Error = "Conversations are unavailable right now."
	} else {
		data.Conversations = convs
	}
	s.enrichInboxDetail(r, p, &data)
	if isHTMX(r) {
		s.renderPartial(w, r, "inbox_main", data)
		return
	}
	s.renderDashboard(w, r, "inbox.html", data)
}

func (s *Server) inboxDetailPage(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	data := dashboardData{Title: "Inbox", Principal: p}
	if convs, err := s.inbox.ListConversations(r.Context(), p.TenantID); err == nil {
		data.Conversations = convs
	}
	if detail, err := s.inbox.GetConversation(r.Context(), p.TenantID, id); err == nil {
		d := detail
		data.Detail = &d
	} else if errors.Is(err, workflow.ErrNotFound) && !isHTMX(r) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	} else {
		data.Error = "Conversation is unavailable right now."
	}
	s.enrichInboxDetail(r, p, &data)
	if isHTMX(r) {
		// Refresh targets ask for the full main region; plain thread
		// navigation keeps the narrower thread swap.
		if r.Header.Get("HX-Target") == "inbox-main" {
			s.renderPartial(w, r, "inbox_main", data)
			return
		}
		s.renderPartial(w, r, "inbox_thread", data)
		return
	}
	s.renderDashboard(w, r, "inbox.html", data)
}

func (s *Server) refreshInboxData(r *http.Request, p *Principal, convID uuid.UUID) dashboardData {
	data := dashboardData{Title: "Inbox", Principal: p}
	if convs, err := s.inbox.ListConversations(r.Context(), p.TenantID); err == nil {
		data.Conversations = convs
	}
	if detail, err := s.inbox.GetConversation(r.Context(), p.TenantID, convID); err == nil {
		d := detail
		data.Detail = &d
	}
	s.enrichInboxDetail(r, p, &data)
	return data
}

func (s *Server) inboxSimulate(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.MockPMSEnabled {
		writeText(w, http.StatusNotFound, "not found\n")
		return
	}
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	body := strings.TrimSpace(r.FormValue("message"))
	if body == "" {
		body = strings.TrimSpace(r.FormValue("body"))
	}
	if body == "" {
		http.Error(w, "message is required", http.StatusBadRequest)
		return
	}
	lang := validLanguage(r.FormValue("language"))
	if _, err := s.messaging.SimulateGuestMessage(r.Context(), p.TenantID, id, body, lang); err != nil {
		s.writeActionError(w, r, "web: simulate guest message", err)
		return
	}
	data := s.refreshInboxData(r, p, id)
	data.SimulateQueued = true
	s.postSuccess(w, r, "/inbox/"+id.String(), "inbox_main", data)
}

// requireDraftInConversation fails closed unless draftID belongs to convID.
func (s *Server) requireDraftInConversation(w http.ResponseWriter, r *http.Request, p *Principal, convID, draftID uuid.UUID) bool {
	drafts, err := s.drafts.ListDrafts(r.Context(), p.TenantID, convID)
	if err != nil {
		s.writeInternalError(w, r, "web: list drafts", err)
		return false
	}
	for _, d := range drafts {
		if d.ID == draftID {
			return true
		}
	}
	http.Error(w, "not found", http.StatusNotFound)
	return false
}

func (s *Server) inboxDraftEdit(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	draftID, ok := parsePathUUID(w, r, "draftID")
	if !ok {
		return
	}
	if !s.requireDraftInConversation(w, r, p, id, draftID) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	body := strings.TrimSpace(r.FormValue("body"))
	if body == "" {
		body = strings.TrimSpace(r.FormValue("draft_body"))
	}
	if err := s.drafts.UpdateDraftBody(r.Context(), p.TenantID, draftID, p.UserID, body); err != nil {
		s.writeActionError(w, r, "web: update draft body", err)
		return
	}
	data := s.refreshInboxData(r, p, id)
	s.postSuccess(w, r, "/inbox/"+id.String(), "inbox_main", data)
}

func (s *Server) inboxDraftApprove(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	draftID, ok := parsePathUUID(w, r, "draftID")
	if !ok {
		return
	}
	if !s.requireDraftInConversation(w, r, p, id, draftID) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	// Send exactly what is in the box: when the composer posts an edited
	// body, route through the reply service so the guest gets the edited
	// text, not stale AI output.
	if body := strings.TrimSpace(r.FormValue("body")); body != "" {
		if s.reply != nil {
			if err := s.reply.SendDraftReply(r.Context(), p.TenantID, id, draftID, p.UserID, body); err != nil {
				s.writeActionError(w, r, "web: approve draft", err)
				return
			}
			data := s.refreshInboxData(r, p, id)
			s.postSuccess(w, r, "/inbox/"+id.String(), "inbox_main", data)
			return
		}
	}
	if err := s.drafts.ApproveAndEnqueueSend(r.Context(), p.TenantID, draftID, p.UserID); err != nil {
		s.writeActionError(w, r, "web: approve draft", err)
		return
	}
	data := s.refreshInboxData(r, p, id)
	s.postSuccess(w, r, "/inbox/"+id.String(), "inbox_main", data)
}

func (s *Server) inboxDraftReject(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	draftID, ok := parsePathUUID(w, r, "draftID")
	if !ok {
		return
	}
	if !s.requireDraftInConversation(w, r, p, id, draftID) {
		return
	}
	if err := s.drafts.RejectDraft(r.Context(), p.TenantID, draftID, p.UserID); err != nil {
		s.writeActionError(w, r, "web: reject draft", err)
		return
	}
	data := s.refreshInboxData(r, p, id)
	s.postSuccess(w, r, "/inbox/"+id.String(), "inbox_main", data)
}
