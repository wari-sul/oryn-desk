package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/store"
)

// PGActionItemService is the Postgres-backed ActionItemService.
type PGActionItemService struct {
	pool *pgxpool.Pool
}

var _ ActionItemService = (*PGActionItemService)(nil)

func NewActionItemService(pool *pgxpool.Pool) *PGActionItemService {
	return &PGActionItemService{pool: pool}
}

func (s *PGActionItemService) ListActionItems(ctx context.Context, tenantID uuid.UUID, openOnly bool) ([]ActionItemView, error) {
	var out []ActionItemView
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var err error
		out, err = queryActionItems(ctx, tx, tenantID, openOnly, nil)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func queryActionItems(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, openOnly bool, conversationID *uuid.UUID) ([]ActionItemView, error) {
	q := `
		SELECT a.id, a.conversation_id, a.property_id, COALESCE(p.name, ''),
		       COALESCE(c.channel, ''), COALESCE(g.name, ''), a.kind, a.title, a.details, a.priority, a.status, a.created_at
		FROM action_items a
		LEFT JOIN properties p ON p.tenant_id = a.tenant_id AND p.id = a.property_id
		LEFT JOIN conversations c ON c.tenant_id = a.tenant_id AND c.id = a.conversation_id
		LEFT JOIN guests g ON g.tenant_id = c.tenant_id AND g.id = c.guest_id
		WHERE a.tenant_id = $1 AND (a.property_id IS NULL OR p.archived_at IS NULL)
		  AND NOT EXISTS (SELECT 1 FROM conversations c2
		    JOIN properties p2 ON p2.tenant_id = c2.tenant_id AND p2.id = c2.property_id
		    WHERE c2.tenant_id = a.tenant_id AND c2.id = a.conversation_id AND p2.archived_at IS NOT NULL)`
	args := []any{tenantID}
	if openOnly {
		q += ` AND a.status IN ('open', 'escalated')`
	}
	if conversationID != nil {
		args = append(args, *conversationID)
		q += fmt.Sprintf(` AND a.conversation_id = $%d`, len(args))
	}
	q += `
		ORDER BY CASE a.status WHEN 'escalated' THEN 0 ELSE 1 END,
		         CASE a.priority WHEN 'urgent' THEN 0 WHEN 'high' THEN 1 WHEN 'normal' THEN 2 ELSE 3 END,
		         a.created_at DESC, a.id DESC`
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("workflow: list action items: %w", err)
	}
	defer rows.Close()
	out := []ActionItemView{}
	for rows.Next() {
		var v ActionItemView
		if err := rows.Scan(&v.ID, &v.ConversationID, &v.PropertyID, &v.PropertyName, &v.Channel, &v.GuestName,
			&v.Kind, &v.Title, &v.Details, &v.Priority, &v.Status, &v.CreatedAt); err != nil {
			return nil, fmt.Errorf("workflow: scan action item: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("workflow: list action items: %w", err)
	}
	return out, nil
}

func (s *PGActionItemService) CreateActionItem(ctx context.Context, tenantID, propertyID uuid.UUID, conversationID, reservationID *uuid.UUID, kind, title, details, priority string) (uuid.UUID, error) {
	if kind == "" {
		return uuid.Nil, fmt.Errorf("%w: action item kind must not be empty", ErrValidation)
	}
	if title == "" {
		return uuid.Nil, fmt.Errorf("%w: action item title must not be empty", ErrValidation)
	}
	switch priority {
	case "":
		priority = "normal"
	case "low", "normal", "high", "urgent":
	default:
		return uuid.Nil, fmt.Errorf("%w: invalid priority %q", ErrValidation, priority)
	}
	var propPtr *uuid.UUID
	if propertyID != uuid.Nil {
		propPtr = &propertyID
	}
	var id uuid.UUID
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			INSERT INTO action_items (tenant_id, property_id, conversation_id, reservation_id, kind, title, details, priority)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			RETURNING id`, tenantID, propPtr, conversationID, reservationID, kind, title, details, priority).Scan(&id)
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("workflow: create action item: %w", err)
	}
	return id, nil
}

func (s *PGActionItemService) ResolveActionItem(ctx context.Context, tenantID, id, actorUserID uuid.UUID) error {
	return s.transition(ctx, tenantID, id, actorUserID, "done", "action_item.resolved")
}

func (s *PGActionItemService) ReopenActionItem(ctx context.Context, tenantID, id, actorUserID uuid.UUID) error {
	return s.transition(ctx, tenantID, id, actorUserID, "open", "action_item.reopened")
}

func isEscalationKind(kind string) bool {
	switch kind {
	case "escalated", "escalation", "escalate":
		return true
	default:
		return false
	}
}

func (s *PGActionItemService) transition(ctx context.Context, tenantID, id, actorUserID uuid.UUID, toStatus, auditAction string) error {
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var status, kind string
		var conversationID *uuid.UUID
		err := tx.QueryRow(ctx, `SELECT status, kind, conversation_id FROM action_items WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, id).Scan(&status, &kind, &conversationID)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: action item %s", ErrNotFound, id)
		}
		if err != nil {
			return fmt.Errorf("workflow: lock action item: %w", err)
		}
		if toStatus == "done" && status == "done" {
			return fmt.Errorf("%w: action item already done", ErrConflict)
		}
		if toStatus == "open" && status != "done" {
			return fmt.Errorf("%w: action item is %s, cannot reopen", ErrConflict, status)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE action_items SET status = $3, updated_at = now()
			WHERE tenant_id = $1 AND id = $2`, tenantID, id, toStatus); err != nil {
			return fmt.Errorf("workflow: update action item: %w", err)
		}
		if conversationID != nil && isEscalationKind(kind) {
			if toStatus == "done" {
				var remaining int
				err := tx.QueryRow(ctx, `
					SELECT count(*) FROM action_items
					WHERE tenant_id = $1 AND conversation_id = $2
					  AND kind IN ('escalated', 'escalation', 'escalate')
					  AND status IN ('open', 'escalated')`, tenantID, *conversationID).Scan(&remaining)
				if err != nil {
					return fmt.Errorf("workflow: count open escalations: %w", err)
				}
				if remaining == 0 {
					if _, err := tx.Exec(ctx, `
						UPDATE conversations SET status = 'open'
						WHERE tenant_id = $1 AND id = $2 AND status = 'escalated'`, tenantID, *conversationID); err != nil {
						return fmt.Errorf("workflow: reopen conversation: %w", err)
					}
				}
			} else if toStatus == "open" {
				if _, err := tx.Exec(ctx, `
					UPDATE conversations SET status = 'escalated'
					WHERE tenant_id = $1 AND id = $2 AND status = 'open'`, tenantID, *conversationID); err != nil {
					return fmt.Errorf("workflow: re-escalate conversation: %w", err)
				}
			}
		}
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), auditAction, id.String(), nil)
	})
}
