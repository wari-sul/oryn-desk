package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

type integrationView struct {
	ID                uuid.UUID
	Provider          string
	ExternalAccountID string
	Status            string
	LastSyncedAt      *time.Time
}

type memberView struct {
	MembershipID uuid.UUID
	UserID       uuid.UUID
	Email        string
	Name         string
	Role         string
}

func validTone(v string) bool {
	switch v {
	case "warm_professional", "concise_friendly", "luxury_concierge":
		return true
	default:
		return false
	}
}

func (s *Server) listIntegrations(ctx context.Context, tenantID uuid.UUID) ([]integrationView, error) {
	if s.pool == nil {
		return nil, nil
	}
	var out []integrationView
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, provider, external_account_id, status, last_synced_at
			FROM integrations ORDER BY created_at`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v integrationView
			if err := rows.Scan(&v.ID, &v.Provider, &v.ExternalAccountID, &v.Status, &v.LastSyncedAt); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Server) listMembers(ctx context.Context, tenantID uuid.UUID) ([]memberView, error) {
	if s.pool == nil {
		return nil, nil
	}
	var out []memberView
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT membership_id, user_id, email, name, role FROM desk_list_tenant_members()`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v memberView
			if err := rows.Scan(&v.MembershipID, &v.UserID, &v.Email, &v.Name, &v.Role); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	return out, err
}

// withAuditLabels resolves each audit target to a readable label: the
// property name where the action touched a property, otherwise the kind of
// thing (Draft, Simulation, Knowledge). Bare UUIDs never reach the table.
func (s *Server) withAuditLabels(ctx context.Context, tenantID uuid.UUID, data dashboardData) dashboardData {
	propNames := map[string]string{}
	if props, err := s.listPropertyViews(ctx, tenantID); err == nil {
		for _, pr := range props {
			propNames[pr.ID.String()] = pr.Name
		}
	}
	labels := make(map[string]string, len(data.Audit))
	for _, en := range data.Audit {
		labels[en.ID.String()] = auditLabel(en, propNames)
	}
	data.AuditTargets = labels
	return data
}

func auditLabel(en workflow.AuditEntryView, propNames map[string]string) string {
	target := strings.TrimSpace(en.Target)
	if strings.HasPrefix(en.Action, "property.") {
		if name, ok := propNames[target]; ok && strings.TrimSpace(name) != "" {
			return name
		}
		return "Property"
	}
	switch {
	case strings.HasPrefix(en.Action, "draft."):
		return "Draft"
	case strings.HasPrefix(en.Action, "reply."):
		return "Reply"
	case strings.HasPrefix(en.Action, "message."):
		return "Message"
	case strings.HasPrefix(en.Action, "conversation."):
		return "Conversation"
	case strings.HasPrefix(en.Action, "testchat."):
		return "Simulation"
	case strings.HasPrefix(en.Action, "action_item."):
		return "Action item"
	case strings.HasPrefix(en.Action, "knowledge."):
		return "Knowledge"
	case strings.HasPrefix(en.Action, "settings."):
		return "Settings"
	default:
		return humanizeLabel(en.Action)
	}
}

func (s *Server) tenantTone(ctx context.Context, tenantID uuid.UUID) string {
	if s.pool == nil {
		return "warm_professional"
	}
	var tone string
	_ = store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var raw json.RawMessage
		if err := tx.QueryRow(ctx, `SELECT settings FROM tenants WHERE id = $1`, tenantID).Scan(&raw); err != nil {
			return err
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err == nil {
			if v, ok := m["host_tone"].(string); ok && validTone(v) {
				tone = v
			}
		}
		return nil
	})
	if tone == "" {
		return "warm_professional"
	}
	return tone
}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	data := dashboardData{Title: "Settings", Principal: p, HostTone: s.tenantTone(r.Context(), p.TenantID)}
	if ints, err := s.listIntegrations(r.Context(), p.TenantID); err == nil {
		data.Integrations = ints
	}
	if members, err := s.listMembers(r.Context(), p.TenantID); err == nil {
		data.Members = members
	}
	if audit, err := s.audit.ListAudit(r.Context(), p.TenantID, 20); err == nil {
		data.Audit = audit
	} else {
		data.Error = "Audit log is unavailable right now."
	}
	if names, err := s.memberNameMap(r, p); err == nil {
		data.ActorNames = names
	}
	data = s.withAuditLabels(r.Context(), p.TenantID, data)
	s.renderDashboard(w, r, "settings.html", data)
}

func (s *Server) settingsSync(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	integrationID := uuid.Nil
	if v := strings.TrimSpace(r.FormValue("integration_id")); v != "" {
		parsed, err := uuid.Parse(v)
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		integrationID = parsed
	} else if s.pool != nil {
		if ints, err := s.listIntegrations(r.Context(), p.TenantID); err == nil && len(ints) > 0 {
			integrationID = ints[0].ID
		}
	}
	report, err := s.sync.SyncIntegration(r.Context(), p.TenantID, integrationID)
	if err != nil {
		s.writeActionError(w, r, "web: sync integration", err)
		return
	}
	data := dashboardData{Title: "Settings", Principal: p, HostTone: s.tenantTone(r.Context(), p.TenantID), SyncReport: &report, Message: "Sync complete."}
	if ints, err := s.listIntegrations(r.Context(), p.TenantID); err == nil {
		data.Integrations = ints
	}
	s.postSuccess(w, r, "/settings", "settings_status", data)
}

func (s *Server) settingsTone(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	tone := strings.TrimSpace(r.FormValue("host_tone"))
	if tone == "" {
		tone = strings.TrimSpace(r.FormValue("tone"))
	}
	if !validTone(tone) {
		http.Error(w, "invalid host tone", http.StatusBadRequest)
		return
	}
	if s.pool != nil {
		err := store.WithTenantTx(r.Context(), s.pool, p.TenantID, func(tx pgx.Tx) error {
			_, err := tx.Exec(r.Context(), `
				UPDATE tenants
				SET settings = COALESCE(settings, '{}'::jsonb) || jsonb_build_object('host_tone', $1::text)
				WHERE id = $2`, tone, p.TenantID)
			return err
		})
		if err != nil {
			s.writeInternalError(w, r, "web: update host tone", err)
			return
		}
	}
	meta, _ := json.Marshal(map[string]string{"host_tone": tone})
	_ = s.audit.Record(r.Context(), p.TenantID, &p.UserID, "settings.tone", p.TenantID.String(), meta)
	s.postSuccess(w, r, "/settings", "", dashboardData{Title: "Settings", Principal: p, HostTone: tone})
}
