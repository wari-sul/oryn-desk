package store

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/argon2"
)

// Fixed seed IDs (demo fixture only; inserts are ON CONFLICT DO NOTHING).
var (
	SeedTenantA               = uuid.MustParse("11111111-1111-4111-8111-111111111111")
	SeedTenantB               = uuid.MustParse("22222222-2222-4222-8222-222222222222")
	SeedOwnerUserID           = uuid.MustParse("33333333-3333-4333-8333-333333333333")
	SeedManagerUserID         = uuid.MustParse("44444444-4444-4444-8444-444444444444")
	SeedIntegrationID         = uuid.MustParse("55555555-5555-4555-8555-555555555555")
	SeedPropertyID            = uuid.MustParse("66666666-6666-4666-8666-666666666666")
	SeedGuestID               = uuid.MustParse("77777777-7777-4777-8777-777777777777")
	SeedReservationID         = uuid.MustParse("88888888-8888-4888-8888-888888888888")
	SeedConversationID        = uuid.MustParse("99999999-9999-4999-8999-999999999999")
	SeedMessageID             = uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	SeedKnowledgeID           = uuid.MustParse("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	SeedAgentUserID           = uuid.MustParse("cccccccc-cccc-4ccc-8ccc-cccccccccccc")
	SeedProperty2ID           = uuid.MustParse("dddddddd-dddd-4ddd-8ddd-dddddddddddd")
	SeedGuest2ID              = uuid.MustParse("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee")
	SeedReservation2ID        = uuid.MustParse("ffffffff-ffff-4fff-8fff-ffffffffffff")
	SeedReservation3ID        = uuid.MustParse("13131313-1313-4131-8131-131313131313")
	SeedConversation2ID       = uuid.MustParse("23232323-2323-4232-8232-232323232323")
	SeedMessage2ID            = uuid.MustParse("34343434-3434-4343-8343-343434343434")
	SeedKnowledge2ID          = uuid.MustParse("45454545-4545-4545-8454-454545454545")
	SeedKnowledge3ID          = uuid.MustParse("56565656-5656-4565-8565-565656565656")
	SeedActionItemID          = uuid.MustParse("67676767-6767-4676-8676-676767676767")
	SeedTenantBIntegrationID  = uuid.MustParse("78787878-7878-4787-8787-787878787878")
	SeedTenantBPropertyID     = uuid.MustParse("89898989-8989-4898-8898-898989898989")
	SeedTenantBGuestID        = uuid.MustParse("90909090-9090-4090-8090-909090909090")
	SeedTenantBReservationID  = uuid.MustParse("a0a0a0a0-a0a0-40a0-a0a0-a0a0a0a0a0a0")
	SeedTenantBConversationID = uuid.MustParse("b1b1b1b1-b1b1-41b1-b1b1-b1b1b1b1b1b1")
	SeedTenantBMessageID      = uuid.MustParse("c2c2c2c2-c2c2-42c2-c2c2-c2c2c2c2c2c2")
)

// SeedOptions configures Seed. Zero values use demo defaults.
type SeedOptions struct {
	OwnerEmail      string
	OwnerPassword   string // plaintext, hashed with argon2id; demo only
	OwnerName       string
	ManagerEmail    string
	ManagerPassword string
	AgentEmail      string
	AgentPassword   string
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
// It refuses to run in production: the fixture contains known demo
// credentials and access codes.
func Seed(ctx context.Context, conn *pgx.Conn, opts SeedOptions) error {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("APP_ENV")), "production") {
		return fmt.Errorf("seed: refusing to run when APP_ENV=production")
	}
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
	if opts.AgentEmail == "" {
		opts.AgentEmail = "agent@demo.oryn.local"
	}
	if opts.AgentPassword == "" {
		opts.AgentPassword = opts.ManagerPassword
	}
	ownerHash, err := HashPassword(opts.OwnerPassword)
	if err != nil {
		return err
	}
	mgrHash, err := HashPassword(opts.ManagerPassword)
	if err != nil {
		return err
	}
	agentHash, err := HashPassword(opts.AgentPassword)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Truncate(time.Second)

	// Users have no RLS; tenant rows must be inserted under their own tenant
	// scope so a non-superuser owner (FORCE RLS) can seed.
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO users (id, email, name, password_hash, is_platform_admin) VALUES
			  ($1, $2, $3, $4, true),
			  ($5, $6, 'Demo Manager', $7, false),
			  ($8, $9, 'Demo Agent', $10, false)
			ON CONFLICT DO NOTHING`,
			SeedOwnerUserID, opts.OwnerEmail, opts.OwnerName, ownerHash,
			SeedManagerUserID, opts.ManagerEmail, mgrHash,
			SeedAgentUserID, opts.AgentEmail, agentHash)
		return err
	}); err != nil {
		return fmt.Errorf("seed users: %w", err)
	}
	seedB := func(tx pgx.Tx) error {
		if err := ScopeTenant(ctx, tx, SeedTenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, settings) VALUES ($1, 'Alpine Ridge Rentals', 'alpine-ridge', '{"host_tone":"warm_professional"}') ON CONFLICT DO NOTHING`, SeedTenantB); err != nil {
			return fmt.Errorf("seed tenant B: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, 'owner') ON CONFLICT DO NOTHING`, SeedTenantB, SeedOwnerUserID); err != nil {
			return fmt.Errorf("seed tenant B membership: %w", err)
		}
		stmts := []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO integrations (id, tenant_id, provider, external_account_id, status)
			  VALUES ($1, $2, 'mock', 'alpine-mock-account', 'active') ON CONFLICT DO NOTHING`,
				[]any{SeedTenantBIntegrationID, SeedTenantB}},
			{`INSERT INTO properties (id, tenant_id, integration_id, external_id, name, address, timezone,
			    check_in_time, check_out_time, pre_checkin_window_hours, autopilot_enabled, host_tone,
			    wifi_name, wifi_password, door_code, access_instructions)
			  VALUES ($1, $2, $3, 'prop-b1', 'Alpine Ridge Cabin', '12 Alpine Ridge Road', 'UTC',
			    '15:00', '11:00', 24, false, 'warm_professional',
			    'AlpineRidge', 'pine-trail-12', '2846#', 'Enter 2846# on the keypad beside the front door.')
			  ON CONFLICT DO NOTHING`,
				[]any{SeedTenantBPropertyID, SeedTenantB, SeedTenantBIntegrationID}},
			{`INSERT INTO guests (id, tenant_id, external_id, name, email, language)
			  VALUES ($1, $2, 'guest-b1', 'Alpine Guest', 'guest-b@example.com', 'en') ON CONFLICT DO NOTHING`,
				[]any{SeedTenantBGuestID, SeedTenantB}},
			{`INSERT INTO reservations (id, tenant_id, property_id, guest_id, external_id, status, check_in, check_out, source, total_amount, currency, guest_count)
			  VALUES ($1, $2, $3, $4, 'res-b1', 'confirmed', $5, $6, 'mock', 310.00, 'USD', 2) ON CONFLICT DO NOTHING`,
				[]any{SeedTenantBReservationID, SeedTenantB, SeedTenantBPropertyID, SeedTenantBGuestID, now.Add(48 * time.Hour), now.Add(96 * time.Hour)}},
			{`INSERT INTO conversations (id, tenant_id, property_id, guest_id, reservation_id, integration_id, external_thread_id, channel, status, last_message_at)
			  VALUES ($1, $2, $3, $4, $5, $6, 'thread-b1', 'mock', 'open', $7) ON CONFLICT DO NOTHING`,
				[]any{SeedTenantBConversationID, SeedTenantB, SeedTenantBPropertyID, SeedTenantBGuestID, SeedTenantBReservationID, SeedTenantBIntegrationID, now}},
			{`INSERT INTO messages (id, tenant_id, conversation_id, external_id, direction, author, body, language, status, sent_at)
			  VALUES ($1, $2, $3, 'msg-b1', 'inbound', 'guest', 'Hi! Can we arrive early?', 'en', 'received', $4) ON CONFLICT DO NOTHING`,
				[]any{SeedTenantBMessageID, SeedTenantB, SeedTenantBConversationID, now}},
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
				return fmt.Errorf("seed tenant B graph: %w", err)
			}
		}
		return nil
	}
	if err := pgx.BeginFunc(ctx, conn, seedB); err != nil {
		return err
	}

	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := ScopeTenant(ctx, tx, SeedTenantA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, settings) VALUES ($1, 'Harborlight Stays', 'harborlight-stays', '{"host_tone":"warm_professional"}') ON CONFLICT DO NOTHING`, SeedTenantA); err != nil {
			return fmt.Errorf("seed tenant: %w", err)
		}
		for _, m := range []struct {
			user uuid.UUID
			role string
		}{
			{SeedOwnerUserID, "owner"},
			{SeedManagerUserID, "manager"},
			{SeedAgentUserID, "agent"},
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
			    check_in_time, check_out_time, pre_checkin_window_hours, autopilot_enabled, host_tone,
			    wifi_name, wifi_password, door_code, access_instructions)
			  VALUES ($1, $2, $3, 'prop-1', 'Sunny Loft', '120 Harbor Walk, Apt 4B', 'UTC',
			    '15:00', '11:00', 24, false, 'warm_professional',
			    'Harborlight-4B', 'surf-wave-94', '4829#', 'Enter 4829# on the Schlage keypad to the right of door 4B.')
			  ON CONFLICT DO NOTHING`,
				[]any{SeedPropertyID, SeedTenantA, SeedIntegrationID}},
			{`INSERT INTO properties (id, tenant_id, integration_id, external_id, name, address, timezone,
			    check_in_time, check_out_time, pre_checkin_window_hours, autopilot_enabled, host_tone,
			    wifi_name, wifi_password, door_code, access_instructions)
			  VALUES ($1, $2, $3, 'prop-2', 'Marina Penthouse', '88 Marina Bay, PH 2', 'UTC',
			    '15:00', '11:00', 24, true, 'warm_professional',
			    'Marina-PH', 'anchor-2026', '7710#', 'Enter 7710# on the keypad at the penthouse door.')
			  ON CONFLICT DO NOTHING`,
				[]any{SeedProperty2ID, SeedTenantA, SeedIntegrationID}},
			{`INSERT INTO property_knowledge (id, tenant_id, property_id, source, title, fields, free_text)
			  VALUES ($1, $2, $3, 'form', 'House notes', '{"parking":"One assigned spot in the Harbor Walk garage, space 14. Use the Harbor Walk entrance and park only in space 14.","pets":"Pets are not allowed without prior host approval.","trash":"Bag trash and take it to the chute on the second floor landing. Recycling goes in the blue bin by the garage.","quiet_hours":"22:00-08:00","early_checkin":"Early check-in fee is $35 subject to availability."}', '')
			  ON CONFLICT DO NOTHING`,
				[]any{SeedKnowledgeID, SeedTenantA, SeedPropertyID}},
			{`INSERT INTO property_knowledge (id, tenant_id, property_id, source, title, fields, free_text)
			  VALUES ($1, $2, $3, 'free_text', 'Host notes', '{}', 'Parking is one assigned spot in the Harbor Walk garage, space 14. Pets are not allowed without prior host approval. Bag trash and take it to the chute on the second floor landing. Quiet hours are 22:00-08:00. Early check-in may be available for a $35 fee, subject to availability, and must be confirmed by the host.')
			  ON CONFLICT DO NOTHING`,
				[]any{SeedKnowledge2ID, SeedTenantA, SeedPropertyID}},
			{`INSERT INTO property_knowledge (id, tenant_id, property_id, source, title, fields, free_text)
			  VALUES ($1, $2, $3, 'pms_import', 'PMS listing', '{"description":"Sunny Loft at 120 Harbor Walk, Apt 4B. Check-in from 15:00 and check-out by 11:00. Quiet hours 22:00-08:00.","parking":"One assigned spot in the Harbor Walk garage, space 14."}', '')
			  ON CONFLICT DO NOTHING`,
				[]any{SeedKnowledge3ID, SeedTenantA, SeedPropertyID}},
			{`INSERT INTO guests (id, tenant_id, external_id, name, email, language)
			  VALUES ($1, $2, 'guest-1', 'Clara Morales', 'clara.morales@example.com', 'en') ON CONFLICT DO NOTHING`,
				[]any{SeedGuestID, SeedTenantA}},
			{`INSERT INTO guests (id, tenant_id, external_id, name, email, language)
			  VALUES ($1, $2, 'guest-2', 'Mateo Silva', 'mateo.silva@example.com', 'es') ON CONFLICT DO NOTHING`,
				[]any{SeedGuest2ID, SeedTenantA}},
			// res-1 is inside the 24h pre-check-in window; res-2 is outside it.
			{`INSERT INTO reservations (id, tenant_id, property_id, guest_id, external_id, status, check_in, check_out, source, total_amount, currency, guest_count)
			  VALUES ($1, $2, $3, $4, 'res-1', 'confirmed', $5, $6, 'mock', 450.00, 'USD', 2) ON CONFLICT DO NOTHING`,
				[]any{SeedReservationID, SeedTenantA, SeedPropertyID, SeedGuestID, now.Add(6 * time.Hour), now.Add(72 * time.Hour)}},
			{`INSERT INTO reservations (id, tenant_id, property_id, guest_id, external_id, status, check_in, check_out, source, total_amount, currency, guest_count)
			  VALUES ($1, $2, $3, $4, 'res-2', 'confirmed', $5, $6, 'mock', 890.00, 'USD', 4) ON CONFLICT DO NOTHING`,
				[]any{SeedReservation2ID, SeedTenantA, SeedProperty2ID, SeedGuest2ID, now.Add(14 * 24 * time.Hour), now.Add(17 * 24 * time.Hour)}},
			{`INSERT INTO reservations (id, tenant_id, property_id, guest_id, external_id, status, check_in, check_out, source, total_amount, currency, guest_count)
			  VALUES ($1, $2, $3, $4, 'res-3', 'inquiry', $5, $6, 'mock', 320.00, 'USD', 2) ON CONFLICT DO NOTHING`,
				[]any{SeedReservation3ID, SeedTenantA, SeedPropertyID, SeedGuest2ID, now.Add(3 * 24 * time.Hour), now.Add(5 * 24 * time.Hour)}},
			{`INSERT INTO conversations (id, tenant_id, property_id, guest_id, reservation_id, integration_id, external_thread_id, channel, status, last_message_at)
			  VALUES ($1, $2, $3, $4, $5, $6, 'thread-1', 'mock', 'open', $7) ON CONFLICT DO NOTHING`,
				[]any{SeedConversationID, SeedTenantA, SeedPropertyID, SeedGuestID, SeedReservationID, SeedIntegrationID, now}},
			{`INSERT INTO conversations (id, tenant_id, property_id, guest_id, reservation_id, integration_id, external_thread_id, channel, status, last_message_at)
			  VALUES ($1, $2, $3, $4, $5, $6, 'thread-2', 'mock', 'open', $7) ON CONFLICT DO NOTHING`,
				[]any{SeedConversation2ID, SeedTenantA, SeedProperty2ID, SeedGuest2ID, SeedReservation2ID, SeedIntegrationID, now}},
			{`INSERT INTO messages (id, tenant_id, conversation_id, external_id, direction, author, body, language, status, sent_at)
			  VALUES ($1, $2, $3, 'msg-1', 'inbound', 'guest', 'Hi! What time is check-in and where do we park?', 'en', 'received', $4) ON CONFLICT DO NOTHING`,
				[]any{SeedMessageID, SeedTenantA, SeedConversationID, now}},
			{`INSERT INTO messages (id, tenant_id, conversation_id, external_id, direction, author, body, language, status, sent_at)
			  VALUES ($1, $2, $3, 'msg-2', 'inbound', 'guest', 'Hola, cual es el codigo de la puerta?', 'es', 'received', $4) ON CONFLICT DO NOTHING`,
				[]any{SeedMessage2ID, SeedTenantA, SeedConversation2ID, now}},
			{`INSERT INTO action_items (id, tenant_id, conversation_id, reservation_id, property_id, kind, title, details, priority, status)
			  VALUES ($1, $2, $3, $4, $5, 'checkin_prep', 'Prepare check-in for Clara Morales', 'Confirm parking spot 14 is clear and send arrival details for Sunny Loft.', 'normal', 'open') ON CONFLICT DO NOTHING`,
				[]any{SeedActionItemID, SeedTenantA, SeedConversationID, SeedReservationID, SeedPropertyID}},
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
				return fmt.Errorf("seed demo graph: %w", err)
			}
		}
		return nil
	})
}
