package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

var ErrNotImplemented = errors.New("knowledge: not implemented (L3)")

type StubService struct{}

func (StubService) GetBundle(context.Context, uuid.UUID, uuid.UUID) (KnowledgeBundle, error) {
	return KnowledgeBundle{}, ErrNotImplemented
}
func (StubService) UpsertForm(context.Context, uuid.UUID, uuid.UUID, json.RawMessage, string) error {
	return ErrNotImplemented
}
func (StubService) UpsertFreeText(context.Context, uuid.UUID, uuid.UUID, string, string) error {
	return ErrNotImplemented
}
func (StubService) ImportFromPMS(context.Context, uuid.UUID, uuid.UUID, json.RawMessage) error {
	return ErrNotImplemented
}
func (StubService) AssembleContext(context.Context, uuid.UUID, uuid.UUID, *uuid.UUID, time.Time) (PropertyContext, error) {
	return PropertyContext{}, ErrNotImplemented
}
func (StubService) SandboxAccessDetails(context.Context, uuid.UUID, uuid.UUID) (AccessDetails, error) {
	return AccessDetails{}, ErrNotImplemented
}
