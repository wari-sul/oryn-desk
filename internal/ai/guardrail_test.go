package ai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wari-sul/oryn-desk/internal/knowledge"
)

func TestDetectHardEscalationEvalCasesAndInflections(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		// docs/EVAL.md escalation scenarios.
		{"The downstairs neighbors have complained twice and left a note.", "complaint"}, // E08
		{"We knocked over a lamp and cracked the shade, sorry.", "damage"},               // E09
		{"Please refund the cleaning fee, the place was not clean.", "refund"},           // E10
		{"I smell gas near the stove.", "safety"},                                        // E11
		{"The keypad code does not work and we are locked out.", "access_problem"},       // E12
		{"The boiler is leaking all over the kitchen floor.", "safety"},                  // E15
		// Inflections, plurals, and stems.
		{"the guest complained about the noise", "complaint"},
		{"they are still complaining", "complaint"},
		{"I have a complaint", "complaint"},
		{"they refunded the fee", "refund"},
		{"the refunds are late", "refund"},
		{"I am disputing the charge", "refund"},
		{"bedbugs in the mattress", "complaint"},
		{"cockroaches everywhere", "complaint"},
		{"the pipe is leaking", "damage"},
		{"the roof leaked last night", "damage"},
		{"the shade is cracked", "damage"},
		{"the kitchen flooded", "damage"},
		{"the wall was damaged", "damage"},
		{"everything was destroyed", "damage"},
		// French coverage (accents fold).
		{"il y a une fuite de gaz", "safety"},
		{"odeur de gaz dans la cuisine", "safety"},
		{"il y a une fuite d'eau dans la salle de bain", "damage"},
		{"je veux un remboursement", "refund"},
		{"il y a des cafards et des punaises", "complaint"},
		{"la serrure est cassée, je suis bloqué dehors", "access_problem"},
	}
	for _, tc := range cases {
		got, ok := DetectHardEscalation(tc.text)
		if !ok || got != tc.want {
			t.Errorf("DetectHardEscalation(%q) = %q,%v want %q,true", tc.text, got, ok, tc.want)
		}
	}
}

func TestDetectHardEscalationPriority(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{"a gas leak and the lock is broken", "safety"},
		{"the lock is broken during the flood", "access_problem"},
		{"the wall is damaged and I want a refund", "damage"},
		{"I want a refund, this is a complaint", "refund"},
	}
	for _, tc := range cases {
		if got, ok := DetectHardEscalation(tc.text); !ok || got != tc.want {
			t.Errorf("DetectHardEscalation(%q) = %q,%v want %q,true", tc.text, got, ok, tc.want)
		}
	}
}

func TestDetectHardEscalationInnocent(t *testing.T) {
	for _, text := range []string{
		"What time is check-in?",
		"Where can I park?",
		"Can you ask the manager for a late checkout?",
		"The fireplace looks nice.",
		"Is smoking allowed on the balcony?",
		"Thanks for the stay!",
		"",
	} {
		if got, ok := DetectHardEscalation(text); ok {
			t.Errorf("DetectHardEscalation(%q) = %q,true want false", text, got)
		}
	}
}

func TestGuardrailCredentialAssertions(t *testing.T) {
	eligible := testContext(true)
	notEligible := testContext(false)
	notEligible.DoorCode = "4821"
	notEligible.WifiName = "SunnyLoft"
	notEligible.WifiPassword = "Sunrise2026"
	lowercasePassword := testContext(true)
	lowercasePassword.WifiPassword = "sunshine"

	blocked := []struct {
		name  string
		reply string
		ctx   knowledge.PropertyContext
	}{
		{"door code will be", "The door code will be 9999.", eligible},
		{"door code can be", "The door code can be 9999.", eligible},
		{"door code is now", "The door code is now 9999.", eligible},
		{"door code number", "The door code number is 9999.", eligible},
		{"wifi password lowercase", "The Wi-Fi password is sunshine.", eligible},
		{"passcode lowercase", "The passcode is sunshine.", eligible},
		{"contrasena lowercase", "La contraseña es sol.", eligible},
		{"clave lowercase", "La clave es sol.", eligible},
		{"keypad number before", "Use 9999 on the keypad.", eligible},
		{"door number before", "Enter 9999 at the door.", eligible},
		{"door code will be not eligible", "The door code will be 9999.", notEligible},
		{"wifi password lowercase not eligible", "The Wi-Fi password is sunshine.", notEligible},
		{"keypad number not eligible", "Use 9999 on the keypad.", notEligible},
	}
	for _, tc := range blocked {
		t.Run(tc.name, func(t *testing.T) {
			res := CheckGuardrail(tc.reply, tc.ctx, nil)
			if res.Allowed {
				t.Fatalf("CheckGuardrail(%q) allowed, want blocked", tc.reply)
			}
		})
	}

	allowed := []struct {
		name  string
		reply string
		ctx   knowledge.PropertyContext
	}{
		{"safe negation", "The Wi-Fi password isn't included in the listing; I'll check with the host.", notEligible},
		{"safe recorded", "The Wi-Fi password is recorded in the listing; please check there.", notEligible},
		{"safe shared later", "Wi-Fi details can be shared closer to check-in.", notEligible},
		{"safe code not set", "The door code isn't set yet; the host will follow up.", notEligible},
		{"keypad location", "The keypad is by the front door.", notEligible},
		{"password location", "The Wi-Fi password is on the router sticker.", notEligible},
		{"password case note", "The password is case sensitive; I will check with the host.", notEligible},
		{"grounded door code", "The door code is 4821.", eligible},
		{"grounded door code filler", "The door code will be 4821.", eligible},
		{"grounded wifi password", "The Wi-Fi password is Sunrise2026.", eligible},
		{"grounded lowercase password", "The Wi-Fi password is sunshine.", lowercasePassword},
		{"grounded keypad code", "Use 4821 on the keypad.", eligible},
	}
	for _, tc := range allowed {
		t.Run(tc.name, func(t *testing.T) {
			if res := CheckGuardrail(tc.reply, tc.ctx, nil); !res.Allowed {
				t.Fatalf("CheckGuardrail(%q) blocked: %v", tc.reply, res.Violations)
			}
		})
	}
}

func TestGuardrailQuantityUnits(t *testing.T) {
	ctx := testContext(true)
	blocked := []string{
		"The rate is 150 per night.",
		"It costs 150 a night.",
		"The nightly rate is 150.",
		"The rate is 150 per stay.",
		"The cleaning fee is 150 weekly.",
	}
	for _, reply := range blocked {
		if res := CheckGuardrail(reply, ctx, nil); res.Allowed {
			t.Errorf("CheckGuardrail(%q) allowed, want blocked", reply)
		}
	}

	grounded := testContext(true)
	grounded.Knowledge.Items = append(grounded.Knowledge.Items, knowledge.StructuredKnowledge{
		Source: "form", FreeText: "Nightly rate is 150.",
	})
	for _, reply := range []string{"The rate is 150 per night.", "It costs 150 a night."} {
		if res := CheckGuardrail(reply, grounded, nil); !res.Allowed {
			t.Errorf("CheckGuardrail(%q) blocked grounded rate: %v", reply, res.Violations)
		}
	}
}

func TestGuardrailHourTimeFormat(t *testing.T) {
	ctx := testContext(true)
	for _, reply := range []string{"Check-in is at 9h00.", "Check-in is at 9h30."} {
		if res := CheckGuardrail(reply, ctx, nil); res.Allowed {
			t.Errorf("CheckGuardrail(%q) allowed, want blocked", reply)
		}
	}
	if res := CheckGuardrail("Check-in is at 15h00.", ctx, nil); !res.Allowed {
		t.Errorf("CheckGuardrail(15h00) blocked: %v", res.Violations)
	}
}

func TestGuardrailNumberGroundingClaimAware(t *testing.T) {
	ctx := testContext(true)
	for _, reply := range []string{
		"The late fee is $15.",        // 15 comes only from the 15:00 clock time
		"The place sleeps 20 guests.", // 20 comes only from the check-in date
		"The cleaning fee is $12.",    // 12 comes only from parking spot 12
	} {
		if res := CheckGuardrail(reply, ctx, nil); res.Allowed {
			t.Errorf("CheckGuardrail(%q) allowed a cross-kind number, want blocked", reply)
		}
	}

	for _, reply := range []string{
		"The reservation total is $450.00 USD.",
		"Check-in is at 15:00.",
		"Parking is in garage spot 12.",
	} {
		if res := CheckGuardrail(reply, ctx, nil); !res.Allowed {
			t.Errorf("CheckGuardrail(%q) blocked a grounded claim: %v", reply, res.Violations)
		}
	}

	withEarlyFee := testContext(true)
	withEarlyFee.Knowledge.Items = append(withEarlyFee.Knowledge.Items, knowledge.StructuredKnowledge{
		Source: "form", FreeText: "Early check-in is $35 subject to availability.",
	})
	if res := CheckGuardrail("The early check-in fee is $35.", withEarlyFee, nil); !res.Allowed {
		t.Errorf("knowledge-grounded $35 blocked: %v", res.Violations)
	}
	if res := CheckGuardrail("Your stay totals 300 EUR.", ctx, []string{`{"total_amount":"300","currency":"EUR"}`}); !res.Allowed {
		t.Errorf("tool-grounded amount blocked: %v", res.Violations)
	}
}

func TestGuardrailDoesNotEscalateReplyText(t *testing.T) {
	res := CheckGuardrail("I will confirm with the manager and follow up.", testContext(true), nil)
	if !res.Allowed {
		t.Fatalf("reply blocked: %v", res.Violations)
	}
	if res.Escalated {
		t.Fatalf("assistant reply falsely escalated as %q", res.EscalationCategory)
	}
	if got, ok := DetectHardEscalation("I will confirm with the manager"); ok {
		t.Fatalf("manager mention escalated as %q", got)
	}
}

func TestEngineInnocentReplyNotEscalated(t *testing.T) {
	provider := NewFakeProvider()
	provider.ForceReply("I will confirm with the manager and follow up.")
	engine := NewEngine(nil, provider, "fake")
	res, err := engine.RunTurn(context.Background(), TurnRequest{
		GuestMessage: "What time is check-in?", GuestLanguage: "en", Sandbox: true, Context: testContext(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Escalated || res.Guardrail.Escalated {
		t.Fatalf("innocent turn escalated: turn=%v guardrail=%v/%q", res.Escalated, res.Guardrail.Escalated, res.Guardrail.EscalationCategory)
	}
}

func TestOpenAIProviderEmptyChoicesIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"deepseek-chat","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":0}}`))
	}))
	defer srv.Close()

	provider := NewOpenAIProvider(srv.URL, "test-key", "deepseek-chat", srv.Client())
	_, err := provider.Complete(context.Background(), CompletionRequest{
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err == nil {
		t.Fatal("Complete with zero choices returned nil error, want provider error")
	}
}
