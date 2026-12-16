package web

import (
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/wari-sul/oryn-desk/internal/workflow"
)

// enrichInboxDetail fills template helpers: property time zone, pending
// draft for the composer, failed outbound messages for Send again, the
// property list for unrouted threads, and member names for display.
func (s *Server) enrichInboxDetail(r *http.Request, p *Principal, data *dashboardData) {
	if data.Detail == nil {
		return
	}
	tz := "UTC"
	if data.Detail.PropertyID != uuid.Nil {
		if prop, err := s.getProperty(r.Context(), p.TenantID, data.Detail.PropertyID); err == nil && prop != nil {
			if strings.TrimSpace(prop.Timezone) != "" {
				tz = prop.Timezone
			}
		}
	}
	if tz == "UTC" {
		if props, err := s.listProperties(r.Context(), p.TenantID); err == nil {
			for _, pr := range props {
				if data.Detail.PropertyID != uuid.Nil && pr.ID == data.Detail.PropertyID && strings.TrimSpace(pr.Timezone) != "" {
					tz = pr.Timezone
					break
				}
			}
			data.Properties = props
		}
	} else if data.Detail.PropertyID == uuid.Nil {
		if props, err := s.listProperties(r.Context(), p.TenantID); err == nil {
			data.Properties = props
		}
	}
	data.PropertyTimezone = tz
	for i, d := range data.Detail.Drafts {
		if d.Status == "draft" {
			dup := data.Detail.Drafts[i]
			data.PendingDraft = &dup
			break
		}
	}
	for _, m := range data.Detail.Messages {
		if m.Direction == "outbound" && m.Status == "failed" {
			data.FailedMessages = append(data.FailedMessages, m)
		}
	}
	if s.usingTestChat() {
		if links, err := s.testchat.ListTestLinks(r.Context(), p.TenantID, data.Detail.Conversation.ID); err == nil {
			data.TestLinks = links
		}
	}
	if names, err := s.memberNameMap(r, p); err == nil {
		data.ActorNames = names
	}
}

func (s *Server) memberNameMap(r *http.Request, p *Principal) (map[string]string, error) {
	members, err := s.listMembers(r.Context(), p.TenantID)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, m := range members {
		name := strings.TrimSpace(m.Name)
		if name == "" {
			name = strings.TrimSpace(m.Email)
		}
		if name == "" {
			continue
		}
		out[m.UserID.String()] = name
	}
	if p != nil {
		if _, ok := out[p.UserID.String()]; !ok {
			n := strings.TrimSpace(p.Name)
			if n == "" {
				n = strings.TrimSpace(p.Email)
			}
			if n != "" {
				out[p.UserID.String()] = n
			}
		}
	}
	return out, nil
}

// inboxReplySend handles the manual composer: no draft required.
func (s *Server) inboxReplySend(w http.ResponseWriter, r *http.Request) {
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
	body := strings.TrimSpace(r.FormValue("body"))
	if body == "" {
		body = strings.TrimSpace(r.FormValue("message"))
	}
	lang := validLanguage(r.FormValue("language"))
	if _, err := s.reply.SendManualReply(r.Context(), p.TenantID, id, p.UserID, body, lang); err != nil {
		s.writeActionError(w, r, "web: send reply", err)
		return
	}
	data := s.refreshInboxData(r, p, id)
	s.postSuccess(w, r, "/inbox/"+id.String(), "inbox_main", data)
}

// inboxMessageRetry requeues one failed outbound message.
func (s *Server) inboxMessageRetry(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	msgID, ok := parsePathUUID(w, r, "messageID")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := s.reply.RetryFailedMessage(r.Context(), p.TenantID, id, msgID, p.UserID); err != nil {
		s.writeActionError(w, r, "web: retry message", err)
		return
	}
	data := s.refreshInboxData(r, p, id)
	s.postSuccess(w, r, "/inbox/"+id.String(), "inbox_main", data)
}

// inboxPropertySet routes an unrouted conversation to a property.
func (s *Server) inboxPropertySet(w http.ResponseWriter, r *http.Request) {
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
	propID, err := uuid.Parse(strings.TrimSpace(r.FormValue("property_id")))
	if err != nil {
		http.Error(w, "property is required", http.StatusBadRequest)
		return
	}
	if err := s.reply.SetConversationProperty(r.Context(), p.TenantID, id, propID, p.UserID); err != nil {
		s.writeActionError(w, r, "web: set conversation property", err)
		return
	}
	data := s.refreshInboxData(r, p, id)
	s.postSuccess(w, r, "/inbox/"+id.String(), "inbox_main", data)
}

// inboxDraftDiscard rejects the pending draft from the composer.
func (s *Server) inboxDraftDiscard(w http.ResponseWriter, r *http.Request) {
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
		s.writeActionError(w, r, "web: discard draft", err)
		return
	}
	data := s.refreshInboxData(r, p, id)
	s.postSuccess(w, r, "/inbox/"+id.String(), "inbox_main", data)
}

var _ = workflow.ErrNotFound
