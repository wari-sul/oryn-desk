package properties

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/wari-sul/oryn-desk/internal/store"
)

var ErrNotImplemented = errors.New("properties: not implemented")

// StubService is a no-database Service for callers without a pool.
type StubService struct{}

func (StubService) CreateProperty(context.Context, uuid.UUID, uuid.UUID, CreateInput) (store.Property, error) {
	return store.Property{}, ErrNotImplemented
}
func (StubService) GetProperty(context.Context, uuid.UUID, uuid.UUID) (store.Property, error) {
	return store.Property{}, ErrNotImplemented
}
func (StubService) ListProperties(context.Context, uuid.UUID) ([]store.Property, error) {
	return nil, ErrNotImplemented
}
func (StubService) UpdateBasics(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, UpdateBasicsInput) (store.Property, error) {
	return store.Property{}, ErrNotImplemented
}
func (StubService) UpdateReplySettings(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, ReplySettingsInput) (store.Property, error) {
	return store.Property{}, ErrNotImplemented
}
func (StubService) ArchiveProperty(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) error {
	return ErrNotImplemented
}
