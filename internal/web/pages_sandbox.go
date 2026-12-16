package web

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/ai"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/store"
)

type reservationView struct {
	ID               uuid.UUID
	PropertyID       uuid.UUID
	Status           string
	CheckIn          *time.Time
	CheckOut         *time.Time
	GuestName        string
	PropertyName     string
	PropertyTimezone string
}

// CheckInLabel formats check-in for select labels without a template func.
func (v reservationView) CheckInLabel() string {
	if v.CheckIn == nil {
		return ""
	}
	return v.CheckIn.Format("2006-01-02 15:04")
}

func (s *Server) listReservations(ctx context.Context, tenantID uuid.UUID) ([]reservationView, error) {
	if s.pool == nil {
		return nil, nil
	}
	var out []reservationView
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		// Joins stay inside the tenant transaction (RLS plus explicit
		// tenant_id equality) so names cannot leak across tenants.
		rows, err := tx.Query(ctx, `
			SELECT r.id, r.property_id, r.status, r.check_in, r.check_out,
			       COALESCE(p.name, ''), COALESCE(g.name, ''), COALESCE(p.timezone, 'UTC')
			FROM reservations r
			LEFT JOIN properties p ON p.tenant_id = r.tenant_id AND p.id = r.property_id
			LEFT JOIN guests g ON g.tenant_id = r.tenant_id AND g.id = r.guest_id
			WHERE (p.id IS NULL OR p.archived_at IS NULL)
			ORDER BY r.check_in DESC NULLS LAST LIMIT 50`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v reservationView
			if err := rows.Scan(&v.ID, &v.PropertyID, &v.Status, &v.CheckIn, &v.CheckOut, &v.PropertyName, &v.GuestName, &v.PropertyTimezone); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Server) sandboxData(r *http.Request, p *Principal) dashboardData {
	data := dashboardData{Title: "Sandbox", Principal: p, HostTone: "warm_professional"}
	if props, err := s.listProperties(r.Context(), p.TenantID); err == nil {
		data.Properties = props
	}
	if res, err := s.listReservations(r.Context(), p.TenantID); err == nil {
		data.Reservations = res
	}
	if convs, err := s.inbox.ListConversations(r.Context(), p.TenantID); err == nil {
		if len(convs) > 20 {
			convs = convs[:20]
		}
		data.Conversations = convs
	}
	data.SandboxInput = sandboxInputView{Language: "en", HostTone: "warm_professional"}
	return data
}

func (s *Server) sandboxPage(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	s.renderDashboard(w, r, "sandbox.html", s.sandboxData(r, p))
}

func (s *Server) sandboxRun(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	propRaw := strings.TrimSpace(r.FormValue("property_id"))
	resRaw := strings.TrimSpace(r.FormValue("reservation_id"))
	message := strings.TrimSpace(r.FormValue("message"))
	if message == "" {
		message = strings.TrimSpace(r.FormValue("guest_message"))
	}
	if message == "" {
		http.Error(w, "guest message is required", http.StatusBadRequest)
		return
	}
	lang := validLanguage(r.FormValue("language"))
	tone := strings.TrimSpace(r.FormValue("host_tone"))
	if !validTone(tone) {
		tone = "warm_professional"
	}
	withinWindow := parseBoolValue(r.FormValue("pre_checkin"))
	if _, present := r.PostForm["within_pre_checkin_window"]; present {
		withinWindow = parseBoolValue(r.FormValue("within_pre_checkin_window"))
	}
	if _, present := r.PostForm["pre_checkin_window"]; present {
		withinWindow = parseBoolValue(r.FormValue("pre_checkin_window"))
	}

	var propertyID uuid.UUID
	var reservationPtr *uuid.UUID
	if propRaw != "" {
		if parsed, err := uuid.Parse(propRaw); err == nil {
			propertyID = parsed
		}
	}
	if resRaw != "" {
		if parsed, err := uuid.Parse(resRaw); err == nil {
			reservationPtr = &parsed
		}
	}

	var propCtx knowledge.PropertyContext
	if propertyID != uuid.Nil && s.knowledge != nil {
		if assembled, err := s.knowledge.AssembleContext(r.Context(), p.TenantID, propertyID, reservationPtr, time.Now()); err == nil {
			propCtx = assembled
		}
	}
	if propCtx.PropertyID == uuid.Nil {
		propCtx.PropertyID = propertyID
	}
	if reservationPtr != nil {
		propCtx.ReservationID = reservationPtr
	}
	propCtx.HostTone = tone
	propCtx.GuestLanguage = lang
	// Sandbox scenario toggle: never expose access details outside the window.
	propCtx = s.applySandboxWindow(r.Context(), p.TenantID, propertyID, propCtx, withinWindow)

	req := ai.TurnRequest{
		TenantID:      p.TenantID,
		GuestMessage:  message,
		GuestLanguage: lang,
		HostTone:      tone,
		Sandbox:       true,
		Context:       propCtx,
	}
	result, err := s.ai.RunTurn(r.Context(), req)
	if err != nil {
		s.writeInternalError(w, r, "web: sandbox turn", err)
		return
	}
	data := s.sandboxData(r, p)
	data.Sandbox = &result
	data.SandboxInput = sandboxInputView{
		PropertyID: propRaw, ReservationID: resRaw, Message: message,
		Language: lang, HostTone: tone, PreCheckin: withinWindow,
	}
	if isHTMX(r) {
		s.renderPartial(w, r, "sandbox_result", data)
		return
	}
	s.renderDashboard(w, r, "sandbox.html", data)
}

// sandboxAccessProvider is implemented by knowledge services that can
// return raw property access fields for sandbox simulation, honoring the
// property door code mode for an optional reservation.
type sandboxAccessProvider interface {
	SandboxAccessDetailsForReservation(ctx context.Context, tenantID, propertyID uuid.UUID, reservationID *uuid.UUID) (knowledge.AccessDetails, error)
}

// applySandboxWindow adjusts access fields for a sandbox turn only. Inside
// the simulated window it fills empty fields from the property record even
// when the assembled context was redacted (outside window or inquiry).
// Outside it clears every access field.
func (s *Server) applySandboxWindow(ctx context.Context, tenantID, propertyID uuid.UUID, pc knowledge.PropertyContext, within bool) knowledge.PropertyContext {
	if !within {
		pc.AccessEligible = false
		pc.AccessDeniedReason = "outside pre-check-in window (sandbox scenario)"
		pc.DoorCode = ""
		pc.WifiName = ""
		pc.WifiPassword = ""
		pc.AccessInstructions = ""
		return pc
	}
	pc.AccessEligible = true
	pc.AccessDeniedReason = ""
	if propertyID == uuid.Nil {
		return pc
	}
	details, ok := s.sandboxAccessDetails(ctx, tenantID, propertyID, pc.ReservationID)
	if !ok {
		return pc
	}
	if details.DoorCodeMode != "" {
		pc.DoorCodeMode = details.DoorCodeMode
	}
	if details.DoorCodeMode == knowledge.DoorCodeModeNone {
		pc.DoorCode = ""
	} else if pc.DoorCode == "" {
		pc.DoorCode = details.DoorCode
	}
	if pc.WifiName == "" {
		pc.WifiName = details.WifiName
	}
	if pc.WifiPassword == "" {
		pc.WifiPassword = details.WifiPassword
	}
	if pc.AccessInstructions == "" {
		pc.AccessInstructions = details.AccessInstructions
	}
	return pc
}

func (s *Server) sandboxAccessDetails(ctx context.Context, tenantID, propertyID uuid.UUID, reservationID *uuid.UUID) (knowledge.AccessDetails, bool) {
	if provider, ok := s.knowledge.(sandboxAccessProvider); ok {
		if details, err := provider.SandboxAccessDetailsForReservation(ctx, tenantID, propertyID, reservationID); err == nil {
			return details, true
		}
		return knowledge.AccessDetails{}, false
	}
	if s.pool == nil {
		return knowledge.AccessDetails{}, false
	}
	prop, err := s.getProperty(ctx, tenantID, propertyID)
	if err != nil || prop == nil || prop.ArchivedAt != nil {
		return knowledge.AccessDetails{}, false
	}
	// Fallback without a mode-aware knowledge service: never release a stored
	// code for none or phone_last4 modes (fail closed).
	doorCode := prop.DoorCode
	mode := prop.DoorCodeMode
	if mode == "" {
		mode = knowledge.DoorCodeModeFixed
	}
	if mode != knowledge.DoorCodeModeFixed {
		doorCode = ""
	}
	return knowledge.AccessDetails{
		DoorCode:           doorCode,
		DoorCodeMode:       mode,
		WifiName:           prop.WifiName,
		WifiPassword:       prop.WifiPassword,
		AccessInstructions: prop.AccessInstructions,
	}, true
}

func (s *Server) sandboxEval(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	results, err := s.ai.RunEval(r.Context(), ai.DefaultEvalCases())
	if err != nil {
		s.writeInternalError(w, r, "web: sandbox eval", err)
		return
	}
	data := s.sandboxData(r, p)
	data.EvalResults = results
	if isHTMX(r) {
		s.renderPartial(w, r, "sandbox_eval", data)
		return
	}
	s.renderDashboard(w, r, "sandbox.html", data)
}

// sandboxSimulate moves the thread simulator out of the inbox workflow.
// It takes a conversation plus a guest message and queues the draft job,
// then sends the host to the thread.
func (s *Server) sandboxSimulate(w http.ResponseWriter, r *http.Request) {
	p := s.requirePrincipal(w, r)
	if p == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	convID, err := uuid.Parse(strings.TrimSpace(r.FormValue("conversation_id")))
	if err != nil {
		http.Error(w, "conversation is required", http.StatusBadRequest)
		return
	}
	body := strings.TrimSpace(r.FormValue("message"))
	if body == "" {
		body = strings.TrimSpace(r.FormValue("body"))
	}
	if body == "" {
		http.Error(w, "message is required", http.StatusBadRequest)
		return
	}
	lang := validLanguage(r.FormValue("language"))
	if _, err := s.messaging.SimulateGuestMessage(r.Context(), p.TenantID, convID, body, lang); err != nil {
		s.writeActionError(w, r, "web: sandbox simulate", err)
		return
	}
	http.Redirect(w, r, "/inbox/"+convID.String(), http.StatusSeeOther)
}
