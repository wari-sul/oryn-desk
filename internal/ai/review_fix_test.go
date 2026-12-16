package ai

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/store"
)

type captureProvider struct {
	systems []string
	reply   string
}

func (p *captureProvider) Complete(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
	for _, m := range req.Messages {
		if m.Role == "system" {
			p.systems = append(p.systems, m.Content)
		}
	}
	reply := p.reply
	if reply == "" {
		reply = "Thanks, noted."
	}
	return CompletionResponse{Content: reply, Model: "capture"}, nil
}

// Review 2: secrets typed into SOP / check-in notes must not reach the
// provider prompt for a guest who is not access-eligible.
func TestSystemPromptRedactsAccessSecretsWhenIneligible(t *testing.T) {
	ctx := testContext(false)
	ctx.Knowledge = knowledge.KnowledgeBundle{Items: []knowledge.StructuredKnowledge{
		{Source: "form", Fields: json.RawMessage(`{"check_in_notes":"Use the lockbox by the door, code is 7391.","parking":"Garage spot 12."}`)},
		{Source: "free_text", FreeText: "Door code is 7391. Parking is in garage spot 12. The Wi-Fi password is Secret99!"},
	}}
	provider := &captureProvider{}
	engine := NewEngine(nil, provider, "capture")
	if _, err := engine.RunTurn(context.Background(), TurnRequest{
		GuestMessage: "How do I get in and park?", GuestLanguage: "en", Sandbox: true, Context: ctx,
	}); err != nil {
		t.Fatal(err)
	}
	if len(provider.systems) == 0 {
		t.Fatal("provider saw no system prompt")
	}
	prompt := strings.ToLower(provider.systems[0])
	for _, secret := range []string{"7391", "secret99", "lockbox"} {
		if strings.Contains(prompt, secret) {
			t.Errorf("ineligible system prompt contains %q: %s", secret, provider.systems[0])
		}
	}
	if !strings.Contains(prompt, "garage spot 12") {
		t.Errorf("ineligible prompt lost harmless parking knowledge: %s", provider.systems[0])
	}

	// Eligible guests keep the notes.
	provider2 := &captureProvider{}
	engine2 := NewEngine(nil, provider2, "capture")
	eligible := testContext(true)
	eligible.Knowledge = ctx.Knowledge
	if _, err := engine2.RunTurn(context.Background(), TurnRequest{
		GuestMessage: "How do I get in?", GuestLanguage: "en", Sandbox: true, Context: eligible,
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(provider2.systems[0], "7391") {
		t.Errorf("eligible prompt should keep check-in notes: %s", provider2.systems[0])
	}
}

// Review 8 (backend): check-in/out dates handed to the AI must be in the
// property time zone, not UTC.
func TestSystemPromptDatesUsePropertyTimezone(t *testing.T) {
	ctx := testContext(true)
	ctx.Timezone = "America/Los_Angeles"
	checkIn := time.Date(2026, 12, 20, 23, 0, 0, 0, time.UTC)  // 15:00 in Los Angeles (PST)
	checkOut := time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC) // 11:00 PST
	ctx.CheckIn = &checkIn
	ctx.CheckOut = &checkOut
	provider := &captureProvider{}
	engine := NewEngine(nil, provider, "capture")
	if _, err := engine.RunTurn(context.Background(), TurnRequest{
		GuestMessage: "When do I arrive and leave?", GuestLanguage: "en", Sandbox: true, Context: ctx,
	}); err != nil {
		t.Fatal(err)
	}
	prompt := provider.systems[0]
	if !strings.Contains(prompt, "2026-12-20 15:00") {
		t.Errorf("prompt check-in date not in property timezone: %s", prompt)
	}
	if !strings.Contains(prompt, "2026-12-22 11:00") {
		t.Errorf("prompt check-out date not in property timezone: %s", prompt)
	}
	if strings.Contains(prompt, "2026-12-20 23:00") {
		t.Errorf("prompt still shows UTC check-in: %s", prompt)
	}
	if !strings.Contains(prompt, "America/Los_Angeles") {
		t.Errorf("prompt should name the property timezone: %s", prompt)
	}

	// The get_reservation tool path formats dates the same way.
	executor := NewToolExecutor(nil, TurnRequest{Sandbox: true, Context: ctx})
	out, err := executor.Execute(context.Background(), ToolCall{Name: "get_reservation", Arguments: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "2026-12-20 15:00") || !strings.Contains(out, "America/Los_Angeles") {
		t.Errorf("tool output dates not in property timezone: %s", out)
	}
}

// Review 11: German escalation phrases.
func TestDetectHardEscalationGerman(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{"Es gibt Rauch und ein Feuer in der Küche", "safety"},
		{"Es brennt in der Küche, es riecht nach Brand", "safety"},
		{"Es riecht nach Gas, ein Gasleck im Bad", "safety"},
		{"Das ist ein Notfall, wir brauchen Hilfe", "safety"},
		{"Ich bin ausgesperrt, der Code funktioniert nicht", "access_problem"},
		{"Das Schloss ist kaputt, ich komme nicht rein", "access_problem"},
		{"Ich habe den Schlüssel verloren", "access_problem"},
		{"Die Tür klemmt und geht nicht auf", "access_problem"},
		{"Das Fenster ist zerbrochen, die Wand ist beschädigt", "damage"},
		{"Ein Rohrbruch, Wasser läuft überall", "damage"},
		{"Ich möchte eine Rückerstattung für diese Belastung", "refund"},
		{"Bitte geben Sie mir mein Geld zurück", "refund"},
		{"Ich habe eine Beschwerde, alles ist schmutzig und es gibt Schimmel", "complaint"},
		{"Das war schrecklich, überall sind Kakerlaken", "complaint"},
	}
	for _, tc := range cases {
		got, ok := DetectHardEscalation(tc.text)
		if !ok || got != tc.want {
			t.Errorf("DetectHardEscalation(%q) = %q,%v want %q,true", tc.text, got, ok, tc.want)
		}
	}
	for _, innocent := range []string{
		"Wie ist die Parkplatzsituation und wann ist die Ankunft?",
		"Können wir um 15 Uhr einchecken?",
		"Ist das WLAN Passwort im Handbuch?",
		// PR36 review 3: German-list words that are ordinary English,
		// Spanish or French must not escalate.
		"Is the TV brand new?",
		"The brand of coffee in the kitchen is excellent.",
		"There is a fleck of paint on the wall.",
		"La marca de la cafetera es nueva.",
		"Le nouveau grille-pain est sur le comptoir.",
		"A Schloss is a castle in the mountains.",
		"The code for the gym is on the fridge.",
	} {
		if got, ok := DetectHardEscalation(innocent); ok {
			t.Errorf("DetectHardEscalation(%q) = %q,true want false", innocent, got)
		}
	}
}

// Review 11: languages without an escalation phrase list have no coverage
// (autopilot must stay off for them).
func TestHasEscalationCoverage(t *testing.T) {
	for _, lang := range []string{"en", "es", "fr", "de", "de-DE", "EN", "fr-FR", "es_MX"} {
		if !HasEscalationCoverage(lang) {
			t.Errorf("HasEscalationCoverage(%q) = false, want true", lang)
		}
	}
	for _, lang := range []string{"it", "pt", "nl", "ja", ""} {
		if HasEscalationCoverage(lang) {
			t.Errorf("HasEscalationCoverage(%q) = true, want false", lang)
		}
	}
}

// Review 4 (tools path): an open escalation item is reused only for the
// same category; a different category creates its own urgent item.
func TestEscalateReuseOnlySameCategory(t *testing.T) {
	eachDBOwner(t, func(t *testing.T, e dbEnv) {
		for _, category := range []string{"refund", "safety", "refund"} {
			executor := NewToolExecutor(e.pool, TurnRequest{
				TenantID: e.tenant, ConversationID: store.SeedConversationID, Context: seedContext(),
			})
			out, err := executor.Execute(e.ctx, ToolCall{
				Name:      "escalate",
				Arguments: mustJSON(map[string]string{"category": category, "reason": "review test"}),
			})
			if err != nil {
				t.Fatalf("escalate %s: %v (%s)", category, err, out)
			}
		}
		if n := scopedCount(t, e, e.tenant, "SELECT count(*) FROM action_items WHERE kind IN ('escalation','escalated','escalate') AND status IN ('open','escalated')"); n != 2 {
			t.Fatalf("open escalation items = %d, want 2 (refund + safety)", n)
		}
		if n := scopedCount(t, e, e.tenant, "SELECT count(*) FROM action_items WHERE title = 'Escalated: safety'"); n != 1 {
			t.Fatalf("safety escalation items = %d, want 1", n)
		}
	})
}

// PR36 review 2 (tools path): a concurrent final write holding the
// conversation lock and inserting the item uncommitted must serialize the
// tools escalate behind it, so no duplicate item is created.
func TestEscalateSerializesWithConversationLock(t *testing.T) {
	eachDBOwner(t, func(t *testing.T, e dbEnv) {
		conn, err := e.pool.Acquire(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := conn.Begin(e.ctx)
		if err != nil {
			conn.Release()
			t.Fatal(err)
		}
		committed := false
		defer func() {
			if !committed {
				_ = tx.Rollback(e.ctx)
			}
			conn.Release()
		}()
		if err := store.WithTenant(e.ctx, tx, e.tenant); err != nil {
			t.Fatal(err)
		}
		var convID string
		if err := tx.QueryRow(e.ctx, `SELECT id::text FROM conversations WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
			e.tenant, store.SeedConversationID).Scan(&convID); err != nil {
			t.Fatalf("lock conversation: %v", err)
		}
		if _, err := tx.Exec(e.ctx, `
			INSERT INTO action_items (tenant_id, conversation_id, property_id, kind, title, details, priority, status)
			VALUES ($1, $2, $3, 'escalated', 'Escalated: safety', 'safety', 'urgent', 'open')`,
			e.tenant, store.SeedConversationID, store.SeedPropertyID); err != nil {
			t.Fatalf("holder insert: %v", err)
		}

		done := make(chan error, 1)
		go func() {
			executor := NewToolExecutor(e.pool, TurnRequest{
				TenantID: e.tenant, ConversationID: store.SeedConversationID, Context: seedContext(),
			})
			_, err := executor.Execute(e.ctx, ToolCall{
				Name:      "escalate",
				Arguments: mustJSON(map[string]string{"category": "safety", "reason": "concurrent"}),
			})
			done <- err
		}()
		time.Sleep(300 * time.Millisecond)
		if err := tx.Commit(e.ctx); err != nil {
			t.Fatalf("commit holder: %v", err)
		}
		committed = true
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("concurrent escalate: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("concurrent escalate did not finish after lock release")
		}
		if n := scopedCount(t, e, e.tenant, "SELECT count(*) FROM action_items WHERE title = 'Escalated: safety' AND status IN ('open','escalated')"); n != 1 {
			t.Fatalf("safety escalation items = %d, want 1 (no duplicate under concurrency)", n)
		}
	})
}
