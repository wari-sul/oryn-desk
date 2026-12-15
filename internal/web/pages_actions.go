package web

import (
	"net/http"
)

func (s *Server) actionItemsPage(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	filter := r.URL.Query().Get("filter")
	openOnly := filter != "all"
	data := dashboardData{Title: "Action Items", Principal: p, OpenOnly: openOnly, Filter: filter}
	if !openOnly {
		data.Filter = "all"
	} else {
		data.Filter = "open"
	}
	items, err := s.actions.ListActionItems(r.Context(), p.TenantID, openOnly)
	if err != nil {
		data.Error = "Action items are unavailable right now."
	} else {
		data.Actions = items
	}
	if isHTMX(r) {
		s.renderPartial(w, r, "action_items_table", data)
		return
	}
	s.renderDashboard(w, r, "action_items.html", data)
}

func (s *Server) actionItemResolve(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := s.actions.ResolveActionItem(r.Context(), p.TenantID, id, p.UserID); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data := dashboardData{Title: "Action Items", Principal: p, OpenOnly: true, Filter: "open"}
	if items, err := s.actions.ListActionItems(r.Context(), p.TenantID, true); err == nil {
		data.Actions = items
	}
	s.postSuccess(w, r, "/action-items", "action_items_table", data)
}

func (s *Server) actionItemReopen(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := s.actions.ReopenActionItem(r.Context(), p.TenantID, id, p.UserID); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data := dashboardData{Title: "Action Items", Principal: p, OpenOnly: false, Filter: "all"}
	if items, err := s.actions.ListActionItems(r.Context(), p.TenantID, false); err == nil {
		data.Actions = items
	}
	s.postSuccess(w, r, "/action-items?filter=all", "action_items_table", data)
}
