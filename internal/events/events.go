package events

// Canonical enums shared across lanes. Values match the SQL CHECK constraints.

const (
	RoleOwner   = "owner"
	RoleManager = "manager"
	RoleAgent   = "agent"
)

const (
	JobSyncIntegration = "sync.integration"
	JobGenerateDraft   = "ai.generate_draft"
	JobSendMessage     = "pms.send_message"
)

var JobKinds = []string{JobSyncIntegration, JobGenerateDraft, JobSendMessage}

const (
	EscalationComplaint     = "complaint"
	EscalationDamage        = "damage"
	EscalationRefund        = "refund"
	EscalationSafety        = "safety"
	EscalationAccessProblem = "access_problem"
)

var EscalationCategories = []string{
	EscalationComplaint, EscalationDamage, EscalationRefund,
	EscalationSafety, EscalationAccessProblem,
}

const (
	DraftDraft    = "draft"
	DraftApproved = "approved"
	DraftSent     = "sent"
	DraftRejected = "rejected"
)

const (
	ReservationInquiry    = "inquiry"
	ReservationConfirmed  = "confirmed"
	ReservationCheckedIn  = "checked_in"
	ReservationCheckedOut = "checked_out"
	ReservationCancelled  = "cancelled"
)

const (
	MessageReceived = "received"
	MessageQueued   = "queued"
	MessageSent     = "sent"
	MessageFailed   = "failed"
)

const (
	DirectionInbound  = "inbound"
	DirectionOutbound = "outbound"
	AuthorGuest       = "guest"
	AuthorAI          = "ai"
	AuthorHost        = "host"
)

const (
	HoldTopicEarlyLate    = "early_late"
	HoldTopicPricingFees  = "pricing_fees"
	HoldTopicPets         = "pets"
	HoldTopicCancellation = "cancellation"
)

var HoldTopics = []string{
	HoldTopicEarlyLate,
	HoldTopicPricingFees,
	HoldTopicPets,
	HoldTopicCancellation,
}

func IsHoldTopic(topic string) bool {
	for _, t := range HoldTopics {
		if t == topic {
			return true
		}
	}
	return false
}

func ValidRole(s string) bool {
	return s == RoleOwner || s == RoleManager || s == RoleAgent
}

func IsHardEscalation(category string) bool {
	for _, c := range EscalationCategories {
		if c == category {
			return true
		}
	}
	return false
}
