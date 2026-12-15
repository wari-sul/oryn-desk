package workflow

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/pms"
	"github.com/wari-sul/oryn-desk/internal/queue"
)

var ErrNotImplemented = errors.New("workflow: not implemented (L4/L6)")

type StubMessaging struct{}

func (StubMessaging) HandleWebhook(context.Context, string, string, []byte) (IngestResult, error) {
	return IngestResult{}, ErrNotImplemented
}
func (StubMessaging) IngestWebhook(context.Context, uuid.UUID, pms.WebhookEvent) error {
	return ErrNotImplemented
}
func (StubMessaging) SimulateGuestMessage(context.Context, uuid.UUID, uuid.UUID, string, string) (uuid.UUID, error) {
	return uuid.Nil, ErrNotImplemented
}
func (StubMessaging) HandleGenerateDraftJob(context.Context, pgx.Tx, queue.Job) error {
	return ErrNotImplemented
}
func (StubMessaging) HandleSendMessageJob(context.Context, pgx.Tx, queue.Job) error {
	return ErrNotImplemented
}
func (StubMessaging) HandleSyncIntegrationJob(context.Context, pgx.Tx, queue.Job) error {
	return ErrNotImplemented
}

type StubDrafts struct{}

func (StubDrafts) ListDrafts(context.Context, uuid.UUID, uuid.UUID) ([]DraftView, error) {
	return nil, ErrNotImplemented
}
func (StubDrafts) UpdateDraftBody(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, string) error {
	return ErrNotImplemented
}
func (StubDrafts) ApproveAndEnqueueSend(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) error {
	return ErrNotImplemented
}
func (StubDrafts) RejectDraft(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) error {
	return ErrNotImplemented
}

type StubActionItems struct{}

func (StubActionItems) ListActionItems(context.Context, uuid.UUID, bool) ([]ActionItemView, error) {
	return nil, ErrNotImplemented
}
func (StubActionItems) CreateActionItem(context.Context, uuid.UUID, uuid.UUID, *uuid.UUID, *uuid.UUID, string, string, string, string) (uuid.UUID, error) {
	return uuid.Nil, ErrNotImplemented
}
func (StubActionItems) ResolveActionItem(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) error {
	return ErrNotImplemented
}
func (StubActionItems) ReopenActionItem(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) error {
	return ErrNotImplemented
}

type StubAutopilot struct{}

func (StubAutopilot) SetAutopilot(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, bool) error {
	return ErrNotImplemented
}

type StubAudit struct{}

func (StubAudit) Record(context.Context, uuid.UUID, *uuid.UUID, string, string, json.RawMessage) error {
	return ErrNotImplemented
}
func (StubAudit) ListAudit(context.Context, uuid.UUID, int) ([]AuditEntryView, error) {
	return nil, ErrNotImplemented
}

type StubInbox struct{}

func (StubInbox) ListConversations(context.Context, uuid.UUID) ([]ConversationSummary, error) {
	return nil, ErrNotImplemented
}
func (StubInbox) GetConversation(context.Context, uuid.UUID, uuid.UUID) (ConversationDetail, error) {
	return ConversationDetail{}, ErrNotImplemented
}
