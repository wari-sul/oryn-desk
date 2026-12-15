package web

import (
	"context"
	"net/http"

	"github.com/google/uuid"
)

// StubAuth is replaced by L1 (internal/web/auth*).
type StubAuth struct{}

func (StubAuth) Login(context.Context, string, string) (*Principal, string, error) {
	return nil, "", ErrNotImplemented
}
func (StubAuth) PrincipalForToken(context.Context, string) (*Principal, error) {
	return nil, ErrNotImplemented
}
func (StubAuth) Logout(context.Context, string) error { return ErrNotImplemented }
func (StubAuth) ListMemberships(context.Context, uuid.UUID) ([]MembershipInfo, error) {
	return nil, ErrNotImplemented
}
func (StubAuth) SwitchTenant(context.Context, string, uuid.UUID) (*Principal, string, error) {
	return nil, "", ErrNotImplemented
}

func (s *Server) stubPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "stub.html", pageData{Title: "ORYN Desk", Body: stubBody(r.URL.Path)})
}

func stubBody(path string) string {
	switch path {
	case "/inbox":
		return "Inbox (L6/L7)"
	case "/properties":
		return "Properties (L3/L7)"
	case "/action-items":
		return "Action items (L6/L7)"
	case "/settings":
		return "Settings (L1/L7)"
	case "/sandbox":
		return "Sandbox (L5/L7)"
	default:
		return "Coming in a later lane."
	}
}

func (s *Server) mockWebhook(w http.ResponseWriter, _ *http.Request) {
	if !s.cfg.MockPMSEnabled {
		writeText(w, http.StatusNotFound, "not found\n")
		return
	}
	writeText(w, http.StatusAccepted, "accepted\n")
}
