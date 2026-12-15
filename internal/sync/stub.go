package sync

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

var ErrNotImplemented = errors.New("sync: not implemented (L3)")

type StubService struct{}

func (StubService) SyncIntegration(context.Context, uuid.UUID, uuid.UUID) (SyncReport, error) {
	return SyncReport{}, ErrNotImplemented
}
func (StubService) ReconcileAll(context.Context) ([]SyncReport, error) {
	return nil, ErrNotImplemented
}
