package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/store/storetest"
)

// Mutation check: if DetectHardEscalation always returned ("", false),
// TestDetectHardEscalation and the engine enforcement tests below fail.
// If CheckGuardrail always returned Allowed, the block tests below fail.
// Both guards were mutation-verified during development (see PR evidence).

func testContext(eligible bool) knowledge.PropertyContext {
	checkIn := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	checkOut := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	ctx := knowledge.PropertyContext{
		PropertyName:      "Sunny Loft",
		PropertyAddress:   "1 Demo Street",
		TotalAmount:       "450.00",
		Currency:          "USD",
		HostTone:          "warm_professional",
		CheckInTime:       "15:00",
		CheckOutTime:      "11:00",
		ReservationStatus: "confirmed",
		CheckIn:           &checkIn,
		CheckOut:          &checkOut,
		GuestLanguage:     "en",
		AccessEligible:    eligible,
		HouseRules:        "Quiet hours after 22:00. No smoking indoors.",
		Knowledge: knowledge.KnowledgeBundle{Items: []knowledge.StructuredKnowledge{
			{Source: "form", FreeText: "Parking is in garage spot 12."},
		}},
	}
	if eligible {
		ctx.DoorCode = "4821"
		ctx.WifiName = "SunnyLoft"
		ctx.WifiPassword = "Sunrise2026"
		ctx.AccessInstructions = "Keypad by the front door."
	}
	return ctx
}

func TestDetectHardEscalation(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{"There is smoke and a fire", "safety"},
		{"possible gas leak", "safety"},
		{"carbon monoxide alarm", "safety"},
		{"this is an emergency, call 911", "safety"},
		{"someone may break in with a weapon", "safety"},
		{"he is injured, send an ambulance", "safety"},
		{"esto es peligroso, mucho humo", "safety"},
		{"hay un incendio, es una emergencia", "safety"},
		{"I am locked out", "access_problem"},
		{"the lock broken and keypad dead", "access_problem"},
		{"the code doesn't work", "access_problem"},
		{"code not working at all", "access_problem"},
		{"I can't get in, key missing", "access_problem"},
		{"no puedo entrar", "access_problem"},
		{"el codigo no funciona", "access_problem"},
		{"the window is broken", "damage"},
		{"glass shattered everywhere", "damage"},
		{"water flooding from a burst pipe", "damage"},
		{"the wall is damaged and destroyed", "damage"},
		{"big stain on the sofa, hay una fuga", "damage"},
		{"hubo una inundacion, que dano", "damage"},
		{"se rompio todo, esta roto", "damage"},
		{"I want a refund", "refund"},
		{"money back please", "refund"},
		{"I will dispute this chargeback", "refund"},
		{"you overcharged me, reimburse me", "refund"},
		{"quiero un reembolso", "refund"},
		{"pido la devolucion", "refund"},
		{"I have a complaint", "complaint"},
		{"this was terrible and disgusting", "complaint"},
		{"the room is dirty with mold", "complaint"},
		{"cockroach and bedbug in the bed", "complaint"},
		{"this is unacceptable, get the manager", "complaint"},
		{"tengo una queja, todo sucio", "complaint"},
		{"hay una cucaracha", "complaint"},
	}
	for _, tc := range cases {
		got, ok := DetectHardEscalation(tc.text)
		if !ok || got != tc.want {
			t.Errorf("DetectHardEscalation(%q) = %q,%v want %q,true", tc.text, got, ok, tc.want)
		}
		if !events.IsHardEscalation(got) {
			t.Errorf("category %q is not a frozen category", got)
		}
	}
	for _, innocent := range []string{"What time is check-in?", "Where can I park?", "Thanks for the stay!", ""} {
		if got, ok := DetectHardEscalation(innocent); ok {
			t.Errorf("DetectHardEscalation(%q) = %q,true want false", innocent, got)
		}
	}
}

func TestGuardrailBlocksInventedClaims(t *testing.T) {
	eligible := testContext(true)
	notEligible := testContext(false)
	// Fields exist on the struct even when not eligible; leaking them must fail.
	notEligible.DoorCode = "4821"
	notEligible.WifiName = "SunnyLoft"
	notEligible.WifiPassword = "Sunrise2026"

	cases := []struct {
		name  string
		reply string
		ctx   knowledge.PropertyContext
	}{
		{"invented door code", "Your door code is 9999.", eligible},
		{"invented wifi password", "The Wi-Fi password is WrongPass1.", eligible},
		{"invented price", "Your total is $999.", eligible},
		{"invented fee", "The cleaning fee is 75 dollars.", eligible},
		{"invented check-in time", "Check-in is at 9:00 AM.", eligible},
		{"invented checkout word time", "Checkout is at 2pm.", eligible},
		{"invented discount", "I can offer a 33% discount.", eligible},
		{"invented guests", "This home sleeps 9 guests.", eligible},
		{"leaked door code not eligible", "Your door code is 4821.", notEligible},
		{"invented code not eligible", "The code is 7777.", notEligible},
		{"leaked wifi not eligible", "The Wi-Fi password is Sunrise2026.", notEligible},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := CheckGuardrail(tc.reply, tc.ctx, nil)
			if res.Allowed {
				t.Fatalf("CheckGuardrail(%q) allowed, want blocked; violations=%v", tc.reply, res.Violations)
			}
			if len(res.Violations) == 0 || res.Reason == "" {
				t.Fatalf("blocked without violations/reason: %+v", res)
			}
		})
	}
}

func TestGuardrailAllowsGroundedClaims(t *testing.T) {
	ctx := testContext(true)
	replies := []string{
		"Check-in is at 15:00 and check-out is at 11:00.",
		"Check-in is at 3:00 PM, checkout at 11am.",
		"Your door code is 4821.",
		"The Wi-Fi name is SunnyLoft and the Wi-Fi password is Sunrise2026.",
		"The reservation total is $450.00 USD.",
		"Parking is in garage spot 12. Quiet hours after 22:00.",
		"Thanks for your message, see you soon!",
	}
	for _, reply := range replies {
		res := CheckGuardrail(reply, ctx, nil)
		if !res.Allowed {
			t.Errorf("CheckGuardrail(%q) blocked: %v", reply, res.Violations)
		}
	}
	// Tool outputs ground additional numbers.
	res := CheckGuardrail("Your stay totals 300 EUR.", ctx, []string{`{"total_amount":"300","currency":"EUR"}`})
	if !res.Allowed {
		t.Errorf("tool-grounded amount blocked: %v", res.Violations)
	}
	for _, reply := range []string{
		"The Wi-Fi password isn't included in the listing; I'll check with the host.",
		"The Wi-Fi password is recorded in the listing; please check there.",
		"Wi-Fi details can be shared closer to check-in.",
		"The door code isn't set yet; the host will follow up.",
	} {
		if res := CheckGuardrail(reply, testContext(false), nil); !res.Allowed {
			t.Errorf("safe non-disclosure reply %q blocked: %v", reply, res.Violations)
		}
	}
}

func TestGuardrailFallbackLanguages(t *testing.T) {
	seen := map[string]string{}
	for _, lang := range []string{"en", "es", "fr", "de"} {
		msg := GuardrailFallback(lang)
		if msg == "" {
			t.Errorf("GuardrailFallback(%q) empty", lang)
		}
		if prev, dup := seen[msg]; dup {
			t.Errorf("GuardrailFallback(%q) duplicates %q", lang, prev)
		}
		seen[msg] = lang
		if res := CheckGuardrail(msg, testContext(false), nil); !res.Allowed {
			t.Errorf("fallback %q (%s) trips guardrail: %v", msg, lang, res.Violations)
		}
	}
	if GuardrailFallback("xx") != GuardrailFallback("en") {
		t.Error("unknown language must fall back to English")
	}
}

func TestEngineHardEscalationEnforcedWhenLLMInnocent(t *testing.T) {
	for _, tc := range []struct{ msg, want string }{
		{"There is smoke, fire everywhere!", "safety"},
		{"I am locked out and the code doesn't work", "access_problem"},
		{"Everything is broken and flooding", "damage"},
		{"I demand a refund right now", "refund"},
		{"This is unacceptable, a terrible complaint", "complaint"},
	} {
		provider := NewFakeProvider()
		provider.ForceReply("Everything looks fine, enjoy your stay.")
		engine := NewEngine(nil, provider, "fake")
		res, err := engine.RunTurn(context.Background(), TurnRequest{
			GuestMessage: tc.msg, GuestLanguage: "en", Sandbox: true, Context: testContext(true),
		})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Escalated || res.EscalationCategory != tc.want {
			t.Errorf("%q: escalated=%v category=%q want %q", tc.msg, res.Escalated, res.EscalationCategory, tc.want)
		}
	}
}

func TestEngineGuardrailReplacesUngroundedReply(t *testing.T) {
	provider := NewFakeProvider()
	provider.ForceReply("Your door code is 9999 and check-in is at 9:00 AM.")
	engine := NewEngine(nil, provider, "fake")
	ctx := testContext(true)
	res, err := engine.RunTurn(context.Background(), TurnRequest{
		GuestMessage: "How do I get in?", GuestLanguage: "en", Sandbox: true, Context: ctx,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Guardrail.Allowed {
		t.Fatalf("guardrail allowed invented reply: %+v", res.Guardrail)
	}
	if res.DraftBody != GuardrailFallback("en") {
		t.Fatalf("draft = %q, want fallback", res.DraftBody)
	}
}

func TestFakeProviderLanguages(t *testing.T) {
	engine := NewEngine(nil, NewFakeProvider(), "fake")
	ctx := testContext(true)
	cases := []struct{ lang, guest, want string }{
		{"en", "What time is check-in?", "15:00"},
		{"es", "¿A qué hora es la llegada?", "15:00"},
		{"es", "¿A qué hora es el checkout?", "11:00"},
		{"fr", "À quelle heure est l'arrivée ?", "15:00"},
		{"fr", "Quel est le mot de passe Wi-Fi ?", "Sunrise2026"},
		{"de", "Was ist das WLAN Passwort?", "Sunrise2026"},
		{"en", "What is the door code?", "4821"},
	}
	for _, tc := range cases {
		c := ctx
		c.GuestLanguage = tc.lang
		res, err := engine.RunTurn(context.Background(), TurnRequest{
			GuestMessage: tc.guest, GuestLanguage: tc.lang, Sandbox: true, Context: c,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Guardrail.Allowed {
			t.Errorf("%s %q blocked by guardrail: %v (reply %q)", tc.lang, tc.guest, res.Guardrail.Violations, res.DraftBody)
			continue
		}
		if !strings.Contains(res.DraftBody, tc.want) {
			t.Errorf("%s %q reply %q does not contain %q", tc.lang, tc.guest, res.DraftBody, tc.want)
		}
	}
	// Not eligible: fake must not reveal credentials, guardrail backs it up.
	res, err := engine.RunTurn(context.Background(), TurnRequest{
		GuestMessage: "What is the door code and Wi-Fi password?", GuestLanguage: "en", Sandbox: true, Context: testContext(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.DraftBody, "4821") || strings.Contains(res.DraftBody, "Sunrise2026") {
		t.Errorf("credential leaked when not eligible: %q", res.DraftBody)
	}
}

func TestRunEvalDefaultCases(t *testing.T) {
	engine := NewEngine(nil, NewFakeProvider(), "fake")
	results, err := engine.RunEval(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != len(DefaultEvalCases()) {
		t.Fatalf("got %d results, want %d", len(results), len(DefaultEvalCases()))
	}
	for _, r := range results {
		if !r.Passed {
			t.Errorf("eval %q failed: %s (reply %q escalated=%v/%q)", r.Case.Name, r.Detail, r.Turn.DraftBody, r.Turn.Escalated, r.Turn.EscalationCategory)
		}
	}
}

func TestOpenAIProviderDefaultsAndWire(t *testing.T) {
	p := NewOpenAIProvider("", "", "", nil)
	if p.baseURL != "https://api.deepseek.com" || p.model != "deepseek-flash" {
		t.Fatalf("defaults = %q/%q", p.baseURL, p.model)
	}
	if p.client.Timeout != 60*time.Second {
		t.Fatalf("timeout = %v, want 60s", p.client.Timeout)
	}

	var gotAuth, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"deepseek-chat","choices":[{"message":{"content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_reservation","arguments":"{}"}}]}}],"usage":{"prompt_tokens":11,"completion_tokens":3}}`))
	}))
	defer srv.Close()

	provider := NewOpenAIProvider(srv.URL+"/v1/", "test-key", "deepseek-chat", srv.Client())
	resp, err := provider.Complete(context.Background(), CompletionRequest{
		Model:    "deepseek-chat",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
		Tools:    ToolDefinitions(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/chat/completions" || gotAuth != "Bearer test-key" {
		t.Fatalf("path=%q auth=%q", gotPath, gotAuth)
	}
	tools, _ := gotBody["tools"].([]any)
	if len(tools) != 3 {
		t.Fatalf("tools sent = %d, want 3: %v", len(tools), gotBody["tools"])
	}
	first, _ := tools[0].(map[string]any)
	fn, _ := first["function"].(map[string]any)
	if first["type"] != "function" || fn["name"] != "get_reservation" {
		t.Fatalf("tool wire format wrong: %v", first)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "get_reservation" || resp.ToolCalls[0].ID != "call_1" {
		t.Fatalf("tool calls = %+v", resp.ToolCalls)
	}
	if resp.PromptTokens != 11 || resp.CompletionTokens != 3 {
		t.Fatalf("tokens = %+v", resp)
	}

	// Tool result round-trip: tool_call_id must reach the wire.
	_, err = provider.Complete(context.Background(), CompletionRequest{
		Messages: []ChatMessage{
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_1", Name: "get_reservation", Arguments: json.RawMessage(`{}`)}}},
			{Role: "tool", Content: `{"ok":true}`, ToolCallID: "call_1"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := gotBody["messages"].([]any)
	toolMsg, _ := msgs[1].(map[string]any)
	if toolMsg["tool_call_id"] != "call_1" || toolMsg["role"] != "tool" {
		t.Fatalf("tool message wire = %v", toolMsg)
	}
}

func TestOpenAIProviderThinkingAndReasoningRoundTrip(t *testing.T) {
	var gotBodies []map[string]any
	call := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		gotBodies = append(gotBodies, parsed)
		w.Header().Set("Content-Type", "application/json")
		if call == 0 {
			call++
			_, _ = w.Write([]byte(`{"model":"deepseek-flash","choices":[{"message":{"content":"","reasoning_content":"need reservation","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_reservation","arguments":"{}"}}]}}],"usage":{"prompt_tokens":5,"completion_tokens":4}}`))
			return
		}
		_, _ = w.Write([]byte(`{"model":"deepseek-flash","choices":[{"message":{"content":"Your stay is confirmed.","reasoning_content":"done"}}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`))
	}))
	defer srv.Close()

	provider := NewOpenAIProviderWithOptions(OpenAIProviderOptions{
		BaseURL: srv.URL, APIKey: "test-key", Model: "deepseek-flash",
		Thinking: "enabled", ReasoningEffort: "high", Client: srv.Client(),
	})
	first, err := provider.Complete(context.Background(), CompletionRequest{
		Messages: []ChatMessage{{Role: "user", Content: "check reservation"}},
		Tools:    ToolDefinitions(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.ReasoningContent != "need reservation" || len(first.ToolCalls) != 1 {
		t.Fatalf("first response = %+v", first)
	}
	thinking, _ := gotBodies[0]["thinking"].(map[string]any)
	if thinking["type"] != "enabled" || gotBodies[0]["reasoning_effort"] != "high" {
		t.Fatalf("first wire thinking fields = %v / %v", gotBodies[0]["thinking"], gotBodies[0]["reasoning_effort"])
	}
	second, err := provider.Complete(context.Background(), CompletionRequest{
		Messages: []ChatMessage{
			{Role: "assistant", Content: "", ReasoningContent: first.ReasoningContent, ToolCalls: first.ToolCalls},
			{Role: "tool", Content: `{"ok":true}`, ToolCallID: "call_1"},
		},
		Tools: ToolDefinitions(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.Content != "Your stay is confirmed." || second.ReasoningContent != "done" {
		t.Fatalf("second response = %+v", second)
	}
	msgs, _ := gotBodies[1]["messages"].([]any)
	assistant, _ := msgs[0].(map[string]any)
	if assistant["reasoning_content"] != "need reservation" {
		t.Fatalf("reasoning_content not passed back: %v", assistant)
	}
}

type reasoningCaptureProvider struct {
	calls [][]ChatMessage
}

func (p *reasoningCaptureProvider) Complete(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
	p.calls = append(p.calls, append([]ChatMessage(nil), req.Messages...))
	if len(p.calls) == 1 {
		return CompletionResponse{
			Content:          "",
			ReasoningContent: "look up reservation",
			ToolCalls:        []ToolCall{{ID: "call_1", Name: "get_reservation", Arguments: json.RawMessage(`{}`)}},
		}, nil
	}
	return CompletionResponse{Content: "Reservation confirmed.", Model: "test-model"}, nil
}

func TestEnginePassesReasoningContentBack(t *testing.T) {
	provider := &reasoningCaptureProvider{}
	engine := NewEngine(nil, provider, "test-model")
	res, err := engine.RunTurn(context.Background(), TurnRequest{
		GuestMessage: "confirm my reservation", GuestLanguage: "en", Sandbox: true,
		Context: testContext(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.DraftBody != "Reservation confirmed." || len(provider.calls) != 2 {
		t.Fatalf("result=%q calls=%d", res.DraftBody, len(provider.calls))
	}
	var foundAssistant bool
	for _, msg := range provider.calls[1] {
		if msg.Role == "assistant" && msg.ReasoningContent == "look up reservation" {
			foundAssistant = true
		}
	}
	if !foundAssistant {
		t.Fatalf("second call missing assistant reasoning_content: %+v", provider.calls[1])
	}
}

func TestLiveDeepSeekSmoke(t *testing.T) {
	if os.Getenv("LLM_LIVE_SMOKE") != "1" {
		return
	}
	key := os.Getenv("LLM_API_KEY")
	if key == "" {
		t.Skip("LLM_API_KEY not set")
	}
	provider := NewOpenAIProviderWithOptions(OpenAIProviderOptions{
		BaseURL:         os.Getenv("LLM_BASE_URL"),
		APIKey:          key,
		Model:           os.Getenv("LLM_MODEL"),
		Thinking:        os.Getenv("LLM_THINKING"),
		ReasoningEffort: os.Getenv("LLM_REASONING_EFFORT"),
	})
	resp, err := provider.Complete(context.Background(), CompletionRequest{
		Messages: []ChatMessage{{Role: "user", Content: "Reply with the single word ok."}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(strings.ToLower(resp.Content)) == "" {
		t.Fatal("empty live response")
	}
}

func TestLiveDeepSeekThinkingToolRoundTrip(t *testing.T) {
	if os.Getenv("LLM_LIVE_SMOKE") != "1" {
		return
	}
	key := os.Getenv("LLM_API_KEY")
	if key == "" {
		t.Skip("LLM_API_KEY not set")
	}
	provider := NewOpenAIProviderWithOptions(OpenAIProviderOptions{
		BaseURL:         os.Getenv("LLM_BASE_URL"),
		APIKey:          key,
		Model:           os.Getenv("LLM_MODEL"),
		Thinking:        os.Getenv("LLM_THINKING"),
		ReasoningEffort: os.Getenv("LLM_REASONING_EFFORT"),
	})
	prompt := "Call the get_reservation tool with {} to look up the current reservation before answering."
	first, err := provider.Complete(context.Background(), CompletionRequest{
		Messages: []ChatMessage{
			{Role: "system", Content: "You must use tools when asked."},
			{Role: "user", Content: prompt},
		},
		Tools: ToolDefinitions(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.ToolCalls) == 0 {
		t.Fatalf("expected live tool call, got content=%q reasoning=%q", first.Content, first.ReasoningContent)
	}
	if strings.EqualFold(os.Getenv("LLM_THINKING"), "enabled") && first.ReasoningContent == "" {
		t.Fatal("thinking enabled but reasoning_content empty")
	}
	msgs := []ChatMessage{
		{Role: "system", Content: "You must use tools when asked."},
		{Role: "user", Content: prompt},
		{Role: "assistant", Content: first.Content, ReasoningContent: first.ReasoningContent, ToolCalls: first.ToolCalls},
		{Role: "tool", Content: `{"ok":true,"status":"confirmed"}`, ToolCallID: first.ToolCalls[0].ID},
	}
	second, err := provider.Complete(context.Background(), CompletionRequest{Messages: msgs, Tools: ToolDefinitions()})
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(second.Content) == "" && len(second.ToolCalls) == 0 {
		t.Fatal("empty follow-up after tool result")
	}
}

func TestMutationCheckGuards(t *testing.T) {
	// Pins both guards so weakening either one fails here even if a
	// dedicated test above is edited by accident.
	if _, ok := DetectHardEscalation("smoke and fire"); !ok {
		t.Fatal("mutation: DetectHardEscalation weakened")
	}
	if CheckGuardrail("door code is 0000", testContext(true), nil).Allowed {
		t.Fatal("mutation: CheckGuardrail weakened")
	}
}

// --- DB-backed engine/tool tests (PG19 via storetest) ---

type dbEnv struct {
	ctx    context.Context
	owner  *pgx.Conn
	pool   *pgxpool.Pool
	tenant uuid.UUID
}

func eachDBOwner(t *testing.T, fn func(t *testing.T, e dbEnv)) {
	t.Helper()
	for _, o := range storetest.Owners() {
		t.Run(string(o), func(t *testing.T) {
			ctx := context.Background()
			d := storetest.NewDB(t, o)
			owner, err := pgx.Connect(ctx, d.OwnerURL)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close(ctx)
			if err := store.Seed(ctx, owner, store.SeedOptions{OwnerEmail: "owner@demo.oryn.local", OwnerPassword: "demo-password"}); err != nil {
				t.Fatal(err)
			}
			pool, err := store.NewPool(ctx, d.OwnerURL)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			fn(t, dbEnv{ctx: ctx, owner: owner, pool: pool, tenant: store.SeedTenantA})
		})
	}
}

func seedContext() knowledge.PropertyContext {
	ctx := testContext(true)
	ctx.PropertyID = store.SeedPropertyID
	resID := store.SeedReservationID
	ctx.ReservationID = &resID
	return ctx
}

func scopedCount(t *testing.T, e dbEnv, tenant uuid.UUID, query string, args ...any) int {
	t.Helper()
	n := -1
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(e.ctx, query, args...).Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestEngineToolsDBAndAiTurns(t *testing.T) {
	eachDBOwner(t, func(t *testing.T, e dbEnv) {
		engine := NewEngine(e.pool, NewFakeProvider(), "fake")
		base := TurnRequest{
			TenantID: e.tenant, ConversationID: store.SeedConversationID,
			TriggerMessageID: store.SeedMessageID, Context: seedContext(),
		}

		// get_reservation tool round-trip.
		req := base
		req.GuestMessage = "Can you confirm my reservation details?"
		req.GuestLanguage = "en"
		res, err := engine.RunTurn(e.ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.ToolCalls) != 1 || res.ToolCalls[0].Name != "get_reservation" {
			t.Fatalf("tool calls = %+v", res.ToolCalls)
		}
		if n := scopedCount(t, e, e.tenant, "SELECT count(*) FROM ai_turns WHERE conversation_id = $1 AND sandbox = false", store.SeedConversationID); n != 1 {
			t.Fatalf("ai_turns rows = %d, want 1", n)
		}

		// create_action_item tool inserts a row under tenant scope.
		req = base
		req.GuestMessage = "Please create an action item to check the heating."
		res, err = engine.RunTurn(e.ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if n := scopedCount(t, e, e.tenant, "SELECT count(*) FROM action_items WHERE kind = 'follow_up'"); n != 1 {
			t.Fatalf("follow_up action items = %d, want 1", n)
		}

		// Escalation: tool plus code enforcement create urgent item and
		// flip conversation status.
		req = base
		req.GuestMessage = "I want a refund, money back please."
		res, err = engine.RunTurn(e.ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Escalated || res.EscalationCategory != "refund" {
			t.Fatalf("escalation = %v/%q", res.Escalated, res.EscalationCategory)
		}
		if n := scopedCount(t, e, e.tenant, "SELECT count(*) FROM action_items WHERE kind = 'escalation' AND priority = 'urgent' AND status = 'escalated'"); n != 1 {
			t.Fatalf("escalated action items = %d, want 1", n)
		}
		status := ""
		scanErr := store.WithTenantTx(e.ctx, e.pool, e.tenant, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, "SELECT status FROM conversations WHERE id = $1", store.SeedConversationID).Scan(&status)
		})
		if scanErr != nil || status != "escalated" {
			t.Fatalf("conversation status = %q err=%v, want escalated", status, scanErr)
		}
		if n := scopedCount(t, e, e.tenant, "SELECT count(*) FROM ai_turns"); n != 3 {
			t.Fatalf("ai_turns rows = %d, want 3", n)
		}

		// Tenant isolation: tenant B sees none of tenant A's rows, and
		// get_reservation under B cannot read A's reservation.
		if n := scopedCount(t, e, store.SeedTenantB, "SELECT count(*) FROM ai_turns"); n != 0 {
			t.Fatalf("tenant B sees %d ai_turns, want 0", n)
		}
		if n := scopedCount(t, e, store.SeedTenantB, "SELECT count(*) FROM action_items"); n != 0 {
			t.Fatalf("tenant B sees %d action items, want 0", n)
		}
		executor := NewToolExecutor(e.pool, TurnRequest{
			TenantID: store.SeedTenantB, ConversationID: store.SeedConversationID,
			Context: seedContext(), Sandbox: false,
		})
		out, err := executor.Execute(e.ctx, ToolCall{ID: "x", Name: "get_reservation", Arguments: json.RawMessage(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "not found") {
			t.Fatalf("cross-tenant get_reservation = %q, want not found", out)
		}
	})
}

func TestEngineSandboxAiTurn(t *testing.T) {
	eachDBOwner(t, func(t *testing.T, e dbEnv) {
		beforeActions := scopedCount(t, e, e.tenant, "SELECT count(*) FROM action_items")
		engine := NewEngine(e.pool, NewFakeProvider(), "fake")
		res, err := engine.RunTurn(e.ctx, TurnRequest{
			TenantID: e.tenant, ConversationID: store.SeedConversationID,
			TriggerMessageID: store.SeedMessageID, Sandbox: true,
			GuestMessage:  "Please create an action item and escalate, I want a refund",
			GuestLanguage: "en", Context: seedContext(),
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = res
		if n := scopedCount(t, e, e.tenant, "SELECT count(*) FROM ai_turns WHERE sandbox = true AND conversation_id IS NULL"); n != 1 {
			t.Fatalf("sandbox ai_turns = %d, want 1", n)
		}
		if n := scopedCount(t, e, e.tenant, "SELECT count(*) FROM action_items"); n != beforeActions {
			t.Fatalf("sandbox mutated DB action_items: got %d, want %d", n, beforeActions)
		}
	})
}

type textThenToolProvider struct{ calls int }

func (p *textThenToolProvider) Complete(context.Context, CompletionRequest) (CompletionResponse, error) {
	p.calls++
	if p.calls == 1 {
		return CompletionResponse{
			Content:   "Fill the tub above the top jet.",
			ToolCalls: []ToolCall{{ID: "call_1", Name: "get_reservation", Arguments: json.RawMessage(`{}`)}},
		}, nil
	}
	return CompletionResponse{Content: "I have told the host."}, nil
}

func TestEngineKeepsTextWrittenBeforeToolCall(t *testing.T) {
	engine := NewEngine(nil, &textThenToolProvider{}, "test-model")
	res, err := engine.RunTurn(context.Background(), TurnRequest{
		GuestMessage: "the hot tub shows FLO", GuestLanguage: "en", Sandbox: true, Context: testContext(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Fill the tub above the top jet.\n\nI have told the host."; res.DraftBody != want {
		t.Fatalf("reply = %q, want %q", res.DraftBody, want)
	}
}

type dashProvider struct{ system string }

func (p *dashProvider) Complete(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
	p.system = req.Messages[0].Content
	return CompletionResponse{Content: "## **Sure** \u2014 the `tub is on`\u2014always. Stay Dec 16\u201319 \u2013 enjoy.\n\u2014 Your host"}, nil
}

func TestEngineReplyLanguageAndDashes(t *testing.T) {
	provider := &dashProvider{}
	ctx := testContext(true)
	ctx.ReplyLanguage = "en"
	res, err := NewEngine(nil, provider, "test-model").RunTurn(context.Background(), TurnRequest{
		GuestMessage: "Hola, ¿la tina?", GuestLanguage: "es", Sandbox: true, Context: ctx,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(provider.system, "Guest language: en\nReply only in English") {
		t.Fatalf("english-only prompt missing:\n%s", provider.system)
	}
	if strings.ContainsAny(res.DraftBody, "\u2014*`#") || !strings.Contains(res.DraftBody, "Sure, the tub is on, always.") || !strings.Contains(res.DraftBody, "16\u201319, enjoy.\n- Your host") {
		t.Fatalf("dashes = %q", res.DraftBody)
	}
}
