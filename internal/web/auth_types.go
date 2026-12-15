package web

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

// Principal is the authenticated user in the current tenant (frozen, L0).
type Principal struct {
	UserID          uuid.UUID
	TenantID        uuid.UUID
	TenantName      string
	TenantSlug      string
	Email           string
	Name            string
	Role            string // owner|manager|agent
	IsPlatformAdmin bool
	CSRFToken       string
}

// AuthService is implemented by L1 (internal/web/auth*).
type AuthService interface {
	Login(ctx context.Context, email, password string) (*Principal, string, error)
	PrincipalForToken(ctx context.Context, rawToken string) (*Principal, error)
	Logout(ctx context.Context, rawToken string) error
}

var ErrNotImplemented = errors.New("web: auth not implemented (L1)")

type StubAuth struct{}

func (StubAuth) Login(context.Context, string, string) (*Principal, string, error) {
	return nil, "", ErrNotImplemented
}
func (StubAuth) PrincipalForToken(context.Context, string) (*Principal, error) {
	return nil, ErrNotImplemented
}
func (StubAuth) Logout(context.Context, string) error { return ErrNotImplemented }

type principalCtxKey struct{}

// WithPrincipal stores p in ctx.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalCtxKey{}, p)
}

// PrincipalFromContext returns the principal, or nil.
func PrincipalFromContext(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalCtxKey{}).(*Principal)
	return p
}
