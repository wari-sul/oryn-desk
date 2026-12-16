package web

import (
	"context"
	"net/http"

	"github.com/google/uuid"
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
	data = s.withActionTimezones(r.Context(), p.TenantID, data)
	if isHTMX(r) {
		s.renderPartial(w, r, "action_items_table", data)
		return
	}
	s.renderDashboard(w, r, "action_items.html", data)
}

// withActionTimezones resolves each action item's property time zone so
// item times render in the property zone instead of a bare UTC (#30).
func (s *Server) withActionTimezones(ctx context.Context, tenantID uuid.UUID, data dashboardData) dashboardData {
	zones := map[string]string{}
	if props, err := s.listPropertyViews(ctx, tenantID); err == nil {
		byID := map[string]string{}
		byName := map[string]string{}
		for _, pr := range props {
			zone := pr.Timezone
			if zone == "" {
				zone = "UTC"
			}
			byID[pr.ID.String()] = zone
			if _, ok := byName[pr.Name]; !ok {
				byName[pr.Name] = zone
			}
		}
		for _, it := range data.Actions {
			zone := "UTC"
			if it.PropertyID != nil {
				if z, ok := byID[it.PropertyID.String()]; ok {
					zone = z
				}
			} else if z, ok := byName[it.PropertyName]; ok {
				zone = z
			}
			zones[it.ID.String()] = zone
		}
	}
	data.ActionTimezones = zones
	return data
}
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
		s.writeActionError(w, r, "web: resolve action item", err)
		return
	}
	data := dashboardData{Title: "Action Items", Principal: p, OpenOnly: openOnly, Filter: filter}
	if items, err := s.actions.ListActionItems(r.Context(), p.TenantID, openOnly); err == nil {
		data.Actions = items
	}
	data = s.withActionTimezones(r.Context(), p.TenantID, data)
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
		s.writeActionError(w, r, "web: reopen action item", err)
		return
	}
	data := dashboardData{Title: "Action Items", Principal: p, OpenOnly: openOnly, Filter: filter}
	if items, err := s.actions.ListActionItems(r.Context(), p.TenantID, openOnly); err == nil {
		data.Actions = items
	}
	data = s.withActionTimezones(r.Context(), p.TenantID, data)
	redirectTo := "/action-items?filter=all"
	if filter == "open" {
		redirectTo = "/action-items"
	}
	s.postSuccess(w, r, redirectTo, "action_items_table", data)
}
