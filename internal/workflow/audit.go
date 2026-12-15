package workflow

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/store"
)

// PGAuditService is the Postgres-backed AuditService.
type PGAuditService struct {
	pool *pgxpool.Pool
}

var _ AuditService = (*PGAuditService)(nil)

func NewAuditService(pool *pgxpool.Pool) *PGAuditService {
	return &PGAuditService{pool: pool}
}

func actorPtr(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

func insertAudit(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, actor *uuid.UUID, action, target string, metadata json.RawMessage) error {
	if len(metadata) == 0 {
		metadata = json.RawMessage("{}")
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO audit_log (tenant_id, actor_user_id, action, target, metadata)
		VALUES ($1, $2, $3, $4, $5)`, tenantID, actor, action, target, metadata)
	if err != nil {
		return fmt.Errorf("workflow: insert audit %s: %w", action, err)
	}
	return nil
}

func (s *PGAuditService) Record(ctx context.Context, tenantID uuid.UUID, actorUserID *uuid.UUID, action, target string, metadata json.RawMessage) error {
	if action == "" {
		return fmt.Errorf("%w: audit action must not be empty", ErrValidation)
	}
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return insertAudit(ctx, tx, tenantID, actorUserID, action, target, metadata)
	})
}

func (s *PGAuditService) ListAudit(ctx context.Context, tenantID uuid.UUID, limit int) ([]AuditEntryView, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	var out []AuditEntryView
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, actor_user_id, action, target, metadata, created_at
			FROM audit_log
			WHERE tenant_id = $1
			ORDER BY created_at DESC, id DESC
			LIMIT $2`, tenantID, limit)
		if err != nil {
			return fmt.Errorf("workflow: list audit: %w", err)
		}
		defer rows.Close()
		out = []AuditEntryView{}
		for rows.Next() {
			var e AuditEntryView
			if err := rows.Scan(&e.ID, &e.ActorUserID, &e.Action, &e.Target, &e.Metadata, &e.CreatedAt); err != nil {
				return fmt.Errorf("workflow: scan audit: %w", err)
			}
			out = append(out, e)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
