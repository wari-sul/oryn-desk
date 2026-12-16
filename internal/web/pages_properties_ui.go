package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/wari-sul/oryn-desk/internal/ai"
	"github.com/wari-sul/oryn-desk/internal/channels"
	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/properties"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

// propertyFromStore maps a store property to the dashboard view model.
func propertyFromStore(p store.Property) propertyView {
	v := propertyView{
		ID: p.ID, IntegrationID: p.IntegrationID, ExternalID: p.ExternalID,
		Name: p.Name, Address: p.Address, Timezone: p.Timezone,
		CheckInTime: p.CheckInTime, CheckOutTime: p.CheckOutTime,
		PreCheckinWindowHours: p.PreCheckinWindowHours,
		AutopilotEnabled:      p.AutopilotEnabled,
		DoorCodeMode:          p.DoorCodeMode,
		ArchivedAt:            p.ArchivedAt,
		AIRepliesEnabled:      p.AIRepliesEnabled,
		ReplyInstructions:     p.ReplyInstructions,
		ReplyLanguage:         p.ReplyLanguage,
		HoldTopics:            append([]string(nil), p.HoldTopics...),
		HostTone:              p.HostTone,
		WifiName:              p.WifiName,
		WifiPassword:          p.WifiPassword,
		DoorCode:              p.DoorCode,
		AccessInstructions:    p.AccessInstructions,
	}
	if v.Timezone == "" {
		v.Timezone = "UTC"
	}
	if v.DoorCodeMode == "" {
		v.DoorCodeMode = knowledge.DoorCodeModeFixed
	}
	return v
}

func (s *Server) usingPropsService() bool {
	if s == nil || s.props == nil {
		return false
	}
	_, ok := s.props.(properties.StubService)
	return !ok
}

func (s *Server) usingSectionsService() bool {
	if s == nil || s.sections == nil {
		return false
	}
	_, ok := s.sections.(knowledge.StubService)
	return !ok
}

func (s *Server) usingTestChat() bool {
	if s == nil || s.testchat == nil {
		return false
	}
	_, ok := s.testchat.(workflow.StubTestChat)
	return !ok
}

// listPropertyViews prefers the property service (tenant scoped, archived
// excluded) and falls back to the dashboard SQL read for stub wiring.
func (s *Server) listPropertyViews(ctx context.Context, tenantID uuid.UUID) ([]propertyView, error) {
	if s.usingPropsService() {
		stored, err := s.props.ListProperties(ctx, tenantID)
		if err != nil {
			return nil, err
		}
		out := make([]propertyView, 0, len(stored))
		for _, p := range stored {
			out = append(out, propertyFromStore(p))
		}
		return out, nil
	}
	return s.listProperties(ctx, tenantID)
}

// getPropertyView returns nil when the property is unknown to this tenant.
func (s *Server) getPropertyView(ctx context.Context, tenantID, id uuid.UUID) (*propertyView, error) {
	if s.usingPropsService() {
		p, err := s.props.GetProperty(ctx, tenantID, id)
		if err != nil {
			if errors.Is(err, properties.ErrNotFound) {
				return nil, nil
			}
			return nil, err
		}
		v := propertyFromStore(p)
		return &v, nil
	}
	return s.getProperty(ctx, tenantID, id)
}

// writePropsError maps service validation and lookup failures to client
// statuses without echoing secrets. Anything else is a 500.
func (s *Server) writePropsError(w http.ResponseWriter, r *http.Request, op string, err error) {
	switch {
	case errors.Is(err, properties.ErrValidation),
		errors.Is(err, knowledge.ErrValidation),
		errors.Is(err, workflow.ErrValidation):
		http.Error(w, "bad request", http.StatusBadRequest)
	case errors.Is(err, properties.ErrNotFound),
		errors.Is(err, knowledge.ErrNotFound),
		errors.Is(err, workflow.ErrNotFound),
		errors.Is(err, workflow.ErrConversationNotFound),
		errors.Is(err, workflow.ErrTestLinkNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, workflow.ErrConflict),
		errors.Is(err, knowledge.ErrPropertyArchived):
		http.Error(w, "conflict", http.StatusConflict)
	case errors.Is(err, knowledge.ErrTooManySections):
		http.Error(w, "section limit reached", http.StatusBadRequest)
	case errors.Is(err, workflow.ErrRateLimited):
		w.Header().Set("Retry-After", "60")
		http.Error(w, "too many messages, please wait a little and try again", http.StatusTooManyRequests)
	default:
		s.writeInternalError(w, r, op, err)
	}
}

// commonTimezones is a short picker of IANA zones. Any valid IANA zone can
// be typed in the text field; the service validates with LoadLocation.
var commonTimezones = []string{
	"UTC",
	"America/New_York", "America/Chicago", "America/Denver", "America/Los_Angeles",
	"America/Anchorage", "Pacific/Honolulu", "America/Toronto", "America/Vancouver",
	"America/Mexico_City", "America/Sao_Paulo", "Europe/London", "Europe/Paris",
	"Europe/Berlin", "Europe/Athens", "Africa/Cairo", "Asia/Dubai", "Asia/Karachi",
	"Asia/Singapore", "Asia/Tokyo", "Asia/Seoul", "Australia/Sydney", "Pacific/Auckland",
}

// propertiesCreate adds a manual property, then opens its detail page.
func (s *Server) propertiesCreate(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	window := int(s.cfg.PreCheckinDefaultHrs)
	if v := strings.TrimSpace(r.FormValue("pre_checkin_window_hours")); v != "" {
		n, err := parseWindowHours(v)
		if err != nil {
			http.Error(w, "pre_checkin_window_hours must be an integer between 0 and 720", http.StatusBadRequest)
			return
		}
		window = n
	}
	created, err := s.props.CreateProperty(r.Context(), p.TenantID, p.UserID, properties.CreateInput{
		Name:                  strings.TrimSpace(r.FormValue("name")),
		Address:               strings.TrimSpace(r.FormValue("address")),
		Timezone:              strings.TrimSpace(r.FormValue("timezone")),
		CheckInTime:           strings.TrimSpace(r.FormValue("check_in_time")),
		CheckOutTime:          strings.TrimSpace(r.FormValue("check_out_time")),
		PreCheckinWindowHours: window,
	})
	if err != nil {
		if errors.Is(err, properties.ErrValidation) {
			s.renderPropertiesWithError(w, r, p, "Check the highlighted fields: "+propsValidationMessage(err))
			return
		}
		s.writePropsError(w, r, "web: create property", err)
		return
	}
	http.Redirect(w, r, "/properties/"+created.ID.String(), http.StatusSeeOther)
}

// renderPropertiesWithError re-renders the list with a 400 and a message.
func (s *Server) renderPropertiesWithError(w http.ResponseWriter, r *http.Request, p *Principal, msg string) {
	data := dashboardData{Title: "Properties", Principal: p, Error: msg, Timezones: commonTimezones}
	if props, err := s.listPropertyViews(r.Context(), p.TenantID); err == nil {
		data.Properties = props
	}
	w.WriteHeader(http.StatusBadRequest)
	s.renderDashboard(w, r, "properties.html", data)
}

// validateAccessInput checks door mode, clock times, and the window hours
// the access form submits. Both the stub and SQL write paths use it.
func validateAccessInput(r *http.Request) error {
	if mode := strings.ToLower(strings.TrimSpace(r.FormValue("door_code_mode"))); mode != "" &&
		mode != "fixed" && mode != "phone_last4" && mode != "none" {
		return fmt.Errorf("door_code_mode must be fixed, phone_last4, or none")
	}
	for _, f := range []struct{ name, value string }{
		{"check_in_time", strings.TrimSpace(r.FormValue("check_in_time"))},
		{"check_out_time", strings.TrimSpace(r.FormValue("check_out_time"))},
	} {
		if f.value != "" && !validClockTime(f.value) {
			return fmt.Errorf("%s must be HH:MM", f.name)
		}
	}
	if v := strings.TrimSpace(r.FormValue("pre_checkin_window_hours")); v != "" {
		if _, err := parseWindowHours(v); err != nil {
			return fmt.Errorf("pre_checkin_window_hours must be an integer between 0 and 720")
		}
	}
	return nil
}

// propsValidationMessage keeps service errors readable for the form.
func propsValidationMessage(err error) string {
	msg := strings.TrimSpace(err.Error())
	if i := strings.Index(msg, ": "); i >= 0 {
		msg = strings.TrimSpace(msg[i+2:])
	}
	if msg == "" {
		return "some fields are invalid."
	}
	return msg
}

func parseWindowHours(v string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 0, err
	}
	if n < 0 || n > maxPreCheckinWindowHours {
		return 0, fmt.Errorf("out of range")
	}
	return n, nil
}

// propertyBasicsUpdate saves name, address, time zone, and check-in/out times.
func (s *Server) propertyBasicsUpdate(w http.ResponseWriter, r *http.Request) {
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
	name := strings.TrimSpace(r.FormValue("name"))
	address := strings.TrimSpace(r.FormValue("address"))
	tz := strings.TrimSpace(r.FormValue("timezone"))
	checkIn := strings.TrimSpace(r.FormValue("check_in_time"))
	checkOut := strings.TrimSpace(r.FormValue("check_out_time"))
	in := properties.UpdateBasicsInput{
		Name: &name, Address: &address, Timezone: &tz,
		CheckInTime: &checkIn, CheckOutTime: &checkOut,
	}
	if rawWin := strings.TrimSpace(r.FormValue("pre_checkin_window_hours")); rawWin != "" {
		window, err := parseWindowHours(rawWin)
		if err != nil {
			http.Error(w, "pre_checkin_window_hours must be an integer between 0 and 720", http.StatusBadRequest)
			return
		}
		in.PreCheckinWindowHours = &window
	}
	if _, err := s.props.UpdateBasics(r.Context(), p.TenantID, id, p.UserID, in); err != nil {
		s.writePropsError(w, r, "web: update property basics", err)
		return
	}
	s.postSuccess(w, r, propertyTabSavedURL(id, "details", "basics"), "", dashboardData{Title: "Properties", Principal: p})
}

// propertyReplyUpdate saves AI reply preferences and the door code mode.
func (s *Server) propertyReplyUpdate(w http.ResponseWriter, r *http.Request) {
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
	aiEnabled := parseBoolValue(r.FormValue("ai_replies_enabled"))
	autoEnabled := parseBoolValue(r.FormValue("autopilot_enabled"))
	tone := strings.TrimSpace(r.FormValue("host_tone"))
	instructions := strings.TrimSpace(r.FormValue("reply_instructions"))
	// Always send a non-nil slice so unchecking every box clears hold_topics.
	holdTopics := make([]string, 0, len(r.PostForm["hold_topics"]))
	for _, raw := range r.PostForm["hold_topics"] {
		if v := strings.ToLower(strings.TrimSpace(raw)); v != "" {
			holdTopics = append(holdTopics, v)
		}
	}
	in := properties.ReplySettingsInput{
		AIRepliesEnabled: &aiEnabled, AutopilotEnabled: &autoEnabled,
		HostTone: &tone, ReplyInstructions: &instructions,
		HoldTopics: &holdTopics,
	}
	if mode := strings.ToLower(strings.TrimSpace(r.FormValue("door_code_mode"))); mode != "" {
		in.DoorCodeMode = &mode
	}
	if language := r.FormValue("reply_language"); language != "" {
		in.ReplyLanguage = &language
	}
	if _, err := s.props.UpdateReplySettings(r.Context(), p.TenantID, id, p.UserID, in); err != nil {
		s.writePropsError(w, r, "web: update reply settings", err)
		return
	}
	s.postSuccess(w, r, propertyTabSavedURL(id, "replies", "reply"), "", dashboardData{Title: "Properties", Principal: p})
}

// propertyAccessUpdateUI saves Wi-Fi, door code, and arrival instructions,
// delegating to the SQL access handler when a database is wired.
func (s *Server) propertyAccessUpdateUI(w http.ResponseWriter, r *http.Request) {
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
	// Validate before the database branch so stub and SQL paths agree.
	if err := validateAccessInput(r); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	prop, err := s.getPropertyView(r.Context(), p.TenantID, id)
	if err != nil {
		s.writePropsError(w, r, "web: load property", err)
		return
	}
	if prop == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	// The SQL access handler is the write path whenever a database is
	// wired (RLS enforces tenancy). Without one there is nothing to
	// persist; keep the audit trail when an audit service is wired.
	if s.pool == nil {
		// Audit metadata names fields only, never values.
		changed := []string{}
		for _, f := range []struct{ name, value string }{
			{"wifi_name", r.FormValue("wifi_name")},
			{"wifi_password", r.FormValue("wifi_password")},
			{"door_code", r.FormValue("door_code")},
			{"access_instructions", r.FormValue("access_instructions")},
			{"check_in_time", strings.TrimSpace(r.FormValue("check_in_time"))},
			{"check_out_time", strings.TrimSpace(r.FormValue("check_out_time"))},
			{"door_code_mode", strings.ToLower(strings.TrimSpace(r.FormValue("door_code_mode")))},
		} {
			if strings.TrimSpace(f.value) != "" {
				changed = append(changed, f.name)
			}
		}
		if v := strings.TrimSpace(r.FormValue("pre_checkin_window_hours")); v != "" {
			changed = append(changed, "pre_checkin_window_hours")
		}
		metadata, _ := json.Marshal(map[string]any{"changed_fields": changed})
		if s.audit != nil {
			_ = s.audit.Record(r.Context(), p.TenantID, &p.UserID, "property.access.update", id.String(), metadata)
		}
		s.postSuccess(w, r, propertyTabSavedURL(id, "access", "access"), "", dashboardData{Title: "Properties", Principal: p})
		return
	}
	s.propertyAccessUpdate(w, r)
}

// propertyArchive archives a property. Archiving is one-way from the app.
func (s *Server) propertyArchive(w http.ResponseWriter, r *http.Request) {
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
	if strings.TrimSpace(r.FormValue("confirm")) != "yes" {
		http.Error(w, "archive confirmation is required", http.StatusBadRequest)
		return
	}
	if err := s.props.ArchiveProperty(r.Context(), p.TenantID, id, p.UserID); err != nil {
		s.writePropsError(w, r, "web: archive property", err)
		return
	}
	if isHTMX(r) {
		w.Header().Set("HX-Redirect", "/properties?saved=archived")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/properties?saved=archived", http.StatusSeeOther)
}

// sectionCreate adds one knowledge topic, defaulting to host-only.
func (s *Server) sectionCreate(w http.ResponseWriter, r *http.Request) {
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
	visibility := strings.ToLower(strings.TrimSpace(r.FormValue("visibility")))
	if visibility == "" {
		visibility = knowledge.VisibilityHost
	} else if visibility != knowledge.VisibilityHost && visibility != knowledge.VisibilityGuest {
		http.Error(w, "visibility must be guest or host", http.StatusBadRequest)
		return
	}
	created, err := s.sections.CreateSection(r.Context(), p.TenantID, id, p.UserID, knowledge.CreateSectionInput{
		Title:      r.FormValue("title"),
		Body:       r.FormValue("body"),
		Visibility: visibility,
	})
	if err != nil {
		s.writePropsError(w, r, "web: create section", err)
		return
	}
	s.postSuccess(w, r, knowledgeRedirectURL(id, created.ID.String(), "", "", "topic_created"), "", dashboardData{Title: "Properties", Principal: p})
}

// sectionUpdate edits title, body, and visibility of one topic. Omitting
// visibility preserves the stored setting so host-only topics never flip.
func (s *Server) sectionUpdate(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	sectionID, ok := parsePathUUID(w, r, "sectionID")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	title := r.FormValue("title")
	body := r.FormValue("body")
	in := knowledge.UpdateSectionInput{Title: &title, Body: &body}
	if rawVis := strings.ToLower(strings.TrimSpace(r.FormValue("visibility"))); rawVis != "" {
		if rawVis != knowledge.VisibilityHost && rawVis != knowledge.VisibilityGuest {
			http.Error(w, "visibility must be guest or host", http.StatusBadRequest)
			return
		}
		in.Visibility = &rawVis
	}
	if _, err := s.sections.UpdateSection(r.Context(), p.TenantID, id, sectionID, p.UserID, in); err != nil {
		s.writePropsError(w, r, "web: update section", err)
		return
	}
	s.postSuccess(w, r, knowledgeRedirectURL(id, sectionID.String(), r.FormValue("filter"), r.FormValue("q"), "topic_saved"), "", dashboardData{Title: "Properties", Principal: p})
}

// sectionVisibility changes one topic's visibility in a single click.
func (s *Server) sectionVisibility(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	sectionID, ok := parsePathUUID(w, r, "sectionID")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	vis := strings.ToLower(strings.TrimSpace(r.FormValue("visibility")))
	if vis != knowledge.VisibilityHost && vis != knowledge.VisibilityGuest {
		http.Error(w, "visibility must be guest or host", http.StatusBadRequest)
		return
	}
	if _, err := s.sections.UpdateSection(r.Context(), p.TenantID, id, sectionID, p.UserID, knowledge.UpdateSectionInput{
		Visibility: &vis,
	}); err != nil {
		s.writePropsError(w, r, "web: update section visibility", err)
		return
	}
	selected := r.FormValue("selected_topic")
	if selected == "" {
		selected = sectionID.String()
	}
	s.postSuccess(w, r, knowledgeRedirectURL(id, selected, r.FormValue("filter"), r.FormValue("q"), "visibility"), "", dashboardData{Title: "Properties", Principal: p})
}

// sectionBulkVisibility applies visibility only to the selected topic IDs.
func (s *Server) sectionBulkVisibility(w http.ResponseWriter, r *http.Request) {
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
	vis := strings.ToLower(strings.TrimSpace(r.FormValue("visibility")))
	if vis != knowledge.VisibilityHost && vis != knowledge.VisibilityGuest {
		http.Error(w, "visibility must be guest or host", http.StatusBadRequest)
		return
	}
	rawIDs := r.PostForm["section_ids"]
	if len(rawIDs) == 0 {
		http.Error(w, "select at least one topic", http.StatusBadRequest)
		return
	}
	ids := make([]uuid.UUID, 0, len(rawIDs))
	seen := make(map[uuid.UUID]bool, len(rawIDs))
	for _, raw := range rawIDs {
		sid, err := uuid.Parse(strings.TrimSpace(raw))
		if err != nil {
			http.Error(w, "invalid topic id", http.StatusBadRequest)
			return
		}
		if !seen[sid] {
			seen[sid] = true
			ids = append(ids, sid)
		}
	}
	for _, sid := range ids {
		if _, err := s.sections.UpdateSection(r.Context(), p.TenantID, id, sid, p.UserID, knowledge.UpdateSectionInput{
			Visibility: &vis,
		}); err != nil {
			s.writePropsError(w, r, "web: bulk update section visibility", err)
			return
		}
	}
	s.postSuccess(w, r, knowledgeRedirectURL(id, r.FormValue("selected_topic"), r.FormValue("filter"), r.FormValue("q"), "visibility"), "", dashboardData{Title: "Properties", Principal: p})
}

// sectionDelete removes one knowledge topic.
func (s *Server) sectionDelete(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	sectionID, ok := parsePathUUID(w, r, "sectionID")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := s.sections.DeleteSection(r.Context(), p.TenantID, id, sectionID, p.UserID); err != nil {
		s.writePropsError(w, r, "web: delete section", err)
		return
	}
	s.postSuccess(w, r, knowledgeRedirectURL(id, "", r.FormValue("filter"), r.FormValue("q"), "topic_deleted"), "", dashboardData{Title: "Properties", Principal: p})
}

// sectionMove shifts one topic up or down and persists the full order.
func (s *Server) sectionMove(w http.ResponseWriter, r *http.Request) {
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
	sectionID, err := uuid.Parse(strings.TrimSpace(r.FormValue("section_id")))
	if err != nil {
		http.Error(w, "section is required", http.StatusBadRequest)
		return
	}
	dir := strings.ToLower(strings.TrimSpace(r.FormValue("direction")))
	if dir != "up" && dir != "down" {
		http.Error(w, "direction must be up or down", http.StatusBadRequest)
		return
	}
	current, err := s.sections.ListSections(r.Context(), p.TenantID, id)
	if err != nil {
		s.writePropsError(w, r, "web: list sections", err)
		return
	}
	at := -1
	for i, sec := range current {
		if sec.ID == sectionID {
			at = i
			break
		}
	}
	if at < 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	swap := at - 1
	if dir == "down" {
		swap = at + 1
	}
	if swap >= 0 && swap < len(current) {
		current[at], current[swap] = current[swap], current[at]
		ordered := make([]uuid.UUID, 0, len(current))
		for _, sec := range current {
			ordered = append(ordered, sec.ID)
		}
		if err := s.sections.ReorderSections(r.Context(), p.TenantID, id, p.UserID, ordered); err != nil {
			s.writePropsError(w, r, "web: reorder sections", err)
			return
		}
	}
	s.postSuccess(w, r, knowledgeRedirectURL(id, sectionID.String(), r.FormValue("filter"), r.FormValue("q"), "topic_moved"), "", dashboardData{Title: "Properties", Principal: p})
}

func knowledgeRedirectURL(id uuid.UUID, topicID, filter, query, saved string) string {
	v := url.Values{}
	if parsed, err := uuid.Parse(strings.TrimSpace(topicID)); err == nil && parsed != uuid.Nil {
		v.Set("topic", parsed.String())
	}
	if f := normalizeTopicFilter(filter); f != "" && f != "all" {
		v.Set("filter", f)
	}
	if q := strings.TrimSpace(query); q != "" {
		v.Set("q", q)
	}
	if saved != "" {
		v.Set("saved", saved)
	}
	base := "/properties/" + id.String()
	if encoded := v.Encode(); encoded != "" {
		return base + "?" + encoded
	}
	return base
}

// importPreview parses pasted or uploaded markdown and shows the topics
// it would create, with suspect credential lines highlighted.
func (s *Server) importPreview(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	doc, filename, err := readImportDoc(w, r)
	if err != nil {
		return
	}
	if len(doc) > knowledge.MaxMarkdownBytes {
		s.renderImportTooLarge(w, r, p, id, len(doc), filename)
		return
	}
	parsed, err := knowledge.ParseMarkdown(doc)
	if err != nil {
		if errors.Is(err, knowledge.ErrValidation) && len(doc) > knowledge.MaxMarkdownBytes {
			s.renderImportTooLarge(w, r, p, id, len(doc), filename)
			return
		}
		s.writePropsError(w, r, "web: parse markdown", err)
		return
	}
	data, err := s.propertyDetailDataForTab(r, p, id, "import")
	if err != nil {
		s.writePropsError(w, r, "web: load property", err)
		return
	}
	if data == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	previewRows := make([]importPreviewSection, 0, len(parsed))
	for _, sec := range parsed {
		previewRows = append(previewRows, importPreviewSection{
			Title:        sec.Title,
			FirstLines:   firstLinesPreview(sec.Body, 2),
			SuspectLines: sec.SuspectLines,
		})
	}
	data.ImportPreview = &importPreview{Filename: filename, Raw: doc, Sections: previewRows}
	s.renderDashboard(w, r, "property_detail.html", *data)
}

func firstLinesPreview(body string, maxLines int) string {
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		out = append(out, trimmed)
		if len(out) >= maxLines {
			break
		}
	}
	return strings.Join(out, "\n")
}

// readImportDoc prefers an uploaded .md file, falling back to pasted text.
func readImportDoc(w http.ResponseWriter, r *http.Request) (string, string, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
	if err := r.ParseMultipartForm(1 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		if errors.Is(err, &http.MaxBytesError{}) {
			http.Error(w, "upload is too large", http.StatusRequestEntityTooLarge)
			return "", "", err
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return "", "", err
		}
	}
	if r.MultipartForm != nil {
		// An untouched file input still submits an empty part; only a
		// real upload wins over the pasted text.
		if files := r.MultipartForm.File["md_file"]; len(files) > 0 && files[0] != nil &&
			strings.TrimSpace(files[0].Filename) != "" && files[0].Size > 0 {
			fh := files[0]
			if fh.Size > int64(knowledge.MaxMarkdownBytes)+1024 {
				return "", "", errImportTooLarge
			}
			f, err := files[0].Open()
			if err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return "", "", err
			}
			defer f.Close()
			raw, err := io.ReadAll(io.LimitReader(f, int64(knowledge.MaxMarkdownBytes)+2))
			if err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return "", "", err
			}
			return string(raw), fh.Filename, nil
		}
	}
	doc := strings.TrimSpace(r.FormValue("markdown"))
	if doc == "" {
		http.Error(w, "paste markdown or choose a .md file", http.StatusBadRequest)
		return "", "", errImportEmpty
	}
	return doc, "", nil
}

var errImportTooLarge = errors.New("web: import document exceeds the size limit")
var errImportEmpty = errors.New("web: import document is empty")

// renderImportTooLarge shows a readable size error on the import step.
func (s *Server) renderImportTooLarge(w http.ResponseWriter, r *http.Request, p *Principal, id uuid.UUID, size int, filename string) {
	data, err := s.propertyDetailDataForTab(r, p, id, "import")
	if err != nil {
		s.writePropsError(w, r, "web: load property", err)
		return
	}
	if data == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	kb := float64(size) / 1024
	data.ImportError = "That document is " + formatKB(kb) + ", over the 200 KB limit. Trim it or split it into smaller files and try again."
	if filename != "" {
		data.ImportError += " File: " + filename + "."
	}
	w.WriteHeader(http.StatusBadRequest)
	s.renderDashboard(w, r, "property_detail.html", *data)
}

func formatKB(kb float64) string {
	if kb >= 1024 {
		return fmt.Sprintf("%.1f MB", kb/1024)
	}
	return fmt.Sprintf("%.0f KB", kb)
}

// importSave stores the previewed sections the host ticked, host-only by
// default, then flips the ones marked guests-can-see.
func (s *Server) importSave(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	doc := r.FormValue("markdown")
	if strings.TrimSpace(doc) == "" {
		http.Error(w, "preview expired, run the import again", http.StatusBadRequest)
		return
	}
	if len(doc) > knowledge.MaxMarkdownBytes {
		s.renderImportTooLarge(w, r, p, id, len(doc), "")
		return
	}
	parsed, err := knowledge.ParseMarkdown(doc)
	if err != nil {
		s.writePropsError(w, r, "web: parse markdown", err)
		return
	}
	chosenIdx := map[int]bool{}
	for _, raw := range r.PostForm["include"] {
		var i int
		if _, err := fmt.Sscanf(strings.TrimSpace(raw), "%d", &i); err == nil && i >= 0 && i < len(parsed) {
			chosenIdx[i] = true
		}
	}
	if len(chosenIdx) == 0 {
		http.Error(w, "tick at least one section to import", http.StatusBadRequest)
		return
	}
	chosen := make([]knowledge.ParsedSection, 0, len(chosenIdx))
	guestIdx := make([]int, 0, len(chosenIdx))
	bulkGuest := parseBoolValue(r.FormValue("all_guest"))
	pos := 0
	for i, sec := range parsed {
		if !chosenIdx[i] {
			continue
		}
		chosen = append(chosen, sec)
		if bulkGuest || parseBoolValue(r.FormValue(fmt.Sprintf("guest_%d", i))) {
			guestIdx = append(guestIdx, pos)
		}
		pos++
	}
	created, err := s.sections.SaveImportedSections(r.Context(), p.TenantID, id, p.UserID, chosen)
	if err != nil {
		s.writePropsError(w, r, "web: import sections", err)
		return
	}
	for _, gi := range guestIdx {
		if gi < 0 || gi >= len(created) {
			continue
		}
		vis := knowledge.VisibilityGuest
		if _, err := s.sections.UpdateSection(r.Context(), p.TenantID, id, created[gi].ID, p.UserID, knowledge.UpdateSectionInput{Visibility: &vis}); err != nil {
			s.writePropsError(w, r, "web: set section visibility", err)
			return
		}
	}
	s.postSuccess(w, r, propertySavedURL(id, "imported"), "", dashboardData{Title: "Properties", Principal: p})
}

// testBookingCreate builds a guest test booking and shows its private link once.
func (s *Server) testBookingCreate(w http.ResponseWriter, r *http.Request) {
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
	prop, err := s.getPropertyView(r.Context(), p.TenantID, id)
	if err != nil {
		s.writePropsError(w, r, "web: load property", err)
		return
	}
	if prop == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	loc := loadLocation(prop.Timezone)
	checkIn, err := parseLocalDateTime(strings.TrimSpace(r.FormValue("check_in")), loc)
	if err != nil {
		http.Error(w, "check-in must be a valid date and time", http.StatusBadRequest)
		return
	}
	checkOut, err := parseLocalDateTime(strings.TrimSpace(r.FormValue("check_out")), loc)
	if err != nil {
		http.Error(w, "check-out must be a valid date and time", http.StatusBadRequest)
		return
	}
	status := strings.ToLower(strings.TrimSpace(r.FormValue("status")))
	if status == "" {
		status = "inquiry"
	}
	channelName, ok := channels.Canonical(r.FormValue("channel"))
	if !ok {
		http.Error(w, "channel is required", http.StatusBadRequest)
		return
	}
	created, err := s.testchat.CreateTestBooking(r.Context(), p.TenantID, p.UserID, workflow.CreateTestBookingInput{
		PropertyID: id,
		GuestName:  strings.TrimSpace(r.FormValue("guest_name")),
		GuestPhone: strings.TrimSpace(r.FormValue("guest_phone")),
		GuestEmail: strings.TrimSpace(r.FormValue("guest_email")),
		Language:   validLanguage(r.FormValue("language")),
		Channel:    channelName,
		CheckIn:    checkIn.UTC(),
		CheckOut:   checkOut.UTC(),
		Status:     status,
	})
	if err != nil {
		s.writePropsError(w, r, "web: create test booking", err)
		return
	}
	data, err := s.propertyDetailDataForTab(r, p, id, "simulate")
	if err != nil {
		s.writePropsError(w, r, "web: load property", err)
		return
	}
	if data == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	data.TestBooking = &testBookingResult{
		Code:         created.Token,
		GuestURL:     guestSignInURL(r),
		ChannelLabel: channels.Label(channelName),
		Status:       created.Status,
		ExpiresAt:    created.ExpiresAt,
	}
	s.renderDashboard(w, r, "property_detail.html", *data)
}

// testLinkRevoke revokes one test link from the inbox thread details.
func (s *Server) testLinkRevoke(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	convID, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	linkID, ok := parsePathUUID(w, r, "linkID")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := s.testchat.RevokeTestLink(r.Context(), p.TenantID, linkID, p.UserID); err != nil {
		s.writePropsError(w, r, "web: revoke test link", err)
		return
	}
	data := s.refreshInboxData(r, p, convID)
	s.postSuccess(w, r, "/inbox/"+convID.String(), "inbox_main", data)
}

// guestSignInURL builds the guest sign-in address (/guest).
func guestSignInURL(r *http.Request) string {
	host := strings.TrimSpace(r.Host)
	if host == "" {
		return "/guest"
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if v := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); v != "" {
		scheme = strings.ToLower(strings.Split(v, ",")[0])
	}
	return scheme + "://" + host + "/guest"
}

// parseLocalDateTime reads a datetime-local value in the property zone.
func parseLocalDateTime(v string, loc *time.Location) (time.Time, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, fmt.Errorf("missing datetime")
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, v, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid datetime %q", v)
}

// propertyImportPage, propertyAccessPage, propertyRepliesPage,
// propertySimulatePage, and propertyDetailsPage each serve one tab URL.
func (s *Server) propertyImportPage(w http.ResponseWriter, r *http.Request) {
	s.renderPropertyTab(w, r, "import")
}
func (s *Server) propertyAccessPage(w http.ResponseWriter, r *http.Request) {
	s.renderPropertyTab(w, r, "access")
}
func (s *Server) propertyRepliesPage(w http.ResponseWriter, r *http.Request) {
	s.renderPropertyTab(w, r, "replies")
}
func (s *Server) propertySimulatePage(w http.ResponseWriter, r *http.Request) {
	s.renderPropertyTab(w, r, "simulate")
}
func (s *Server) propertyDetailsPage(w http.ResponseWriter, r *http.Request) {
	s.renderPropertyTab(w, r, "details")
}

func (s *Server) renderPropertyTab(w http.ResponseWriter, r *http.Request, tab string) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	data, err := s.propertyDetailDataForTab(r, p, id, tab)
	if err != nil {
		s.writePropsError(w, r, "web: load property", err)
		return
	}
	if data == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	s.renderDashboard(w, r, "property_detail.html", *data)
}

var suggestedTopicNames = []string{
	"House rules",
	"Check-in and check-out",
	"Parking",
	"Amenities",
	"Where things are",
	"Equipment guides",
	"Cancellation and fees",
	"Local tips",
}

// propertyDetailData loads the property detail model for the default Knowledge tab.
func (s *Server) propertyDetailData(r *http.Request, p *Principal, id uuid.UUID) (*dashboardData, error) {
	return s.propertyDetailDataForTab(r, p, id, "knowledge")
}

// propertyDetailDataForTab loads the shared header, missing links, and the
// active tab state. Secrets stay redacted from GET HTML for every role.
func (s *Server) propertyDetailDataForTab(r *http.Request, p *Principal, id uuid.UUID, tab string) (*dashboardData, error) {
	prop, err := s.getPropertyView(r.Context(), p.TenantID, id)
	if err != nil {
		return nil, err
	}
	if prop == nil {
		return nil, nil
	}
	// Compute access completeness before redacting credentials so Missing
	// stays accurate for every role without leaking values.
	hasAccess := propertyHasAccess(prop)

	view := *prop
	view.WifiPassword = ""
	if p.Role != "owner" && p.Role != "manager" {
		view.DoorCode = ""
		view.WifiName = ""
		view.AccessInstructions = ""
	}
	if tab == "" {
		tab = "knowledge"
	}
	data := dashboardData{
		Title:            view.Name,
		Principal:        p,
		Property:         &view,
		PropertyTab:      tab,
		Message:          savedMessage(r.URL.Query().Get("saved")),
		Timezones:        commonTimezones,
		SuggestedTopics:  suggestedTopicNames,
		HoldTopicOptions: buildHoldTopicOptions(view.HoldTopics),
		HoldTopicLabels:  holdTopicLabels(view.HoldTopics),
		ChannelOptions:   buildChannelOptions(),
	}

	var allLegacy []legacyKnowledgeView
	if bundle, err := s.knowledge.GetBundle(r.Context(), p.TenantID, id); err == nil {
		for _, it := range bundle.Items {
			if it.Source == knowledge.SourceSection {
				continue
			}
			if lv, ok := buildLegacyKnowledgeView(it); ok {
				allLegacy = append(allLegacy, lv)
			}
		}
	}
	var allSections []knowledge.Section
	if s.usingSectionsService() {
		if secs, err := s.sections.ListSections(r.Context(), p.TenantID, id); err == nil {
			allSections = secs
		}
	}

	data.Missing = missingChecklist(id, hasAccess, allLegacy, allSections)
	data.AllTopicsCount = len(allSections) + len(allLegacy)
	if len(allSections) > 0 {
		data.FirstSectionID = allSections[0].ID.String()
		data.LastSectionID = allSections[len(allSections)-1].ID.String()
	}

	if tab == "knowledge" {
		populateKnowledgeTab(&data, r, p, allSections, allLegacy)
	} else {
		data.Sections = allSections
		data.LegacyKnowledge = allLegacy
	}
	return &data, nil
}

func buildChannelOptions() []channelOption {
	supported := channels.Supported()
	opts := make([]channelOption, 0, len(supported))
	for _, key := range supported {
		opts = append(opts, channelOption{
			Value: key,
			Label: channels.Label(key),
		})
	}
	return opts
}

func buildHoldTopicOptions(selected []string) []holdTopicOption {
	active := make(map[string]bool, len(selected))
	for _, t := range selected {
		active[strings.ToLower(strings.TrimSpace(t))] = true
	}
	opts := make([]holdTopicOption, 0, len(events.HoldTopics))
	for _, topic := range events.HoldTopics {
		opts = append(opts, holdTopicOption{
			Value:   topic,
			Label:   ai.HoldTopicLabel(topic),
			Checked: active[topic],
		})
	}
	return opts
}

func holdTopicLabels(selected []string) []string {
	active := make(map[string]bool, len(selected))
	for _, t := range selected {
		active[strings.ToLower(strings.TrimSpace(t))] = true
	}
	var labels []string
	for _, topic := range events.HoldTopics {
		if active[topic] {
			labels = append(labels, ai.HoldTopicLabel(topic))
		}
	}
	return labels
}

func populateKnowledgeTab(data *dashboardData, r *http.Request, p *Principal, allSections []knowledge.Section, allLegacy []legacyKnowledgeView) {
	q := r.URL.Query()
	filter := normalizeTopicFilter(q.Get("filter"))
	search := strings.TrimSpace(q.Get("q"))
	data.TopicFilter = filter
	data.TopicQuery = search
	if data.Property != nil {
		pid := data.Property.ID
		data.TopicBackHref = knowledgeRedirectURL(pid, "", filter, search, "")
		data.FilterAllHref = knowledgeRedirectURL(pid, "", "all", search, "")
		data.FilterGuestsHref = knowledgeRedirectURL(pid, "", "guests", search, "")
		data.FilterHostHref = knowledgeRedirectURL(pid, "", "host", search, "")
		addQ := url.Values{}
		addQ.Set("new", "1")
		if filter != "all" {
			addQ.Set("filter", filter)
		}
		data.AddTopicHref = "/properties/" + pid.String() + "?" + addQ.Encode()
	}

	filteredSections := make([]knowledge.Section, 0, len(allSections))
	for _, sec := range allSections {
		if matchesTopicFilter(sec.Visibility, sec.Title, sec.Body, filter, search) {
			filteredSections = append(filteredSections, sec)
		}
	}
	filteredLegacy := make([]legacyKnowledgeView, 0, len(allLegacy))
	for _, lv := range allLegacy {
		if matchesTopicFilter(lv.Visibility, lv.Title, lv.Body, filter, search) {
			filteredLegacy = append(filteredLegacy, lv)
		}
	}
	data.Sections = filteredSections
	data.LegacyKnowledge = filteredLegacy

	canEdit := p != nil && (p.Role == "owner" || p.Role == "manager")
	draftTitle := strings.TrimSpace(q.Get("title"))
	if canEdit && (parseBoolValue(q.Get("new")) || draftTitle != "") {
		data.NewTopicMode = true
		data.DraftTitle = draftTitle
		data.HasSelectedPane = true
		return
	}
	if legacyRaw := strings.TrimSpace(q.Get("legacy")); legacyRaw != "" {
		if legacyID, err := uuid.Parse(legacyRaw); err == nil {
			for i := range allLegacy {
				if allLegacy[i].ID == legacyID {
					sel := allLegacy[i]
					data.SelectedLegacy = &sel
					data.HasSelectedPane = true
					return
				}
			}
		}
	}
	if topicRaw := strings.TrimSpace(q.Get("topic")); topicRaw != "" {
		if topicID, err := uuid.Parse(topicRaw); err == nil {
			for i := range allSections {
				if allSections[i].ID == topicID {
					sel := allSections[i]
					data.SelectedTopic = &sel
					data.HasSelectedPane = true
					return
				}
			}
		}
	}
	// Default desktop selection when no query selection is active: phone
	// stays list-first because HasSelectedPane remains false.
	if len(filteredSections) > 0 {
		sel := filteredSections[0]
		data.SelectedTopic = &sel
	} else if len(filteredLegacy) > 0 {
		sel := filteredLegacy[0]
		data.SelectedLegacy = &sel
	} else if canEdit && len(allSections) == 0 && len(allLegacy) == 0 {
		data.NewTopicMode = true
	}
}

func normalizeTopicFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "guests", "guest":
		return "guests"
	case "host":
		return "host"
	default:
		return "all"
	}
}

func matchesTopicFilter(visibility, title, body, filter, search string) bool {
	isGuest := knowledge.GuestVisible(visibility)
	switch filter {
	case "guests":
		if !isGuest {
			return false
		}
	case "host":
		if isGuest {
			return false
		}
	}
	if search != "" {
		needle := strings.ToLower(search)
		if !strings.Contains(strings.ToLower(title), needle) && !strings.Contains(strings.ToLower(body), needle) {
			return false
		}
	}
	return true
}

func buildLegacyKnowledgeView(it knowledge.StructuredKnowledge) (legacyKnowledgeView, bool) {
	var parts []string
	if ft := strings.TrimSpace(it.FreeText); ft != "" {
		parts = append(parts, ft)
	}
	if fieldsText := formatLegacyFields(it.Fields); fieldsText != "" {
		parts = append(parts, fieldsText)
	}
	body := strings.TrimSpace(strings.Join(parts, "\n\n"))
	if body == "" {
		return legacyKnowledgeView{}, false
	}
	title := strings.TrimSpace(it.Title)
	sourceLabel := legacySourceLabel(it.Source)
	if title == "" {
		title = sourceLabel
	}
	vis := knowledge.VisibilityHost
	if knowledge.GuestVisible(it.Visibility) {
		vis = knowledge.VisibilityGuest
	}
	id := it.ID
	if id == uuid.Nil {
		id = uuid.NewSHA1(uuid.NameSpaceOID, []byte(it.Source+":"+title))
	}
	return legacyKnowledgeView{
		ID:          id,
		Title:       title,
		Source:      it.Source,
		SourceLabel: sourceLabel,
		Visibility:  vis,
		Body:        body,
		UpdatedAt:   it.UpdatedAt,
	}, true
}

func legacySourceLabel(source string) string {
	switch source {
	case knowledge.SourcePMSImport:
		return "PMS import"
	case knowledge.SourceForm:
		return "Earlier form"
	case knowledge.SourceFreeText:
		return "Earlier notes"
	default:
		return humanizeLabel(source)
	}
}

func formatLegacyFields(raw json.RawMessage) string {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		val := strings.TrimSpace(knowledgeValueToString(m[k]))
		if val == "" {
			continue
		}
		lines = append(lines, humanizeLabel(k)+": "+val)
	}
	return strings.Join(lines, "\n")
}

func propertyHasAccess(prop *propertyView) bool {
	if prop == nil {
		return false
	}
	if strings.TrimSpace(prop.AccessInstructions) == "" {
		return false
	}
	return strings.TrimSpace(prop.WifiPassword) != "" ||
		strings.TrimSpace(prop.DoorCode) != "" ||
		prop.DoorCodeMode == knowledge.DoorCodeModePhoneLast4
}

// missingChecklist names setup gaps with direct links to fix each one.
func missingChecklist(propID uuid.UUID, hasAccess bool, legacy []legacyKnowledgeView, sections []knowledge.Section) []missingItem {
	base := "/properties/" + propID.String()
	var missing []missingItem
	if !hasAccess {
		missing = append(missing, missingItem{Label: "Access", Href: base + "/access"})
	}
	hay := checklistHaystack(legacy, sections)
	if !strings.Contains(hay, "park") {
		missing = append(missing, missingItem{Label: "Parking", Href: base + "?new=1&title=" + url.QueryEscape("Parking")})
	}
	if !strings.Contains(hay, "house rule") && !strings.Contains(hay, "rules") {
		missing = append(missing, missingItem{Label: "House rules", Href: base + "?new=1&title=" + url.QueryEscape("House rules")})
	}
	if !strings.Contains(hay, "check-out") && !strings.Contains(hay, "checkout") && !strings.Contains(hay, "check out") {
		missing = append(missing, missingItem{Label: "Check-out", Href: base + "?new=1&title=" + url.QueryEscape("Check-out")})
	}
	return missing
}

func checklistHaystack(legacy []legacyKnowledgeView, sections []knowledge.Section) string {
	var b strings.Builder
	for _, lv := range legacy {
		b.WriteString("\n" + lv.Title + "\n" + lv.Body)
	}
	for _, sec := range sections {
		b.WriteString("\n" + sec.Title + "\n" + sec.Body)
	}
	return strings.ToLower(b.String())
}
