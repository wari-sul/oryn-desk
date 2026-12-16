package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/store"
)

// PGInboxService is the Postgres-backed InboxService.
type PGInboxService struct {
	pool *pgxpool.Pool
}

var _ InboxService = (*PGInboxService)(nil)

func NewInboxService(pool *pgxpool.Pool) *PGInboxService {
	return &PGInboxService{pool: pool}
}

const summarySelect = `
	SELECT c.id, COALESCE(p.name, ''), COALESCE(g.name, ''), c.status, c.channel,
	       COALESCE(lm.body, ''), c.last_message_at,
	       COALESCE(dc.cnt, 0), COALESCE(ac.cnt, 0)
	FROM conversations c
	LEFT JOIN properties p ON p.tenant_id = c.tenant_id AND p.id = c.property_id
	LEFT JOIN guests g ON g.tenant_id = c.tenant_id AND g.id = c.guest_id
	LEFT JOIN LATERAL (
		SELECT m.body FROM messages m
		WHERE m.tenant_id = c.tenant_id AND m.conversation_id = c.id
		ORDER BY m.created_at DESC, m.id DESC LIMIT 1
	) lm ON true
	LEFT JOIN LATERAL (
		SELECT count(*)::int AS cnt FROM drafts d
		WHERE d.tenant_id = c.tenant_id AND d.conversation_id = c.id AND d.status = 'draft'
	) dc ON true
	LEFT JOIN LATERAL (
		SELECT count(*)::int AS cnt FROM action_items a
		WHERE a.tenant_id = c.tenant_id AND a.conversation_id = c.id AND a.status IN ('open', 'escalated')
	) ac ON true`

func scanSummary(row pgx.Row) (ConversationSummary, error) {
	var s ConversationSummary
	err := row.Scan(&s.ID, &s.PropertyName, &s.GuestName, &s.Status, &s.Channel,
		&s.LastMessage, &s.LastMessageAt, &s.PendingDrafts, &s.OpenActionItems)
	if err != nil {
		return s, err
	}
	if strings.TrimSpace(s.GuestName) == "" {
		s.GuestName = "Unknown guest"
	}
	if strings.TrimSpace(s.PropertyName) == "" {
		s.PropertyName = "Unassigned property"
	}
	return s, nil
}

func (s *PGInboxService) ListConversations(ctx context.Context, tenantID uuid.UUID) ([]ConversationSummary, error) {
	var out []ConversationSummary
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, summarySelect+`
			WHERE c.tenant_id = $1 AND (c.property_id IS NULL OR p.archived_at IS NULL)
			ORDER BY c.last_message_at DESC NULLS LAST, c.created_at DESC, c.id DESC LIMIT 100`, tenantID)
		if err != nil {
			return fmt.Errorf("workflow: list conversations: %w", err)
		}
		defer rows.Close()
		out = []ConversationSummary{}
		for rows.Next() {
			sum, err := scanSummary(rows)
			if err != nil {
				return fmt.Errorf("workflow: scan conversation: %w", err)
			}
			out = append(out, sum)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *PGInboxService) GetConversation(ctx context.Context, tenantID, conversationID uuid.UUID) (ConversationDetail, error) {
	var detail ConversationDetail
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var summary ConversationSummary
		var propID *uuid.UUID
		row := tx.QueryRow(ctx, `
			SELECT c.id, COALESCE(p.name, ''), COALESCE(g.name, ''), c.status, c.channel,
			       COALESCE(lm.body, ''), c.last_message_at,
			       COALESCE(dc.cnt, 0), COALESCE(ac.cnt, 0),
			       c.property_id, c.reservation_id,
			       COALESCE(r.status, ''), r.check_in, r.check_out,
			       COALESCE(p.autopilot_enabled, false)
			FROM conversations c
			LEFT JOIN properties p ON p.tenant_id = c.tenant_id AND p.id = c.property_id
			LEFT JOIN guests g ON g.tenant_id = c.tenant_id AND g.id = c.guest_id
			LEFT JOIN reservations r ON r.tenant_id = c.tenant_id AND r.id = c.reservation_id
			LEFT JOIN LATERAL (
				SELECT m.body FROM messages m
				WHERE m.tenant_id = c.tenant_id AND m.conversation_id = c.id
				ORDER BY m.created_at DESC, m.id DESC LIMIT 1
			) lm ON true
			LEFT JOIN LATERAL (
				SELECT count(*)::int AS cnt FROM drafts d
				WHERE d.tenant_id = c.tenant_id AND d.conversation_id = c.id AND d.status = 'draft'
			) dc ON true
			LEFT JOIN LATERAL (
				SELECT count(*)::int AS cnt FROM action_items a
				WHERE a.tenant_id = c.tenant_id AND a.conversation_id = c.id AND a.status IN ('open', 'escalated')
			) ac ON true
			WHERE c.tenant_id = $1 AND c.id = $2 AND (c.property_id IS NULL OR p.archived_at IS NULL)`, tenantID, conversationID)
		err := row.Scan(&summary.ID, &summary.PropertyName, &summary.GuestName, &summary.Status, &summary.Channel,
			&summary.LastMessage, &summary.LastMessageAt, &summary.PendingDrafts, &summary.OpenActionItems,
			&propID, &detail.ReservationID, &detail.ReservationStatus,
			&detail.CheckIn, &detail.CheckOut, &detail.AutopilotEnabled)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: conversation %s", ErrNotFound, conversationID)
		}
		if err != nil {
			return fmt.Errorf("workflow: get conversation: %w", err)
		}
		if strings.TrimSpace(summary.GuestName) == "" {
			summary.GuestName = "Unknown guest"
		}
		if strings.TrimSpace(summary.PropertyName) == "" {
			summary.PropertyName = "Unassigned property"
		}
		detail.Conversation = summary
		if propID != nil {
			detail.PropertyID = *propID
		}

		rows, err := tx.Query(ctx, `
			SELECT id, direction, author, body, language, status, created_at
			FROM messages
			WHERE tenant_id = $1 AND conversation_id = $2
			ORDER BY created_at ASC, id ASC`, tenantID, conversationID)
		if err != nil {
			return fmt.Errorf("workflow: list messages: %w", err)
		}
		detail.Messages = []MessageView{}
		for rows.Next() {
			var m MessageView
			if err := rows.Scan(&m.ID, &m.Direction, &m.Author, &m.Body, &m.Language, &m.Status, &m.CreatedAt); err != nil {
				rows.Close()
				return fmt.Errorf("workflow: scan message: %w", err)
			}
			detail.Messages = append(detail.Messages, m)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("workflow: list messages: %w", err)
		}
		rows.Close()

		drafts, err := queryDrafts(ctx, tx, tenantID, conversationID)
		if err != nil {
			return err
		}
		detail.Drafts = drafts
		actions, err := queryActionItems(ctx, tx, tenantID, false, &conversationID)
		if err != nil {
			return err
		}
		detail.Actions = actions
		return nil
	})
	if err != nil {
		return ConversationDetail{}, err
	}
	return detail, nil
}
