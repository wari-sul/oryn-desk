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

// PGAutopilotService is the Postgres-backed AutopilotService.
type PGAutopilotService struct {
	pool *pgxpool.Pool
}

var _ AutopilotService = (*PGAutopilotService)(nil)

func NewAutopilotService(pool *pgxpool.Pool) *PGAutopilotService {
	return &PGAutopilotService{pool: pool}
}

func (s *PGAutopilotService) SetAutopilot(ctx context.Context, tenantID, propertyID, actorUserID uuid.UUID, enabled bool) error {
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		ct, err := tx.Exec(ctx, `
			UPDATE properties SET autopilot_enabled = $3, updated_at = now()
			WHERE tenant_id = $1 AND id = $2`, tenantID, propertyID, enabled)
		if err != nil {
			return fmt.Errorf("workflow: set autopilot: %w", err)
		}
		if ct.RowsAffected() != 1 {
			return fmt.Errorf("%w: property %s", ErrNotFound, propertyID)
		}
		meta, _ := json.Marshal(map[string]bool{"enabled": enabled})
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "property.autopilot_toggled", propertyID.String(), meta)
	})
}
