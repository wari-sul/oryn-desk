package store

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/argon2"
)

// Fixed seed IDs (demo fixture only; inserts are ON CONFLICT DO NOTHING).
var (
	SeedTenantA        = uuid.MustParse("11111111-1111-4111-8111-111111111111")
	SeedTenantB        = uuid.MustParse("22222222-2222-4222-8222-222222222222")
	SeedOwnerUserID    = uuid.MustParse("33333333-3333-4333-8333-333333333333")
	SeedManagerUserID  = uuid.MustParse("44444444-4444-4444-8444-444444444444")
	SeedIntegrationID  = uuid.MustParse("55555555-5555-4555-8555-555555555555")
	SeedPropertyID     = uuid.MustParse("66666666-6666-4666-8666-666666666666")
	SeedGuestID        = uuid.MustParse("77777777-7777-4777-8777-777777777777")
	SeedReservationID  = uuid.MustParse("88888888-8888-4888-8888-888888888888")
	SeedConversationID = uuid.MustParse("99999999-9999-4999-8999-999999999999")
	SeedMessageID      = uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	SeedKnowledgeID    = uuid.MustParse("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
)

// SeedOptions configures Seed. Zero values use demo defaults.
type SeedOptions struct {
	OwnerEmail      string
	OwnerPassword   string // plaintext, hashed with argon2id; demo only
	OwnerName       string
	ManagerEmail    string
	ManagerPassword string
}

// HashPassword returns an argon2id hash (PHC string).
func HashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	h := argon2.IDKey([]byte(password), salt, 1, 64*1024, 4, 32)
	return fmt.Sprintf("$argon2id$v=19$m=65536,t=1,p=4$%s$%s",
		base64.RawURLEncoding.EncodeToString(salt),
		base64.RawURLEncoding.EncodeToString(h)), nil
}

// Seed loads the demo fixture on an owner connection (not the app pool).
// The app role cannot create tenants or users, so callers must pass an
// owner *pgx.Conn. Idempotent: fixed IDs plus ON CONFLICT DO NOTHING.
func Seed(ctx context.Context, conn *pgx.Conn, opts SeedOptions) error {
	if opts.OwnerEmail == "" {
		opts.OwnerEmail = "owner@demo.oryn.local"
	}
	if opts.OwnerPassword == "" {
		opts.OwnerPassword = "demo-password"
	}
	if opts.OwnerName == "" {
		opts.OwnerName = "Demo Owner"
	}
	if opts.ManagerEmail == "" {
		opts.ManagerEmail = "manager@demo.oryn.local"
	}
	if opts.ManagerPassword == "" {
		opts.ManagerPassword = "demo-password"
	}
	ownerHash, err := HashPassword(opts.OwnerPassword)
	if err != nil {
		return err
	}
	mgrHash, err := HashPassword(opts.ManagerPassword)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Truncate(time.Second)
	checkIn := now.Add(24 * time.Hour)
	checkOut := now.Add(72 * time.Hour)

	// Users have no RLS; tenant rows must be inserted under their own tenant
	// scope so a non-superuser owner (FORCE RLS) can seed.
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO users (id, email, name, password_hash, is_platform_admin) VALUES
			  ($1, $2, $3, $4, true),
			  ($5, $6, 'Demo Manager', $7, false)
			ON CONFLICT DO NOTHING`,
			SeedOwnerUserID, opts.OwnerEmail, opts.OwnerName, ownerHash,
			SeedManagerUserID, opts.ManagerEmail, mgrHash)
		return err
	}); err != nil {
		return fmt.Errorf("seed users: %w", err)
	}
	seedB := func(tx pgx.Tx) error {
		if err := ScopeTenant(ctx, tx, SeedTenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, settings) VALUES ($1, 'Second Home Rentals', 'second-home', '{}') ON CONFLICT DO NOTHING`, SeedTenantB); err != nil {
			return fmt.Errorf("seed tenant B: %w", err)
		}
		_, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, 'owner') ON CONFLICT DO NOTHING`, SeedTenantB, SeedOwnerUserID)
		return err
	}
	if err := pgx.BeginFunc(ctx, conn, seedB); err != nil {
		return err
	}

	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := ScopeTenant(ctx, tx, SeedTenantA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, settings) VALUES ($1, 'Demo Stay Co', 'demo-stay', '{}') ON CONFLICT DO NOTHING`, SeedTenantA); err != nil {
			return fmt.Errorf("seed tenant: %w", err)
		}
		for _, m := range []struct {
			user uuid.UUID
			role string
		}{
			{SeedOwnerUserID, "owner"},
			{SeedManagerUserID, "manager"},
		} {
			if _, err := tx.Exec(ctx, `
				INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)
				ON CONFLICT DO NOTHING`, SeedTenantA, m.user, m.role); err != nil {
				return fmt.Errorf("seed membership: %w", err)
			}
		}
		stmts := []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO integrations (id, tenant_id, provider, external_account_id, status)
			  VALUES ($1, $2, 'mock', 'mock-account', 'active') ON CONFLICT DO NOTHING`,
				[]any{SeedIntegrationID, SeedTenantA}},
			{`INSERT INTO properties (id, tenant_id, integration_id, external_id, name, address, timezone,
			    wifi_name, wifi_password, door_code, access_instructions)
			  VALUES ($1, $2, $3, 'prop-1', 'Sunny Loft', '1 Demo Street', 'UTC',
			    'DemoWifi', 'demo-wifi-pass', '1234', 'Keypad by the door.')
			  ON CONFLICT DO NOTHING`,
				[]any{SeedPropertyID, SeedTenantA, SeedIntegrationID}},
			{`INSERT INTO property_knowledge (id, tenant_id, property_id, source, title, fields, free_text)
			  VALUES ($1, $2, $3, 'form', 'House notes', '{"quiet_hours":"22:00-08:00"}', 'Be kind to neighbors.')
			  ON CONFLICT DO NOTHING`,
				[]any{SeedKnowledgeID, SeedTenantA, SeedPropertyID}},
			{`INSERT INTO guests (id, tenant_id, external_id, name, email, language)
			  VALUES ($1, $2, 'guest-1', 'Demo Guest', 'guest@example.com', 'en') ON CONFLICT DO NOTHING`,
				[]any{SeedGuestID, SeedTenantA}},
			{`INSERT INTO reservations (id, tenant_id, property_id, guest_id, external_id, status, check_in, check_out, source, total_amount, currency, guest_count)
			  VALUES ($1, $2, $3, $4, 'res-1', 'confirmed', $5, $6, 'mock', 450.00, 'USD', 2) ON CONFLICT DO NOTHING`,
				[]any{SeedReservationID, SeedTenantA, SeedPropertyID, SeedGuestID, checkIn, checkOut}},
			{`INSERT INTO conversations (id, tenant_id, property_id, guest_id, reservation_id, integration_id, external_thread_id, channel, status, last_message_at)
			  VALUES ($1, $2, $3, $4, $5, $6, 'thread-1', 'mock', 'open', $7) ON CONFLICT DO NOTHING`,
				[]any{SeedConversationID, SeedTenantA, SeedPropertyID, SeedGuestID, SeedReservationID, SeedIntegrationID, now}},
			{`INSERT INTO messages (id, tenant_id, conversation_id, external_id, direction, author, body, language, status, sent_at)
			  VALUES ($1, $2, $3, 'msg-1', 'inbound', 'guest', 'Hi, what time is check-in?', 'en', 'received', $4) ON CONFLICT DO NOTHING`,
				[]any{SeedMessageID, SeedTenantA, SeedConversationID, now}},
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
				return fmt.Errorf("seed demo graph: %w", err)
			}
		}
		return nil
	})
}
