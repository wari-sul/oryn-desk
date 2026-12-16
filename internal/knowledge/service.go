package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/channels"
	"github.com/wari-sul/oryn-desk/internal/store"
)

// PGService is the Postgres-backed knowledge service.
type PGService struct {
	pool *pgxpool.Pool
}

var _ Service = (*PGService)(nil)

// NewService returns a knowledge service backed by pool.
func NewService(pool *pgxpool.Pool) *PGService {
	return &PGService{pool: pool}
}

func (s *PGService) GetBundle(ctx context.Context, tenantID, propertyID uuid.UUID) (KnowledgeBundle, error) {
	bundle := KnowledgeBundle{PropertyID: propertyID, Items: []StructuredKnowledge{}}
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return loadBundle(ctx, tx, tenantID, propertyID, &bundle)
	})
	if err != nil {
		return KnowledgeBundle{}, err
	}
	return bundle, nil
}

func loadBundle(ctx context.Context, tx pgx.Tx, tenantID, propertyID uuid.UUID, bundle *KnowledgeBundle) error {
	rows, err := tx.Query(ctx, `
		SELECT id, fields, free_text, source, title, visibility, position, updated_at
		FROM property_knowledge
		WHERE tenant_id = $1 AND property_id = $2
		ORDER BY position ASC, created_at ASC, id ASC`, tenantID, propertyID)
	if err != nil {
		return fmt.Errorf("knowledge: load bundle: %w", err)
	}
	defer rows.Close()
	bundle.Items = bundle.Items[:0]
	for rows.Next() {
		var item StructuredKnowledge
		if err := rows.Scan(&item.ID, &item.Fields, &item.FreeText, &item.Source, &item.Title, &item.Visibility, &item.Position, &item.UpdatedAt); err != nil {
			return fmt.Errorf("knowledge: scan bundle row: %w", err)
		}
		bundle.Items = append(bundle.Items, item)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("knowledge: load bundle: %w", err)
	}
	return nil
}

func (s *PGService) UpsertForm(ctx context.Context, tenantID, propertyID uuid.UUID, fields json.RawMessage, title string) error {
	return s.upsert(ctx, tenantID, propertyID, "form", title, fields, "")
}

func (s *PGService) UpsertFreeText(ctx context.Context, tenantID, propertyID uuid.UUID, freeText, title string) error {
	return s.upsert(ctx, tenantID, propertyID, "free_text", title, nil, freeText)
}

func (s *PGService) ImportFromPMS(ctx context.Context, tenantID, propertyID uuid.UUID, fields json.RawMessage) error {
	return s.upsert(ctx, tenantID, propertyID, "pms_import", "", fields, "")
}

// upsert is one atomic INSERT ... ON CONFLICT keyed by the
// (tenant, property, source) unique constraint, so concurrent writers cannot
// create duplicate rows. Per-source semantics match the old select-then-write:
// form replaces title and fields, free_text replaces title and free text, and
// pms_import replaces fields only.
func (s *PGService) upsert(ctx context.Context, tenantID, propertyID uuid.UUID, source, title string, fields json.RawMessage, freeText string) error {
	fieldsJSON := "{}"
	if len(fields) > 0 {
		fieldsJSON = string(fields)
	}
	insertFields, insertFreeText := "{}", ""
	if source != "free_text" {
		insertFields = fieldsJSON
	}
	if source == "free_text" {
		insertFreeText = freeText
	}
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO property_knowledge (tenant_id, property_id, source, title, fields, free_text)
			VALUES ($1, $2, $3, $4, $5::jsonb, $6)
			ON CONFLICT (tenant_id, property_id, source) WHERE source <> 'section' DO UPDATE SET
				title = CASE WHEN EXCLUDED.source = 'pms_import' THEN property_knowledge.title ELSE EXCLUDED.title END,
				fields = CASE WHEN EXCLUDED.source = 'free_text' THEN property_knowledge.fields ELSE EXCLUDED.fields END,
				free_text = CASE WHEN EXCLUDED.source = 'free_text' THEN EXCLUDED.free_text ELSE property_knowledge.free_text END,
				updated_at = now()`,
			tenantID, propertyID, source, title, insertFields, insertFreeText)
		if err != nil {
			return fmt.Errorf("knowledge: upsert %s row: %w", source, err)
		}
		return nil
	})
}

// GuestVisible reports whether an item may enter an AI prompt. Empty means
// guest (legacy rows and manually built contexts); anything else that is not
// "guest" fails closed.
func GuestVisible(visibility string) bool {
	v := strings.ToLower(strings.TrimSpace(visibility))
	return v == "" || v == VisibilityGuest
}

// PhoneLast4Digits returns the last four digits of a phone number.
func PhoneLast4Digits(phone string) (string, bool) {
	var digits []byte
	for i := 0; i < len(phone); i++ {
		if phone[i] >= '0' && phone[i] <= '9' {
			digits = append(digits, phone[i])
		}
	}
	if len(digits) < 4 {
		return "", false
	}
	return string(digits[len(digits)-4:]), true
}

func (s *PGService) AssembleContext(ctx context.Context, tenantID, propertyID uuid.UUID, reservationID *uuid.UUID, now time.Time) (PropertyContext, error) {
	pc := PropertyContext{PropertyID: propertyID, ReservationID: reservationID}
	var (
		windowHours                            int
		doorCode, wifiName, wifiPassword, inst string
		guestPhone                             string
		resFound                               bool
		resStatus                              string
		checkIn, checkOut                      *time.Time
		archivedAt                             *time.Time
		doorCodeMode                           string
	)
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		// A property host_tone overrides the tenant default; an empty
		// property tone (the column default) inherits tenants.settings.
		err := tx.QueryRow(ctx, `
			SELECT p.name, p.address, p.timezone, p.check_in_time, p.check_out_time,
			       p.pre_checkin_window_hours,
			       COALESCE(NULLIF(p.host_tone, ''), NULLIF(t.settings->>'host_tone', ''), 'warm_professional'),
			       p.wifi_name, p.wifi_password, p.door_code, p.access_instructions,
			       p.door_code_mode, p.archived_at, p.ai_replies_enabled, p.reply_instructions, p.hold_topics, p.reply_language
			FROM properties p
			JOIN tenants t ON t.id = p.tenant_id
			WHERE p.tenant_id = $1 AND p.id = $2`, tenantID, propertyID).
			Scan(&pc.PropertyName, &pc.PropertyAddress, &pc.Timezone, &pc.CheckInTime, &pc.CheckOutTime,
				&windowHours, &pc.HostTone, &wifiName, &wifiPassword, &doorCode, &inst,
				&doorCodeMode, &archivedAt, &pc.AIRepliesEnabled, &pc.ReplyInstructions, &pc.HoldTopics, &pc.ReplyLanguage)
		if err != nil {
			return fmt.Errorf("knowledge: load property: %w", err)
		}
		if archivedAt != nil {
			return nil
		}
		bundle := KnowledgeBundle{PropertyID: propertyID}
		if err := loadBundle(ctx, tx, tenantID, propertyID, &bundle); err != nil {
			return err
		}
		items := bundle.Items[:0]
		for _, item := range bundle.Items {
			if GuestVisible(item.Visibility) {
				items = append(items, item)
			}
		}
		bundle.Items = items
		pc.Knowledge = bundle
		if reservationID != nil {
			var totalAmount, reservationSource string
			err := tx.QueryRow(ctx, `
				SELECT r.status, r.check_in, r.check_out, r.total_amount::text, r.currency, r.source, g.name, g.language, g.phone
				FROM reservations r
				JOIN guests g ON g.tenant_id = r.tenant_id AND g.id = r.guest_id
				WHERE r.tenant_id = $1 AND r.id = $2 AND r.property_id = $3`, tenantID, *reservationID, propertyID).
				Scan(&resStatus, &checkIn, &checkOut, &totalAmount, &pc.Currency, &reservationSource, &pc.GuestName, &pc.GuestLanguage, &guestPhone)
			if err == nil {
				resFound = true
				pc.ReservationStatus = resStatus
				pc.CheckIn = checkIn
				pc.CheckOut = checkOut
				pc.TotalAmount = totalAmount
				if c, ok := channels.Canonical(reservationSource); ok {
					pc.Channel = c
				} else if src := channels.Normalize(reservationSource); src != "" {
					pc.Channel = src
				}
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("knowledge: load reservation: %w", err)
			}
		}
		if reservationID != nil {
			var conversationChannel string
			err := tx.QueryRow(ctx, `
				SELECT channel FROM conversations
				WHERE tenant_id = $1 AND reservation_id = $2
				ORDER BY last_message_at DESC NULLS LAST, created_at DESC, id DESC
				LIMIT 1`, tenantID, *reservationID).Scan(&conversationChannel)
			if err == nil {
				if c, ok := channels.Canonical(conversationChannel); ok {
					pc.Channel = c
				} else if pc.Channel == "" {
					pc.Channel = channels.Normalize(conversationChannel)
				}
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("knowledge: load reservation conversation channel: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return PropertyContext{}, err
	}
	if archivedAt != nil {
		// Archived properties are hidden from the AI and sandbox entirely.
		return PropertyContext{PropertyID: propertyID, ReservationID: reservationID, Archived: true, AccessDeniedReason: "property_archived"}, nil
	}
	if doorCodeMode == "" {
		doorCodeMode = DoorCodeModeFixed
	}
	pc.DoorCodeMode = doorCodeMode

	// Access gate: code-enforced, never prompt-enforced. Access fields stay
	// empty unless every check passes.
	switch {
	case reservationID == nil || !resFound:
		pc.AccessDeniedReason = "no_reservation"
	case resStatus != "confirmed" && resStatus != "checked_in":
		pc.AccessDeniedReason = "reservation_not_confirmed"
	case checkIn == nil || checkOut == nil || now.Before(checkIn.Add(-time.Duration(windowHours)*time.Hour)):
		pc.AccessDeniedReason = "outside_pre_checkin_window"
	case now.After(*checkOut):
		pc.AccessDeniedReason = "after_checkout"
	default:
		pc.AccessEligible = true
	}
	// The street address is released only to a confirmed or checked-in
	// reservation that is not past checkout.
	addressOK := resFound && (resStatus == "confirmed" || resStatus == "checked_in") && checkOut != nil && !now.After(*checkOut)
	if !addressOK {
		pc.PropertyAddress = ""
	}
	if pc.AccessEligible {
		pc.WifiName = wifiName
		pc.WifiPassword = wifiPassword
		pc.AccessInstructions = inst
		switch doorCodeMode {
		case DoorCodeModeNone:
			pc.DoorCode = ""
		case DoorCodeModePhoneLast4:
			if code, ok := PhoneLast4Digits(guestPhone); ok {
				pc.DoorCode = code
			} else {
				pc.DoorCodeMissingPhone = true
			}
		default:
			pc.DoorCode = doorCode
		}
	}
	pc.HouseRules = extractHouseRules(pc.Knowledge)
	if !pc.AccessEligible || doorCodeMode != DoorCodeModeFixed {
		// Secrets typed into notes must not travel with the context to the
		// AI for a guest outside the access window, and a stored fixed code
		// must never leak when the mode is none or phone_last4.
		secrets := []string{doorCode, wifiPassword, wifiName}
		RedactKnowledgeBundle(&pc.Knowledge, secrets)
		pc.HouseRules = RedactAccessSecrets(pc.HouseRules, secrets)
	}
	return pc, nil
}

// SandboxAccessDetails returns raw property access fields regardless of
// reservation eligibility. Sandbox-only: production paths must use the
// AssembleContext access gate. Without a reservation a phone_last4 code
// cannot be derived, so it returns an empty code.
func (s *PGService) SandboxAccessDetails(ctx context.Context, tenantID, propertyID uuid.UUID) (AccessDetails, error) {
	return s.SandboxAccessDetailsForReservation(ctx, tenantID, propertyID, nil)
}

// SandboxAccessDetailsForReservation is SandboxAccessDetails honoring the
// property door code mode for an optional reservation: none never releases
// a code, phone_last4 derives it from that reservation guest phone, and an
// archived property returns ErrPropertyArchived.
func (s *PGService) SandboxAccessDetailsForReservation(ctx context.Context, tenantID, propertyID uuid.UUID, reservationID *uuid.UUID) (AccessDetails, error) {
	var d AccessDetails
	var storedCode string
	var archivedAt *time.Time
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT door_code, door_code_mode, archived_at, wifi_name, wifi_password, access_instructions
			FROM properties WHERE tenant_id = $1 AND id = $2`, tenantID, propertyID).
			Scan(&storedCode, &d.DoorCodeMode, &archivedAt, &d.WifiName, &d.WifiPassword, &d.AccessInstructions)
		if err != nil {
			return err
		}
		if archivedAt != nil {
			return ErrPropertyArchived
		}
		if d.DoorCodeMode == "" {
			d.DoorCodeMode = DoorCodeModeFixed
		}
		switch d.DoorCodeMode {
		case DoorCodeModeNone:
			d.DoorCode = ""
		case DoorCodeModePhoneLast4:
			d.DoorCode = ""
			if reservationID != nil {
				var phone string
				err := tx.QueryRow(ctx, `
					SELECT g.phone FROM reservations r
					JOIN guests g ON g.tenant_id = r.tenant_id AND g.id = r.guest_id
					WHERE r.tenant_id = $1 AND r.id = $2 AND r.property_id = $3`,
					tenantID, *reservationID, propertyID).Scan(&phone)
				if err == nil {
					if code, ok := PhoneLast4Digits(phone); ok {
						d.DoorCode = code
					}
				} else if !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
			}
		default:
			d.DoorCode = storedCode
		}
		return nil
	})
	if err != nil {
		return AccessDetails{}, fmt.Errorf("knowledge: sandbox access details: %w", err)
	}
	return d, nil
}

func extractHouseRules(bundle KnowledgeBundle) string {
	for _, item := range bundle.Items {
		if len(item.Fields) == 0 {
			continue
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(item.Fields, &obj); err != nil {
			continue
		}
		for _, key := range []string{"house_rules", "houseRules", "rules"} {
			raw, ok := obj[key]
			if !ok {
				continue
			}
			var s string
			if err := json.Unmarshal(raw, &s); err == nil && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
			var list []string
			if err := json.Unmarshal(raw, &list); err == nil && len(list) > 0 {
				return strings.Join(list, "; ")
			}
		}
	}
	for _, item := range bundle.Items {
		for _, line := range strings.Split(item.FreeText, "\n") {
			lower := strings.ToLower(strings.TrimSpace(line))
			if !strings.HasPrefix(lower, "house rules") {
				continue
			}
			rest := strings.TrimSpace(line[len("house rules"):])
			rest = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(rest, ":"), "-"))
			if rest != "" {
				return rest
			}
		}
	}
	return ""
}
