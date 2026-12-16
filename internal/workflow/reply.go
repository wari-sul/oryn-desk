package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/queue"
	"github.com/wari-sul/oryn-desk/internal/store"
)

// ReplyService owns host-initiated replies: sending an edited draft,
// writing a manual reply with no draft, routing an unrouted conversation,
// and resending a failed outbound message.
type ReplyService interface {
	SendDraftReply(ctx context.Context, tenantID, conversationID, draftID, actorUserID uuid.UUID, body string) error
	SendManualReply(ctx context.Context, tenantID, conversationID, actorUserID uuid.UUID, body, language string) (uuid.UUID, error)
	SetConversationProperty(ctx context.Context, tenantID, conversationID, propertyID, actorUserID uuid.UUID) error
	RetryFailedMessage(ctx context.Context, tenantID, conversationID, messageID, actorUserID uuid.UUID) error
}

// PGReplyService is the Postgres-backed ReplyService.
type PGReplyService struct {
	pool *pgxpool.Pool
}

var _ ReplyService = (*PGReplyService)(nil)

// StubReply fails closed for tests without a pool.
type StubReply struct{}

var _ ReplyService = StubReply{}

func (StubReply) SendDraftReply(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, string) error {
	return ErrNotImplemented
}

func (StubReply) SendManualReply(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, string, string) (uuid.UUID, error) {
	return uuid.Nil, ErrNotImplemented
}

func (StubReply) SetConversationProperty(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID) error {
	return ErrNotImplemented
}

func (StubReply) RetryFailedMessage(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID) error {
	return ErrNotImplemented
}

// NewReplyService returns a ReplyService backed by pool.
func NewReplyService(pool *pgxpool.Pool) *PGReplyService {
	return &PGReplyService{pool: pool}
}

// conversationPropertyArchivedTx reports whether the conversation belongs to
// an archived property. Sends and routing refuse archived threads.
func conversationPropertyArchivedTx(ctx context.Context, tx pgx.Tx, tenantID, conversationID uuid.UUID) (bool, error) {
	var archived bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM conversations c
		  JOIN properties p ON p.tenant_id = c.tenant_id AND p.id = c.property_id
		  WHERE c.tenant_id = $1 AND c.id = $2 AND p.archived_at IS NOT NULL)`,
		tenantID, conversationID).Scan(&archived)
	if err != nil {
		return false, fmt.Errorf("workflow: check archived conversation: %w", err)
	}
	return archived, nil
}

func normalizeReplyBody(body string) (string, error) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return "", fmt.Errorf("%w: reply body must not be empty", ErrValidation)
	}
	if len(trimmed) > 8000 {
		return "", fmt.Errorf("%w: reply body too long", ErrValidation)
	}
	return trimmed, nil
}

func normalizeReplyLanguage(language string) string {
	switch strings.ToLower(strings.TrimSpace(language)) {
	case "es", "fr":
		return strings.ToLower(strings.TrimSpace(language))
	default:
		return "en"
	}
}

// SendDraftReply sends exactly the body the host sees. It updates a draft
// still in draft status with the supplied body, then approves and enqueues
// the send in one transaction so the guest never gets stale AI text.
func (s *PGReplyService) SendDraftReply(ctx context.Context, tenantID, conversationID, draftID, actorUserID uuid.UUID, body string) error {
	trimmed, err := normalizeReplyBody(body)
	if err != nil {
		return err
	}
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		// Lock the conversation before the draft: the draft worker takes
		// the same order, so Send never deadlocks against a new draft.
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM conversations WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
			tenantID, conversationID).Scan(&one); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: conversation %s", ErrNotFound, conversationID)
			}
			return fmt.Errorf("workflow: lock conversation: %w", err)
		}
		archived, err := conversationPropertyArchivedTx(ctx, tx, tenantID, conversationID)
		if err != nil {
			return err
		}
		if archived {
			return fmt.Errorf("%w: conversation property is archived", ErrConflict)
		}
		var lockedConvID uuid.UUID
		var language, status string
		err = tx.QueryRow(ctx, `
			SELECT conversation_id, language, status FROM drafts
			WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, draftID).
			Scan(&lockedConvID, &language, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: draft %s", ErrNotFound, draftID)
		}
		if err != nil {
			return fmt.Errorf("workflow: lock draft: %w", err)
		}
		if lockedConvID != conversationID {
			return fmt.Errorf("%w: draft %s not in conversation", ErrNotFound, draftID)
		}
		if status != events.DraftDraft {
			return fmt.Errorf("%w: draft is %s, cannot send", ErrConflict, status)
		}
		if language == "" {
			language = "en"
		}
		msgID := uuid.New()
		if _, err := tx.Exec(ctx, `
			INSERT INTO messages (id, tenant_id, conversation_id, direction, author, body, language, status, idempotency_key)
			VALUES ($1, $2, $3, 'outbound', 'host', $4, $5, 'queued', $6)`,
			msgID, tenantID, conversationID, trimmed, language, "draft:"+draftID.String()); err != nil {
			return fmt.Errorf("workflow: insert outbound reply: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE drafts
			SET body = $3, status = 'approved', approved_by_user_id = $4, sent_message_id = $5, updated_at = now()
			WHERE tenant_id = $1 AND id = $2`, tenantID, draftID, trimmed, actorPtr(actorUserID), msgID); err != nil {
			return fmt.Errorf("workflow: mark draft approved: %w", err)
		}
		if err := resolveHoldReviewItemsTx(ctx, tx, tenantID, conversationID); err != nil {
			return err
		}
		payload, err := json.Marshal(msgSendPayload{
			MessageID:      msgID,
			ConversationID: conversationID,
			DraftID:        draftID,
		})
		if err != nil {
			return fmt.Errorf("workflow: marshal send payload: %w", err)
		}
		if _, _, err := queue.Enqueue(ctx, tx, tenantID, events.JobSendMessage, payload, "send:"+draftID.String(), time.Time{}); err != nil {
			return fmt.Errorf("workflow: enqueue send: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE conversations SET last_message_at = now() WHERE tenant_id = $1 AND id = $2`,
			tenantID, conversationID); err != nil {
			return fmt.Errorf("workflow: touch conversation: %w", err)
		}
		if err := insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "draft.sent", draftID.String(),
			json.RawMessage(fmt.Sprintf(`{"message_id":%q}`, msgID.String()))); err != nil {
			return err
		}
		meta, _ := json.Marshal(map[string]string{"message_id": msgID.String()})
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "draft.approved", draftID.String(), meta)
	})
}

// SendManualReply lets the host answer with no AI draft, for example after
// a reject or on a thread that never produced one. It writes one queued
// outbound host message and enqueues the existing send job.
func (s *PGReplyService) SendManualReply(ctx context.Context, tenantID, conversationID, actorUserID uuid.UUID, body, language string) (uuid.UUID, error) {
	trimmed, err := normalizeReplyBody(body)
	if err != nil {
		return uuid.Nil, err
	}
	lang := normalizeReplyLanguage(language)
	msgID := uuid.New()
	err = store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM conversations WHERE tenant_id = $1 AND id = $2)`,
			tenantID, conversationID).Scan(&exists); err != nil {
			return fmt.Errorf("workflow: find conversation: %w", err)
		}
		if !exists {
			return fmt.Errorf("%w: conversation %s", ErrNotFound, conversationID)
		}
		archived, err := conversationPropertyArchivedTx(ctx, tx, tenantID, conversationID)
		if err != nil {
			return err
		}
		if archived {
			return fmt.Errorf("%w: conversation property is archived", ErrConflict)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO messages (id, tenant_id, conversation_id, direction, author, body, language, status, idempotency_key)
			VALUES ($1, $2, $3, 'outbound', 'host', $4, $5, 'queued', $6)`,
			msgID, tenantID, conversationID, trimmed, lang, "manual:"+msgID.String()); err != nil {
			return fmt.Errorf("workflow: insert manual reply: %w", err)
		}
		if err := resolveHoldReviewItemsTx(ctx, tx, tenantID, conversationID); err != nil {
			return err
		}
		payload, err := json.Marshal(msgSendPayload{
			MessageID:      msgID,
			ConversationID: conversationID,
		})
		if err != nil {
			return fmt.Errorf("workflow: marshal send payload: %w", err)
		}
		if _, _, err := queue.Enqueue(ctx, tx, tenantID, events.JobSendMessage, payload, "send-manual:"+msgID.String(), time.Time{}); err != nil {
			return fmt.Errorf("workflow: enqueue send: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE conversations SET last_message_at = now() WHERE tenant_id = $1 AND id = $2`,
			tenantID, conversationID); err != nil {
			return fmt.Errorf("workflow: touch conversation: %w", err)
		}
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "reply.sent", msgID.String(),
			json.RawMessage(fmt.Sprintf(`{"conversation_id":%q}`, conversationID.String())))
	})
	if err != nil {
		return uuid.Nil, err
	}
	return msgID, nil
}

// SetConversationProperty routes an unrouted thread to a property so the
// host can reply with grounded facts. The property must belong to the
// tenant, and the thread must not already have one.
func (s *PGReplyService) SetConversationProperty(ctx context.Context, tenantID, conversationID, propertyID, actorUserID uuid.UUID) error {
	if propertyID == uuid.Nil {
		return fmt.Errorf("%w: property must not be empty", ErrValidation)
	}
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var archivedAt *time.Time
		err := tx.QueryRow(ctx, `SELECT archived_at FROM properties WHERE tenant_id = $1 AND id = $2`,
			tenantID, propertyID).Scan(&archivedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: property %s", ErrNotFound, propertyID)
		}
		if err != nil {
			return fmt.Errorf("workflow: find property: %w", err)
		}
		if archivedAt != nil {
			return fmt.Errorf("%w: property is archived", ErrConflict)
		}
		var current pgtype.UUID
		err = tx.QueryRow(ctx, `SELECT property_id FROM conversations WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
			tenantID, conversationID).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: conversation %s", ErrNotFound, conversationID)
		}
		if err != nil {
			return fmt.Errorf("workflow: lock conversation: %w", err)
		}
		if current.Valid {
			return fmt.Errorf("%w: conversation %s already routed", ErrConflict, conversationID)
		}
		ct, err := tx.Exec(ctx, `UPDATE conversations SET property_id = $3 WHERE tenant_id = $1 AND id = $2`,
			tenantID, conversationID, propertyID)
		if err != nil {
			return fmt.Errorf("workflow: set conversation property: %w", err)
		}
		if ct.RowsAffected() != 1 {
			return fmt.Errorf("%w: conversation %s", ErrNotFound, conversationID)
		}
		meta, _ := json.Marshal(map[string]string{"property_id": propertyID.String()})
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "conversation.property.set", conversationID.String(), meta)
	})
}

// RetryFailedMessage requeues a failed outbound message so the host can
// press Send again. Only failed outbound messages in this conversation
// qualify; anything else is a conflict.
func (s *PGReplyService) RetryFailedMessage(ctx context.Context, tenantID, conversationID, messageID, actorUserID uuid.UUID) error {
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var lockedConvID uuid.UUID
		var direction, status string
		err := tx.QueryRow(ctx, `
			SELECT conversation_id, direction, status FROM messages
			WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, messageID).
			Scan(&lockedConvID, &direction, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: message %s", ErrNotFound, messageID)
		}
		if err != nil {
			return fmt.Errorf("workflow: lock message: %w", err)
		}
		if lockedConvID != conversationID {
			return fmt.Errorf("%w: message %s not in conversation", ErrNotFound, messageID)
		}
		if direction != "outbound" || status != events.MessageFailed {
			return fmt.Errorf("%w: message is %s/%s, want outbound/failed", ErrConflict, direction, status)
		}
		archived, err := conversationPropertyArchivedTx(ctx, tx, tenantID, conversationID)
		if err != nil {
			return err
		}
		if archived {
			return fmt.Errorf("%w: conversation property is archived", ErrConflict)
		}
		if _, err := tx.Exec(ctx, `UPDATE messages SET status = 'queued' WHERE tenant_id = $1 AND id = $2`,
			tenantID, messageID); err != nil {
			return fmt.Errorf("workflow: requeue failed message: %w", err)
		}
		// Revive a dead send job under either key the message may have
		// used: manual sends use send-manual:, a retried draft send uses
		// send-retry:. Requeue before enqueueing so a dead row never
		// blocks Enqueue's dedupe without creating a live job.
		requeuedManual, err := queue.RequeueDead(ctx, tx, tenantID, "send-manual:"+messageID.String())
		if err != nil {
			return err
		}
		requeuedRetry, err := queue.RequeueDead(ctx, tx, tenantID, "send-retry:"+messageID.String())
		if err != nil {
			return err
		}
		if !requeuedManual && !requeuedRetry {
			var draftID uuid.UUID
			_ = tx.QueryRow(ctx, `SELECT id FROM drafts WHERE tenant_id = $1 AND sent_message_id = $2 ORDER BY created_at DESC LIMIT 1`,
				tenantID, messageID).Scan(&draftID)
			payload, err := json.Marshal(msgSendPayload{
				MessageID:      messageID,
				ConversationID: conversationID,
				DraftID:        draftID,
			})
			if err != nil {
				return fmt.Errorf("workflow: marshal resend payload: %w", err)
			}
			_, created, err := queue.Enqueue(ctx, tx, tenantID, events.JobSendMessage, payload, "send-retry:"+messageID.String(), time.Time{})
			if err != nil {
				return fmt.Errorf("workflow: enqueue resend: %w", err)
			}
			if !created {
				return fmt.Errorf("%w: send job for message %s already exists", ErrConflict, messageID)
			}
		}
		meta, _ := json.Marshal(map[string]string{"message_id": messageID.String()})
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "message.retry", messageID.String(), meta)
	})
}
