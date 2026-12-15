package ai

import (
	"context"
	"encoding/json"
	"fmt"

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
	if e.ToolEscalated && e.DBEscalated {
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
		if c.CheckIn != nil {
			out["check_in"] = c.CheckIn.Format("2006-01-02 15:04")
		}
		if c.CheckOut != nil {
			out["check_out"] = c.CheckOut.Format("2006-01-02 15:04")
		}
		return mustJSONString(out), nil
	}
	var output string
	err := store.WithTenantTx(ctx, e.pool, e.req.TenantID, func(tx pgx.Tx) error {
		var status, total, currency, checkInTime, checkOutTime string
		var checkIn, checkOut *string
		row := e.reservationRow(ctx, tx)
		if row == nil {
			output = `{"ok":false,"error":"reservation not found"}`
			return nil
		}
		if err := row.Scan(&status, &total, &currency, &checkInTime, &checkOutTime, &checkIn, &checkOut); err != nil {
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
		if checkIn != nil {
			out["check_in"] = *checkIn
		}
		if checkOut != nil {
			out["check_out"] = *checkOut
		}
		output = mustJSONString(out)
		return nil
	})
	return output, err
}

func (e *ToolExecutor) reservationRow(ctx context.Context, tx pgx.Tx) pgx.Row {
	q := `SELECT r.status, r.total_amount::text, r.currency, p.check_in_time, p.check_out_time,
		to_char(r.check_in AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI'), to_char(r.check_out AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI')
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
		if _, err := tx.Exec(ctx, `INSERT INTO action_items
			(tenant_id, conversation_id, reservation_id, property_id, kind, title, details, priority, status)
			VALUES ($1, $2, $3, $4, 'escalation', $5, $6, 'urgent', 'escalated')`,
			e.req.TenantID, nullableUUID(e.req.ConversationID), nullableUUIDPtr(e.req.Context.ReservationID),
			nullableUUID(e.req.Context.PropertyID), title, reason); err != nil {
			return err
		}
		if e.req.ConversationID != uuid.Nil {
			if _, err := tx.Exec(ctx, `UPDATE conversations SET status = 'escalated' WHERE id = $1`, e.req.ConversationID); err != nil {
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

func nullableUUID(u uuid.UUID) any {
	if u == uuid.Nil {
		return nil
	}
	return u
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
