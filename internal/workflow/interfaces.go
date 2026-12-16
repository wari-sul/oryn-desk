package workflow

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/pms"
	"github.com/wari-sul/oryn-desk/internal/queue"
)

// Frozen workflow contract (L0). L4/L6 replace stub.go.

// Views are read models for the dashboard (L6/L7).

type MessageView struct {
	ID        uuid.UUID
	Direction string
	Author    string
	Body      string
	Language  string
	Status    string
	CreatedAt time.Time
}

type DraftView struct {
	ID                 uuid.UUID
	ConversationID     uuid.UUID
	Status             string
	Body               string
	Model              string
	CreatedBy          string
	Escalated          bool
	EscalationCategory string
	GuardrailTripped   bool
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

type ConversationSummary struct {
	ID              uuid.UUID
	PropertyName    string
	GuestName       string
	Status          string
	Channel         string
	LastMessage     string
	LastMessageAt   *time.Time
	PendingDrafts   int
	OpenActionItems int
}

type ConversationDetail struct {
	Conversation      ConversationSummary
	PropertyID        uuid.UUID
	ReservationID     *uuid.UUID
	ReservationStatus string
	CheckIn           *time.Time
	CheckOut          *time.Time
	AutopilotEnabled  bool
	Messages          []MessageView
	Drafts            []DraftView
	Actions           []ActionItemView
}

type ActionItemView struct {
	ID             uuid.UUID
	ConversationID *uuid.UUID
	PropertyID     *uuid.UUID
	PropertyName   string
	Channel        string
	GuestName      string
	Kind           string
	Title          string
	Details        string
	Priority       string
	Status         string
	CreatedAt      time.Time
}

type AuditEntryView struct {
	ID          uuid.UUID
	ActorUserID *uuid.UUID
	Action      string
	Target      string
	Metadata    json.RawMessage
	CreatedAt   time.Time
}

// IngestResult reports the outcome of a webhook ingest.
type IngestResult struct {
	MessageID      uuid.UUID
	ConversationID uuid.UUID
	Duplicate      bool
}

// MessagingService ingests inbound messages and runs queue jobs.
type MessagingService interface {
	HandleWebhook(ctx context.Context, provider, signature string, payload []byte) (IngestResult, error)
	IngestWebhook(ctx context.Context, tenantID uuid.UUID, ev pms.WebhookEvent) error
	SimulateGuestMessage(ctx context.Context, tenantID, conversationID uuid.UUID, body, language string) (uuid.UUID, error)
	HandleGenerateDraftJob(ctx context.Context, tx pgx.Tx, job queue.Job) error
	HandleSendMessageJob(ctx context.Context, tx pgx.Tx, job queue.Job) error
	HandleSyncIntegrationJob(ctx context.Context, tx pgx.Tx, job queue.Job) error
}

// DraftService owns the draft lifecycle.
type DraftService interface {
	ListDrafts(ctx context.Context, tenantID, conversationID uuid.UUID) ([]DraftView, error)
	UpdateDraftBody(ctx context.Context, tenantID, draftID, actorUserID uuid.UUID, body string) error
	ApproveAndEnqueueSend(ctx context.Context, tenantID, draftID, actorUserID uuid.UUID) error
	RejectDraft(ctx context.Context, tenantID, draftID, actorUserID uuid.UUID) error
}

// ActionItemService lists, creates, resolves, and reopens action items.
type ActionItemService interface {
	ListActionItems(ctx context.Context, tenantID uuid.UUID, openOnly bool) ([]ActionItemView, error)
	CreateActionItem(ctx context.Context, tenantID, propertyID uuid.UUID, conversationID, reservationID *uuid.UUID, kind, title, details, priority string) (uuid.UUID, error)
	ResolveActionItem(ctx context.Context, tenantID, id, actorUserID uuid.UUID) error
	ReopenActionItem(ctx context.Context, tenantID, id, actorUserID uuid.UUID) error
}

// AutopilotService toggles per-property autopilot.
type AutopilotService interface {
	SetAutopilot(ctx context.Context, tenantID, propertyID, actorUserID uuid.UUID, enabled bool) error
}

// AuditService appends and reads the audit log.
type AuditService interface {
	Record(ctx context.Context, tenantID uuid.UUID, actorUserID *uuid.UUID, action, target string, metadata json.RawMessage) error
	ListAudit(ctx context.Context, tenantID uuid.UUID, limit int) ([]AuditEntryView, error)
}

// TestChatService creates guest test bookings and serves the guest access-code
// thread. Host methods are tenant scoped; guest methods resolve the tenant by
// access code through the desk_testchat_lookup definer function.
type TestChatService interface {
	CreateTestBooking(ctx context.Context, tenantID, actorUserID uuid.UUID, in CreateTestBookingInput) (CreatedTestBooking, error)
	PostGuestMessage(ctx context.Context, code, body, language string) (uuid.UUID, error)
	ListTestThread(ctx context.Context, code string) (TestThread, error)
	RevokeTestLink(ctx context.Context, tenantID, linkID, actorUserID uuid.UUID) error
	ListTestLinks(ctx context.Context, tenantID, conversationID uuid.UUID) ([]TestLinkView, error)
}

// InboxService is the dashboard inbox read model.
type InboxService interface {
	ListConversations(ctx context.Context, tenantID uuid.UUID) ([]ConversationSummary, error)
	GetConversation(ctx context.Context, tenantID, conversationID uuid.UUID) (ConversationDetail, error)
}
