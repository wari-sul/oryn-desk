package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/ai"
	"github.com/wari-sul/oryn-desk/internal/channels"
	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/pms"
	"github.com/wari-sul/oryn-desk/internal/queue"
	"github.com/wari-sul/oryn-desk/internal/store"
	syncsvc "github.com/wari-sul/oryn-desk/internal/sync"
)

var (
	ErrInvalidSignature     = errors.New("workflow: invalid webhook signature")
	ErrIntegrationNotFound  = errors.New("workflow: integration not found")
	ErrIntegrationInactive  = errors.New("workflow: integration not active")
	ErrConversationNotFound = errors.New("workflow: conversation not found")
	ErrRateLimited          = errors.New("workflow: rate limited")
	ErrPermanentSend        = errors.New("workflow: permanent send failure")
)

// ErrPermanent aliases ErrPermanentSend for adapters returning a permanent sentinel.
var ErrPermanent = ErrPermanentSend

type PGMessagingService struct {
	pool              *pgxpool.Pool
	registry          pms.Registry
	knowledge         knowledge.Service
	syncSvc           syncsvc.Service
	aiEngine          ai.Engine
	mockWebhookSecret string
}

func NewMessagingService(pool *pgxpool.Pool, registry pms.Registry, knowledgeSvc knowledge.Service, syncSvc syncsvc.Service, aiEngine ai.Engine, mockWebhookSecret string) *PGMessagingService {
	return &PGMessagingService{
		pool:              pool,
		registry:          registry,
		knowledge:         knowledgeSvc,
		syncSvc:           syncSvc,
		aiEngine:          aiEngine,
		mockWebhookSecret: mockWebhookSecret,
	}
}

var _ MessagingService = (*PGMessagingService)(nil)

type generateDraftPayload struct {
	ConversationID   uuid.UUID `json:"conversation_id"`
	TriggerMessageID uuid.UUID `json:"trigger_message_id"`
	MessageID        uuid.UUID `json:"message_id,omitempty"`
}

type msgSendPayload struct {
	MessageID      uuid.UUID `json:"message_id"`
	DraftID        uuid.UUID `json:"draft_id,omitempty"`
	ConversationID uuid.UUID `json:"conversation_id,omitempty"`
}

type syncIntegrationPayload struct {
	IntegrationID uuid.UUID `json:"integration_id"`
}

func (s *PGMessagingService) HandleWebhook(ctx context.Context, provider, signature string, payload []byte) (IngestResult, error) {
	if s == nil || s.pool == nil {
		return IngestResult{}, errors.New("workflow: messaging service pool is nil")
	}
	if s.registry == nil {
		return IngestResult{}, errors.New("workflow: registry is nil")
	}
	adapter, err := s.registry.Get(provider)
	if err != nil {
		return IngestResult{}, fmt.Errorf("workflow: get adapter %q: %w", provider, err)
	}
	if adapter == nil {
		return IngestResult{}, fmt.Errorf("workflow: get adapter %q: nil adapter", provider)
	}
	ev, err := adapter.ParseWebhook(ctx, payload)
	if err != nil {
		return IngestResult{}, fmt.Errorf("workflow: parse webhook: %w", err)
	}
	var integrationID, tenantID uuid.UUID
	var status, webhookSecretHash string
	err = s.pool.QueryRow(ctx, `SELECT integration_id, tenant_id, status, webhook_secret_hash FROM desk_resolve_integration($1, $2)`,
		provider, ev.ExternalAccountID).Scan(&integrationID, &tenantID, &status, &webhookSecretHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return IngestResult{}, ErrIntegrationNotFound
	}
	if err != nil {
		return IngestResult{}, fmt.Errorf("workflow: resolve integration: %w", err)
	}
	if status != "active" {
		return IngestResult{}, ErrIntegrationInactive
	}
	secret := webhookSecretHash
	if provider == "mock" && secret == "" {
		secret = s.mockWebhookSecret
	}
	ok, err := adapter.VerifyWebhook(ctx, payload, signature, secret)
	if err != nil {
		return IngestResult{}, fmt.Errorf("workflow: verify webhook: %w", err)
	}
	if !ok {
		return IngestResult{}, ErrInvalidSignature
	}
	var result IngestResult
	err = store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		r, err := s.ingestInboundTx(ctx, tx, tenantID, pgUUID(integrationID), ev)
		if err != nil {
			return err
		}
		result = r
		return nil
	})
	if err != nil {
		return IngestResult{}, err
	}
	return result, nil
}

func (s *PGMessagingService) IngestWebhook(ctx context.Context, tenantID uuid.UUID, ev pms.WebhookEvent) error {
	if s == nil || s.pool == nil {
		return errors.New("workflow: messaging service pool is nil")
	}
	provider := ev.Provider
	if provider == "" {
		provider = "mock"
	}
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var integrationID pgtype.UUID
		err := tx.QueryRow(ctx, `
			SELECT id FROM integrations
			WHERE tenant_id = $1 AND provider = $2 AND status = 'active'
			ORDER BY created_at ASC, id ASC LIMIT 1`, tenantID, provider).Scan(&integrationID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("workflow: resolve integration: %w", err)
		}
		_, err = s.ingestInboundTx(ctx, tx, tenantID, integrationID, ev)
		return err
	})
}

// ingestInboundTx finds or creates the conversation, dedupes the inbound
// message, and atomically enqueues draft generation in the same tx.
func (s *PGMessagingService) ingestInboundTx(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, integrationID pgtype.UUID, ev pms.WebhookEvent) (IngestResult, error) {
	threadID := strings.TrimSpace(ev.ExternalThreadID)
	var conversationID uuid.UUID
	if threadID != "" {
		err := tx.QueryRow(ctx, `SELECT id FROM conversations WHERE tenant_id = $1 AND external_thread_id = $2`,
			tenantID, threadID).Scan(&conversationID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return IngestResult{}, fmt.Errorf("workflow: find conversation: %w", err)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			cid, err := s.createConversationTx(ctx, tx, tenantID, integrationID, ev, threadID)
			if err != nil {
				return IngestResult{}, err
			}
			conversationID = cid
		}
	} else {
		cid, err := s.createConversationTx(ctx, tx, tenantID, integrationID, ev, "")
		if err != nil {
			return IngestResult{}, err
		}
		conversationID = cid
	}

	language := strings.TrimSpace(ev.Language)
	author := normalizeAuthor(ev.Author)
	var msgID uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO messages (tenant_id, conversation_id, external_id, direction, author, body, language, status)
		VALUES ($1, $2, NULLIF($3, ''), 'inbound', $4, $5, $6, 'received')
		ON CONFLICT (tenant_id, external_id) DO NOTHING
		RETURNING id`,
		tenantID, conversationID, strings.TrimSpace(ev.ExternalMessageID), author, ev.Body, language).Scan(&msgID)
	if errors.Is(err, pgx.ErrNoRows) {
		var existingMsg, existingConv uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id, conversation_id FROM messages WHERE tenant_id = $1 AND external_id = $2`,
			tenantID, strings.TrimSpace(ev.ExternalMessageID)).Scan(&existingMsg, &existingConv)
		if err != nil {
			return IngestResult{}, fmt.Errorf("workflow: lookup duplicate message: %w", err)
		}
		return IngestResult{MessageID: existingMsg, ConversationID: existingConv, Duplicate: true}, nil
	}
	if err != nil {
		return IngestResult{}, fmt.Errorf("workflow: insert inbound message: %w", err)
	}

	if _, err := tx.Exec(ctx, `UPDATE conversations SET last_message_at = now() WHERE tenant_id = $1 AND id = $2`,
		tenantID, conversationID); err != nil {
		return IngestResult{}, fmt.Errorf("workflow: update conversation: %w", err)
	}
	payload, err := json.Marshal(generateDraftPayload{
		ConversationID:   conversationID,
		TriggerMessageID: msgID,
		MessageID:        msgID,
	})
	if err != nil {
		return IngestResult{}, fmt.Errorf("workflow: marshal draft job: %w", err)
	}
	if _, _, err := queue.Enqueue(ctx, tx, tenantID, events.JobGenerateDraft, payload, "draft:"+msgID.String(), time.Time{}); err != nil {
		return IngestResult{}, err
	}
	return IngestResult{MessageID: msgID, ConversationID: conversationID, Duplicate: false}, nil
}

type webhookRouting struct {
	PropertyExternalID    string
	ReservationExternalID string
	GuestExternalID       string
}

// webhookRoutingFromEvent prefers the parsed event fields and falls back to
// raw payload keys for adapters that do not surface routing identifiers.
func webhookRoutingFromEvent(ev pms.WebhookEvent) webhookRouting {
	routing := webhookRouting{
		PropertyExternalID:    strings.TrimSpace(ev.PropertyExternalID),
		ReservationExternalID: strings.TrimSpace(ev.ReservationExternalID),
		GuestExternalID:       strings.TrimSpace(ev.GuestExternalID),
	}
	raw := webhookRoutingFromRaw(ev.Raw)
	if routing.PropertyExternalID == "" {
		routing.PropertyExternalID = raw.PropertyExternalID
	}
	if routing.ReservationExternalID == "" {
		routing.ReservationExternalID = raw.ReservationExternalID
	}
	if routing.GuestExternalID == "" {
		routing.GuestExternalID = raw.GuestExternalID
	}
	return routing
}

func webhookRoutingFromRaw(raw json.RawMessage) webhookRouting {
	if len(raw) == 0 {
		return webhookRouting{}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return webhookRouting{}
	}
	get := func(keys ...string) string {
		for _, key := range keys {
			v, ok := fields[key]
			if !ok {
				continue
			}
			var s string
			if json.Unmarshal(v, &s) == nil {
				if s = strings.TrimSpace(s); s != "" {
					return s
				}
			}
		}
		return ""
	}
	return webhookRouting{
		PropertyExternalID:    get("property_external_id", "external_property_id", "property_id", "propertyId", "PropertyExternalID"),
		ReservationExternalID: get("reservation_external_id", "external_reservation_id", "reservation_id", "reservationId", "ReservationExternalID"),
		GuestExternalID:       get("guest_external_id", "external_guest_id", "guest_id", "guestId", "GuestExternalID"),
	}
}

func (s *PGMessagingService) createConversationTx(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, integrationID pgtype.UUID, ev pms.WebhookEvent, threadID string) (uuid.UUID, error) {
	routing := webhookRoutingFromEvent(ev)
	var propertyID, guestID, reservationID pgtype.UUID
	channelName := channels.Normalize(ev.Provider)
	if channelName == "" {
		channelName = "mock"
	}
	if routing.ReservationExternalID != "" {
		var rid, pid, gid uuid.UUID
		var reservationSource string
		err := tx.QueryRow(ctx, `
			SELECT id, property_id, guest_id, source FROM reservations
			WHERE tenant_id = $1 AND external_id = $2`, tenantID, routing.ReservationExternalID).Scan(&rid, &pid, &gid, &reservationSource)
		switch {
		case err == nil:
			reservationID = pgUUID(rid)
			propertyID = pgUUID(pid)
			guestID = pgUUID(gid)
			if source := channels.Normalize(reservationSource); source != "" {
				channelName = source
			}
		case errors.Is(err, pgx.ErrNoRows):
		default:
			return uuid.Nil, fmt.Errorf("workflow: find routed reservation: %w", err)
		}
	}
	if !propertyID.Valid && routing.PropertyExternalID != "" {
		var pid uuid.UUID
		err := tx.QueryRow(ctx, `
			SELECT id FROM properties
			WHERE tenant_id = $1 AND external_id = $2`, tenantID, routing.PropertyExternalID).Scan(&pid)
		switch {
		case err == nil:
			propertyID = pgUUID(pid)
		case errors.Is(err, pgx.ErrNoRows):
		default:
			return uuid.Nil, fmt.Errorf("workflow: find routed property: %w", err)
		}
	}
	if !guestID.Valid && routing.GuestExternalID != "" {
		var gid uuid.UUID
		err := tx.QueryRow(ctx, `
			SELECT id FROM guests
			WHERE tenant_id = $1 AND external_id = $2`, tenantID, routing.GuestExternalID).Scan(&gid)
		switch {
		case err == nil:
			guestID = pgUUID(gid)
		case errors.Is(err, pgx.ErrNoRows):
		default:
			return uuid.Nil, fmt.Errorf("workflow: find routed guest: %w", err)
		}
	}
	if !propertyID.Valid {
		pid, err := singlePropertyFallback(ctx, tx, tenantID, integrationID)
		if err != nil {
			return uuid.Nil, err
		}
		propertyID = pid
	}
	var cid uuid.UUID
	if threadID != "" {
		err := tx.QueryRow(ctx, `
			INSERT INTO conversations (tenant_id, property_id, guest_id, reservation_id, integration_id, external_thread_id, channel, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 'open')
			ON CONFLICT (tenant_id, external_thread_id) DO NOTHING
			RETURNING id`, tenantID, propertyID, guestID, reservationID, integrationID, threadID, channelName).Scan(&cid)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `SELECT id FROM conversations WHERE tenant_id = $1 AND external_thread_id = $2`,
				tenantID, threadID).Scan(&cid)
			if err != nil {
				return uuid.Nil, fmt.Errorf("workflow: select existing conversation: %w", err)
			}
			return cid, nil
		}
		if err != nil {
			return uuid.Nil, fmt.Errorf("workflow: create conversation: %w", err)
		}
		return cid, nil
	}
	err := tx.QueryRow(ctx, `
		INSERT INTO conversations (tenant_id, property_id, guest_id, reservation_id, integration_id, external_thread_id, channel, status)
		VALUES ($1, $2, $3, $4, $5, NULL, $6, 'open')
		RETURNING id`, tenantID, propertyID, guestID, reservationID, integrationID, channelName).Scan(&cid)
	if err != nil {
		return uuid.Nil, fmt.Errorf("workflow: create conversation: %w", err)
	}
	return cid, nil
}

// singlePropertyFallback guesses a property only when the routing scope has
// exactly one candidate. A valid integration narrows the scope to its
// properties; otherwise the whole tenant is the scope. Ambiguous routing
// stays NULL so a draft never uses another property's facts.
func singlePropertyFallback(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, integrationID pgtype.UUID) (pgtype.UUID, error) {
	query := `SELECT id FROM properties WHERE tenant_id = $1 AND archived_at IS NULL`
	args := []any{tenantID}
	if integrationID.Valid {
		query += ` AND integration_id = $2`
		args = append(args, integrationID)
	}
	query += ` ORDER BY created_at ASC, id ASC LIMIT 2`
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("workflow: find candidate property: %w", err)
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return pgtype.UUID{}, fmt.Errorf("workflow: scan candidate property: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return pgtype.UUID{}, fmt.Errorf("workflow: find candidate property: %w", err)
	}
	if len(ids) != 1 {
		return pgtype.UUID{}, nil
	}
	return pgUUID(ids[0]), nil
}

func normalizeAuthor(a string) string {
	switch strings.ToLower(strings.TrimSpace(a)) {
	case events.AuthorAI:
		return events.AuthorAI
	case events.AuthorHost:
		return events.AuthorHost
	default:
		return events.AuthorGuest
	}
}

func pgUUID(u uuid.UUID) pgtype.UUID {
	if u == uuid.Nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: u, Valid: true}
}

func uuidFromPG(p pgtype.UUID) uuid.UUID {
	return uuid.UUID(p.Bytes)
}

func (s *PGMessagingService) SimulateGuestMessage(ctx context.Context, tenantID, conversationID uuid.UUID, body, language string) (uuid.UUID, error) {
	if s == nil || s.pool == nil {
		return uuid.Nil, errors.New("workflow: messaging service pool is nil")
	}
	if strings.TrimSpace(body) == "" {
		return uuid.Nil, errors.New("workflow: simulate: body is empty")
	}
	language = strings.TrimSpace(language)
	externalID := "sim-" + uuid.NewString()
	var msgID uuid.UUID
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var exists bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM conversations WHERE tenant_id = $1 AND id = $2)`,
			tenantID, conversationID).Scan(&exists)
		if err != nil {
			return fmt.Errorf("workflow: find conversation: %w", err)
		}
		if !exists {
			return ErrConversationNotFound
		}
		err = tx.QueryRow(ctx, `
			INSERT INTO messages (tenant_id, conversation_id, external_id, direction, author, body, language, status)
			VALUES ($1, $2, $3, 'inbound', 'guest', $4, $5, 'received')
			RETURNING id`, tenantID, conversationID, externalID, body, language).Scan(&msgID)
		if err != nil {
			return fmt.Errorf("workflow: insert simulated message: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE conversations SET last_message_at = now() WHERE tenant_id = $1 AND id = $2`,
			tenantID, conversationID); err != nil {
			return fmt.Errorf("workflow: update conversation: %w", err)
		}
		payload, err := json.Marshal(generateDraftPayload{
			ConversationID:   conversationID,
			TriggerMessageID: msgID,
			MessageID:        msgID,
		})
		if err != nil {
			return fmt.Errorf("workflow: marshal draft job: %w", err)
		}
		_, _, err = queue.Enqueue(ctx, tx, tenantID, events.JobGenerateDraft, payload, "draft:"+msgID.String(), time.Time{})
		return err
	})
	if err != nil {
		return uuid.Nil, err
	}
	return msgID, nil
}

// HandleGenerateDraftJob wraps the draft handler: when the job is on its
// final attempt (or fails permanently), an urgent action item is left for
// the host in a fresh transaction, since the handler savepoint rolls back.
func (s *PGMessagingService) HandleGenerateDraftJob(ctx context.Context, tx pgx.Tx, job queue.Job) error {
	err := s.handleGenerateDraftJob(ctx, tx, job)
	if err == nil {
		return nil
	}
	if s.shouldRecordDraftFailure(job, err) {
		_ = s.recordDraftFailed(ctx, job, err)
	}
	return err
}

func (s *PGMessagingService) shouldRecordDraftFailure(job queue.Job, err error) bool {
	if s == nil || s.pool == nil {
		return false
	}
	var p generateDraftPayload
	if jerr := json.Unmarshal(job.Payload, &p); jerr != nil || p.ConversationID == uuid.Nil {
		return false
	}
	if queue.IsPermanent(err) {
		return true
	}
	maxAttempts := job.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = queue.DefaultMaxAttempts
	}
	return job.Attempts >= maxAttempts
}

// recordDraftFailed persists one urgent "Reply to this guest" item per
// conversation outside the failing job transaction.
func (s *PGMessagingService) recordDraftFailed(ctx context.Context, job queue.Job, cause error) error {
	var p generateDraftPayload
	if err := json.Unmarshal(job.Payload, &p); err != nil {
		return err
	}
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return store.WithTenantTx(fctx, s.pool, job.TenantID, func(tx pgx.Tx) error {
		var propertyID, reservationID pgtype.UUID
		// FOR UPDATE serializes concurrent draft-failure recordings so
		// the check-then-insert below cannot duplicate the item.
		err := tx.QueryRow(fctx, `SELECT property_id, reservation_id FROM conversations WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
			job.TenantID, p.ConversationID).Scan(&propertyID, &reservationID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(fctx, `SELECT EXISTS(SELECT 1 FROM action_items
			WHERE tenant_id = $1 AND conversation_id = $2 AND kind = 'draft_failed'
			  AND status IN ('open', 'escalated'))`, job.TenantID, p.ConversationID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return nil
		}
		details := "The AI draft could not be generated. Reply to this guest manually."
		if cause != nil && cause.Error() != "" {
			details += " Last error: " + truncateDraftCause(cause.Error())
		}
		_, err = tx.Exec(fctx, `
			INSERT INTO action_items (tenant_id, conversation_id, reservation_id, property_id, kind, title, details, priority, status)
			VALUES ($1, $2, $3, $4, 'draft_failed', 'Reply to this guest', $5, 'urgent', 'open')`,
			job.TenantID, p.ConversationID, reservationID, propertyID, details)
		return err
	})
}

func truncateDraftCause(s string) string {
	if len(s) > 300 {
		return s[:300]
	}
	return s
}

func (s *PGMessagingService) handleGenerateDraftJob(ctx context.Context, tx pgx.Tx, job queue.Job) error {
	var p generateDraftPayload
	if err := json.Unmarshal(job.Payload, &p); err != nil {
		return queue.Permanent(fmt.Errorf("workflow: parse draft job payload: %w", err))
	}
	triggerID := p.TriggerMessageID
	if triggerID == uuid.Nil {
		triggerID = p.MessageID
	}
	if p.ConversationID == uuid.Nil || triggerID == uuid.Nil {
		return queue.Permanent(errors.New("workflow: draft job missing conversation_id or trigger_message_id"))
	}

	var draftExists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM drafts WHERE tenant_id = $1 AND trigger_message_id = $2)`,
		job.TenantID, triggerID).Scan(&draftExists); err != nil {
		return fmt.Errorf("workflow: check existing draft: %w", err)
	}
	if draftExists {
		return nil
	}

	var propertyID, reservationID pgtype.UUID
	var conversationStatus, conversationChannel string
	err := tx.QueryRow(ctx, `SELECT property_id, reservation_id, status, channel FROM conversations WHERE tenant_id = $1 AND id = $2`,
		job.TenantID, p.ConversationID).Scan(&propertyID, &reservationID, &conversationStatus, &conversationChannel)
	if errors.Is(err, pgx.ErrNoRows) {
		return queue.Permanent(fmt.Errorf("workflow: conversation %s not found", p.ConversationID))
	}
	if err != nil {
		return fmt.Errorf("workflow: load conversation: %w", err)
	}
	if !propertyID.Valid {
		// No safe property facts: surface routing to the host instead of
		// drafting (and possibly sending) against another property.
		return recordRoutingUnresolved(ctx, tx, job.TenantID, p.ConversationID)
	}

	var triggerBody, triggerLanguage string
	err = tx.QueryRow(ctx, `SELECT body, language FROM messages WHERE tenant_id = $1 AND id = $2`,
		job.TenantID, triggerID).Scan(&triggerBody, &triggerLanguage)
	if errors.Is(err, pgx.ErrNoRows) {
		return queue.Permanent(fmt.Errorf("workflow: trigger message %s not found", triggerID))
	}
	if err != nil {
		return fmt.Errorf("workflow: load trigger message: %w", err)
	}

	autopilotEnabled := false
	propertyTone := ""
	aiRepliesEnabled := true
	var holdTopics []string
	if propertyID.Valid {
		var archivedAt *time.Time
		err := tx.QueryRow(ctx, `SELECT autopilot_enabled, host_tone, ai_replies_enabled, archived_at, hold_topics FROM properties WHERE tenant_id = $1 AND id = $2`,
			job.TenantID, propertyID).Scan(&autopilotEnabled, &propertyTone, &aiRepliesEnabled, &archivedAt, &holdTopics)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("workflow: load property: %w", err)
		}
		if archivedAt != nil {
			// Archived properties are hidden from the AI: no draft.
			return nil
		}
	}
	if !aiRepliesEnabled {
		// No AI draft, but hard-escalation detection still raises its
		// action item so the host sees the thread.
		return recordHardEscalationOnly(ctx, tx, job.TenantID, p.ConversationID, reservationID, propertyID, triggerBody)
	}

	var propCtx knowledge.PropertyContext
	if s.knowledge != nil {
		var reservationPtr *uuid.UUID
		if reservationID.Valid {
			r := uuidFromPG(reservationID)
			reservationPtr = &r
		}
		propCtx, err = s.knowledge.AssembleContext(ctx, job.TenantID, uuidFromPG(propertyID), reservationPtr, time.Now().UTC())
		if err != nil {
			return fmt.Errorf("workflow: assemble context: %w", err)
		}
	}
	if c, ok := channels.Canonical(conversationChannel); ok {
		propCtx.Channel = c
	} else if propCtx.Channel == "" {
		propCtx.Channel = channels.Normalize(conversationChannel)
	}
	if propCtx.Archived {
		return nil
	}
	// A property tone overrides the tenant default; AssembleContext already
	// resolves the tenant fallback when the property tone is empty.
	hostTone := propCtx.HostTone
	if propertyTone != "" {
		hostTone = propertyTone
	}
	if hostTone == "" {
		hostTone = "warm_professional"
	}
	guestLanguage := strings.TrimSpace(triggerLanguage)
	if guestLanguage == "" {
		guestLanguage = propCtx.GuestLanguage
	}
	if guestLanguage == "" {
		guestLanguage = "en"
	}

	if s.aiEngine == nil {
		return queue.Permanent(errors.New("workflow: ai engine is nil"))
	}
	turnRes, found, err := loadExistingTurnTx(ctx, tx, job.TenantID, p.ConversationID, triggerID)
	if err != nil {
		return err
	}
	if !found {
		history, err := loadHistory(ctx, tx, job.TenantID, p.ConversationID, triggerID)
		if err != nil {
			return err
		}
		turnRes, err = s.aiEngine.RunTurn(ctx, ai.TurnRequest{
			TenantID:         job.TenantID,
			ConversationID:   p.ConversationID,
			TriggerMessageID: triggerID,
			GuestMessage:     triggerBody,
			GuestLanguage:    guestLanguage,
			HostTone:         hostTone,
			History:          history,
			Sandbox:          false,
			Context:          propCtx,
		})
		if err != nil {
			return fmt.Errorf("workflow: run ai turn: %w", err)
		}
	}

	escalated := turnRes.Escalated || turnRes.Guardrail.Escalated
	escalationCategory := turnRes.EscalationCategory
	if escalationCategory == "" {
		escalationCategory = turnRes.Guardrail.EscalationCategory
	}
	guardrailTripped := !turnRes.Guardrail.Allowed
	draftLanguage := guestLanguage

	// Serialize the final write per conversation. With several draft
	// workers, the job for an older message can finish after the job for a
	// newer one; locking the conversation row here (held until this tx
	// commits) makes the stale check and the writes below atomic against
	// each other. Escalation and routing items use the same lock.
	var lockedStatus string
	err = tx.QueryRow(ctx, `SELECT status FROM conversations WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
		job.TenantID, p.ConversationID).Scan(&lockedStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return queue.Permanent(fmt.Errorf("workflow: conversation %s not found", p.ConversationID))
	}
	if err != nil {
		return fmt.Errorf("workflow: lock conversation: %w", err)
	}
	conversationStatus = lockedStatus

	// A concurrent duplicate job for the same trigger may have written
	// the draft while this job was in the AI turn.
	var draftExistsNow bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM drafts WHERE tenant_id = $1 AND trigger_message_id = $2)`,
		job.TenantID, triggerID).Scan(&draftExistsNow); err != nil {
		return fmt.Errorf("workflow: recheck existing draft: %w", err)
	}
	if draftExistsNow {
		return nil
	}

	var triggerCreatedAt time.Time
	if err := tx.QueryRow(ctx, `SELECT created_at FROM messages WHERE tenant_id = $1 AND id = $2`,
		job.TenantID, triggerID).Scan(&triggerCreatedAt); err != nil {
		return fmt.Errorf("workflow: load trigger time: %w", err)
	}
	var stale, newerDraftExists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM messages
			WHERE tenant_id = $1 AND conversation_id = $2 AND direction = 'inbound'
			  AND (created_at, id) > ($3, $4))`,
		job.TenantID, p.ConversationID, triggerCreatedAt, triggerID).Scan(&stale); err != nil {
		return fmt.Errorf("workflow: check stale draft: %w", err)
	}
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM drafts d
			JOIN messages tm ON tm.tenant_id = d.tenant_id AND tm.id = d.trigger_message_id
			WHERE d.tenant_id = $1 AND d.conversation_id = $2
			  AND (tm.created_at, tm.id) > ($3, $4))`,
		job.TenantID, p.ConversationID, triggerCreatedAt, triggerID).Scan(&newerDraftExists); err != nil {
		return fmt.Errorf("workflow: check newer draft: %w", err)
	}

	draftStatus := events.DraftDraft
	if stale && newerDraftExists {
		// A newer draft already exists: keep this stale answer visible
		// in history but not approvable or sendable.
		draftStatus = events.DraftRejected
	}
	var draftID uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO drafts (tenant_id, conversation_id, trigger_message_id, body, model, language, status, escalated, escalation_category, guardrail_tripped, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'ai')
		RETURNING id`,
		job.TenantID, p.ConversationID, triggerID, turnRes.DraftBody, turnRes.Model, draftLanguage, draftStatus, escalated, escalationCategory, guardrailTripped).Scan(&draftID)
	if err != nil {
		return fmt.Errorf("workflow: insert draft: %w", err)
	}
	// A newer draft supersedes older drafts still in 'draft' status.
	// 'approved' drafts are already queued to the guest and must always
	// be delivered. A stale draft never supersedes a newer one.
	if !stale {
		if _, err := tx.Exec(ctx, `
			UPDATE drafts SET status = 'rejected', updated_at = now()
			WHERE tenant_id = $1 AND conversation_id = $2 AND id <> $3 AND status = 'draft'`,
			job.TenantID, p.ConversationID, draftID); err != nil {
			return fmt.Errorf("workflow: supersede older drafts: %w", err)
		}
	}

	if escalated {
		if _, err := tx.Exec(ctx, `UPDATE conversations SET status = 'escalated' WHERE tenant_id = $1 AND id = $2`,
			job.TenantID, p.ConversationID); err != nil {
			return fmt.Errorf("workflow: escalate conversation: %w", err)
		}
		var exists bool
		if escalationCategory != "" {
			// Reuse only an item for the same category. Category is in
			// details (this path) or the title (tools path); legacy rows
			// with neither encoding keep matching.
			err = tx.QueryRow(ctx, `
				SELECT EXISTS(SELECT 1 FROM action_items
					WHERE tenant_id = $1 AND conversation_id = $2
					  AND kind IN ('escalated', 'escalation', 'escalate')
					  AND status IN ('open', 'escalated')
					  AND (details = $3 OR title = 'Escalated: ' || $3
					    OR (details = '' AND title NOT LIKE 'Escalated: %')))`,
				job.TenantID, p.ConversationID, escalationCategory).Scan(&exists)
		} else {
			err = tx.QueryRow(ctx, `
				SELECT EXISTS(SELECT 1 FROM action_items
					WHERE tenant_id = $1 AND conversation_id = $2
					  AND kind IN ('escalated', 'escalation', 'escalate')
					  AND status IN ('open', 'escalated'))`,
				job.TenantID, p.ConversationID).Scan(&exists)
		}
		if err != nil {
			return fmt.Errorf("workflow: check escalated action item: %w", err)
		}
		if !exists {
			details := escalationCategory
			title := "Escalated conversation"
			if details == "" {
				details = "AI escalation"
			} else {
				title = "Escalated: " + escalationCategory
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO action_items (tenant_id, conversation_id, reservation_id, property_id, kind, title, details, priority, status)
				VALUES ($1, $2, $3, $4, 'escalated', $6, $5, 'urgent', 'open')`,
				job.TenantID, p.ConversationID, reservationID, propertyID, details, title); err != nil {
				return fmt.Errorf("workflow: insert escalated action item: %w", err)
			}
		}
	} else if guardrailTripped {
		details := strings.Join(turnRes.Guardrail.Violations, "; ")
		if details == "" {
			details = turnRes.Guardrail.Reason
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO action_items (tenant_id, conversation_id, reservation_id, property_id, kind, title, details, priority, status)
			VALUES ($1, $2, $3, $4, 'guardrail_review', 'Guardrail review needed', $5, 'high', 'open')`,
			job.TenantID, p.ConversationID, reservationID, propertyID, details); err != nil {
			return fmt.Errorf("workflow: insert guardrail action item: %w", err)
		}
	}

	if propCtx.DoorCodeMissingPhone {
		var exists bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM action_items
			WHERE tenant_id = $1 AND conversation_id = $2 AND kind = 'door_code_phone_missing'
			  AND status IN ('open', 'escalated'))`, job.TenantID, p.ConversationID).Scan(&exists)
		if err != nil {
			return fmt.Errorf("workflow: check door code phone item: %w", err)
		}
		if !exists {
			if _, err := tx.Exec(ctx, `
				INSERT INTO action_items (tenant_id, conversation_id, reservation_id, property_id, kind, title, details, priority, status)
				VALUES ($1, $2, $3, $4, 'door_code_phone_missing', 'Guest phone needed for door code',
					'This property uses the last four digits of the guest phone as the door code, but the reservation guest has no usable phone number. Add a phone number or send the code manually.',
					'high', 'open')`,
				job.TenantID, p.ConversationID, reservationID, propertyID); err != nil {
				return fmt.Errorf("workflow: insert door code phone item: %w", err)
			}
		}
	}

	heldTopics := ai.MatchHeldTopics(triggerBody, holdTopics)
	if !escalated && !stale && autopilotEnabled && len(heldTopics) > 0 {
		labels := make([]string, 0, len(heldTopics))
		for _, topic := range heldTopics {
			labels = append(labels, ai.HoldTopicLabel(topic))
		}
		title := "Held for review: " + strings.Join(labels, ", ")
		details := "Always ask me first rule matched: " + strings.Join(heldTopics, ", ") + ". Review and approve the draft before sending."
		var exists bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM action_items
			WHERE tenant_id = $1 AND conversation_id = $2 AND kind = 'hold_review'
			  AND status IN ('open', 'escalated') AND details = $3)`,
			job.TenantID, p.ConversationID, details).Scan(&exists)
		if err != nil {
			return fmt.Errorf("workflow: check hold action item: %w", err)
		}
		if !exists {
			if _, err := tx.Exec(ctx, `
				INSERT INTO action_items (tenant_id, conversation_id, reservation_id, property_id, kind, title, details, priority, status)
				VALUES ($1, $2, $3, $4, 'hold_review', $5, $6, 'high', 'open')`,
				job.TenantID, p.ConversationID, reservationID, propertyID, title, details); err != nil {
				return fmt.Errorf("workflow: insert hold action item: %w", err)
			}
		}
	}

	// Autopilot gate: escalated, guardrail-blocked, or held-topic drafts never
	// auto-send, and a conversation with any open escalation stays manual.
	autopilotAllowed := autopilotEnabled && !escalated && !stale && turnRes.Guardrail.Allowed && conversationStatus != "escalated" &&
		len(heldTopics) == 0 && ai.HasEscalationCoverage(guestLanguage)
	if autopilotAllowed {
		var openEscalation bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM action_items
			WHERE tenant_id = $1 AND conversation_id = $2
			  AND kind IN ('escalated', 'escalation', 'escalate')
			  AND status IN ('open', 'escalated'))`, job.TenantID, p.ConversationID).Scan(&openEscalation)
		if err != nil {
			return fmt.Errorf("workflow: check open escalation: %w", err)
		}
		autopilotAllowed = !openEscalation
	}
	if autopilotAllowed {
		if _, err := tx.Exec(ctx, `UPDATE drafts SET status = 'approved', updated_at = now() WHERE tenant_id = $1 AND id = $2`,
			job.TenantID, draftID); err != nil {
			return fmt.Errorf("workflow: approve draft: %w", err)
		}
		idempotencyKey := "draft:" + draftID.String()
		var outboundID uuid.UUID
		err := tx.QueryRow(ctx, `
			INSERT INTO messages (tenant_id, conversation_id, direction, author, body, language, status, idempotency_key)
			VALUES ($1, $2, 'outbound', 'ai', $3, $4, 'queued', $5)
			ON CONFLICT (tenant_id, idempotency_key) DO NOTHING
			RETURNING id`,
			job.TenantID, p.ConversationID, turnRes.DraftBody, draftLanguage, idempotencyKey).Scan(&outboundID)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `SELECT id FROM messages WHERE tenant_id = $1 AND idempotency_key = $2`,
				job.TenantID, idempotencyKey).Scan(&outboundID)
			if err != nil {
				return fmt.Errorf("workflow: lookup outbound message: %w", err)
			}
		} else if err != nil {
			return fmt.Errorf("workflow: insert outbound message: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE drafts SET sent_message_id = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2`,
			job.TenantID, draftID, outboundID); err != nil {
			return fmt.Errorf("workflow: link draft message: %w", err)
		}
		payload, err := json.Marshal(msgSendPayload{
			MessageID:      outboundID,
			DraftID:        draftID,
			ConversationID: p.ConversationID,
		})
		if err != nil {
			return fmt.Errorf("workflow: marshal send job: %w", err)
		}
		if _, _, err := queue.Enqueue(ctx, tx, job.TenantID, events.JobSendMessage, payload, "send:"+draftID.String(), time.Time{}); err != nil {
			return err
		}
	}
	return nil
}

// recordHardEscalationOnly runs hard-escalation detection and its action item
// without an AI draft. Used when a property has ai_replies_enabled = false.
func recordHardEscalationOnly(ctx context.Context, tx pgx.Tx, tenantID, conversationID uuid.UUID, reservationID, propertyID pgtype.UUID, body string) error {
	category, ok := ai.DetectHardEscalation(body)
	if !ok {
		return nil
	}
	var lockedID uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM conversations WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
		tenantID, conversationID).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("workflow: lock conversation for escalation: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE conversations SET status = 'escalated' WHERE tenant_id = $1 AND id = $2`,
		tenantID, conversationID); err != nil {
		return fmt.Errorf("workflow: escalate conversation: %w", err)
	}
	var exists bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM action_items
			WHERE tenant_id = $1 AND conversation_id = $2
			  AND kind IN ('escalated', 'escalation', 'escalate')
			  AND status IN ('open', 'escalated')
			  AND (details = $3 OR title = 'Escalated: ' || $3
			    OR (details = '' AND title NOT LIKE 'Escalated: %')))`,
		tenantID, conversationID, category).Scan(&exists)
	if err != nil {
		return fmt.Errorf("workflow: check escalated action item: %w", err)
	}
	if exists {
		return nil
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO action_items (tenant_id, conversation_id, reservation_id, property_id, kind, title, details, priority, status)
		VALUES ($1, $2, $3, $4, 'escalated', $6, $5, 'urgent', 'open')`,
		tenantID, conversationID, reservationID, propertyID, category, "Escalated: "+category)
	if err != nil {
		return fmt.Errorf("workflow: insert escalated action item: %w", err)
	}
	return nil
}

// recordRoutingUnresolved raises one host-visible item per conversation that
// arrived without a resolvable property, then lets the draft job finish.
func recordRoutingUnresolved(ctx context.Context, tx pgx.Tx, tenantID, conversationID uuid.UUID) error {
	// Lock the conversation row so concurrent jobs cannot both pass the
	// exists check and duplicate the routing item.
	var lockedID uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM conversations WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
		tenantID, conversationID).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("workflow: lock conversation for routing item: %w", err)
	}
	var exists bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM action_items
		WHERE tenant_id = $1 AND conversation_id = $2
		  AND kind = 'routing_unresolved' AND status IN ('open', 'escalated'))`,
		tenantID, conversationID).Scan(&exists)
	if err != nil {
		return fmt.Errorf("workflow: check routing action item: %w", err)
	}
	if exists {
		return nil
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO action_items (tenant_id, conversation_id, kind, title, details, priority, status)
		VALUES ($1, $2, 'routing_unresolved', 'Conversation needs property routing',
			'An inbound message could not be matched to a property. Set the property on this conversation, then reply.',
			'high', 'open')`, tenantID, conversationID)
	if err != nil {
		return fmt.Errorf("workflow: insert routing action item: %w", err)
	}
	return nil
}

func loadExistingTurnTx(ctx context.Context, tx pgx.Tx, tenantID, conversationID, triggerID uuid.UUID) (ai.TurnResult, bool, error) {
	var raw json.RawMessage
	err := tx.QueryRow(ctx, `
		SELECT response FROM ai_turns
		WHERE tenant_id = $1 AND trigger_message_id = $2 AND conversation_id = $3 AND sandbox = false
		ORDER BY created_at ASC, id ASC LIMIT 1`, tenantID, triggerID, conversationID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return ai.TurnResult{}, false, nil
	}
	if err != nil {
		return ai.TurnResult{}, false, fmt.Errorf("workflow: load existing ai turn: %w", err)
	}
	var stored struct {
		DraftBody          string             `json:"draft_body"`
		Model              string             `json:"model"`
		Guardrail          ai.GuardrailResult `json:"guardrail"`
		Escalated          bool               `json:"escalated"`
		EscalationCategory string             `json:"escalation_category"`
		DetectedTopics     []string           `json:"detected_topics"`
		HeldTopics         []string           `json:"held_topics"`
		HoldTopic          string             `json:"hold_topic"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return ai.TurnResult{}, false, fmt.Errorf("workflow: decode existing ai turn: %w", err)
	}
	return ai.TurnResult{
		DraftBody:          stored.DraftBody,
		Model:              stored.Model,
		Guardrail:          stored.Guardrail,
		Escalated:          stored.Escalated,
		EscalationCategory: stored.EscalationCategory,
		DetectedTopics:     stored.DetectedTopics,
		HeldTopics:         stored.HeldTopics,
		HoldTopic:          stored.HoldTopic,
		Response:           raw,
	}, true, nil
}

func loadHistory(ctx context.Context, tx pgx.Tx, tenantID, conversationID, excludeMessageID uuid.UUID) ([]ai.ChatMessage, error) {
	rows, err := tx.Query(ctx, `
		SELECT direction, author, body FROM (
			SELECT direction, author, body, created_at, id FROM messages
			WHERE tenant_id = $1 AND conversation_id = $2 AND id <> $3
			ORDER BY created_at DESC, id DESC LIMIT 10
		) recent ORDER BY created_at ASC, id ASC`, tenantID, conversationID, excludeMessageID)
	if err != nil {
		return nil, fmt.Errorf("workflow: load history: %w", err)
	}
	defer rows.Close()
	var history []ai.ChatMessage
	for rows.Next() {
		var direction, author, body string
		if err := rows.Scan(&direction, &author, &body); err != nil {
			return nil, fmt.Errorf("workflow: scan history: %w", err)
		}
		role := "assistant"
		if direction == events.DirectionInbound || author == events.AuthorGuest {
			role = "user"
		}
		history = append(history, ai.ChatMessage{Role: role, Content: body})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("workflow: load history: %w", err)
	}
	return history, nil
}

func (s *PGMessagingService) HandleSendMessageJob(ctx context.Context, tx pgx.Tx, job queue.Job) error {
	var p msgSendPayload
	if err := json.Unmarshal(job.Payload, &p); err != nil {
		return queue.Permanent(fmt.Errorf("workflow: parse send job payload: %w", err))
	}
	if p.MessageID == uuid.Nil {
		return queue.Permanent(errors.New("workflow: send job missing message_id"))
	}

	var body, language, status, channel string
	var inAppOnly bool
	var idempotencyKey, externalThreadID, provider pgtype.Text
	var integrationID pgtype.UUID
	err := tx.QueryRow(ctx, `
		SELECT m.body, m.language, m.status, m.idempotency_key,
		       c.external_thread_id, c.integration_id, c.channel, c.in_app_only, i.provider
		FROM messages m
		JOIN conversations c ON c.tenant_id = m.tenant_id AND c.id = m.conversation_id
		LEFT JOIN integrations i ON i.tenant_id = c.tenant_id AND i.id = c.integration_id
		WHERE m.tenant_id = $1 AND m.id = $2`, job.TenantID, p.MessageID).
		Scan(&body, &language, &status, &idempotencyKey, &externalThreadID, &integrationID, &channel, &inAppOnly, &provider)
	if errors.Is(err, pgx.ErrNoRows) {
		return queue.Permanent(fmt.Errorf("workflow: message %s not found", p.MessageID))
	}
	if err != nil {
		return fmt.Errorf("workflow: load message: %w", err)
	}
	if status == events.MessageSent {
		return nil
	}
	if inAppOnly {
		// Explicitly local conversations never call an external provider:
		// marking the message sent in-app is the delivery.
		if _, err := tx.Exec(ctx, `
			UPDATE messages SET status = 'sent', sent_at = now()
			WHERE tenant_id = $1 AND id = $2`, job.TenantID, p.MessageID); err != nil {
			return fmt.Errorf("workflow: mark in-app message sent: %w", err)
		}
		draftID := p.DraftID
		if draftID == uuid.Nil {
			var linked uuid.UUID
			err := tx.QueryRow(ctx, `SELECT id FROM drafts WHERE tenant_id = $1 AND sent_message_id = $2 ORDER BY created_at DESC LIMIT 1`,
				job.TenantID, p.MessageID).Scan(&linked)
			if err == nil {
				draftID = linked
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("workflow: lookup linked draft: %w", err)
			}
		}
		if draftID != uuid.Nil {
			if _, err := tx.Exec(ctx, `UPDATE drafts SET status = 'sent', updated_at = now() WHERE tenant_id = $1 AND id = $2`,
				job.TenantID, draftID); err != nil {
				return fmt.Errorf("workflow: mark draft sent: %w", err)
			}
		}
		return nil
	}

	providerName := ""
	if provider.Valid {
		providerName = provider.String
	}
	if providerName == "" {
		providerName = channel
	}
	if providerName == "" {
		providerName = "mock"
	}
	if s.registry == nil {
		return s.deadLetterSend(ctx, job.TenantID, p.MessageID, errors.New("workflow: registry is nil"))
	}
	adapter, err := s.registry.Get(providerName)
	if err != nil {
		return s.deadLetterSend(ctx, job.TenantID, p.MessageID, fmt.Errorf("workflow: get adapter %q: %w", providerName, err))
	}
	if adapter == nil {
		return s.deadLetterSend(ctx, job.TenantID, p.MessageID, errors.New("workflow: adapter is nil"))
	}

	sendKey := ""
	if idempotencyKey.Valid {
		sendKey = idempotencyKey.String
	}
	if sendKey == "" {
		if p.DraftID != uuid.Nil {
			sendKey = "draft:" + p.DraftID.String()
		} else {
			sendKey = "msg:" + p.MessageID.String()
		}
	}
	threadID := ""
	if externalThreadID.Valid {
		threadID = externalThreadID.String
	}
	resp, err := adapter.SendMessage(ctx, pms.SendMessageRequest{
		TenantID:         job.TenantID,
		IntegrationID:    uuidFromPG(integrationID),
		ExternalThreadID: threadID,
		Body:             body,
		IdempotencyKey:   sendKey,
		Language:         language,
	})
	if err != nil {
		if isRateLimitedError(err) {
			return queue.Snooze(15 * time.Second)
		}
		if isPermanentSendError(err) {
			return s.deadLetterSend(ctx, job.TenantID, p.MessageID, err)
		}
		if finalSendAttempt(job) {
			return s.deadLetterSend(ctx, job.TenantID, p.MessageID, err)
		}
		return err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE messages SET status = 'sent', external_id = NULLIF($3, ''), sent_at = now()
		WHERE tenant_id = $1 AND id = $2`, job.TenantID, p.MessageID, resp.ExternalID); err != nil {
		return fmt.Errorf("workflow: mark message sent: %w", err)
	}
	draftID := p.DraftID
	if draftID == uuid.Nil {
		var linked uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM drafts WHERE tenant_id = $1 AND sent_message_id = $2 ORDER BY created_at DESC LIMIT 1`,
			job.TenantID, p.MessageID).Scan(&linked)
		if err == nil {
			draftID = linked
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("workflow: lookup linked draft: %w", err)
		}
	}
	if draftID != uuid.Nil {
		if _, err := tx.Exec(ctx, `UPDATE drafts SET status = 'sent', updated_at = now() WHERE tenant_id = $1 AND id = $2`,
			job.TenantID, draftID); err != nil {
			return fmt.Errorf("workflow: mark draft sent: %w", err)
		}
	}
	return nil
}

// finalSendAttempt reports whether this claim is the job's last attempt.
func finalSendAttempt(job queue.Job) bool {
	maxAttempts := job.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = queue.DefaultMaxAttempts
	}
	return job.Attempts >= maxAttempts
}

// deadLetterSend persists a terminal send failure outside the job savepoint,
// which rolls back, and raises one urgent host action per conversation.
func (s *PGMessagingService) deadLetterSend(ctx context.Context, tenantID, messageID uuid.UUID, cause error) error {
	if s == nil || s.pool == nil {
		return queue.Permanent(cause)
	}
	if err := s.markSendFailed(ctx, tenantID, messageID); err != nil {
		return queue.Permanent(fmt.Errorf("%w (mark message failed: %v)", cause, err))
	}
	return queue.Permanent(cause)
}

func (s *PGMessagingService) markSendFailed(ctx context.Context, tenantID, messageID uuid.UUID) error {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return store.WithTenantTx(fctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var conversationID uuid.UUID
		var status string
		err := tx.QueryRow(fctx, `SELECT conversation_id, status FROM messages
			WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, messageID).Scan(&conversationID, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if status == events.MessageSent {
			return nil
		}
		if _, err := tx.Exec(fctx, `UPDATE messages SET status = 'failed'
			WHERE tenant_id = $1 AND id = $2`, tenantID, messageID); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(fctx, `SELECT EXISTS(SELECT 1 FROM action_items
			WHERE tenant_id = $1 AND conversation_id = $2 AND kind = 'send_failed'
			  AND status IN ('open', 'escalated'))`, tenantID, conversationID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return nil
		}
		_, err = tx.Exec(fctx, `INSERT INTO action_items
			(tenant_id, conversation_id, kind, title, details, priority, status)
			VALUES ($1, $2, 'send_failed', 'Reply failed to send',
				'The messaging provider could not deliver an approved reply. Resend it or reply to the guest manually.',
				'urgent', 'open')`, tenantID, conversationID)
		return err
	})
}

var statusTextPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:http(?:\s+status)?(?:\s+code)?|status(?:\s+code)?)\s*[:=]?\s*([1-5][0-9]{2})\b`),
	regexp.MustCompile(`(?i)(?:^|:\s+)([1-5][0-9]{2})\s+(?:bad request|unauthorized|payment required|forbidden|not found|method not allowed|not acceptable|request timeout|conflict|gone|payload too large|unsupported media type|range not satisfiable|expectation failed|unprocessable (?:content|entity)|too early|too many requests|internal server error|not implemented|bad gateway|service unavailable|gateway timeout)\b`),
}

type statusCoder interface{ StatusCode() int }
type httpStatusCoder interface{ HTTPStatus() int }

func statusCodeFromError(err error) int {
	if err == nil {
		return 0
	}
	var sc statusCoder
	if errors.As(err, &sc) {
		if code := sc.StatusCode(); code >= 100 && code <= 599 {
			return code
		}
	}
	var hc httpStatusCoder
	if errors.As(err, &hc) {
		if code := hc.HTTPStatus(); code >= 100 && code <= 599 {
			return code
		}
	}
	s := err.Error()
	for _, re := range statusTextPatterns {
		m := re.FindStringSubmatch(s)
		if len(m) != 2 {
			continue
		}
		var code int
		if _, err := fmt.Sscanf(m[1], "%d", &code); err == nil {
			return code
		}
	}
	return 0
}

func isTransientStatus(code int) bool {
	switch code {
	case 408, 425, 429:
		return true
	}
	return false
}

func isRateLimitedError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrRateLimited) {
		return true
	}
	if statusCodeFromError(err) == 429 {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "rate limit") ||
		strings.Contains(s, "rate-limited") || strings.Contains(s, "too many requests")
}

func isPermanentSendError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrPermanentSend) {
		return true
	}
	if isRateLimitedError(err) {
		return false
	}
	if code := statusCodeFromError(err); code >= 400 && code < 500 {
		if isTransientStatus(code) {
			return false
		}
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "permanent")
}

func (s *PGMessagingService) HandleSyncIntegrationJob(ctx context.Context, tx pgx.Tx, job queue.Job) error {
	var p syncIntegrationPayload
	if err := json.Unmarshal(job.Payload, &p); err != nil {
		return queue.Permanent(fmt.Errorf("workflow: parse sync job payload: %w", err))
	}
	if p.IntegrationID == uuid.Nil {
		return queue.Permanent(errors.New("workflow: sync job missing integration_id"))
	}
	if s.syncSvc == nil {
		return queue.Permanent(errors.New("workflow: sync service is nil"))
	}
	if _, err := s.syncSvc.SyncIntegration(ctx, job.TenantID, p.IntegrationID); err != nil {
		return err
	}
	return nil
}
