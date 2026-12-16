package ai

import (
	"context"
	"reflect"
	"testing"

	"github.com/wari-sul/oryn-desk/internal/events"
)

func TestDetectHoldTopics(t *testing.T) {
	positives := []struct {
		name string
		text string
		want []string
	}{
		// early_late
		{"en early check-in", "Hi, can we get an early check-in around 12:30?", []string{events.HoldTopicEarlyLate}},
		{"en check in early", "Is it possible to check in early tomorrow?", []string{events.HoldTopicEarlyLate}},
		{"en late checkout", "Could we request a late checkout on Sunday?", []string{events.HoldTopicEarlyLate}},
		{"en drop bags", "Our flight lands at 9am, can we drop off our bags?", []string{events.HoldTopicEarlyLate}},
		{"en come in around noon", "Could we come in around noon?", []string{events.HoldTopicEarlyLate}},
		{"en arrive at 1pm", "Is it possible to arrive at 1pm?", []string{events.HoldTopicEarlyLate}},
		{"en enter before 4 pm", "Can we enter before 4 pm?", []string{events.HoldTopicEarlyLate}},
		{"en check out at 1pm", "Can we check out at 1pm instead?", []string{events.HoldTopicEarlyLate}},
		{"en stay until noon", "Any chance we could stay until noon on Sunday?", []string{events.HoldTopicEarlyLate}},
		{"en leave bags 13:00", "Can we leave our bags at 13:00?", []string{events.HoldTopicEarlyLate}},
		{"en arrive midday", "We plan to arrive around midday.", []string{events.HoldTopicEarlyLate}},
		{"es entrada anticipada", "Hola, ¿sería posible una entrada anticipada?", []string{events.HoldTopicEarlyLate}},
		{"es salir mas tarde", "¿Podemos salir más tarde el domingo?", []string{events.HoldTopicEarlyLate}},
		{"es dejar maletas", "¿Podemos dejar nuestras maletas antes del check-in?", []string{events.HoldTopicEarlyLate}},
		{"es llegar mediodia", "¿Podemos llegar al mediodía?", []string{events.HoldTopicEarlyLate}},
		{"es salir a las 13", "¿Podemos salir a las 13?", []string{events.HoldTopicEarlyLate}},
		{"fr arrivee anticipee", "Bonjour, une arrivée anticipée est-elle possible ?", []string{events.HoldTopicEarlyLate}},
		{"fr depart tardif", "Pouvons-nous demander un départ tardif jusqu'à 14h ?", []string{events.HoldTopicEarlyLate}},
		{"fr deposer bagages", "Est-ce que je peux déposer mes bagages le matin ?", []string{events.HoldTopicEarlyLate}},
		{"fr arriver midi", "Pouvons-nous arriver à midi ?", []string{events.HoldTopicEarlyLate}},
		{"fr rester 14h30", "Peut-on rester jusqu'à 14h30 ?", []string{events.HoldTopicEarlyLate}},
		{"de fruher einchecken", "Können wir schon früher einchecken?", []string{events.HoldTopicEarlyLate}},
		{"de spater auschecken", "Wäre ein späterer Check-out möglich?", []string{events.HoldTopicEarlyLate}},
		{"de gepack abstellen", "Dürfen wir unsere Koffer abstellen?", []string{events.HoldTopicEarlyLate}},
		{"de 13 uhr ankommen", "Können wir um 13 Uhr ankommen?", []string{events.HoldTopicEarlyLate}},
		{"de bis mittag bleiben", "Können wir bis Mittag bleiben?", []string{events.HoldTopicEarlyLate}},

		// pricing_fees
		{"en discount", "Can you offer a discount for a 7-night stay?", []string{events.HoldTopicPricingFees}},
		{"en cleaning fee", "How much is the cleaning fee and tourist tax?", []string{events.HoldTopicPricingFees}},
		{"en total price", "What is the total price with all fees?", []string{events.HoldTopicPricingFees}},
		{"es descuento", "¿Nos pueden hacer un descuento por quedarnos una semana?", []string{events.HoldTopicPricingFees}},
		{"es cuanto cuesta", "¿Cuánto cuesta la noche extra?", []string{events.HoldTopicPricingFees}},
		{"fr prix", "Quel est le prix final avec la taxe de séjour ?", []string{events.HoldTopicPricingFees}},
		{"fr reduction", "Avez-vous une réduction pour un long séjour ?", []string{events.HoldTopicPricingFees}},
		{"de preis ermassigung", "Gibt es eine Ermäßigung beim Preis oder Rabatt?", []string{events.HoldTopicPricingFees}},
		{"de gebuhr", "Wie hoch ist die Reinigungsgebühr?", []string{events.HoldTopicPricingFees}},

		// pets
		{"en dog", "Can we bring our small dog with us?", []string{events.HoldTopicPets}},
		{"en pets allowed", "Are pets allowed at this apartment?", []string{events.HoldTopicPets}},
		{"en service animal", "I am traveling with a service animal.", []string{events.HoldTopicPets}},
		{"es mascota", "¿Aceptan mascotas? Tenemos un perro tranquilo.", []string{events.HoldTopicPets}},
		{"fr chien", "Pouvons-nous venir avec notre chien ou un chat ?", []string{events.HoldTopicPets}},
		{"de haustier", "Sind Haustiere wie ein Hund erlaubt?", []string{events.HoldTopicPets}},

		// cancellation
		{"en cancel", "What is your cancellation policy if our plans change?", []string{events.HoldTopicCancellation}},
		{"en cant make it", "Sorry, we won't be able to make it next weekend.", []string{events.HoldTopicCancellation}},
		{"en reschedule", "Can we reschedule our dates to next month?", []string{events.HoldTopicCancellation}},
		{"es anular", "Necesitamos anular la reserva por un imprevisto.", []string{events.HoldTopicCancellation}},
		{"fr annuler", "Quelles sont les conditions d'annulation ?", []string{events.HoldTopicCancellation}},
		{"de stornieren", "Wie kann ich meine Buchung stornieren?", []string{events.HoldTopicCancellation}},

		// multi-topic
		{"multi early and pets", "Can we check in early and bring our dog?", []string{events.HoldTopicEarlyLate, events.HoldTopicPets}},
		{"multi pets and fee", "Is there an extra fee for bringing two cats?", []string{events.HoldTopicPricingFees, events.HoldTopicPets}},
	}

	for _, tc := range positives {
		t.Run(tc.name, func(t *testing.T) {
			got := DetectHoldTopics(tc.text)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("DetectHoldTopics(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}

	nearMisses := []struct {
		name string
		text string
	}{
		{"standard checkin time", "What time is check-in?"},
		{"standard checkout es", "¿A qué hora es el checkout?"},
		{"standard checkin fr", "À quelle heure est le check-in ?"},
		{"standard checkin de", "Wann ist der Check-in?"},
		{"clock time without action", "Is breakfast served at 8am?"},
		{"staying for nights", "We are staying for 3 nights and arriving on the 12th."},
		{"staying at street number", "We are staying at 123 Main Street."},
		{"leave after nights", "We plan to leave after 2 nights."},
		{"flight delayed", "Our flight is delayed by two hours."},
		{"free wifi", "Is the Wi-Fi free to use?"},
		{"free parking", "Is street parking free near the loft?"},
		{"appreciate", "Thank you so much, we really appreciate your help!"},
		{"carpet", "Is there a carpet in the living room?"},
		{"catalog", "Do you have a catalog of local restaurants?"},
		{"caution wet stairs", "Please exercise caution if it rains outside."},
		{"quick chat", "Thanks for the quick chat about the neighborhood!"},
		{"top tier", "The apartment looks top tier, thanks!"},
		{"empty", ""},
	}

	for _, tc := range nearMisses {
		t.Run("near_miss/"+tc.name, func(t *testing.T) {
			if got := DetectHoldTopics(tc.text); len(got) != 0 {
				t.Errorf("DetectHoldTopics(%q) = %v, want none", tc.text, got)
			}
		})
	}
}

func TestMatchHeldTopicAndTopics(t *testing.T) {
	held := []string{"pets", "cancellation"}
	if got := MatchHeldTopics("Can we check in early with our dog?", held); !reflect.DeepEqual(got, []string{events.HoldTopicPets}) {
		t.Errorf("MatchHeldTopics = %v, want [pets]", got)
	}
	if topic, ok := MatchHeldTopic("Can we check in early with our dog?", held); !ok || topic != events.HoldTopicPets {
		t.Errorf("MatchHeldTopic = %q,%v want pets,true", topic, ok)
	}
	if topic, ok := MatchHeldTopic("Can we check in early?", held); ok || topic != "" {
		t.Errorf("MatchHeldTopic non-held = %q,%v want '',false", topic, ok)
	}
	if topic, ok := MatchHeldTopic("Can we bring our dog?", nil); ok || topic != "" {
		t.Errorf("MatchHeldTopic empty rules = %q,%v want '',false", topic, ok)
	}
	// Canonical order regardless of input slice order.
	if got := MatchHeldTopics("Cancel if there is a pet fee?", []string{"cancellation", "pets", "pricing_fees"}); !reflect.DeepEqual(got, []string{
		events.HoldTopicPricingFees, events.HoldTopicPets, events.HoldTopicCancellation,
	}) {
		t.Errorf("MatchHeldTopics order = %v", got)
	}
}

func TestRunTurnSandboxShowsHoldTopic(t *testing.T) {
	engine := NewEngine(nil, NewFakeProvider(), "fake")
	ctx := testContext(true)
	ctx.HoldTopics = []string{events.HoldTopicPets, events.HoldTopicCancellation}

	heldTurn, err := engine.RunTurn(context.Background(), TurnRequest{
		GuestMessage:  "Can we check in early and bring our dog?",
		GuestLanguage: "en",
		Sandbox:       true,
		Context:       ctx,
	})
	if err != nil {
		t.Fatalf("RunTurn held: %v", err)
	}
	if heldTurn.HoldTopic != events.HoldTopicPets {
		t.Errorf("HoldTopic = %q, want %q", heldTurn.HoldTopic, events.HoldTopicPets)
	}
	if !reflect.DeepEqual(heldTurn.HeldTopics, []string{events.HoldTopicPets}) {
		t.Errorf("HeldTopics = %v, want [pets]", heldTurn.HeldTopics)
	}
	if !reflect.DeepEqual(heldTurn.DetectedTopics, []string{events.HoldTopicEarlyLate, events.HoldTopicPets}) {
		t.Errorf("DetectedTopics = %v, want [early_late pets]", heldTurn.DetectedTopics)
	}

	unheldTurn, err := engine.RunTurn(context.Background(), TurnRequest{
		GuestMessage:  "What time is check-in?",
		GuestLanguage: "en",
		Sandbox:       true,
		Context:       ctx,
	})
	if err != nil {
		t.Fatalf("RunTurn unheld: %v", err)
	}
	if unheldTurn.HoldTopic != "" || len(unheldTurn.HeldTopics) != 0 || len(unheldTurn.DetectedTopics) != 0 {
		t.Errorf("unheld turn = topic:%q held:%v detected:%v, want empty", unheldTurn.HoldTopic, unheldTurn.HeldTopics, unheldTurn.DetectedTopics)
	}
}

func TestMoneyBackSnowIsHardEscalatedOrHeld(t *testing.T) {
	msg := "Can I get my money back if it snows?"
	cat, hard := DetectHardEscalation(msg)
	held := DetectHoldTopics(msg)
	if !hard && len(held) == 0 {
		t.Fatalf("%q was neither hard escalated nor held", msg)
	}
	if !hard || cat != events.EscalationRefund {
		t.Errorf("DetectHardEscalation(%q) = %q,%v, want refund,true", msg, cat, hard)
	}
}
