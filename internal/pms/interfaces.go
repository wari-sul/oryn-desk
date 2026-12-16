package pms

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Frozen PMS contract (L0). L2 replaces stub.go without changing this file.

type PMSProperty struct {
	ExternalID string
	Name       string
	Address    string
	Timezone   string
	Metadata   json.RawMessage
}

type PMSGuest struct {
	ExternalID string
	Name       string
	Email      string
	Phone      string
	Language   string
}

type PMSReservation struct {
	ExternalID         string
	PropertyExternalID string
	GuestExternalID    string
	Status             string
	CheckIn            time.Time
	CheckOut           time.Time
	Source             string
	TotalAmount        string
	Currency           string
	GuestCount         int
	Raw                json.RawMessage
}

type PMSMessage struct {
	ExternalID            string
	ThreadExternalID      string
	Direction             string
	Author                string
	Body                  string
	Language              string
	SentAt                time.Time
	PropertyExternalID    string
	ReservationExternalID string
	GuestExternalID       string
}

type SendMessageRequest struct {
	TenantID         uuid.UUID
	IntegrationID    uuid.UUID
	ExternalThreadID string
	Body             string
	IdempotencyKey   string
	Language         string
}

type SendMessageResponse struct {
	ExternalID string
}

type WebhookEvent struct {
	Type                  string
	Provider              string
	ExternalAccountID     string
	ExternalThreadID      string
	ExternalMessageID     string
	Body                  string
	Language              string
	Author                string
	PropertyExternalID    string
	ReservationExternalID string
	GuestExternalID       string
	Raw                   json.RawMessage
}

// PMSAdapter is implemented by Mock (L2) and later Hostaway.
// Fetch methods are cursor-paginated: pass a nil or empty cursor for the
// first page; the returned nextCursor is nil when exhausted.
type PMSAdapter interface {
	Provider() string
	FetchProperties(ctx context.Context, cursor map[string]any) ([]PMSProperty, map[string]any, error)
	FetchReservations(ctx context.Context, cursor map[string]any) ([]PMSReservation, map[string]any, error)
	FetchGuests(ctx context.Context, cursor map[string]any) ([]PMSGuest, map[string]any, error)
	FetchMessages(ctx context.Context, cursor map[string]any) ([]PMSMessage, map[string]any, error)
	SendMessage(ctx context.Context, req SendMessageRequest) (SendMessageResponse, error)
	VerifyWebhook(ctx context.Context, payload []byte, signature, secret string) (bool, error)
	ParseWebhook(ctx context.Context, payload []byte) (WebhookEvent, error)
}

// CredentialCipher encrypts integration credentials at rest.
type CredentialCipher interface {
	Encrypt(plaintext []byte) ([]byte, error)
	Decrypt(ciphertext []byte) ([]byte, error)
}

// Registry resolves an adapter by provider name.
type Registry interface {
	Get(provider string) (PMSAdapter, error)
}
