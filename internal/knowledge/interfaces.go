package knowledge

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Frozen knowledge contract (L0). L3 replaces stub.go.

const (
	VisibilityGuest = "guest"
	VisibilityHost  = "host"

	SourceForm      = "form"
	SourceFreeText  = "free_text"
	SourcePMSImport = "pms_import"
	SourceSection   = "section"

	DoorCodeModeFixed      = "fixed"
	DoorCodeModePhoneLast4 = "phone_last4"
	DoorCodeModeNone       = "none"
)

// StructuredKnowledge is the form-shaped knowledge for one property.
type StructuredKnowledge struct {
	ID         uuid.UUID
	Fields     json.RawMessage // wifi, check-in, house rules, etc. (property-specific keys)
	FreeText   string
	Source     string // form | free_text | pms_import | section
	Title      string
	Visibility string // guest | host (empty on legacy/manual rows means guest)
	Position   int
	UpdatedAt  time.Time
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
	Channel            string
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
	// DoorCodeMode is fixed, phone_last4, or none. Empty means fixed (legacy).
	DoorCodeMode string
	// DoorCodeMissingPhone is set when phone_last4 is eligible but the guest
	// phone has fewer than four digits, so no code can be released.
	DoorCodeMissingPhone bool
	AIRepliesEnabled     bool
	ReplyInstructions    string
	HoldTopics           []string
	ReplyLanguage        string // guest or en; empty means guest
	Archived             bool
}

// AccessDetails holds raw property access fields. Sandbox simulation only:
// production paths must use the AssembleContext access gate.
type AccessDetails struct {
	DoorCode           string
	DoorCodeMode       string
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
