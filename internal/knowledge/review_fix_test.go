package knowledge_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/wari-sul/oryn-desk/internal/knowledge"
)

// Review 2: secrets typed into check-in notes / SOP free text must be
// scrubbed from the context handed to the AI for ineligible guests.
func TestAssembleContextRedactsKnowledgeSecretsWhenIneligible(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenant(t, e, tenantA, "a")
		prop := seedProperty(t, e, tenantA)
		guest := seedGuest(t, e, tenantA)
		ctx := e.ctx

		fields := json.RawMessage(`{"check_in_notes":"Use the lockbox by the side door, code is 9876.","parking":"Garage spot 12."}`)
		if err := e.svc.UpsertForm(ctx, tenantA, prop, fields, "Form"); err != nil {
			t.Fatalf("UpsertForm: %v", err)
		}
		if err := e.svc.UpsertFreeText(ctx, tenantA, prop, "Lockbox code is 9876. Parking is in garage spot 12. The Wi-Fi password is wifi-secret-pass.", "SOP"); err != nil {
			t.Fatalf("UpsertFreeText: %v", err)
		}

		checkIn := time.Date(2030, 1, 10, 15, 0, 0, 0, time.UTC)
		checkOut := time.Date(2030, 1, 12, 11, 0, 0, 0, time.UTC)
		inquiry := seedReservation(t, e, tenantA, prop, guest, "inquiry", checkIn, checkOut)
		confirmed := seedReservation(t, e, tenantA, prop, guest, "confirmed", checkIn, checkOut)

		bundleText := func(pc knowledge.PropertyContext) string {
			// Content only: random IDs and timestamps can contain the digits.
			out := pc.HouseRules
			for _, it := range pc.Knowledge.Items {
				out += "\n" + it.Title + "\n" + string(it.Fields) + "\n" + it.FreeText
			}
			return out
		}

		ineligible, err := e.svc.AssembleContext(ctx, tenantA, prop, &inquiry, checkIn)
		if err != nil {
			t.Fatalf("AssembleContext ineligible: %v", err)
		}
		if ineligible.AccessEligible {
			t.Fatal("inquiry reservation must not be access eligible")
		}
		text := bundleText(ineligible)
		lower := strings.ToLower(text)
		for _, secret := range []string{"9876", "wifi-secret-pass", "lockbox", "check_in_notes"} {
			if strings.Contains(lower, secret) {
				t.Errorf("ineligible knowledge contains %q: %s", secret, text)
			}
		}
		if !strings.Contains(text, "Garage spot 12") {
			t.Errorf("ineligible knowledge lost parking fact: %s", text)
		}

		eligible, err := e.svc.AssembleContext(ctx, tenantA, prop, &confirmed, checkIn)
		if err != nil {
			t.Fatalf("AssembleContext eligible: %v", err)
		}
		if !eligible.AccessEligible {
			t.Fatal("confirmed reservation inside window must be eligible")
		}
		if !strings.Contains(bundleText(eligible), "9876") {
			t.Errorf("eligible knowledge should keep check-in notes: %s", bundleText(eligible))
		}
	})
}
