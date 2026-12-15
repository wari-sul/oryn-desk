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

// actionItemFilter resolves the active list filter from the form or query, falling back to def.
func actionItemFilter(r *http.Request, def string) (bool, string) {
	filter := r.FormValue("filter")
	if filter == "" {
		filter = r.URL.Query().Get("filter")
	}
	switch filter {
	case "all":
		return false, "all"
	case "open":
		return true, "open"
	default:
		if def == "all" {
			return false, "all"
		}
		return true, "open"
	}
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
	openOnly, filter := actionItemFilter(r, "open")
	if err := s.actions.ResolveActionItem(r.Context(), p.TenantID, id, p.UserID); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data := dashboardData{Title: "Action Items", Principal: p, OpenOnly: openOnly, Filter: filter}
	if items, err := s.actions.ListActionItems(r.Context(), p.TenantID, openOnly); err == nil {
		data.Actions = items
	}
	redirectTo := "/action-items"
	if filter == "all" {
		redirectTo = "/action-items?filter=all"
	}
	s.postSuccess(w, r, redirectTo, "action_items_table", data)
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
	openOnly, filter := actionItemFilter(r, "all")
	if err := s.actions.ReopenActionItem(r.Context(), p.TenantID, id, p.UserID); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data := dashboardData{Title: "Action Items", Principal: p, OpenOnly: openOnly, Filter: filter}
	if items, err := s.actions.ListActionItems(r.Context(), p.TenantID, openOnly); err == nil {
		data.Actions = items
	}
	redirectTo := "/action-items?filter=all"
	if filter == "open" {
		redirectTo = "/action-items"
	}
	s.postSuccess(w, r, redirectTo, "action_items_table", data)
}
