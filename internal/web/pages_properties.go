package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/store"
)

type propertyView struct {
	ID                    uuid.UUID
	IntegrationID         *uuid.UUID
	ExternalID            *string
	Name                  string
	Address               string
	Timezone              string
	CheckInTime           string
	CheckOutTime          string
	PreCheckinWindowHours int32
	AutopilotEnabled      bool
	DoorCodeMode          string
	ArchivedAt            *time.Time
	AIRepliesEnabled      bool
	ReplyInstructions     string
	HostTone              string
	WifiName              string
	WifiPassword          string
	DoorCode              string
	AccessInstructions    string
}

func (s *Server) listProperties(ctx context.Context, tenantID uuid.UUID) ([]propertyView, error) {
	if s.pool == nil {
		return nil, nil
	}
	var out []propertyView
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, integration_id, external_id, name, address, timezone,
			       check_in_time, check_out_time, pre_checkin_window_hours,
			       autopilot_enabled, door_code_mode, archived_at, ai_replies_enabled,
			       reply_instructions, host_tone, wifi_name, wifi_password,
			       door_code, access_instructions
			FROM properties WHERE archived_at IS NULL ORDER BY name`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v propertyView
			if err := rows.Scan(&v.ID, &v.IntegrationID, &v.ExternalID, &v.Name,
				&v.Address, &v.Timezone, &v.CheckInTime, &v.CheckOutTime,
				&v.PreCheckinWindowHours, &v.AutopilotEnabled, &v.DoorCodeMode,
				&v.ArchivedAt, &v.AIRepliesEnabled, &v.ReplyInstructions, &v.HostTone,
				&v.WifiName, &v.WifiPassword, &v.DoorCode, &v.AccessInstructions); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Server) getProperty(ctx context.Context, tenantID, id uuid.UUID) (*propertyView, error) {
	if s.pool == nil {
		return &propertyView{
			ID: id, Name: "Property", Timezone: "UTC",
			CheckInTime: "15:00", CheckOutTime: "11:00",
			PreCheckinWindowHours: int32(s.cfg.PreCheckinDefaultHrs),
			DoorCodeMode:          "fixed", AIRepliesEnabled: true,
			HostTone: "warm_professional",
		}, nil
	}
	var out *propertyView
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var v propertyView
		err := tx.QueryRow(ctx, `
			SELECT id, integration_id, external_id, name, address, timezone,
			       check_in_time, check_out_time, pre_checkin_window_hours,
			       autopilot_enabled, door_code_mode, archived_at, ai_replies_enabled,
			       reply_instructions, host_tone, wifi_name, wifi_password,
			       door_code, access_instructions
			FROM properties WHERE id = $1`, id).Scan(
			&v.ID, &v.IntegrationID, &v.ExternalID, &v.Name, &v.Address,
			&v.Timezone, &v.CheckInTime, &v.CheckOutTime,
			&v.PreCheckinWindowHours, &v.AutopilotEnabled, &v.DoorCodeMode,
			&v.ArchivedAt, &v.AIRepliesEnabled, &v.ReplyInstructions, &v.HostTone,
			&v.WifiName, &v.WifiPassword, &v.DoorCode, &v.AccessInstructions)
		if err == pgx.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		out = &v
		return nil
	})
	return out, err
}

func knowledgeFieldsFromBundle(items []structFields) map[string]string {
	out := map[string]string{}
	for _, it := range items {
		var m map[string]any
		if len(it.Fields) == 0 {
			continue
		}
		if err := json.Unmarshal(it.Fields, &m); err != nil {
			continue
		}
		for k, v := range m {
			out[k] = knowledgeValueToString(v)
		}
	}
	return out
}

// knowledgeValueToString renders arrays as a readable comma list so PMS
// imports like ["wifi","pool"] never show as Go slice brackets.
func knowledgeValueToString(v any) string {
	switch t := v.(type) {
	case []any:
		parts := make([]string, 0, len(t))
		for _, e := range t {
			if s := strings.TrimSpace(fmt.Sprint(e)); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	case []string:
		return strings.Join(t, ", ")
	default:
		return fmt.Sprint(v)
	}
}

type structFields struct {
	Fields json.RawMessage
}

func (s *Server) propertiesPage(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	data := dashboardData{Title: "Properties", Principal: p}
	props, err := s.listProperties(r.Context(), p.TenantID)
	if err != nil {
		data.Error = "Properties are unavailable right now."
	} else {
		data.Properties = props
	}
	if isHTMX(r) {
		s.renderPartial(w, r, "properties_table", data)
		return
	}
	s.renderDashboard(w, r, "properties.html", data)
}

// savedMessage maps a fixed set of flash keys to static text. Unknown
// keys render nothing, so the query value is never echoed into the page.
func savedMessage(key string) string {
	switch key {
	case "knowledge":
		return "Structured knowledge saved."
	case "sop":
		return "SOP notes saved."
	case "import":
		return "PMS import finished."
	case "access":
		return "Access settings saved."
	case "autopilot":
		return "Autopilot setting saved."
	default:
		return ""
	}
}

func propertySavedURL(id uuid.UUID, key string) string {
	return "/properties/" + id.String() + "?saved=" + key
}

func (s *Server) propertyDetailPage(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	prop, err := s.getProperty(r.Context(), p.TenantID, id)
	if err != nil {
		s.writeInternalError(w, r, "web: load property", err)
		return
	}
	if prop == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	// Copy before redacting so the stored view is never mutated. Agents
	// never see credential fields. The Wi-Fi password is never echoed
	// into GET HTML for any role: blank on submit preserves it.
	view := *prop
	view.WifiPassword = ""
	if p.Role != "owner" && p.Role != "manager" {
		view.DoorCode = ""
		view.WifiName = ""
		view.AccessInstructions = ""
	}
	data := dashboardData{Title: view.Name, Principal: p, Property: &view, Message: savedMessage(r.URL.Query().Get("saved"))}
	if bundle, err := s.knowledge.GetBundle(r.Context(), p.TenantID, id); err == nil {
		data.KnowledgeItems = bundle.Items
		var items []structFields
		for _, it := range bundle.Items {
			items = append(items, structFields{Fields: it.Fields})
			if it.Source == "free_text" && it.FreeText != "" && data.FreeText == "" {
				data.FreeText = it.FreeText
			}
			if data.FreeText == "" && it.FreeText != "" {
				data.FreeText = it.FreeText
			}
		}
		data.KnowledgeFields = knowledgeFieldsFromBundle(items)
	}
	s.renderDashboard(w, r, "property_detail.html", data)
}

func (s *Server) propertyKnowledgeForm(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	// Start from the existing form JSON so keys the template does not
	// submit (for example trash or early_checkin) survive a save.
	merged := map[string]any{}
	if bundle, err := s.knowledge.GetBundle(r.Context(), p.TenantID, id); err == nil {
		for _, item := range bundle.Items {
			if item.Source != "form" || len(item.Fields) == 0 {
				continue
			}
			var existing map[string]any
			if json.Unmarshal(item.Fields, &existing) == nil {
				merged = existing
			}
			break
		}
	}
	for _, key := range []string{"quiet_hours", "parking", "pets", "check_in_notes", "amenities"} {
		if _, present := r.PostForm[key]; present {
			v := strings.TrimSpace(r.FormValue(key))
			if key == "amenities" {
				v = normalizeAmenitiesInput(v)
			}
			merged[key] = v
		}
	}
	raw, _ := json.Marshal(merged)
	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		title = "Property knowledge"
	}
	if err := s.knowledge.UpsertForm(r.Context(), p.TenantID, id, raw, title); err != nil {
		s.writeActionError(w, r, "web: save structured knowledge", err)
		return
	}
	s.postSuccess(w, r, propertySavedURL(id, "knowledge"), "", dashboardData{Title: "Properties", Principal: p})
}

// normalizeAmenitiesInput keeps the amenities round-trip stable: legacy
// bracket strings like "[wifi pool]" become "wifi, pool", and comma or
// newline lists are canonicalized with one comma separator.
func normalizeAmenitiesInput(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]") {
		v = strings.TrimSpace(v[1 : len(v)-1])
	}
	if v == "" {
		return ""
	}
	parts := strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '\n' || r == ';' })
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		// Split legacy space-joined bracket content.
		if !strings.Contains(v, ",") && len(parts) == 1 {
			for _, w := range strings.Fields(p) {
				if w != "" {
					out = append(out, w)
				}
			}
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, ", ")
}

func (s *Server) propertyKnowledgeText(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	text := strings.TrimSpace(r.FormValue("free_text"))
	if text == "" {
		text = strings.TrimSpace(r.FormValue("text"))
	}
	if text == "" {
		text = strings.TrimSpace(r.FormValue("body"))
	}
	if text == "" {
		http.Error(w, "free_text is required", http.StatusBadRequest)
		return
	}
	title := strings.TrimSpace(r.FormValue("title"))
	if err := s.knowledge.UpsertFreeText(r.Context(), p.TenantID, id, text, title); err != nil {
		s.writeActionError(w, r, "web: save free text knowledge", err)
		return
	}
	s.postSuccess(w, r, propertySavedURL(id, "sop"), "", dashboardData{Title: "Properties", Principal: p})
}

func (s *Server) propertyKnowledgeImport(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	// A real import is a PMS sync for the property integration, which
	// upserts genuine pms_import knowledge. Never overwrite knowledge
	// with a placeholder payload.
	prop, err := s.getProperty(r.Context(), p.TenantID, id)
	if err != nil {
		s.writeInternalError(w, r, "web: load property", err)
		return
	}
	if prop == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if prop.IntegrationID != nil && s.sync != nil {
		if _, err := s.sync.SyncIntegration(r.Context(), p.TenantID, *prop.IntegrationID); err != nil {
			s.writeActionError(w, r, "web: import pms knowledge", err)
			return
		}
	}
	// No linked integration: leave existing knowledge untouched.
	s.postSuccess(w, r, propertySavedURL(id, "import"), "", dashboardData{Title: "Properties", Principal: p})
}

func (s *Server) propertyAccessUpdate(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	hours := int64(-1)
	if v := strings.TrimSpace(r.FormValue("pre_checkin_window_hours")); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil || n < 0 || n > maxPreCheckinWindowHours {
			http.Error(w, "pre_checkin_window_hours must be an integer between 0 and 720", http.StatusBadRequest)
			return
		}
		hours = n
	}
	checkInTime := strings.TrimSpace(r.FormValue("check_in_time"))
	if checkInTime != "" && !validClockTime(checkInTime) {
		http.Error(w, "check_in_time must be HH:MM", http.StatusBadRequest)
		return
	}
	checkOutTime := strings.TrimSpace(r.FormValue("check_out_time"))
	if checkOutTime != "" && !validClockTime(checkOutTime) {
		http.Error(w, "check_out_time must be HH:MM", http.StatusBadRequest)
		return
	}
	// Audit metadata records which fields were submitted, never values.
	changed := []string{}
	for _, f := range []struct{ name, value string }{
		{"wifi_name", r.FormValue("wifi_name")},
		{"wifi_password", r.FormValue("wifi_password")},
		{"door_code", r.FormValue("door_code")},
		{"access_instructions", r.FormValue("access_instructions")},
		{"check_in_time", checkInTime},
		{"check_out_time", checkOutTime},
	} {
		if strings.TrimSpace(f.value) != "" {
			changed = append(changed, f.name)
		}
	}
	if hours >= 0 {
		changed = append(changed, "pre_checkin_window_hours")
	}
	metadata, _ := json.Marshal(map[string]any{"changed_fields": changed})

	if s.pool != nil {
		notFound := false
		err := store.WithTenantTx(r.Context(), s.pool, p.TenantID, func(tx pgx.Tx) error {
			// Blank wifi_password preserves the stored value: GET pages
			// never echo it, so the field normally arrives blank.
			tag, err := tx.Exec(r.Context(), `
				UPDATE properties SET
					wifi_name = $1,
					wifi_password = CASE WHEN $2 = '' THEN wifi_password ELSE $2 END,
					door_code = $3,
					access_instructions = $4,
					pre_checkin_window_hours = CASE WHEN $5 < 0 THEN pre_checkin_window_hours ELSE $5::int END,
					check_in_time = CASE WHEN $6 = '' THEN check_in_time ELSE $6 END,
					check_out_time = CASE WHEN $7 = '' THEN check_out_time ELSE $7 END,
					updated_at = now()
				WHERE id = $8`,
				r.FormValue("wifi_name"), r.FormValue("wifi_password"),
				r.FormValue("door_code"), r.FormValue("access_instructions"),
				hours, checkInTime, checkOutTime, id)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				notFound = true
				return nil
			}
			_, err = tx.Exec(r.Context(), `
				INSERT INTO audit_log (tenant_id, actor_user_id, action, target, metadata)
				VALUES ($1, $2, 'property.access.update', $3, $4)`,
				p.TenantID, p.UserID, id.String(), metadata)
			return err
		})
		if err != nil {
			s.writeInternalError(w, r, "web: update property access", err)
			return
		}
		if notFound {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
	} else if s.audit != nil {
		_ = s.audit.Record(r.Context(), p.TenantID, &p.UserID, "property.access.update", id.String(), metadata)
	}
	s.postSuccess(w, r, propertySavedURL(id, "access"), "", dashboardData{Title: "Properties", Principal: p})
}

// maxPreCheckinWindowHours caps the window at 30 days, far below any
// time.Duration overflow risk when converted to a duration.
const maxPreCheckinWindowHours = 720

func validClockTime(v string) bool {
	if len(v) != 5 || v[2] != ':' {
		return false
	}
	hour, err1 := strconv.Atoi(v[:2])
	minute, err2 := strconv.Atoi(v[3:])
	return err1 == nil && err2 == nil && hour >= 0 && hour <= 23 && minute >= 0 && minute <= 59
}

func parseBoolValue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func (s *Server) propertyAutopilot(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	id, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	enabled := false
	if _, present := r.PostForm["enabled"]; present {
		enabled = parseBoolValue(r.FormValue("enabled"))
	} else if _, present := r.PostForm["autopilot_enabled"]; present {
		enabled = parseBoolValue(r.FormValue("autopilot_enabled"))
	}
	if err := s.autopilot.SetAutopilot(r.Context(), p.TenantID, id, p.UserID, enabled); err != nil {
		s.writeActionError(w, r, "web: set autopilot", err)
		return
	}
	s.postSuccess(w, r, propertySavedURL(id, "autopilot"), "", dashboardData{Title: "Properties", Principal: p})
}
