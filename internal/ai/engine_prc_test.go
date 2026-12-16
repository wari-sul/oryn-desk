package ai

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/store"
)

type failingProvider struct{ calls int }

func (p *failingProvider) Complete(context.Context, CompletionRequest) (CompletionResponse, error) {
	p.calls++
	return CompletionResponse{}, errors.New("provider unavailable")
}

// A hard-escalation message must be persisted even when the LLM call fails.
func TestEngineEscalatesBeforeProviderError(t *testing.T) {
	eachDBOwner(t, func(t *testing.T, e dbEnv) {
		provider := &failingProvider{}
		engine := NewEngine(e.pool, provider, "fake")
		_, err := engine.RunTurn(e.ctx, TurnRequest{
			TenantID: e.tenant, ConversationID: store.SeedConversationID,
			TriggerMessageID: store.SeedMessageID,
			GuestMessage:     "I smell gas in the kitchen",
			GuestLanguage:    "en",
			Context:          seedContext(),
		})
		if err == nil {
			t.Fatal("RunTurn err = nil, want provider error")
		}
		if provider.calls != 1 {
			t.Errorf("provider calls = %d, want 1", provider.calls)
		}
		if n := scopedCount(t, e, e.tenant, `SELECT count(*) FROM action_items
			WHERE kind IN ('escalated', 'escalation', 'escalate')
			  AND priority = 'urgent' AND status = 'escalated'`); n != 1 {
			t.Errorf("escalation action items = %d, want 1", n)
		}
		status := ""
		err = store.WithTenantTx(e.ctx, e.pool, e.tenant, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT status FROM conversations WHERE id = $1`, store.SeedConversationID).Scan(&status)
		})
		if err != nil {
			t.Fatal(err)
		}
		if status != "escalated" {
			t.Errorf("conversation status = %q, want escalated", status)
		}
		if n := scopedCount(t, e, e.tenant, `SELECT count(*) FROM ai_turns`); n != 0 {
			t.Errorf("ai_turns = %d, want 0 for a failed turn", n)
		}
	})
}

// Sandbox turns keep their in-memory behavior: no DB escalation on failure.
func TestEngineSandboxProviderErrorDoesNotEscalate(t *testing.T) {
	eachDBOwner(t, func(t *testing.T, e dbEnv) {
		before := scopedCount(t, e, e.tenant, `SELECT count(*) FROM action_items`)
		engine := NewEngine(e.pool, &failingProvider{}, "fake")
		_, err := engine.RunTurn(e.ctx, TurnRequest{
			TenantID: e.tenant, ConversationID: store.SeedConversationID,
			TriggerMessageID: store.SeedMessageID, Sandbox: true,
			GuestMessage:  "I smell gas in the kitchen",
			GuestLanguage: "en",
			Context:       seedContext(),
		})
		if err == nil {
			t.Fatal("RunTurn err = nil, want provider error")
		}
		if n := scopedCount(t, e, e.tenant, `SELECT count(*) FROM action_items`); n != before {
			t.Errorf("action items = %d, want unchanged %d", n, before)
		}
		status := ""
		if err := store.WithTenantTx(e.ctx, e.pool, e.tenant, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT status FROM conversations WHERE id = $1`, store.SeedConversationID).Scan(&status)
		}); err != nil {
			t.Fatal(err)
		}
		if status == "escalated" {
			t.Error("sandbox turn escalated the conversation")
		}
	})
}
