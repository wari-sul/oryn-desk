package web

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

// dashboardDraftItem is one draft waiting for review with its thread link.
type dashboardDraftItem struct {
	DraftID        uuid.UUID
	ConversationID uuid.UUID
	GuestName      string
	PropertyName   string
	Channel        string
	Preview        string
	CreatedAt      workflow.DraftView
}

// dashboardData loads the attention sections for the home page.
func (s *Server) dashboardData(r *http.Request, p *Principal) dashboardData {
	data := dashboardData{Title: "Dashboard", Principal: p, HostTone: "warm_professional"}
	if s.pool == nil {
		if items, err := s.actions.ListActionItems(r.Context(), p.TenantID, true); err == nil {
			for _, it := range items {
				if it.Priority == "urgent" {
					data.DashboardUrgent = append(data.DashboardUrgent, it)
				}
				data.DashboardOpen = append(data.DashboardOpen, it)
			}
		}
		return data
	}
	ctx := r.Context()
	if drafts, err := s.loadPendingDrafts(ctx, p.TenantID); err == nil {
		data.DashboardDrafts = drafts
	}
	if urgent, err := s.actions.ListActionItems(ctx, p.TenantID, true); err == nil {
		for _, it := range urgent {
			if it.Priority == "urgent" || it.Status == "escalated" {
				data.DashboardUrgent = append(data.DashboardUrgent, it)
			}
		}
		data.DashboardOpen = urgent
		if len(data.DashboardOpen) > 10 {
			data.DashboardOpen = data.DashboardOpen[:10]
		}
		if len(data.DashboardUrgent) > 10 {
			data.DashboardUrgent = data.DashboardUrgent[:10]
		}
	}
	if checkins, err := s.loadUpcomingCheckins(ctx, p.TenantID); err == nil {
		data.DashboardCheckins = checkins
	}
	if at, text, err := s.loadLastSync(ctx, p.TenantID); err == nil {
		data.LastSyncAt = at
		data.LastSyncText = text
	}
	return data
}

func (s *Server) loadPendingDrafts(ctx context.Context, tenantID uuid.UUID) ([]dashboardDraftItem, error) {
	var out []dashboardDraftItem
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT d.id, d.conversation_id, d.body, d.created_at,
			       COALESCE(g.name, ''), COALESCE(p.name, ''), COALESCE(c.channel, '')
			FROM drafts d
			JOIN conversations c ON c.tenant_id = d.tenant_id AND c.id = d.conversation_id
			LEFT JOIN guests g ON g.tenant_id = c.tenant_id AND g.id = c.guest_id
			LEFT JOIN properties p ON p.tenant_id = c.tenant_id AND p.id = c.property_id
			WHERE d.tenant_id = $1 AND d.status = 'draft' AND (c.property_id IS NULL OR p.archived_at IS NULL)
			ORDER BY d.created_at ASC, d.id ASC LIMIT 10`, tenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var it dashboardDraftItem
			var dv workflow.DraftView
			if err := rows.Scan(&it.DraftID, &it.ConversationID, &it.Preview, &dv.CreatedAt, &it.GuestName, &it.PropertyName, &it.Channel); err != nil {
				return err
			}
			if it.GuestName == "" {
				it.GuestName = "Unknown guest"
			}
			if it.PropertyName == "" {
				it.PropertyName = "Unassigned property"
			}
			if len(it.Preview) > 120 {
				it.Preview = it.Preview[:117] + "..."
			}
			dv.ID = it.DraftID
			it.CreatedAt = dv
			out = append(out, it)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Server) loadUpcomingCheckins(ctx context.Context, tenantID uuid.UUID) ([]reservationView, error) {
	var out []reservationView
	now := time.Now().UTC()
	until := now.Add(48 * time.Hour)
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT r.id, r.property_id, r.status, r.check_in, r.check_out,
			       COALESCE(g.name, ''), COALESCE(p.name, ''), COALESCE(p.timezone, 'UTC')
			FROM reservations r
			LEFT JOIN guests g ON g.tenant_id = r.tenant_id AND g.id = r.guest_id
			LEFT JOIN properties p ON p.tenant_id = r.tenant_id AND p.id = r.property_id
			WHERE r.tenant_id = $1 AND r.check_in >= $2 AND r.check_in <= $3
			  AND r.status IN ('confirmed', 'checked_in') AND (p.id IS NULL OR p.archived_at IS NULL)
			ORDER BY r.check_in ASC LIMIT 10`, tenantID, now, until)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v reservationView
			if err := rows.Scan(&v.ID, &v.PropertyID, &v.Status, &v.CheckIn, &v.CheckOut, &v.GuestName, &v.PropertyName, &v.PropertyTimezone); err != nil {
				return err
			}
			if v.GuestName == "" {
				v.GuestName = "Unknown guest"
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Server) loadLastSync(ctx context.Context, tenantID uuid.UUID) (*string, string, error) {
	var last *time.Time
	var provider, account string
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT last_synced_at, provider, external_account_id
			FROM integrations ORDER BY last_synced_at DESC NULLS LAST LIMIT 1`).
			Scan(&last, &provider, &account)
	})
	if err != nil {
		return nil, "Never synced", nil
	}
	if last == nil {
		return nil, "Never synced", nil
	}
	text := "Synced " + relTime(*last)
	if provider != "" {
		text += " (" + provider + ")"
	}
	stamp := last.UTC().Format(time.RFC3339)
	return &stamp, text, nil
}
