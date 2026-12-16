package store

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

type Tenant struct {
	ID        uuid.UUID       `json:"id"`
	Name      string          `json:"name"`
	Slug      string          `json:"slug"`
	Settings  json.RawMessage `json:"settings"`
	CreatedAt time.Time       `json:"created_at"`
}

type User struct {
	ID              uuid.UUID `json:"id"`
	Email           string    `json:"email"`
	Name            string    `json:"name"`
	PasswordHash    string    `json:"-"`
	IsPlatformAdmin bool      `json:"is_platform_admin"`
	CreatedAt       time.Time `json:"created_at"`
}

type Membership struct {
	ID        uuid.UUID `json:"id"`
	TenantID  uuid.UUID `json:"tenant_id"`
	UserID    uuid.UUID `json:"user_id"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

type Session struct {
	ID        uuid.UUID `json:"id"`
	TenantID  uuid.UUID `json:"tenant_id"`
	UserID    uuid.UUID `json:"user_id"`
	TokenHash string    `json:"-"`
	CSRFToken string    `json:"-"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

type Integration struct {
	ID                   uuid.UUID       `json:"id"`
	TenantID             uuid.UUID       `json:"tenant_id"`
	Provider             string          `json:"provider"`
	ExternalAccountID    string          `json:"external_account_id"`
	EncryptedCredentials []byte          `json:"-"`
	WebhookSecretHash    string          `json:"-"`
	SyncCursor           json.RawMessage `json:"sync_cursor"`
	Status               string          `json:"status"`
	LastSyncedAt         *time.Time      `json:"last_synced_at,omitempty"`
	CreatedAt            time.Time       `json:"created_at"`
}

type Property struct {
	ID                    uuid.UUID       `json:"id"`
	TenantID              uuid.UUID       `json:"tenant_id"`
	IntegrationID         *uuid.UUID      `json:"integration_id,omitempty"`
	ExternalID            *string         `json:"external_id,omitempty"`
	Name                  string          `json:"name"`
	Address               string          `json:"address"`
	Timezone              string          `json:"timezone"`
	CheckInTime           string          `json:"check_in_time"`
	CheckOutTime          string          `json:"check_out_time"`
	PreCheckinWindowHours int32           `json:"pre_checkin_window_hours"`
	AutopilotEnabled      bool            `json:"autopilot_enabled"`
	DoorCodeMode          string          `json:"door_code_mode"`
	ArchivedAt            *time.Time      `json:"archived_at,omitempty"`
	AIRepliesEnabled      bool            `json:"ai_replies_enabled"`
	ReplyInstructions     string          `json:"reply_instructions"`
	HoldTopics            []string        `json:"hold_topics"`
	ReplyLanguage         string          `json:"reply_language"` // guest or en
	HostTone              string          `json:"host_tone"`
	WifiName              string          `json:"wifi_name"`
	WifiPassword          string          `json:"-"`
	DoorCode              string          `json:"-"`
	AccessInstructions    string          `json:"access_instructions"`
	Metadata              json.RawMessage `json:"metadata"`
	CreatedAt             time.Time       `json:"created_at"`
	UpdatedAt             time.Time       `json:"updated_at"`
}

type PropertyKnowledge struct {
	ID         uuid.UUID       `json:"id"`
	TenantID   uuid.UUID       `json:"tenant_id"`
	PropertyID uuid.UUID       `json:"property_id"`
	Source     string          `json:"source"`
	Title      string          `json:"title"`
	Visibility string          `json:"visibility"`
	Position   int32           `json:"position"`
	Fields     json.RawMessage `json:"fields"`
	FreeText   string          `json:"free_text"`
	UpdatedAt  time.Time       `json:"updated_at"`
	CreatedAt  time.Time       `json:"created_at"`
}

type Guest struct {
	ID         uuid.UUID `json:"id"`
	TenantID   uuid.UUID `json:"tenant_id"`
	ExternalID *string   `json:"external_id,omitempty"`
	Name       string    `json:"name"`
	Email      string    `json:"email"`
	Phone      string    `json:"phone"`
	Language   string    `json:"language"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type Reservation struct {
	ID          uuid.UUID       `json:"id"`
	TenantID    uuid.UUID       `json:"tenant_id"`
	PropertyID  uuid.UUID       `json:"property_id"`
	GuestID     uuid.UUID       `json:"guest_id"`
	ExternalID  *string         `json:"external_id,omitempty"`
	Status      string          `json:"status"`
	CheckIn     *time.Time      `json:"check_in,omitempty"`
	CheckOut    *time.Time      `json:"check_out,omitempty"`
	Source      string          `json:"source"`
	TotalAmount pgtype.Numeric  `json:"total_amount"`
	Currency    string          `json:"currency"`
	GuestCount  int32           `json:"guest_count"`
	Raw         json.RawMessage `json:"raw"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

type Conversation struct {
	ID               uuid.UUID  `json:"id"`
	TenantID         uuid.UUID  `json:"tenant_id"`
	PropertyID       *uuid.UUID `json:"property_id,omitempty"`
	GuestID          *uuid.UUID `json:"guest_id,omitempty"`
	ReservationID    *uuid.UUID `json:"reservation_id,omitempty"`
	IntegrationID    *uuid.UUID `json:"integration_id,omitempty"`
	ExternalThreadID *string    `json:"external_thread_id,omitempty"`
	Channel          string     `json:"channel"`
	InAppOnly        bool       `json:"in_app_only"`
	Status           string     `json:"status"`
	LastMessageAt    *time.Time `json:"last_message_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
}

type Message struct {
	ID             uuid.UUID  `json:"id"`
	TenantID       uuid.UUID  `json:"tenant_id"`
	ConversationID uuid.UUID  `json:"conversation_id"`
	ExternalID     *string    `json:"external_id,omitempty"`
	Direction      string     `json:"direction"`
	Author         string     `json:"author"`
	Body           string     `json:"body"`
	Language       string     `json:"language"`
	Status         string     `json:"status"`
	IdempotencyKey *string    `json:"idempotency_key,omitempty"`
	SentAt         *time.Time `json:"sent_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
}

type Draft struct {
	ID                 uuid.UUID  `json:"id"`
	TenantID           uuid.UUID  `json:"tenant_id"`
	ConversationID     uuid.UUID  `json:"conversation_id"`
	TriggerMessageID   *uuid.UUID `json:"trigger_message_id,omitempty"`
	Body               string     `json:"body"`
	Model              string     `json:"model"`
	Language           string     `json:"language"`
	Status             string     `json:"status"`
	Escalated          bool       `json:"escalated"`
	EscalationCategory string     `json:"escalation_category"`
	GuardrailTripped   bool       `json:"guardrail_tripped"`
	CreatedBy          string     `json:"created_by"`
	ApprovedByUserID   *uuid.UUID `json:"approved_by_user_id,omitempty"`
	SentMessageID      *uuid.UUID `json:"sent_message_id,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

type ActionItem struct {
	ID             uuid.UUID  `json:"id"`
	TenantID       uuid.UUID  `json:"tenant_id"`
	ConversationID *uuid.UUID `json:"conversation_id,omitempty"`
	ReservationID  *uuid.UUID `json:"reservation_id,omitempty"`
	PropertyID     *uuid.UUID `json:"property_id,omitempty"`
	Kind           string     `json:"kind"`
	Title          string     `json:"title"`
	Details        string     `json:"details"`
	Priority       string     `json:"priority"`
	Status         string     `json:"status"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

type AITurn struct {
	ID                 uuid.UUID       `json:"id"`
	TenantID           uuid.UUID       `json:"tenant_id"`
	ConversationID     *uuid.UUID      `json:"conversation_id,omitempty"`
	Sandbox            bool            `json:"sandbox"`
	TriggerMessageID   *uuid.UUID      `json:"trigger_message_id,omitempty"`
	Request            json.RawMessage `json:"request"`
	Response           json.RawMessage `json:"response"`
	Model              string          `json:"model"`
	LatencyMs          *int32          `json:"latency_ms,omitempty"`
	PromptTokens       *int32          `json:"prompt_tokens,omitempty"`
	CompletionTokens   *int32          `json:"completion_tokens,omitempty"`
	Guardrail          json.RawMessage `json:"guardrail"`
	Escalated          bool            `json:"escalated"`
	EscalationCategory string          `json:"escalation_category"`
	CreatedAt          time.Time       `json:"created_at"`
}

type AuditEntry struct {
	ID          uuid.UUID       `json:"id"`
	TenantID    uuid.UUID       `json:"tenant_id"`
	ActorUserID *uuid.UUID      `json:"actor_user_id,omitempty"`
	Action      string          `json:"action"`
	Target      string          `json:"target"`
	Metadata    json.RawMessage `json:"metadata"`
	CreatedAt   time.Time       `json:"created_at"`
}

type Job struct {
	ID         int64           `json:"id"`
	TenantID   uuid.UUID       `json:"tenant_id"`
	Kind       string          `json:"kind"`
	Payload    json.RawMessage `json:"payload"`
	DedupeKey  *string         `json:"dedupe_key,omitempty"`
	RunAt      time.Time       `json:"run_at"`
	Status     string          `json:"status"`
	Attempts   int32           `json:"attempts"`
	LockedBy   *string         `json:"locked_by,omitempty"`
	LockedAt   *time.Time      `json:"locked_at,omitempty"`
	LeaseUntil *time.Time      `json:"lease_until,omitempty"`
	ClaimToken *uuid.UUID      `json:"claim_token,omitempty"`
	LastError  string          `json:"last_error"`
	CreatedAt  time.Time       `json:"created_at"`
}
