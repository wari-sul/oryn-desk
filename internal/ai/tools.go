package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/store"
)

// ToolDefinitions returns the allowlisted tool schemas sent to providers.
func ToolDefinitions() []ToolDef {
	return []ToolDef{
		{
			Name:        "get_reservation",
			Description: "Read grounded details for the current reservation.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"reservation_id":{"type":"string"}},"additionalProperties":false}`),
		},
		{
			Name:        "create_action_item",
			Description: "Create a host action item for follow-up.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"kind":{"type":"string"},"title":{"type":"string"},"details":{"type":"string"},"priority":{"type":"string","enum":["low","normal","high","urgent"]}},"required":["kind","title"],"additionalProperties":false}`),
		},
		{
			Name:        "escalate",
			Description: "Escalate the conversation to a human host.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"category":{"type":"string","enum":["complaint","damage","refund","safety","access_problem"]},"reason":{"type":"string"},"details":{"type":"string"}},"required":["category"],"additionalProperties":false}`),
		},
	}
}

// ToolExecutor runs allowlisted tools. Sandbox mode never touches the DB.
type ToolExecutor struct {
	pool               *pgxpool.Pool
	req                TurnRequest
	ToolEscalated      bool
	EscalationCategory string
	DBEscalated        bool
}

func NewToolExecutor(pool *pgxpool.Pool, req TurnRequest) *ToolExecutor {
	return &ToolExecutor{pool: pool, req: req}
}

func (e *ToolExecutor) Execute(ctx context.Context, call ToolCall) (string, error) {
	switch call.Name {
	case "get_reservation":
		return e.getReservation(ctx, call)
	case "create_action_item":
		return e.createActionItem(ctx, call)
	case "escalate":
		return e.escalate(ctx, call)
	default:
		return "", fmt.Errorf("ai: unknown tool %q", call.Name)
	}
}

// EnsureEscalated creates the escalated action item if the escalate tool
// has not already done so (non-sandbox only).
func (e *ToolExecutor) EnsureEscalated(ctx context.Context, category, reason string) (string, error) {
	if e.ToolEscalated && e.DBEscalated && e.EscalationCategory == category {
		return `{"ok":true,"already_escalated":true}`, nil
	}
	if e.req.Sandbox || e.pool == nil {
		e.ToolEscalated = true
		if e.EscalationCategory == "" {
			e.EscalationCategory = category
		}
		return `{"ok":true,"sandbox":true,"escalated":true}`, nil
	}
	call := ToolCall{ID: "engine-escalate", Name: "escalate", Arguments: mustJSON(map[string]string{
		"category": category, "reason": reason,
	})}
	return e.escalate(ctx, call)
}

func (e *ToolExecutor) getReservation(ctx context.Context, _ ToolCall) (string, error) {
	if e.req.Sandbox || e.pool == nil {
		c := e.req.Context
		out := map[string]any{
			"ok": true, "sandbox": true, "status": c.ReservationStatus,
			"check_in_time": c.CheckInTime, "check_out_time": c.CheckOutTime,
			"total_amount": c.TotalAmount, "currency": c.Currency,
		}
		if strings.TrimSpace(c.Timezone) != "" {
			out["timezone"] = c.Timezone
		}
		if c.CheckIn != nil {
			out["check_in"] = formatInPropertyTZ(*c.CheckIn, c.Timezone)
		}
		if c.CheckOut != nil {
			out["check_out"] = formatInPropertyTZ(*c.CheckOut, c.Timezone)
		}
		return mustJSONString(out), nil
	}
	var output string
	err := store.WithTenantTx(ctx, e.pool, e.req.TenantID, func(tx pgx.Tx) error {
		var status, total, currency, checkInTime, checkOutTime, tz string
		var checkIn, checkOut *time.Time
		row := e.reservationRow(ctx, tx)
		if row == nil {
			output = `{"ok":false,"error":"reservation not found"}`
			return nil
		}
		if err := row.Scan(&status, &total, &currency, &checkInTime, &checkOutTime, &tz, &checkIn, &checkOut); err != nil {
			if err == pgx.ErrNoRows {
				output = `{"ok":false,"error":"reservation not found"}`
				return nil
			}
			return err
		}
		out := map[string]any{
			"ok": true, "status": status, "total_amount": total, "currency": currency,
			"check_in_time": checkInTime, "check_out_time": checkOutTime,
		}
		if strings.TrimSpace(tz) != "" {
			out["timezone"] = tz
		}
		if checkIn != nil {
			out["check_in"] = formatInPropertyTZ(*checkIn, tz)
		}
		if checkOut != nil {
			out["check_out"] = formatInPropertyTZ(*checkOut, tz)
		}
		output = mustJSONString(out)
		return nil
	})
	return output, err
}

func (e *ToolExecutor) reservationRow(ctx context.Context, tx pgx.Tx) pgx.Row {
	q := `SELECT r.status, r.total_amount::text, r.currency, p.check_in_time, p.check_out_time,
		p.timezone, r.check_in, r.check_out
		FROM reservations r JOIN properties p ON p.tenant_id = r.tenant_id AND p.id = r.property_id`
	if e.req.ConversationID != uuid.Nil {
		return tx.QueryRow(ctx, q+` JOIN conversations c ON c.tenant_id = r.tenant_id AND c.reservation_id = r.id WHERE c.id = $1`, e.req.ConversationID)
	}
	if e.req.Context.ReservationID != nil {
		return tx.QueryRow(ctx, q+` WHERE r.id = $1`, *e.req.Context.ReservationID)
	}
	return nil
}

func (e *ToolExecutor) createActionItem(ctx context.Context, call ToolCall) (string, error) {
	var args struct {
		Kind     string `json:"kind"`
		Title    string `json:"title"`
		Details  string `json:"details"`
		Priority string `json:"priority"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return "", fmt.Errorf("ai: bad create_action_item arguments: %w", err)
	}
	if args.Kind == "" {
		args.Kind = "follow_up"
	}
	if args.Title == "" {
		args.Title = "Follow up with guest"
	}
	switch args.Priority {
	case "low", "normal", "high", "urgent":
	default:
		args.Priority = "normal"
	}
	if e.req.Sandbox || e.pool == nil {
		return mustJSONString(map[string]any{"ok": true, "sandbox": true, "kind": args.Kind, "title": args.Title}), nil
	}
	var id uuid.UUID
	err := store.WithTenantTx(ctx, e.pool, e.req.TenantID, func(tx pgx.Tx) error {
		if err := acquireToolLock(ctx, tx, "action_item", e.req.TenantID.String(), e.req.ConversationID.String(),
			args.Kind, args.Title, args.Details, args.Priority); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT id FROM action_items
			WHERE tenant_id = $1
			  AND conversation_id IS NOT DISTINCT FROM $2
			  AND reservation_id IS NOT DISTINCT FROM $3
			  AND property_id IS NOT DISTINCT FROM $4
			  AND kind = $5 AND title = $6 AND details = $7 AND priority = $8
			  AND status = 'open'
			ORDER BY created_at ASC, id ASC LIMIT 1`,
			e.req.TenantID, nullableUUID(e.req.ConversationID), nullableUUIDPtr(e.req.Context.ReservationID),
			nullableUUID(e.req.Context.PropertyID), args.Kind, args.Title, args.Details, args.Priority).Scan(&id)
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO action_items
			(tenant_id, conversation_id, reservation_id, property_id, kind, title, details, priority, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'open') RETURNING id`,
			e.req.TenantID, nullableUUID(e.req.ConversationID), nullableUUIDPtr(e.req.Context.ReservationID),
			nullableUUID(e.req.Context.PropertyID), args.Kind, args.Title, args.Details, args.Priority).Scan(&id)
	})
	if err != nil {
		return "", err
	}
	return mustJSONString(map[string]any{"ok": true, "action_item_id": id.String(), "kind": args.Kind, "title": args.Title}), nil
}

func (e *ToolExecutor) escalate(ctx context.Context, call ToolCall) (string, error) {
	var args struct {
		Category string `json:"category"`
		Reason   string `json:"reason"`
		Details  string `json:"details"`
	}
	if len(call.Arguments) > 0 {
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return "", fmt.Errorf("ai: bad escalate arguments: %w", err)
		}
	}
	category := args.Category
	if !events.IsHardEscalation(category) {
		if detected, ok := DetectHardEscalation(e.req.GuestMessage); ok {
			category = detected
		} else {
			category = events.EscalationComplaint
		}
	}
	reason := args.Reason
	if reason == "" {
		reason = args.Details
	}
	if reason == "" {
		reason = "Guest message requires host attention."
	}
	e.ToolEscalated = true
	e.EscalationCategory = category
	if e.req.Sandbox || e.pool == nil {
		return mustJSONString(map[string]any{"ok": true, "sandbox": true, "escalated": true, "category": category}), nil
	}
	title := "Escalated: " + category
	err := store.WithTenantTx(ctx, e.pool, e.req.TenantID, func(tx pgx.Tx) error {
		if err := acquireToolLock(ctx, tx, "escalate", e.req.TenantID.String(), e.req.ConversationID.String(), nullableUUIDString(e.req.Context.PropertyID)); err != nil {
			return err
		}
		// Take the same per-conversation row lock the workflow final
		// write uses, so this check-then-insert cannot duplicate an
		// escalation item against a concurrent final write.
		if e.req.ConversationID != uuid.Nil {
			var lockedID uuid.UUID
			lerr := tx.QueryRow(ctx, `SELECT id FROM conversations WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
				e.req.TenantID, e.req.ConversationID).Scan(&lockedID)
			if lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
				return lerr
			}
		}
		var existing uuid.UUID
		var err error
		// Reuse only an item for the same category. Category is stored in
		// the title ("Escalated: <cat>") by this path and in details by the
		// workflow path; legacy rows with neither encoding keep matching.
		sameCategory := `AND (details = $3 OR title = 'Escalated: ' || $3
			OR (details = '' AND title NOT LIKE 'Escalated: %'))`
		if e.req.ConversationID != uuid.Nil {
			err = tx.QueryRow(ctx, `SELECT id FROM action_items
				WHERE tenant_id = $1 AND conversation_id = $2
				  AND kind IN ('escalated', 'escalation', 'escalate')
				  AND status IN ('open', 'escalated') `+sameCategory+`
				ORDER BY created_at ASC, id ASC LIMIT 1`, e.req.TenantID, e.req.ConversationID, category).Scan(&existing)
		} else {
			err = tx.QueryRow(ctx, `SELECT id FROM action_items
				WHERE tenant_id = $1 AND conversation_id IS NULL
				  AND property_id IS NOT DISTINCT FROM $2
				  AND kind IN ('escalated', 'escalation', 'escalate')
				  AND status IN ('open', 'escalated')
				  AND (details = $3 OR title = 'Escalated: ' || $3
				    OR (details = '' AND title NOT LIKE 'Escalated: %'))
				ORDER BY created_at ASC, id ASC LIMIT 1`,
				e.req.TenantID, nullableUUID(e.req.Context.PropertyID), category).Scan(&existing)
		}
		switch {
		case err == nil:
		case errors.Is(err, pgx.ErrNoRows):
			if _, err := tx.Exec(ctx, `INSERT INTO action_items
				(tenant_id, conversation_id, reservation_id, property_id, kind, title, details, priority, status)
				VALUES ($1, $2, $3, $4, 'escalation', $5, $6, 'urgent', 'escalated')`,
				e.req.TenantID, nullableUUID(e.req.ConversationID), nullableUUIDPtr(e.req.Context.ReservationID),
				nullableUUID(e.req.Context.PropertyID), title, reason); err != nil {
				return err
			}
		default:
			return err
		}
		if e.req.ConversationID != uuid.Nil {
			if _, err := tx.Exec(ctx, `UPDATE conversations SET status = 'escalated'
				WHERE tenant_id = $1 AND id = $2`, e.req.TenantID, e.req.ConversationID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	e.DBEscalated = true
	return mustJSONString(map[string]any{"ok": true, "escalated": true, "category": category}), nil
}

func acquireToolLock(ctx context.Context, tx pgx.Tx, parts ...string) error {
	h := fnv.New64a()
	for _, part := range parts {
		_, _ = h.Write([]byte(part))
		_, _ = h.Write([]byte{0})
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(h.Sum64()))
	return err
}

func nullableUUID(u uuid.UUID) any {
	if u == uuid.Nil {
		return nil
	}
	return u
}

func nullableUUIDString(u uuid.UUID) string {
	if u == uuid.Nil {
		return ""
	}
	return u.String()
}

func nullableUUIDPtr(u *uuid.UUID) any {
	if u == nil || *u == uuid.Nil {
		return nil
	}
	return *u
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func mustJSONString(v any) string {
	return string(mustJSON(v))
}
