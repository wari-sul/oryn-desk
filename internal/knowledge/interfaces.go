package knowledge

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Frozen knowledge contract (L0). L3 replaces stub.go.

// StructuredKnowledge is the form-shaped knowledge for one property.
type StructuredKnowledge struct {
	Fields    json.RawMessage // wifi, check-in, house rules, etc. (property-specific keys)
	FreeText  string
	Source    string // form | free_text | pms_import
	UpdatedAt time.Time
}

// KnowledgeBundle aggregates every knowledge row for a property.
type KnowledgeBundle struct {
	PropertyID uuid.UUID
	Items      []StructuredKnowledge
}

// PropertyContext is the grounded context handed to the AI engine.
// Access fields are populated only when AccessEligible is true.
type PropertyContext struct {
	PropertyID         uuid.UUID
	ReservationID      *uuid.UUID
	PropertyName       string
	PropertyAddress    string
	GuestName          string
	TotalAmount        string
	Currency           string
	HostTone           string
	Timezone           string
	CheckInTime        string
	CheckOutTime       string
	Knowledge          KnowledgeBundle
	ReservationStatus  string
	CheckIn            *time.Time
	CheckOut           *time.Time
	GuestLanguage      string
	AccessEligible     bool
	AccessDeniedReason string
	DoorCode           string
	WifiName           string
	WifiPassword       string
	AccessInstructions string
	HouseRules         string
}

// AccessDetails holds raw property access fields. Sandbox simulation only:
// production paths must use the AssembleContext access gate.
type AccessDetails struct {
	DoorCode           string
	WifiName           string
	WifiPassword       string
	AccessInstructions string
}

// Service is the knowledge read/write contract.
type Service interface {
	GetBundle(ctx context.Context, tenantID, propertyID uuid.UUID) (KnowledgeBundle, error)
	UpsertForm(ctx context.Context, tenantID, propertyID uuid.UUID, fields json.RawMessage, title string) error
	UpsertFreeText(ctx context.Context, tenantID, propertyID uuid.UUID, freeText, title string) error
	ImportFromPMS(ctx context.Context, tenantID, propertyID uuid.UUID, fields json.RawMessage) error
	AssembleContext(ctx context.Context, tenantID, propertyID uuid.UUID, reservationID *uuid.UUID, now time.Time) (PropertyContext, error)
}
