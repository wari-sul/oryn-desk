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

// MembershipInfo is one tenant membership of a user.
type MembershipInfo struct {
	TenantID   uuid.UUID
	TenantName string
	TenantSlug string
	Role       string
}

// AuthService is implemented by L1 (internal/web/auth*).
type AuthService interface {
	Login(ctx context.Context, email, password string) (*Principal, string, error)
	PrincipalForToken(ctx context.Context, rawToken string) (*Principal, error)
	Logout(ctx context.Context, rawToken string) error
	ListMemberships(ctx context.Context, userID uuid.UUID) ([]MembershipInfo, error)
	SwitchTenant(ctx context.Context, rawToken string, targetTenantID uuid.UUID) (*Principal, string, error)
}

var ErrNotImplemented = errors.New("web: auth not implemented (L1)")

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
