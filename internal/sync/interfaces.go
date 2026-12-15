package sync

import (
	"context"

	"github.com/google/uuid"
)

// Frozen sync contract (L0). L3 replaces stub.go.

type SyncReport struct {
	IntegrationID uuid.UUID
	Properties    int
	Reservations  int
	Guests        int
	Messages      int
	Skipped       int
}

// Service syncs one integration or all active integrations.
type Service interface {
	SyncIntegration(ctx context.Context, tenantID, integrationID uuid.UUID) (SyncReport, error)
	ReconcileAll(ctx context.Context) ([]SyncReport, error)
}
