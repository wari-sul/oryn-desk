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
	authRole := func(h http.Handler, roles ...string) http.Handler {
		return wrap(wrapRole(h, requireRole, roles...), requireAuth)
	}
	// Form POSTs get a bounded body before CSRF parsing reads it. The
	// webhook route below keeps its own larger limit and is not wrapped.
	authCSRF := func(h http.Handler) http.Handler {
		return limitFormBody(wrap(wrap(h, requireCSRF), requireAuth))
	}
	authRoleCSRF := func(h http.Handler, roles ...string) http.Handler {
		return limitFormBody(wrap(wrapRole(wrap(h, requireCSRF), requireRole, roles...), requireAuth))
	}

	mux.Handle("GET /inbox", auth(http.HandlerFunc(s.inboxPage)))
	mux.Handle("GET /inbox/{id}", auth(http.HandlerFunc(s.inboxDetailPage)))
	mux.Handle("POST /inbox/{id}/simulate", authCSRF(http.HandlerFunc(s.inboxSimulate)))
	mux.Handle("POST /inbox/{id}/drafts/{draftID}/edit", authCSRF(http.HandlerFunc(s.inboxDraftEdit)))
	mux.Handle("POST /inbox/{id}/drafts/{draftID}/approve", authCSRF(http.HandlerFunc(s.inboxDraftApprove)))
	mux.Handle("POST /inbox/{id}/drafts/{draftID}/reject", authCSRF(http.HandlerFunc(s.inboxDraftReject)))
	mux.Handle("POST /inbox/{id}/drafts/{draftID}/discard", authCSRF(http.HandlerFunc(s.inboxDraftDiscard)))
	mux.Handle("POST /inbox/{id}/reply", authCSRF(http.HandlerFunc(s.inboxReplySend)))
	mux.Handle("POST /inbox/{id}/messages/{messageID}/retry", authCSRF(http.HandlerFunc(s.inboxMessageRetry)))
	mux.Handle("POST /inbox/{id}/property", authCSRF(http.HandlerFunc(s.inboxPropertySet)))

	mux.Handle("GET /properties", auth(http.HandlerFunc(s.propertiesPage)))
	mux.Handle("POST /properties", authRoleCSRF(http.HandlerFunc(s.propertiesCreate), "owner", "manager"))
	mux.Handle("GET /properties/{id}", auth(http.HandlerFunc(s.propertyDetailPage)))
	mux.Handle("GET /properties/{id}/import", authRole(http.HandlerFunc(s.propertyImportPage), "owner", "manager"))
	mux.Handle("GET /properties/{id}/access", auth(http.HandlerFunc(s.propertyAccessPage)))
	mux.Handle("GET /properties/{id}/replies", auth(http.HandlerFunc(s.propertyRepliesPage)))
	mux.Handle("GET /properties/{id}/simulate", auth(http.HandlerFunc(s.propertySimulatePage)))
	mux.Handle("GET /properties/{id}/details", auth(http.HandlerFunc(s.propertyDetailsPage)))
	mux.Handle("POST /properties/{id}/basics", authRoleCSRF(http.HandlerFunc(s.propertyBasicsUpdate), "owner", "manager"))
	mux.Handle("POST /properties/{id}/reply", authRoleCSRF(http.HandlerFunc(s.propertyReplyUpdate), "owner", "manager"))
	mux.Handle("POST /properties/{id}/archive", authRoleCSRF(http.HandlerFunc(s.propertyArchive), "owner", "manager"))
	mux.Handle("POST /properties/{id}/sections", authRoleCSRF(http.HandlerFunc(s.sectionCreate), "owner", "manager"))
	mux.Handle("POST /properties/{id}/sections/move", authRoleCSRF(http.HandlerFunc(s.sectionMove), "owner", "manager"))
	mux.Handle("POST /properties/{id}/sections/bulk-visibility", authRoleCSRF(http.HandlerFunc(s.sectionBulkVisibility), "owner", "manager"))
	mux.Handle("POST /properties/{id}/sections/{sectionID}", authRoleCSRF(http.HandlerFunc(s.sectionUpdate), "owner", "manager"))
	mux.Handle("POST /properties/{id}/sections/{sectionID}/visibility", authRoleCSRF(http.HandlerFunc(s.sectionVisibility), "owner", "manager"))
	mux.Handle("POST /properties/{id}/sections/{sectionID}/delete", authRoleCSRF(http.HandlerFunc(s.sectionDelete), "owner", "manager"))
	mux.Handle("POST /properties/{id}/knowledge/import/preview", authRoleCSRF(http.HandlerFunc(s.importPreview), "owner", "manager"))
	mux.Handle("POST /properties/{id}/knowledge/import/save", authRoleCSRF(http.HandlerFunc(s.importSave), "owner", "manager"))
	mux.Handle("POST /properties/{id}/knowledge/import", authRoleCSRF(http.HandlerFunc(s.propertyKnowledgeImport), "owner", "manager"))
	mux.Handle("POST /properties/{id}/test-links", authRoleCSRF(http.HandlerFunc(s.testBookingCreate), "owner", "manager"))
	mux.Handle("POST /inbox/{id}/test-links/{linkID}/revoke", authCSRF(http.HandlerFunc(s.testLinkRevoke)))
	mux.Handle("POST /properties/{id}/access", authRoleCSRF(http.HandlerFunc(s.propertyAccessUpdateUI), "owner", "manager"))

	mux.Handle("GET /action-items", auth(http.HandlerFunc(s.actionItemsPage)))
	mux.Handle("POST /action-items/{id}/resolve", authCSRF(http.HandlerFunc(s.actionItemResolve)))
	mux.Handle("POST /action-items/{id}/reopen", authCSRF(http.HandlerFunc(s.actionItemReopen)))

	mux.Handle("GET /settings", auth(http.HandlerFunc(s.settingsPage)))
	mux.Handle("POST /settings/sync", authRoleCSRF(http.HandlerFunc(s.settingsSync), "owner", "manager"))
	mux.Handle("POST /settings/tone", authRoleCSRF(http.HandlerFunc(s.settingsTone), "owner", "manager"))

	mux.Handle("GET /sandbox", auth(http.HandlerFunc(s.sandboxPage)))
	mux.Handle("POST /sandbox/run", authRoleCSRF(http.HandlerFunc(s.sandboxRun), "owner", "manager"))
	mux.Handle("POST /sandbox/eval", authRoleCSRF(http.HandlerFunc(s.sandboxEval), "owner", "manager"))
	mux.Handle("POST /sandbox/simulate", authCSRF(http.HandlerFunc(s.sandboxSimulate)))

	mux.Handle("POST /webhooks/pms/mock", http.HandlerFunc(s.handleMockWebhook))
}
