package store

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Tenant-scoped store helpers. Every helper runs under WithTenantTx.

const propertyColumns = `id, tenant_id, integration_id, external_id, name, address, timezone,
	check_in_time, check_out_time, pre_checkin_window_hours, autopilot_enabled, door_code_mode,
	archived_at, ai_replies_enabled, reply_instructions, hold_topics, reply_language, host_tone,
	wifi_name, wifi_password, door_code, access_instructions, metadata, created_at, updated_at`

const integrationColumns = `id, tenant_id, provider, external_account_id, encrypted_credentials,
	webhook_secret_hash, sync_cursor, status, last_synced_at, created_at`

type rowScanner interface {
	Scan(...any) error
}

func scanProperty(row rowScanner) (Property, error) {
	var p Property
	err := row.Scan(&p.ID, &p.TenantID, &p.IntegrationID, &p.ExternalID, &p.Name, &p.Address,
		&p.Timezone, &p.CheckInTime, &p.CheckOutTime, &p.PreCheckinWindowHours, &p.AutopilotEnabled,
		&p.DoorCodeMode, &p.ArchivedAt, &p.AIRepliesEnabled, &p.ReplyInstructions,
		&p.HoldTopics, &p.ReplyLanguage, &p.HostTone, &p.WifiName, &p.WifiPassword, &p.DoorCode, &p.AccessInstructions, &p.Metadata,
		&p.CreatedAt, &p.UpdatedAt)
	return p, err
}

func scanIntegration(row rowScanner) (Integration, error) {
	var in Integration
	err := row.Scan(&in.ID, &in.TenantID, &in.Provider, &in.ExternalAccountID, &in.EncryptedCredentials,
		&in.WebhookSecretHash, &in.SyncCursor, &in.Status, &in.LastSyncedAt, &in.CreatedAt)
	return in, err
}

// ListProperties returns the tenant's unarchived properties ordered by name.
func ListProperties(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID) ([]Property, error) {
	out := []Property{}
	err := WithTenantTx(ctx, pool, tenantID, func(tx pgx.Tx) error {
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

// GetProperty returns one property, or pgx.ErrNoRows outside the tenant.
func GetProperty(ctx context.Context, pool *pgxpool.Pool, tenantID, id uuid.UUID) (Property, error) {
	var out Property
	err := WithTenantTx(ctx, pool, tenantID, func(tx pgx.Tx) error {
		p, err := scanProperty(tx.QueryRow(ctx, `SELECT `+propertyColumns+`
			FROM properties WHERE tenant_id = $1 AND id = $2`, tenantID, id))
		if err != nil {
			return err
		}
		out = p
		return nil
	})
	if err != nil {
		return Property{}, err
	}
	return out, nil
}

// UpdatePropertyAccess updates check-in/out presentation and access fields.
func UpdatePropertyAccess(ctx context.Context, pool *pgxpool.Pool, tenantID, id uuid.UUID, checkInTime, checkOutTime string, windowHrs int32, wifiName, wifiPass, doorCode, instructions string) error {
	if windowHrs < 0 {
		return errors.New("store: pre-check-in window hours must be non-negative")
	}
	return WithTenantTx(ctx, pool, tenantID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE properties SET
			check_in_time = $3, check_out_time = $4, pre_checkin_window_hours = $5,
			wifi_name = $6, wifi_password = $7, door_code = $8, access_instructions = $9,
			updated_at = now()
			WHERE tenant_id = $1 AND id = $2`,
			tenantID, id, checkInTime, checkOutTime, windowHrs, wifiName, wifiPass, doorCode, instructions)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		return nil
	})
}

// GetTenantSettings returns the tenant row including its settings JSON.
func GetTenantSettings(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID) (Tenant, error) {
	var out Tenant
	err := WithTenantTx(ctx, pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id, name, slug, settings, created_at
			FROM tenants WHERE id = $1`, tenantID).
			Scan(&out.ID, &out.Name, &out.Slug, &out.Settings, &out.CreatedAt)
	})
	if err != nil {
		return Tenant{}, err
	}
	return out, nil
}

// UpdateTenantHostTone merges host_tone into the tenant settings JSON.
func UpdateTenantHostTone(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, tone string) error {
	tone = strings.TrimSpace(tone)
	if tone == "" {
		return errors.New("store: host tone must not be empty")
	}
	return WithTenantTx(ctx, pool, tenantID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE tenants SET
			settings = coalesce(settings, '{}'::jsonb) || jsonb_build_object('host_tone', $2::text)
			WHERE id = $1`, tenantID, tone)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		return nil
	})
}

// ListIntegrations returns the tenant's integrations ordered by provider.
func ListIntegrations(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID) ([]Integration, error) {
	out := []Integration{}
	err := WithTenantTx(ctx, pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+integrationColumns+`
			FROM integrations WHERE tenant_id = $1 ORDER BY provider ASC, external_account_id ASC`, tenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			in, err := scanIntegration(rows)
			if err != nil {
				return err
			}
			out = append(out, in)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
