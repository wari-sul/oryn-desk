package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/channels"
	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/pms"
	"github.com/wari-sul/oryn-desk/internal/queue"
	"github.com/wari-sul/oryn-desk/internal/store"
)

const maxPages = 10000

// PGService is the Postgres-backed sync service.
type PGService struct {
	pool      *pgxpool.Pool
	registry  pms.Registry
	knowledge knowledge.Service
}

var _ Service = (*PGService)(nil)

// NewService returns a sync service backed by pool.
func NewService(pool *pgxpool.Pool, registry pms.Registry, knowledgeSvc knowledge.Service) *PGService {
	return &PGService{pool: pool, registry: registry, knowledge: knowledgeSvc}
}

// paginate drains a cursor-paginated fetch. The returned cursor is nil once
// the adapter reports exhaustion.
func paginate[T any](fetch func(context.Context, map[string]any) ([]T, map[string]any, error), ctx context.Context, start map[string]any) ([]T, map[string]any, error) {
	var out []T
	cursor := start
	for page := 0; ; page++ {
		if page >= maxPages {
			return nil, nil, fmt.Errorf("sync: pagination exceeded %d pages", maxPages)
		}
		items, next, err := fetch(ctx, cursor)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, items...)
		if next == nil {
			return out, nil, nil
		}
		cursor = next
	}
}

func cursorFor(all map[string]any, key string) map[string]any {
	if all == nil {
		return nil
	}
	v, ok := all[key]
	if !ok || v == nil {
		return nil
	}
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func jsonOrEmpty(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	return string(raw)
}

func metadataNonEmpty(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != "{}"
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

type generateDraftPayload struct {
	ConversationID   uuid.UUID `json:"conversation_id"`
	TriggerMessageID uuid.UUID `json:"trigger_message_id"`
	MessageID        uuid.UUID `json:"message_id,omitempty"`
}

type messageRouting struct {
	propertyID    pgtype.UUID
	guestID       pgtype.UUID
	reservationID pgtype.UUID
}

func pgUUID(u uuid.UUID) pgtype.UUID {
	if u == uuid.Nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: u, Valid: true}
}

// resolveMessageRouting maps optional PMS external ids to local rows.
// Anything that does not resolve stays NULL: a message is never linked to a
// guessed property, guest, or reservation.
func resolveMessageRouting(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, m pms.PMSMessage) (messageRouting, error) {
	var r messageRouting
	if id := strings.TrimSpace(m.ReservationExternalID); id != "" {
		var rid, pid, gid uuid.UUID
		err := tx.QueryRow(ctx, `
			SELECT id, property_id, guest_id FROM reservations
			WHERE tenant_id = $1 AND external_id = $2`, tenantID, id).Scan(&rid, &pid, &gid)
		switch {
		case err == nil:
			r.reservationID = pgUUID(rid)
			r.propertyID = pgUUID(pid)
			r.guestID = pgUUID(gid)
		case errors.Is(err, pgx.ErrNoRows):
		default:
			return r, fmt.Errorf("sync: resolve reservation %q: %w", id, err)
		}
	}
	if !r.propertyID.Valid {
		if id := strings.TrimSpace(m.PropertyExternalID); id != "" {
			var pid uuid.UUID
			err := tx.QueryRow(ctx, `SELECT id FROM properties WHERE tenant_id = $1 AND external_id = $2`, tenantID, id).Scan(&pid)
			switch {
			case err == nil:
				r.propertyID = pgUUID(pid)
			case errors.Is(err, pgx.ErrNoRows):
			default:
				return r, fmt.Errorf("sync: resolve property %q: %w", id, err)
			}
		}
	}
	if !r.guestID.Valid {
		if id := strings.TrimSpace(m.GuestExternalID); id != "" {
			var gid uuid.UUID
			err := tx.QueryRow(ctx, `SELECT id FROM guests WHERE tenant_id = $1 AND external_id = $2`, tenantID, id).Scan(&gid)
			switch {
			case err == nil:
				r.guestID = pgUUID(gid)
			case errors.Is(err, pgx.ErrNoRows):
			default:
				return r, fmt.Errorf("sync: resolve guest %q: %w", id, err)
			}
		}
	}
	return r, nil
}

func validReservationStatus(s string) bool {
	switch s {
	case "inquiry", "confirmed", "checked_in", "checked_out", "cancelled":
		return true
	}
	return false
}

func reservationChannelTx(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, reservationID pgtype.UUID) (string, error) {
	if !reservationID.Valid {
		return "", nil
	}
	var source string
	err := tx.QueryRow(ctx, `
		SELECT source FROM reservations WHERE tenant_id = $1 AND id = $2`,
		tenantID, uuidFromPG(reservationID)).Scan(&source)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("sync: load reservation channel: %w", err)
	}
	return channels.Normalize(source), nil
}

func conversationChannelTx(ctx context.Context, tx pgx.Tx, tenantID, conversationID uuid.UUID) (string, error) {
	var source string
	err := tx.QueryRow(ctx, `
		SELECT r.source FROM conversations c
		JOIN reservations r ON r.tenant_id = c.tenant_id AND r.id = c.reservation_id
		WHERE c.tenant_id = $1 AND c.id = $2`, tenantID, conversationID).Scan(&source)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("sync: load conversation channel: %w", err)
	}
	return channels.Normalize(source), nil
}

func uuidFromPG(p pgtype.UUID) uuid.UUID {
	return uuid.UUID(p.Bytes)
}

func (s *PGService) SyncIntegration(ctx context.Context, tenantID, integrationID uuid.UUID) (SyncReport, error) {
	report := SyncReport{IntegrationID: integrationID}

	var provider, status string
	var storedCursor map[string]any
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var raw json.RawMessage
		err := tx.QueryRow(ctx, `
			SELECT provider, sync_cursor, status FROM integrations
			WHERE tenant_id = $1 AND id = $2`, tenantID, integrationID).Scan(&provider, &raw, &status)
		if err != nil {
			return fmt.Errorf("sync: load integration: %w", err)
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &storedCursor); err != nil {
				return fmt.Errorf("sync: decode sync_cursor: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return report, err
	}
	if status == "paused" {
		return report, fmt.Errorf("sync: integration %s is paused", integrationID)
	}
	if s.registry == nil {
		return report, errors.New("sync: no PMS registry configured")
	}
	adapter, err := s.registry.Get(provider)
	if err != nil {
		return report, fmt.Errorf("sync: resolve adapter for %q: %w", provider, err)
	}

	// Fetch every page before writing, so an adapter error aborts cleanly.
	propCursor := cursorFor(storedCursor, "properties")
	properties, nextProp, err := paginate(adapter.FetchProperties, ctx, propCursor)
	if err != nil {
		return report, fmt.Errorf("sync: fetch properties: %w", err)
	}
	guests, nextGuest, err := paginate(adapter.FetchGuests, ctx, cursorFor(storedCursor, "guests"))
	if err != nil {
		return report, fmt.Errorf("sync: fetch guests: %w", err)
	}
	reservations, nextRes, err := paginate(adapter.FetchReservations, ctx, cursorFor(storedCursor, "reservations"))
	if err != nil {
		return report, fmt.Errorf("sync: fetch reservations: %w", err)
	}
	messages, nextMsg, err := paginate(adapter.FetchMessages, ctx, cursorFor(storedCursor, "messages"))
	if err != nil {
		return report, fmt.Errorf("sync: fetch messages: %w", err)
	}

	type importedProperty struct {
		id       uuid.UUID
		metadata json.RawMessage
	}
	var imported []importedProperty

	err = store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		for _, p := range properties {
			if p.ExternalID == "" {
				report.Skipped++
				continue
			}
			tz := p.Timezone
			if tz == "" {
				tz = "UTC"
			}
			var id uuid.UUID
			err := tx.QueryRow(ctx, `
				INSERT INTO properties (tenant_id, integration_id, external_id, name, address, timezone, metadata)
				VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb)
				ON CONFLICT (tenant_id, external_id) DO UPDATE SET
					integration_id = EXCLUDED.integration_id,
					name = EXCLUDED.name,
					address = EXCLUDED.address,
					timezone = EXCLUDED.timezone,
					metadata = EXCLUDED.metadata,
					updated_at = now()
				RETURNING id`, tenantID, integrationID, p.ExternalID, p.Name, p.Address, tz, jsonOrEmpty(p.Metadata)).Scan(&id)
			if err != nil {
				return fmt.Errorf("sync: upsert property %q: %w", p.ExternalID, err)
			}
			report.Properties++
			if metadataNonEmpty(p.Metadata) {
				imported = append(imported, importedProperty{id: id, metadata: p.Metadata})
			}
		}
		for _, g := range guests {
			if g.ExternalID == "" {
				report.Skipped++
				continue
			}
			lang := g.Language
			if lang == "" {
				lang = "en"
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO guests (tenant_id, external_id, name, email, phone, language)
				VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT (tenant_id, external_id) DO UPDATE SET
					name = EXCLUDED.name,
					email = EXCLUDED.email,
					phone = EXCLUDED.phone,
					language = EXCLUDED.language,
					updated_at = now()`, tenantID, g.ExternalID, g.Name, g.Email, g.Phone, lang); err != nil {
				return fmt.Errorf("sync: upsert guest %q: %w", g.ExternalID, err)
			}
			report.Guests++
		}
		for _, r := range reservations {
			if r.ExternalID == "" || !validReservationStatus(r.Status) {
				report.Skipped++
				continue
			}
			amount := r.TotalAmount
			if amount == "" {
				amount = "0"
			} else if _, perr := strconv.ParseFloat(amount, 64); perr != nil {
				report.Skipped++
				continue
			}
			currency := r.Currency
			if currency == "" {
				currency = "USD"
			}
			source := channels.Normalize(r.Source)
			guestCount := r.GuestCount
			if guestCount <= 0 {
				guestCount = 1
			}
			var propertyDBID, guestDBID uuid.UUID
			err := tx.QueryRow(ctx, `SELECT id FROM properties WHERE tenant_id = $1 AND external_id = $2`, tenantID, r.PropertyExternalID).Scan(&propertyDBID)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					report.Skipped++
					continue
				}
				return fmt.Errorf("sync: resolve property for reservation %q: %w", r.ExternalID, err)
			}
			err = tx.QueryRow(ctx, `SELECT id FROM guests WHERE tenant_id = $1 AND external_id = $2`, tenantID, r.GuestExternalID).Scan(&guestDBID)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					report.Skipped++
					continue
				}
				return fmt.Errorf("sync: resolve guest for reservation %q: %w", r.ExternalID, err)
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO reservations (tenant_id, property_id, guest_id, external_id, status, check_in, check_out, source, total_amount, currency, guest_count, raw)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::numeric, $10, $11, $12::jsonb)
				ON CONFLICT (tenant_id, external_id) DO UPDATE SET
					property_id = EXCLUDED.property_id,
					guest_id = EXCLUDED.guest_id,
					status = EXCLUDED.status,
					check_in = EXCLUDED.check_in,
					check_out = EXCLUDED.check_out,
					source = EXCLUDED.source,
					total_amount = EXCLUDED.total_amount,
					currency = EXCLUDED.currency,
					guest_count = EXCLUDED.guest_count,
					raw = EXCLUDED.raw,
					updated_at = now()`, tenantID, propertyDBID, guestDBID, r.ExternalID, r.Status,
				timePtr(r.CheckIn), timePtr(r.CheckOut), source, amount, currency, guestCount, jsonOrEmpty(r.Raw)); err != nil {
				return fmt.Errorf("sync: upsert reservation %q: %w", r.ExternalID, err)
			}
			report.Reservations++
		}
		return nil
	})
	if err != nil {
		return report, err
	}

	// Import after commit: the knowledge service opens its own tenant tx and
	// needs the property row visible to its foreign key check.
	if s.knowledge != nil {
		for _, imp := range imported {
			if err := s.knowledge.ImportFromPMS(ctx, tenantID, imp.id, imp.metadata); err != nil {
				return report, fmt.Errorf("sync: import PMS knowledge for property %s: %w", imp.id, err)
			}
		}
	}

	err = store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		conversations := map[string]uuid.UUID{}
		for _, m := range messages {
			if m.ExternalID == "" || m.ThreadExternalID == "" {
				report.Skipped++
				continue
			}
			if m.Direction != "inbound" && m.Direction != "outbound" {
				report.Skipped++
				continue
			}
			if m.Author != "guest" && m.Author != "ai" && m.Author != "host" {
				report.Skipped++
				continue
			}
			convID, ok := conversations[m.ThreadExternalID]
			if !ok {
				err := tx.QueryRow(ctx, `
					SELECT id FROM conversations WHERE tenant_id = $1 AND external_thread_id = $2`,
					tenantID, m.ThreadExternalID).Scan(&convID)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return fmt.Errorf("sync: resolve conversation %q: %w", m.ThreadExternalID, err)
				}
				if errors.Is(err, pgx.ErrNoRows) {
					routing, rerr := resolveMessageRouting(ctx, tx, tenantID, m)
					if rerr != nil {
						return rerr
					}
					channelName := provider
					if routed, rerr := reservationChannelTx(ctx, tx, tenantID, routing.reservationID); rerr != nil {
						return rerr
					} else if routed != "" {
						channelName = routed
					}
					if err := tx.QueryRow(ctx, `
						INSERT INTO conversations (tenant_id, property_id, guest_id, reservation_id, integration_id, external_thread_id, channel, last_message_at)
						VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
						ON CONFLICT (tenant_id, external_thread_id) DO NOTHING
						RETURNING id`, tenantID, routing.propertyID, routing.guestID, routing.reservationID,
						integrationID, m.ThreadExternalID, channelName, timePtr(m.SentAt)).Scan(&convID); err != nil {
						if !errors.Is(err, pgx.ErrNoRows) {
							return fmt.Errorf("sync: create conversation %q: %w", m.ThreadExternalID, err)
						}
						// Lost a race with another writer: re-read.
						if err := tx.QueryRow(ctx, `
							SELECT id FROM conversations WHERE tenant_id = $1 AND external_thread_id = $2`,
							tenantID, m.ThreadExternalID).Scan(&convID); err != nil {
							return fmt.Errorf("sync: resolve conversation %q: %w", m.ThreadExternalID, err)
						}
					}
				}
				conversations[m.ThreadExternalID] = convID
			}
			if channelName, cerr := conversationChannelTx(ctx, tx, tenantID, convID); cerr != nil {
				return cerr
			} else if channelName != "" {
				if _, err := tx.Exec(ctx, `
					UPDATE conversations SET channel = $3
					WHERE tenant_id = $1 AND id = $2 AND channel <> $3`, tenantID, convID, channelName); err != nil {
					return fmt.Errorf("sync: update conversation channel %q: %w", m.ThreadExternalID, err)
				}
			}
			lang := m.Language
			if lang == "" {
				lang = "en"
			}
			msgStatus := "received"
			if m.Direction == "outbound" {
				msgStatus = "sent"
			}
			var msgID uuid.UUID
			err := tx.QueryRow(ctx, `
				INSERT INTO messages (tenant_id, conversation_id, external_id, direction, author, body, language, status, sent_at, created_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10, now()))
				ON CONFLICT (tenant_id, external_id) DO NOTHING
				RETURNING id`,
				tenantID, convID, m.ExternalID, m.Direction, m.Author, m.Body, lang, msgStatus, timePtr(m.SentAt), timePtr(m.SentAt)).Scan(&msgID)
			if errors.Is(err, pgx.ErrNoRows) {
				report.Skipped++
				continue
			}
			if err != nil {
				return fmt.Errorf("sync: insert message %q: %w", m.ExternalID, err)
			}
			report.Messages++
			if sent := timePtr(m.SentAt); sent != nil {
				if _, err := tx.Exec(ctx, `
					UPDATE conversations SET last_message_at = $3
					WHERE tenant_id = $1 AND id = $2 AND (last_message_at IS NULL OR $3 > last_message_at)`,
					tenantID, convID, *sent); err != nil {
					return fmt.Errorf("sync: touch conversation %q: %w", m.ThreadExternalID, err)
				}
			}
			if status != "active" || m.Direction != "inbound" || m.Author != "guest" {
				continue
			}
			var propertyID pgtype.UUID
			if err := tx.QueryRow(ctx, `
				SELECT property_id FROM conversations WHERE tenant_id = $1 AND id = $2`,
				tenantID, convID).Scan(&propertyID); err != nil {
				return fmt.Errorf("sync: load conversation property %q: %w", m.ThreadExternalID, err)
			}
			if !propertyID.Valid {
				// Unroutable thread: keep the message but do not draft.
				continue
			}
			payload, err := json.Marshal(generateDraftPayload{
				ConversationID:   convID,
				TriggerMessageID: msgID,
				MessageID:        msgID,
			})
			if err != nil {
				return fmt.Errorf("sync: marshal draft job: %w", err)
			}
			if _, _, err := queue.Enqueue(ctx, tx, tenantID, events.JobGenerateDraft, payload, "draft:"+msgID.String(), time.Time{}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return report, err
	}

	updatedCursor := map[string]any{
		"properties":   nextProp,
		"guests":       nextGuest,
		"reservations": nextRes,
		"messages":     nextMsg,
	}
	cursorJSON, err := json.Marshal(updatedCursor)
	if err != nil {
		return report, fmt.Errorf("sync: encode sync_cursor: %w", err)
	}
	err = store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE integrations SET sync_cursor = $3::jsonb, last_synced_at = now()
			WHERE tenant_id = $1 AND id = $2`, tenantID, integrationID, string(cursorJSON)); err != nil {
			return fmt.Errorf("sync: save sync_cursor: %w", err)
		}
		return nil
	})
	if err != nil {
		return report, err
	}
	return report, nil
}

func (s *PGService) ReconcileAll(ctx context.Context) ([]SyncReport, error) {
	var reports []SyncReport
	var errs []error
	for _, provider := range []string{"mock", "hostaway"} {
		rows, err := s.pool.Query(ctx, `SELECT integration_id, tenant_id, external_account_id, status FROM desk_list_active_integrations($1)`, provider)
		if err != nil {
			return reports, fmt.Errorf("sync: list active %s integrations: %w", provider, err)
		}
		type pending struct {
			integrationID, tenantID uuid.UUID
		}
		var todo []pending
		for rows.Next() {
			var p pending
			var acct, status string
			if err := rows.Scan(&p.integrationID, &p.tenantID, &acct, &status); err != nil {
				rows.Close()
				return reports, fmt.Errorf("sync: scan active integration: %w", err)
			}
			todo = append(todo, p)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return reports, fmt.Errorf("sync: list active %s integrations: %w", provider, err)
		}
		rows.Close()
		for _, p := range todo {
			rep, err := s.SyncIntegration(ctx, p.tenantID, p.integrationID)
			if err != nil {
				errs = append(errs, fmt.Errorf("sync: integration %s (tenant %s, %s): %w", p.integrationID, p.tenantID, provider, err))
				continue
			}
			reports = append(reports, rep)
		}
	}
	if len(errs) > 0 {
		return reports, errors.Join(errs...)
	}
	return reports, nil
}
