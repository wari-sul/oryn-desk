package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/store"
)

var (
	ErrInvalidCredentials = errors.New("web: invalid credentials")
	ErrInvalidSession     = errors.New("web: invalid session")
	ErrNoMembership       = errors.New("web: user has no tenant membership")
	ErrTenantForbidden    = errors.New("web: user is not a member of tenant")
)

// TenantMember is one member of a tenant, from desk_list_tenant_members().
type TenantMember struct {
	MembershipID uuid.UUID
	UserID       uuid.UUID
	Email        string
	Name         string
	Role         string
}

// DBAuthService implements AuthService against Postgres sessions.
type DBAuthService struct {
	pool *pgxpool.Pool
	ttl  time.Duration
	// sem bounds concurrent Argon2id verifications, each costing ~64 MiB.
	sem chan struct{}
}

func NewDBAuthService(pool *pgxpool.Pool, ttl time.Duration) *DBAuthService {
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	return &DBAuthService{pool: pool, ttl: ttl, sem: make(chan struct{}, argonSemaphoreSize)}
}

// verifyPassword runs VerifyPassword under the concurrency bound. When
// saturated it fails fast with ErrLoginBusy instead of allocating more.
func (s *DBAuthService) verifyPassword(password, encodedHash string) (bool, error) {
	if s != nil && s.sem != nil {
		select {
		case s.sem <- struct{}{}:
			defer func() { <-s.sem }()
		default:
			return false, ErrLoginBusy
		}
	}
	return VerifyPassword(password, encodedHash)
}

// SessionTTL returns the configured session lifetime.
func (s *DBAuthService) SessionTTL() time.Duration { return s.ttl }

type membershipRow struct {
	id         uuid.UUID
	tenantID   uuid.UUID
	tenantName string
	tenantSlug string
	role       string
}

func (m membershipRow) info() MembershipInfo {
	return MembershipInfo{TenantID: m.tenantID, TenantName: m.tenantName, TenantSlug: m.tenantSlug, Role: m.role}
}

type sessionRow struct {
	sessionID uuid.UUID
	principal *Principal
	expiresAt time.Time
}

var (
	dummyHash     string
	dummyHashOnce sync.Once
)

func dummyPasswordHash() string {
	dummyHashOnce.Do(func() {
		h, err := HashPassword("dummy-password-for-timing")
		if err == nil {
			dummyHash = h
		}
	})
	return dummyHash
}

func (s *DBAuthService) Login(ctx context.Context, email, password string) (*Principal, string, error) {
	if s == nil || s.pool == nil {
		return nil, "", errors.New("web: auth service has no pool")
	}
	email = strings.TrimSpace(email)
	var userID uuid.UUID
	var userEmail, name, passwordHash string
	var isAdmin bool
	err := s.pool.QueryRow(ctx, `SELECT user_id, email, name, password_hash, is_platform_admin
		FROM desk_auth_lookup_user($1)`, email).
		Scan(&userID, &userEmail, &name, &passwordHash, &isAdmin)
	if errors.Is(err, pgx.ErrNoRows) {
		if h := dummyPasswordHash(); h != "" {
			if _, verr := s.verifyPassword(password, h); errors.Is(verr, ErrLoginBusy) {
				return nil, "", verr
			}
		}
		return nil, "", ErrInvalidCredentials
	}
	if err != nil {
		return nil, "", fmt.Errorf("web: lookup user: %w", err)
	}
	ok, err := s.verifyPassword(password, passwordHash)
	if err != nil {
		return nil, "", fmt.Errorf("web: verify password: %w", err)
	}
	if !ok {
		return nil, "", ErrInvalidCredentials
	}
	memberships, err := s.listMembershipRows(ctx, userID)
	if err != nil {
		return nil, "", err
	}
	if len(memberships) == 0 {
		return nil, "", ErrNoMembership
	}
	first := memberships[0]
	rawToken, csrfToken, err := randomTokenPair()
	if err != nil {
		return nil, "", err
	}
	if err := s.insertSession(ctx, first.tenantID, userID, rawToken, csrfToken); err != nil {
		return nil, "", err
	}
	return &Principal{
		UserID: userID, TenantID: first.tenantID, TenantName: first.tenantName,
		TenantSlug: first.tenantSlug, Email: userEmail, Name: name, Role: first.role,
		IsPlatformAdmin: isAdmin, CSRFToken: csrfToken,
	}, rawToken, nil
}

func (s *DBAuthService) PrincipalForToken(ctx context.Context, rawToken string) (*Principal, error) {
	row, err := s.lookupSession(ctx, rawToken)
	if err != nil {
		return nil, err
	}
	return row.principal, nil
}

func (s *DBAuthService) Logout(ctx context.Context, rawToken string) error {
	if strings.TrimSpace(rawToken) == "" {
		return nil
	}
	row, err := s.lookupSession(ctx, rawToken)
	if errors.Is(err, ErrInvalidSession) {
		return nil
	}
	if err != nil {
		return err
	}
	return store.WithTenantTx(ctx, s.pool, row.principal.TenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM sessions WHERE id = $1 AND tenant_id = $2`,
			row.sessionID, row.principal.TenantID)
		return err
	})
}

func (s *DBAuthService) ListMemberships(ctx context.Context, userID uuid.UUID) ([]MembershipInfo, error) {
	rows, err := s.listMembershipRows(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]MembershipInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.info())
	}
	return out, nil
}

func (s *DBAuthService) SwitchTenant(ctx context.Context, rawToken string, targetTenantID uuid.UUID) (*Principal, string, error) {
	if targetTenantID == uuid.Nil {
		return nil, "", ErrTenantForbidden
	}
	current, err := s.lookupSession(ctx, rawToken)
	if err != nil {
		return nil, "", err
	}
	memberships, err := s.listMembershipRows(ctx, current.principal.UserID)
	if err != nil {
		return nil, "", err
	}
	var target *membershipRow
	for i := range memberships {
		if memberships[i].tenantID == targetTenantID {
			target = &memberships[i]
			break
		}
	}
	if target == nil {
		return nil, "", ErrTenantForbidden
	}
	if err := store.WithTenantTx(ctx, s.pool, current.principal.TenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM sessions WHERE id = $1 AND tenant_id = $2`,
			current.sessionID, current.principal.TenantID)
		return err
	}); err != nil {
		return nil, "", fmt.Errorf("web: delete old session: %w", err)
	}
	rawToken, csrfToken, err := randomTokenPair()
	if err != nil {
		return nil, "", err
	}
	if err := s.insertSession(ctx, target.tenantID, current.principal.UserID, rawToken, csrfToken); err != nil {
		return nil, "", err
	}
	return &Principal{
		UserID: current.principal.UserID, TenantID: target.tenantID,
		TenantName: target.tenantName, TenantSlug: target.tenantSlug,
		Email: current.principal.Email, Name: current.principal.Name, Role: target.role,
		IsPlatformAdmin: current.principal.IsPlatformAdmin, CSRFToken: csrfToken,
	}, rawToken, nil
}

// ListTenantMembers lists members of tenantID via desk_list_tenant_members().
func (s *DBAuthService) ListTenantMembers(ctx context.Context, tenantID uuid.UUID) ([]TenantMember, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("web: auth service has no pool")
	}
	var out []TenantMember
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT membership_id, user_id, email, name, role
			FROM desk_list_tenant_members() ORDER BY email`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m TenantMember
			if err := rows.Scan(&m.MembershipID, &m.UserID, &m.Email, &m.Name, &m.Role); err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("web: list tenant members: %w", err)
	}
	if out == nil {
		out = []TenantMember{}
	}
	return out, nil
}

func (s *DBAuthService) listMembershipRows(ctx context.Context, userID uuid.UUID) ([]membershipRow, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("web: auth service has no pool")
	}
	if userID == uuid.Nil {
		return []membershipRow{}, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT membership_id, tenant_id, tenant_name, tenant_slug, role
		FROM desk_auth_list_memberships($1) ORDER BY tenant_id, tenant_slug`, userID)
	if err != nil {
		return nil, fmt.Errorf("web: list memberships: %w", err)
	}
	defer rows.Close()
	var out []membershipRow
	for rows.Next() {
		var m membershipRow
		if err := rows.Scan(&m.id, &m.tenantID, &m.tenantName, &m.tenantSlug, &m.role); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if out == nil {
		out = []membershipRow{}
	}
	return out, nil
}

func (s *DBAuthService) lookupSession(ctx context.Context, rawToken string) (*sessionRow, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("web: auth service has no pool")
	}
	if strings.TrimSpace(rawToken) == "" {
		return nil, ErrInvalidSession
	}
	tokenHash := hashSessionToken(rawToken)
	var row sessionRow
	var tenantID, userID uuid.UUID
	var tenantName, tenantSlug, email, name, role, csrf string
	var isAdmin bool
	err := s.pool.QueryRow(ctx, `SELECT session_id, tenant_id, tenant_name, tenant_slug, user_id, user_email, user_name, role, is_platform_admin, csrf_token, expires_at
		FROM desk_auth_lookup_session($1)`, tokenHash).
		Scan(&row.sessionID, &tenantID, &tenantName, &tenantSlug, &userID, &email, &name, &role, &isAdmin, &csrf, &row.expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrInvalidSession
	}
	if err != nil {
		return nil, fmt.Errorf("web: lookup session: %w", err)
	}
	row.principal = &Principal{
		UserID: userID, TenantID: tenantID, TenantName: tenantName, TenantSlug: tenantSlug,
		Email: email, Name: name, Role: role, IsPlatformAdmin: isAdmin, CSRFToken: csrf,
	}
	return &row, nil
}

func (s *DBAuthService) insertSession(ctx context.Context, tenantID, userID uuid.UUID, rawToken, csrfToken string) error {
	expiresAt := time.Now().Add(s.ttl).UTC()
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO sessions (tenant_id, user_id, token_hash, csrf_token, expires_at)
			VALUES ($1, $2, $3, $4, $5)`,
			tenantID, userID, hashSessionToken(rawToken), csrfToken, expiresAt)
		if err != nil {
			return fmt.Errorf("web: insert session: %w", err)
		}
		return nil
	})
}

func hashSessionToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}

func randomTokenPair() (string, string, error) {
	sessionBytes := make([]byte, 32)
	if _, err := rand.Read(sessionBytes); err != nil {
		return "", "", fmt.Errorf("web: session token: %w", err)
	}
	csrfBytes := make([]byte, 32)
	if _, err := rand.Read(csrfBytes); err != nil {
		return "", "", fmt.Errorf("web: csrf token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(sessionBytes),
		base64.RawURLEncoding.EncodeToString(csrfBytes), nil
}
