package ai

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/store"
)

func TestToolSideEffectsDuplicateResistant(t *testing.T) {
	eachDBOwner(t, func(t *testing.T, e dbEnv) {
		req := TurnRequest{
			TenantID: e.tenant, ConversationID: store.SeedConversationID,
			TriggerMessageID: store.SeedMessageID, Context: seedContext(),
		}
		exec := NewToolExecutor(e.pool, req)

		createCall := ToolCall{
			ID: "create-1", Name: "create_action_item",
			Arguments: json.RawMessage(`{"kind":"follow_up","title":"Check heating","details":"Guest asked about heating.","priority":"high"}`),
		}
		out1, err := exec.Execute(e.ctx, createCall)
		if err != nil {
			t.Fatal(err)
		}
		out2, err := exec.Execute(e.ctx, createCall)
		if err != nil {
			t.Fatal(err)
		}
		var first, second struct {
			ActionItemID string `json:"action_item_id"`
		}
		if err := json.Unmarshal([]byte(out1), &first); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(out2), &second); err != nil {
			t.Fatal(err)
		}
		if first.ActionItemID == "" || first.ActionItemID != second.ActionItemID {
			t.Fatalf("action item ids = %q, %q, want same id", first.ActionItemID, second.ActionItemID)
		}
		if n := scopedCount(t, e, e.tenant, `SELECT count(*) FROM action_items WHERE kind = 'follow_up' AND title = 'Check heating'`); n != 1 {
			t.Fatalf("follow_up action items = %d, want 1", n)
		}

		escCall := ToolCall{
			ID: "esc-1", Name: "escalate",
			Arguments: json.RawMessage(`{"category":"refund","reason":"Guest requested a refund."}`),
		}
		if _, err := exec.Execute(e.ctx, escCall); err != nil {
			t.Fatal(err)
		}
		if _, err := exec.Execute(e.ctx, escCall); err != nil {
			t.Fatal(err)
		}
		if n := scopedCount(t, e, e.tenant, `SELECT count(*) FROM action_items WHERE kind = 'escalation' AND status = 'escalated'`); n != 1 {
			t.Fatalf("escalation action items = %d, want 1", n)
		}
		var status string
		err = store.WithTenantTx(e.ctx, e.pool, e.tenant, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT status FROM conversations WHERE id = $1`, store.SeedConversationID).Scan(&status)
		})
		if err != nil {
			t.Fatal(err)
		}
		if status != "escalated" {
			t.Fatalf("conversation status = %q, want escalated", status)
		}
	})
}
