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

type sendMessagePayload struct {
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
			cid, err := s.createConversationTx(ctx, tx, tenantID, integrationID, ev.Provider, threadID)
			if err != nil {
				return IngestResult{}, err
			}
			conversationID = cid
		}
	} else {
		cid, err := s.createConversationTx(ctx, tx, tenantID, integrationID, ev.Provider, "")
		if err != nil {
			return IngestResult{}, err
		}
		conversationID = cid
	}

	language := ev.Language
	if language == "" {
		language = "en"
	}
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

func (s *PGMessagingService) createConversationTx(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, integrationID pgtype.UUID, provider, threadID string) (uuid.UUID, error) {
	var propertyID pgtype.UUID
	if integrationID.Valid {
		err := tx.QueryRow(ctx, `
			SELECT id FROM properties
			WHERE tenant_id = $1 AND integration_id = $2
			ORDER BY created_at ASC, id ASC LIMIT 1`, tenantID, integrationID).Scan(&propertyID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, fmt.Errorf("workflow: find property: %w", err)
		}
	}
	if !propertyID.Valid {
		err := tx.QueryRow(ctx, `
			SELECT id FROM properties
			WHERE tenant_id = $1
			ORDER BY created_at ASC, id ASC LIMIT 1`, tenantID).Scan(&propertyID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, fmt.Errorf("workflow: find property: %w", err)
		}
	}
	channel := provider
	if channel == "" {
		channel = "mock"
	}
	var cid uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO conversations (tenant_id, property_id, integration_id, external_thread_id, channel, status)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5, 'open')
		RETURNING id`, tenantID, propertyID, integrationID, threadID, channel).Scan(&cid)
	if err != nil {
		return uuid.Nil, fmt.Errorf("workflow: create conversation: %w", err)
	}
	return cid, nil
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
	if language == "" {
		language = "en"
	}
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

func (s *PGMessagingService) HandleGenerateDraftJob(ctx context.Context, tx pgx.Tx, job queue.Job) error {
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
	err := tx.QueryRow(ctx, `SELECT property_id, reservation_id FROM conversations WHERE tenant_id = $1 AND id = $2`,
		job.TenantID, p.ConversationID).Scan(&propertyID, &reservationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return queue.Permanent(fmt.Errorf("workflow: conversation %s not found", p.ConversationID))
	}
	if err != nil {
		return fmt.Errorf("workflow: load conversation: %w", err)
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

	history, err := loadHistory(ctx, tx, job.TenantID, p.ConversationID)
	if err != nil {
		return err
	}

	autopilotEnabled := false
	hostTone := ""
	if propertyID.Valid {
		var tone string
		err := tx.QueryRow(ctx, `SELECT autopilot_enabled, host_tone FROM properties WHERE tenant_id = $1 AND id = $2`,
			job.TenantID, propertyID).Scan(&autopilotEnabled, &tone)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("workflow: load property: %w", err)
		}
		if err == nil {
			hostTone = tone
		}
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
	if hostTone == "" {
		hostTone = propCtx.HostTone
	}
	guestLanguage := triggerLanguage
	if guestLanguage == "" {
		guestLanguage = propCtx.GuestLanguage
	}
	if guestLanguage == "" {
		guestLanguage = "en"
	}

	if s.aiEngine == nil {
		return queue.Permanent(errors.New("workflow: ai engine is nil"))
	}
	turnRes, err := s.aiEngine.RunTurn(ctx, ai.TurnRequest{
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

	escalated := turnRes.Escalated || turnRes.Guardrail.Escalated
	escalationCategory := turnRes.EscalationCategory
	if escalationCategory == "" {
		escalationCategory = turnRes.Guardrail.EscalationCategory
	}
	guardrailTripped := !turnRes.Guardrail.Allowed
	draftLanguage := guestLanguage

	var draftID uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO drafts (tenant_id, conversation_id, trigger_message_id, body, model, language, status, escalated, escalation_category, guardrail_tripped, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, 'draft', $7, $8, $9, 'ai')
		RETURNING id`,
		job.TenantID, p.ConversationID, triggerID, turnRes.DraftBody, turnRes.Model, draftLanguage, escalated, escalationCategory, guardrailTripped).Scan(&draftID)
	if err != nil {
		return fmt.Errorf("workflow: insert draft: %w", err)
	}

	if escalated {
		if _, err := tx.Exec(ctx, `UPDATE conversations SET status = 'escalated' WHERE tenant_id = $1 AND id = $2`,
			job.TenantID, p.ConversationID); err != nil {
			return fmt.Errorf("workflow: escalate conversation: %w", err)
		}
		var exists bool
		err := tx.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM action_items
				WHERE tenant_id = $1 AND conversation_id = $2
				  AND kind IN ('escalated', 'escalation', 'escalate')
				  AND status IN ('open', 'escalated'))`,
			job.TenantID, p.ConversationID).Scan(&exists)
		if err != nil {
			return fmt.Errorf("workflow: check escalated action item: %w", err)
		}
		if !exists {
			details := escalationCategory
			if details == "" {
				details = "AI escalation"
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO action_items (tenant_id, conversation_id, reservation_id, property_id, kind, title, details, priority, status)
				VALUES ($1, $2, $3, $4, 'escalated', 'Escalated conversation', $5, 'urgent', 'open')`,
				job.TenantID, p.ConversationID, reservationID, propertyID, details); err != nil {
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

	// Autopilot gate: escalated or guardrail-blocked drafts never auto-send.
	if autopilotEnabled && !escalated && turnRes.Guardrail.Allowed {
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
		payload, err := json.Marshal(sendMessagePayload{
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

func loadHistory(ctx context.Context, tx pgx.Tx, tenantID, conversationID uuid.UUID) ([]ai.ChatMessage, error) {
	rows, err := tx.Query(ctx, `
		SELECT direction, author, body FROM (
			SELECT direction, author, body, created_at, id FROM messages
			WHERE tenant_id = $1 AND conversation_id = $2
			ORDER BY created_at DESC, id DESC LIMIT 10
		) recent ORDER BY created_at ASC, id ASC`, tenantID, conversationID)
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
	var p sendMessagePayload
	if err := json.Unmarshal(job.Payload, &p); err != nil {
		return queue.Permanent(fmt.Errorf("workflow: parse send job payload: %w", err))
	}
	if p.MessageID == uuid.Nil {
		return queue.Permanent(errors.New("workflow: send job missing message_id"))
	}

	var body, language, status, channel string
	var idempotencyKey, externalThreadID, provider pgtype.Text
	var integrationID pgtype.UUID
	err := tx.QueryRow(ctx, `
		SELECT m.body, m.language, m.status, m.idempotency_key,
		       c.external_thread_id, c.integration_id, c.channel, i.provider
		FROM messages m
		JOIN conversations c ON c.tenant_id = m.tenant_id AND c.id = m.conversation_id
		LEFT JOIN integrations i ON i.tenant_id = c.tenant_id AND i.id = c.integration_id
		WHERE m.tenant_id = $1 AND m.id = $2`, job.TenantID, p.MessageID).
		Scan(&body, &language, &status, &idempotencyKey, &externalThreadID, &integrationID, &channel, &provider)
	if errors.Is(err, pgx.ErrNoRows) {
		return queue.Permanent(fmt.Errorf("workflow: message %s not found", p.MessageID))
	}
	if err != nil {
		return fmt.Errorf("workflow: load message: %w", err)
	}
	if status == events.MessageSent {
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
		return queue.Permanent(errors.New("workflow: registry is nil"))
	}
	adapter, err := s.registry.Get(providerName)
	if err != nil {
		return queue.Permanent(fmt.Errorf("workflow: get adapter %q: %w", providerName, err))
	}
	if adapter == nil {
		return queue.Permanent(errors.New("workflow: adapter is nil"))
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
			return queue.Permanent(err)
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

var statusCodeRe = regexp.MustCompile(`\b([1-5][0-9]{2})\b`)

type statusCoder interface{ StatusCode() int }
type httpStatusCoder interface{ HTTPStatus() int }

func statusCodeFromError(err error) int {
	var sc statusCoder
	if errors.As(err, &sc) {
		if code := sc.StatusCode(); code != 0 {
			return code
		}
	}
	var hc httpStatusCoder
	if errors.As(err, &hc) {
		if code := hc.HTTPStatus(); code != 0 {
			return code
		}
	}
	m := statusCodeRe.FindStringSubmatch(err.Error())
	if len(m) == 2 {
		var code int
		_, _ = fmt.Sscanf(m[1], "%d", &code)
		return code
	}
	return 0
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
	return strings.Contains(s, "429") || strings.Contains(s, "rate limit") ||
		strings.Contains(s, "rate-limited") || strings.Contains(s, "too many requests")
}

func isPermanentSendError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrPermanentSend) {
		return true
	}
	if code := statusCodeFromError(err); code >= 400 && code < 500 {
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
