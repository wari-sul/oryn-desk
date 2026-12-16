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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/queue"
	"github.com/wari-sul/oryn-desk/internal/store"
)

var (
	ErrConflict   = errors.New("workflow: conflict")
	ErrNotFound   = errors.New("workflow: not found")
	ErrValidation = errors.New("workflow: validation")
)

// PGDraftService is the Postgres-backed DraftService.
type PGDraftService struct {
	pool *pgxpool.Pool
}

var _ DraftService = (*PGDraftService)(nil)

func NewDraftService(pool *pgxpool.Pool) *PGDraftService {
	return &PGDraftService{pool: pool}
}

func (s *PGDraftService) ListDrafts(ctx context.Context, tenantID, conversationID uuid.UUID) ([]DraftView, error) {
	var out []DraftView
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var err error
		out, err = queryDrafts(ctx, tx, tenantID, conversationID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func queryDrafts(ctx context.Context, tx pgx.Tx, tenantID, conversationID uuid.UUID) ([]DraftView, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, conversation_id, status, body, model, created_by,
		       escalated, escalation_category, guardrail_tripped, created_at, updated_at
		FROM drafts
		WHERE tenant_id = $1 AND conversation_id = $2
		ORDER BY created_at ASC, id ASC`, tenantID, conversationID)
	if err != nil {
		return nil, fmt.Errorf("workflow: list drafts: %w", err)
	}
	defer rows.Close()
	out := []DraftView{}
	for rows.Next() {
		var d DraftView
		if err := rows.Scan(&d.ID, &d.ConversationID, &d.Status, &d.Body, &d.Model, &d.CreatedBy,
			&d.Escalated, &d.EscalationCategory, &d.GuardrailTripped, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, fmt.Errorf("workflow: scan draft: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("workflow: list drafts: %w", err)
	}
	return out, nil
}

func (s *PGDraftService) UpdateDraftBody(ctx context.Context, tenantID, draftID, actorUserID uuid.UUID, body string) error {
	if strings.TrimSpace(body) == "" {
		return fmt.Errorf("%w: draft body must not be empty", ErrValidation)
	}
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `SELECT status FROM drafts WHERE tenant_id = $1 AND id = $2`, tenantID, draftID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: draft %s", ErrNotFound, draftID)
		}
		if err != nil {
			return fmt.Errorf("workflow: load draft: %w", err)
		}
		if status != events.DraftDraft {
			return fmt.Errorf("%w: draft is %s, want draft", ErrConflict, status)
		}
		ct, err := tx.Exec(ctx, `
			UPDATE drafts SET body = $3, updated_at = now()
			WHERE tenant_id = $1 AND id = $2 AND status = 'draft'`, tenantID, draftID, body)
		if err != nil {
			return fmt.Errorf("workflow: update draft: %w", err)
		}
		if ct.RowsAffected() != 1 {
			return fmt.Errorf("%w: draft %s changed concurrently", ErrConflict, draftID)
		}
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "draft.edited", draftID.String(), nil)
	})
}

type sendMessagePayload struct {
	MessageID      string `json:"message_id"`
	ConversationID string `json:"conversation_id"`
	DraftID        string `json:"draft_id"`
}

func (s *PGDraftService) ApproveAndEnqueueSend(ctx context.Context, tenantID, draftID, actorUserID uuid.UUID) error {
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var conversationID uuid.UUID
		var body, language, status string
		err := tx.QueryRow(ctx, `
			SELECT conversation_id, body, language, status FROM drafts
			WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, draftID).
			Scan(&conversationID, &body, &language, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: draft %s", ErrNotFound, draftID)
		}
		if err != nil {
			return fmt.Errorf("workflow: lock draft: %w", err)
		}
		if status == events.DraftSent {
			return nil
		}
		archived, err := conversationPropertyArchivedTx(ctx, tx, tenantID, conversationID)
		if err != nil {
			return err
		}
		if archived {
			return fmt.Errorf("%w: conversation property is archived", ErrConflict)
		}
		if status == events.DraftApproved {
			return retryFailedDraftSend(ctx, tx, tenantID, draftID, conversationID, actorUserID)
		}
		if status != events.DraftDraft {
			return fmt.Errorf("%w: draft is %s, cannot approve", ErrConflict, status)
		}
		if language == "" {
			language = "en"
		}
		msgID := uuid.New()
		if _, err := tx.Exec(ctx, `
			INSERT INTO messages (id, tenant_id, conversation_id, direction, author, body, language, status, idempotency_key)
			VALUES ($1, $2, $3, 'outbound', 'host', $4, $5, 'queued', $6)`,
			msgID, tenantID, conversationID, body, language, "draft:"+draftID.String()); err != nil {
			return fmt.Errorf("workflow: insert outbound message: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE drafts
			SET status = 'approved', approved_by_user_id = $3, sent_message_id = $4, updated_at = now()
			WHERE tenant_id = $1 AND id = $2`, tenantID, draftID, actorPtr(actorUserID), msgID); err != nil {
			return fmt.Errorf("workflow: mark draft approved: %w", err)
		}
		if err := resolveHoldReviewItemsTx(ctx, tx, tenantID, conversationID); err != nil {
			return err
		}
		payload, err := json.Marshal(sendMessagePayload{
			MessageID:      msgID.String(),
			ConversationID: conversationID.String(),
			DraftID:        draftID.String(),
		})
		if err != nil {
			return fmt.Errorf("workflow: marshal send payload: %w", err)
		}
		if _, _, err := queue.Enqueue(ctx, tx, tenantID, events.JobSendMessage, payload, "send:"+draftID.String(), time.Time{}); err != nil {
			return fmt.Errorf("workflow: enqueue send: %w", err)
		}
		meta, _ := json.Marshal(map[string]string{"message_id": msgID.String()})
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "draft.approved", draftID.String(), meta)
	})
}

// retryFailedDraftSend revives an approved draft whose outbound message
// failed. A re-approve of a healthy approved draft stays a no-op.
func retryFailedDraftSend(ctx context.Context, tx pgx.Tx, tenantID, draftID, conversationID, actorUserID uuid.UUID) error {
	var messageID uuid.UUID
	var messageStatus string
	err := tx.QueryRow(ctx, `
		SELECT m.id, m.status FROM drafts d
		JOIN messages m ON m.tenant_id = d.tenant_id AND m.id = d.sent_message_id
		WHERE d.tenant_id = $1 AND d.id = $2
		FOR UPDATE OF m`, tenantID, draftID).Scan(&messageID, &messageStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("workflow: load approved draft message: %w", err)
	}
	if messageStatus != events.MessageFailed {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE messages SET status = 'queued'
		WHERE tenant_id = $1 AND id = $2`, tenantID, messageID); err != nil {
		return fmt.Errorf("workflow: requeue failed message: %w", err)
	}
	requeued, err := queue.RequeueDead(ctx, tx, tenantID, "send:"+draftID.String())
	if err != nil {
		return err
	}
	if !requeued {
		payload, err := json.Marshal(sendMessagePayload{
			MessageID:      messageID.String(),
			ConversationID: conversationID.String(),
			DraftID:        draftID.String(),
		})
		if err != nil {
			return fmt.Errorf("workflow: marshal resend payload: %w", err)
		}
		if _, _, err := queue.Enqueue(ctx, tx, tenantID, events.JobSendMessage, payload, "send-retry:"+messageID.String(), time.Time{}); err != nil {
			return fmt.Errorf("workflow: enqueue resend: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE drafts SET updated_at = now() WHERE tenant_id = $1 AND id = $2`, tenantID, draftID); err != nil {
		return fmt.Errorf("workflow: touch draft: %w", err)
	}
	meta, _ := json.Marshal(map[string]string{"message_id": messageID.String()})
	return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "draft.reapproved", draftID.String(), meta)
}

func resolveHoldReviewItemsTx(ctx context.Context, tx pgx.Tx, tenantID, conversationID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `
		UPDATE action_items SET status = 'done', updated_at = now()
		WHERE tenant_id = $1 AND conversation_id = $2
		  AND kind = 'hold_review' AND status IN ('open', 'escalated')`,
		tenantID, conversationID); err != nil {
		return fmt.Errorf("workflow: resolve hold review items: %w", err)
	}
	return nil
}

func (s *PGDraftService) RejectDraft(ctx context.Context, tenantID, draftID, actorUserID uuid.UUID) error {
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var status string
		var conversationID uuid.UUID
		err := tx.QueryRow(ctx, `SELECT status, conversation_id FROM drafts WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, draftID).Scan(&status, &conversationID)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: draft %s", ErrNotFound, draftID)
		}
		if err != nil {
			return fmt.Errorf("workflow: lock draft: %w", err)
		}
		if status != events.DraftDraft {
			return fmt.Errorf("%w: draft is %s, cannot reject", ErrConflict, status)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE drafts SET status = 'rejected', updated_at = now()
			WHERE tenant_id = $1 AND id = $2 AND status = 'draft'`, tenantID, draftID); err != nil {
			return fmt.Errorf("workflow: reject draft: %w", err)
		}
		if err := resolveHoldReviewItemsTx(ctx, tx, tenantID, conversationID); err != nil {
			return err
		}
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "draft.rejected", draftID.String(), nil)
	})
}
