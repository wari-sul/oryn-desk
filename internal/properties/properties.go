package properties

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/store"
)

var (
	ErrNotFound   = errors.New("properties: not found")
	ErrValidation = errors.New("properties: validation")
)

const (
	MaxNameRunes              = 200
	MaxAddressRunes           = 500
	MaxToneRunes              = 100
	MaxReplyInstructionsRunes = 4000
	MaxPreCheckinWindowHours  = 720
	DefaultPreCheckinWindow   = 24
)

const propertyColumns = `id, tenant_id, integration_id, external_id, name, address, timezone,
	check_in_time, check_out_time, pre_checkin_window_hours, autopilot_enabled, door_code_mode,
	archived_at, ai_replies_enabled, reply_instructions, hold_topics, reply_language, host_tone,
	wifi_name, wifi_password, door_code, access_instructions, metadata, created_at, updated_at`

// Service manages manual tenant properties and their reply settings.
// ListProperties excludes archived properties; GetProperty returns an
// archived property by id so the host can still inspect it.
type Service interface {
	CreateProperty(ctx context.Context, tenantID, actorUserID uuid.UUID, in CreateInput) (store.Property, error)
	GetProperty(ctx context.Context, tenantID, propertyID uuid.UUID) (store.Property, error)
	ListProperties(ctx context.Context, tenantID uuid.UUID) ([]store.Property, error)
	UpdateBasics(ctx context.Context, tenantID, propertyID, actorUserID uuid.UUID, in UpdateBasicsInput) (store.Property, error)
	UpdateReplySettings(ctx context.Context, tenantID, propertyID, actorUserID uuid.UUID, in ReplySettingsInput) (store.Property, error)
	ArchiveProperty(ctx context.Context, tenantID, propertyID, actorUserID uuid.UUID) error
}

type CreateInput struct {
	Name                  string
	Address               string
	Timezone              string // empty defaults to UTC
	CheckInTime           string // empty defaults to 15:00
	CheckOutTime          string // empty defaults to 11:00
	PreCheckinWindowHours int
}

type UpdateBasicsInput struct {
	Name                  *string
	Address               *string
	Timezone              *string
	CheckInTime           *string
	CheckOutTime          *string
	PreCheckinWindowHours *int
}

type ReplySettingsInput struct {
	AIRepliesEnabled  *bool
	AutopilotEnabled  *bool
	HostTone          *string // empty string means inherit the tenant default
	ReplyInstructions *string
	DoorCodeMode      *string   // fixed | phone_last4 | none
	HoldTopics        *[]string // subset of events.HoldTopics; nil leaves unchanged
	ReplyLanguage     *string   // guest or en; nil leaves unchanged
}

// PGService is the Postgres-backed property service.
type PGService struct {
	pool *pgxpool.Pool
}

var _ Service = (*PGService)(nil)

// NewService returns a property service backed by pool.
func NewService(pool *pgxpool.Pool) *PGService {
	return &PGService{pool: pool}
}

func scanProperty(row interface{ Scan(...any) error }) (store.Property, error) {
	var p store.Property
	err := row.Scan(&p.ID, &p.TenantID, &p.IntegrationID, &p.ExternalID, &p.Name, &p.Address,
		&p.Timezone, &p.CheckInTime, &p.CheckOutTime, &p.PreCheckinWindowHours, &p.AutopilotEnabled,
		&p.DoorCodeMode, &p.ArchivedAt, &p.AIRepliesEnabled, &p.ReplyInstructions,
		&p.HoldTopics, &p.ReplyLanguage, &p.HostTone, &p.WifiName, &p.WifiPassword, &p.DoorCode, &p.AccessInstructions, &p.Metadata,
		&p.CreatedAt, &p.UpdatedAt)
	return p, err
}

func actorPtr(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

func insertAudit(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, actor *uuid.UUID, action string, propertyID uuid.UUID, meta map[string]any) error {
	raw := json.RawMessage("{}")
	if meta != nil {
		b, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		raw = b
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO audit_log (tenant_id, actor_user_id, action, target, metadata)
		VALUES ($1, $2, $3, $4, $5)`, tenantID, actor, action, propertyID.String(), raw)
	if err != nil {
		return fmt.Errorf("properties: audit %s: %w", action, err)
	}
	return nil
}

func validClockTime(v string) bool {
	if len(v) != 5 || v[2] != ':' {
		return false
	}
	h, err1 := strconv.Atoi(v[:2])
	m, err2 := strconv.Atoi(v[3:])
	return err1 == nil && err2 == nil && h >= 0 && h <= 23 && m >= 0 && m <= 59
}

func runeLen(s string) int {
	n := 0
	for range s {
		n++
	}
	return n
}

func validateTimezone(tz string) (string, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return "UTC", nil
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return "", fmt.Errorf("%w: timezone %q is not a valid IANA time zone", ErrValidation, tz)
	}
	return tz, nil
}

func validateName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("%w: name must not be empty", ErrValidation)
	}
	if runeLen(name) > MaxNameRunes {
		return "", fmt.Errorf("%w: name exceeds %d characters", ErrValidation, MaxNameRunes)
	}
	return name, nil
}

func validateAddress(addr string) (string, error) {
	addr = strings.TrimSpace(addr)
	if runeLen(addr) > MaxAddressRunes {
		return "", fmt.Errorf("%w: address exceeds %d characters", ErrValidation, MaxAddressRunes)
	}
	return addr, nil
}

func validateClock(field, v, fallback string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return fallback, nil
	}
	if !validClockTime(v) {
		return "", fmt.Errorf("%w: %s must be HH:MM", ErrValidation, field)
	}
	return v, nil
}

func validateWindow(h int) error {
	if h < 0 || h > MaxPreCheckinWindowHours {
		return fmt.Errorf("%w: pre-checkin window hours must be between 0 and %d", ErrValidation, MaxPreCheckinWindowHours)
	}
	return nil
}

func (s *PGService) CreateProperty(ctx context.Context, tenantID, actorUserID uuid.UUID, in CreateInput) (store.Property, error) {
	name, err := validateName(in.Name)
	if err != nil {
		return store.Property{}, err
	}
	address, err := validateAddress(in.Address)
	if err != nil {
		return store.Property{}, err
	}
	tz, err := validateTimezone(in.Timezone)
	if err != nil {
		return store.Property{}, err
	}
	checkIn, err := validateClock("check_in_time", in.CheckInTime, "15:00")
	if err != nil {
		return store.Property{}, err
	}
	checkOut, err := validateClock("check_out_time", in.CheckOutTime, "11:00")
	if err != nil {
		return store.Property{}, err
	}
	if err := validateWindow(in.PreCheckinWindowHours); err != nil {
		return store.Property{}, err
	}
	var created store.Property
	err = store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			INSERT INTO properties (tenant_id, integration_id, external_id, name, address, timezone,
				check_in_time, check_out_time, pre_checkin_window_hours)
			VALUES ($1, NULL, NULL, $2, $3, $4, $5, $6, $7)
			RETURNING `+propertyColumns,
			tenantID, name, address, tz, checkIn, checkOut, in.PreCheckinWindowHours)
		p, err := scanProperty(row)
		if err != nil {
			return fmt.Errorf("properties: create: %w", err)
		}
		created = p
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "property.created", p.ID, nil)
	})
	if err != nil {
		return store.Property{}, err
	}
	return created, nil
}

func (s *PGService) GetProperty(ctx context.Context, tenantID, propertyID uuid.UUID) (store.Property, error) {
	var out store.Property
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		p, err := scanProperty(tx.QueryRow(ctx, `SELECT `+propertyColumns+`
			FROM properties WHERE tenant_id = $1 AND id = $2`, tenantID, propertyID))
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: property %s", ErrNotFound, propertyID)
		}
		if err != nil {
			return fmt.Errorf("properties: get: %w", err)
		}
		out = p
		return nil
	})
	if err != nil {
		return store.Property{}, err
	}
	return out, nil
}

func (s *PGService) ListProperties(ctx context.Context, tenantID uuid.UUID) ([]store.Property, error) {
	out := []store.Property{}
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+propertyColumns+`
			FROM properties WHERE tenant_id = $1 AND archived_at IS NULL ORDER BY name ASC, id ASC`, tenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			p, err := scanProperty(rows)
			if err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *PGService) UpdateBasics(ctx context.Context, tenantID, propertyID, actorUserID uuid.UUID, in UpdateBasicsInput) (store.Property, error) {
	var updated store.Property
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		cur, err := scanProperty(tx.QueryRow(ctx, `SELECT `+propertyColumns+`
			FROM properties WHERE tenant_id = $1 AND id = $2`, tenantID, propertyID))
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: property %s", ErrNotFound, propertyID)
		}
		if err != nil {
			return fmt.Errorf("properties: load: %w", err)
		}
		name, address, tz := cur.Name, cur.Address, cur.Timezone
		checkIn, checkOut := cur.CheckInTime, cur.CheckOutTime
		window := int(cur.PreCheckinWindowHours)
		changed := []string{}
		if in.Name != nil {
			v, err := validateName(*in.Name)
			if err != nil {
				return err
			}
			name = v
			changed = append(changed, "name")
		}
		if in.Address != nil {
			v, err := validateAddress(*in.Address)
			if err != nil {
				return err
			}
			address = v
			changed = append(changed, "address")
		}
		if in.Timezone != nil {
			v, err := validateTimezone(*in.Timezone)
			if err != nil {
				return err
			}
			tz = v
			changed = append(changed, "timezone")
		}
		if in.CheckInTime != nil {
			v, err := validateClock("check_in_time", *in.CheckInTime, checkIn)
			if err != nil {
				return err
			}
			checkIn = v
			changed = append(changed, "check_in_time")
		}
		if in.CheckOutTime != nil {
			v, err := validateClock("check_out_time", *in.CheckOutTime, checkOut)
			if err != nil {
				return err
			}
			checkOut = v
			changed = append(changed, "check_out_time")
		}
		if in.PreCheckinWindowHours != nil {
			if err := validateWindow(*in.PreCheckinWindowHours); err != nil {
				return err
			}
			window = *in.PreCheckinWindowHours
			changed = append(changed, "pre_checkin_window_hours")
		}
		row := tx.QueryRow(ctx, `
			UPDATE properties SET name = $3, address = $4, timezone = $5, check_in_time = $6,
				check_out_time = $7, pre_checkin_window_hours = $8, updated_at = now()
			WHERE tenant_id = $1 AND id = $2 RETURNING `+propertyColumns,
			tenantID, propertyID, name, address, tz, checkIn, checkOut, window)
		p, err := scanProperty(row)
		if err != nil {
			return fmt.Errorf("properties: update basics: %w", err)
		}
		updated = p
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "property.updated", propertyID,
			map[string]any{"changed_fields": changed})
	})
	if err != nil {
		return store.Property{}, err
	}
	return updated, nil
}

func validDoorCodeMode(m string) bool {
	switch m {
	case "fixed", "phone_last4", "none":
		return true
	}
	return false
}

func validateHoldTopics(topics []string) ([]string, error) {
	seen := make(map[string]bool, len(topics))
	for _, raw := range topics {
		v := strings.ToLower(strings.TrimSpace(raw))
		if !events.IsHoldTopic(v) {
			return nil, fmt.Errorf("%w: hold_topics contains invalid topic %q", ErrValidation, raw)
		}
		seen[v] = true
	}
	out := make([]string, 0, len(seen))
	for _, canonical := range events.HoldTopics {
		if seen[canonical] {
			out = append(out, canonical)
		}
	}
	return out, nil
}

func (s *PGService) UpdateReplySettings(ctx context.Context, tenantID, propertyID, actorUserID uuid.UUID, in ReplySettingsInput) (store.Property, error) {
	var updated store.Property
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		cur, err := scanProperty(tx.QueryRow(ctx, `SELECT `+propertyColumns+`
			FROM properties WHERE tenant_id = $1 AND id = $2`, tenantID, propertyID))
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: property %s", ErrNotFound, propertyID)
		}
		if err != nil {
			return fmt.Errorf("properties: load: %w", err)
		}
		aiEnabled, autopilot := cur.AIRepliesEnabled, cur.AutopilotEnabled
		tone, instructions, mode := cur.HostTone, cur.ReplyInstructions, cur.DoorCodeMode
		holdTopics := make([]string, len(cur.HoldTopics))
		copy(holdTopics, cur.HoldTopics)
		language := cur.ReplyLanguage
		changed := []string{}
		if in.AIRepliesEnabled != nil {
			aiEnabled = *in.AIRepliesEnabled
			changed = append(changed, "ai_replies_enabled")
		}
		if in.AutopilotEnabled != nil {
			autopilot = *in.AutopilotEnabled
			changed = append(changed, "autopilot_enabled")
		}
		if in.HostTone != nil {
			v := strings.TrimSpace(*in.HostTone)
			if runeLen(v) > MaxToneRunes {
				return fmt.Errorf("%w: host tone exceeds %d characters", ErrValidation, MaxToneRunes)
			}
			tone = v
			changed = append(changed, "host_tone")
		}
		if in.ReplyInstructions != nil {
			v := strings.TrimSpace(*in.ReplyInstructions)
			if runeLen(v) > MaxReplyInstructionsRunes {
				return fmt.Errorf("%w: reply instructions exceed %d characters", ErrValidation, MaxReplyInstructionsRunes)
			}
			instructions = v
			changed = append(changed, "reply_instructions")
		}
		if in.DoorCodeMode != nil {
			v := strings.ToLower(strings.TrimSpace(*in.DoorCodeMode))
			if !validDoorCodeMode(v) {
				return fmt.Errorf("%w: door_code_mode %q must be fixed, phone_last4, or none", ErrValidation, *in.DoorCodeMode)
			}
			mode = v
			changed = append(changed, "door_code_mode")
		}
		if in.HoldTopics != nil {
			v, err := validateHoldTopics(*in.HoldTopics)
			if err != nil {
				return err
			}
			holdTopics = v
			changed = append(changed, "hold_topics")
		}
		if in.ReplyLanguage != nil {
			v := strings.ToLower(strings.TrimSpace(*in.ReplyLanguage))
			if v != "guest" && v != "en" {
				return fmt.Errorf("%w: reply_language %q must be guest or en", ErrValidation, *in.ReplyLanguage)
			}
			language = v
			changed = append(changed, "reply_language")
		}
		row := tx.QueryRow(ctx, `
			UPDATE properties SET ai_replies_enabled = $3, autopilot_enabled = $4, host_tone = $5,
				reply_instructions = $6, door_code_mode = $7, hold_topics = $8, reply_language = $9, updated_at = now()
			WHERE tenant_id = $1 AND id = $2 RETURNING `+propertyColumns,
			tenantID, propertyID, aiEnabled, autopilot, tone, instructions, mode, holdTopics, language)
		p, err := scanProperty(row)
		if err != nil {
			return fmt.Errorf("properties: update reply settings: %w", err)
		}
		updated = p
		meta := map[string]any{"changed_fields": changed}
		if in.HoldTopics != nil {
			meta["hold_topics"] = holdTopics
		}
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "property.reply_settings_updated", propertyID, meta)
	})
	if err != nil {
		return store.Property{}, err
	}
	return updated, nil
}

func (s *PGService) ArchiveProperty(ctx context.Context, tenantID, propertyID, actorUserID uuid.UUID) error {
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var archivedAt *time.Time
		err := tx.QueryRow(ctx, `SELECT archived_at FROM properties WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
			tenantID, propertyID).Scan(&archivedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: property %s", ErrNotFound, propertyID)
		}
		if err != nil {
			return fmt.Errorf("properties: load for archive: %w", err)
		}
		if archivedAt != nil {
			return nil
		}
		if _, err := tx.Exec(ctx, `
			UPDATE properties SET archived_at = now(), updated_at = now()
			WHERE tenant_id = $1 AND id = $2 AND archived_at IS NULL`, tenantID, propertyID); err != nil {
			return fmt.Errorf("properties: archive: %w", err)
		}
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "property.archived", propertyID, nil)
	})
}
