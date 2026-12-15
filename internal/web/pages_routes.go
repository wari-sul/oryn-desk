package web

import "net/http"

func wrap(h http.Handler, mw func(http.Handler) http.Handler) http.Handler {
	if mw == nil {
		return h
	}
	return mw(h)
}

func wrapRole(h http.Handler, mw func(...string) func(http.Handler) http.Handler, roles ...string) http.Handler {
	if mw == nil {
		return h
	}
	return mw(roles...)(h)
}

// RegisterDashboardRoutes wires L7 pages. Middleware comes from L1 (Phase 3).
func (s *Server) RegisterDashboardRoutes(
	mux *http.ServeMux,
	requireAuth func(http.Handler) http.Handler,
	requireRole func(...string) func(http.Handler) http.Handler,
	requireCSRF func(http.Handler) http.Handler,
) {
	auth := func(h http.Handler) http.Handler { return wrap(h, requireAuth) }
	authCSRF := func(h http.Handler) http.Handler { return wrap(wrap(h, requireCSRF), requireAuth) }
	authRoleCSRF := func(h http.Handler, roles ...string) http.Handler {
		return wrap(wrapRole(wrap(h, requireCSRF), requireRole, roles...), requireAuth)
	}

	mux.Handle("GET /inbox", auth(http.HandlerFunc(s.inboxPage)))
	mux.Handle("GET /inbox/{id}", auth(http.HandlerFunc(s.inboxDetailPage)))
	mux.Handle("POST /inbox/{id}/simulate", authCSRF(http.HandlerFunc(s.inboxSimulate)))
	mux.Handle("POST /inbox/{id}/drafts/{draftID}/edit", authCSRF(http.HandlerFunc(s.inboxDraftEdit)))
	mux.Handle("POST /inbox/{id}/drafts/{draftID}/approve", authCSRF(http.HandlerFunc(s.inboxDraftApprove)))
	mux.Handle("POST /inbox/{id}/drafts/{draftID}/reject", authCSRF(http.HandlerFunc(s.inboxDraftReject)))

	mux.Handle("GET /properties", auth(http.HandlerFunc(s.propertiesPage)))
	mux.Handle("GET /properties/{id}", auth(http.HandlerFunc(s.propertyDetailPage)))
	mux.Handle("POST /properties/{id}/knowledge/form", authCSRF(http.HandlerFunc(s.propertyKnowledgeForm)))
	mux.Handle("POST /properties/{id}/knowledge/text", authCSRF(http.HandlerFunc(s.propertyKnowledgeText)))
	mux.Handle("POST /properties/{id}/knowledge/import", authCSRF(http.HandlerFunc(s.propertyKnowledgeImport)))
	mux.Handle("POST /properties/{id}/access", authRoleCSRF(http.HandlerFunc(s.propertyAccessUpdate), "owner", "manager"))
	mux.Handle("POST /properties/{id}/autopilot", authRoleCSRF(http.HandlerFunc(s.propertyAutopilot), "owner", "manager"))

	mux.Handle("GET /action-items", auth(http.HandlerFunc(s.actionItemsPage)))
	mux.Handle("POST /action-items/{id}/resolve", authCSRF(http.HandlerFunc(s.actionItemResolve)))
	mux.Handle("POST /action-items/{id}/reopen", authCSRF(http.HandlerFunc(s.actionItemReopen)))

	mux.Handle("GET /settings", auth(http.HandlerFunc(s.settingsPage)))
	mux.Handle("POST /settings/sync", authRoleCSRF(http.HandlerFunc(s.settingsSync), "owner", "manager"))
	mux.Handle("POST /settings/tone", authRoleCSRF(http.HandlerFunc(s.settingsTone), "owner", "manager"))

	mux.Handle("GET /sandbox", auth(http.HandlerFunc(s.sandboxPage)))
	mux.Handle("POST /sandbox/run", authCSRF(http.HandlerFunc(s.sandboxRun)))
	mux.Handle("POST /sandbox/eval", authCSRF(http.HandlerFunc(s.sandboxEval)))

	mux.Handle("POST /webhooks/pms/mock", http.HandlerFunc(s.handleMockWebhook))
}
