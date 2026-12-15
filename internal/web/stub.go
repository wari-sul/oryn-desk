package web

import (
	"context"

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
