package web

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wari-sul/oryn-desk/internal/workflow"
)

func TestActionTimePropertyZone(t *testing.T) {
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	item := workflow.ActionItemView{
		ID:         uuid.MustParse("11111111-1111-4111-8111-111111111111"),
		Title:      "Fix leak",
		CreatedAt:  at,
		PropertyID: &[]uuid.UUID{uuid.MustParse("55555555-5555-4555-8555-555555555555")}[0],
	}
	zones := map[string]string{item.ID.String(): "America/New_York"}
	got := actionTime(item, zones)
	if got != "Jun 15, 08:00" {
		t.Fatalf("actionTime in New York = %q, want Jun 15, 08:00", got)
	}
	if strings.Contains(got, "UTC") {
		t.Fatalf("zoned time must not carry a UTC label: %q", got)
	}

	// Unknown or empty zones fall back to a labeled UTC time, never bare.
	for name, z := range map[string]map[string]string{
		"nil map":   nil,
		"empty map": {},
		"blank":     {item.ID.String(): ""},
	} {
		got := actionTime(item, z)
		if got != "Jun 15, 12:00 UTC" {
			t.Fatalf("%s: actionTime = %q, want Jun 15, 12:00 UTC", name, got)
		}
	}
}

func TestDashboardDeepLinks(t *testing.T) {
	tmpls, err := dashboardTemplates()
	if err != nil {
		t.Fatal(err)
	}
	conv := uuid.MustParse("33333333-3333-4333-8333-333333333333")
	noConvID := uuid.MustParse("44444444-4444-4444-8444-444444444444")
	data := dashboardData{
		Title: "Dashboard",
		Principal: &Principal{
			UserID:   uuid.MustParse("22222222-2222-4222-8222-222222222222"),
			TenantID: uuid.MustParse("11111111-1111-4111-8111-111111111111"),
			Email:    "owner@example.com", Role: "owner", CSRFToken: "csrf",
		},
		DashboardUrgent: []workflow.ActionItemView{
			{ID: uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"), Title: "With thread", ConversationID: &conv, Priority: "urgent", Status: "open", Channel: "booking"},
			{ID: noConvID, Title: "No thread", Priority: "high", Status: "open", Channel: "vrbo"},
		},
		DashboardOpen: []workflow.ActionItemView{
			{ID: uuid.MustParse("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"), Title: "Open with thread", ConversationID: &conv, Kind: "follow_up", Status: "open", Channel: "direct"},
		},
	}
	var b strings.Builder
	if err := tmpls["dashboard.html"].ExecuteTemplate(&b, "dashboard.html", data); err != nil {
		t.Fatal(err)
	}
	body := b.String()
	if !strings.Contains(body, `href="/inbox/`+conv.String()+`"`) {
		t.Fatalf("item with a conversation must link to its thread, body:\n%s", body)
	}
	if !strings.Contains(body, `href="/action-items?filter=all#item-`+noConvID.String()+`"`) {
		t.Fatalf("item without a conversation must link to its anchored list row, body:\n%s", body)
	}
	if strings.Contains(body, `href="/action-items?filter=all">`) {
		t.Fatalf("bare list links remain for deep-linkable items")
	}
	for _, want := range []string{"Booking.com", "Vrbo", "Direct"} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard missing channel badge %q", want)
		}
	}
}

func TestSettingsLastSyncedIsLabeled(t *testing.T) {
	tmpls, err := dashboardTemplates()
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	data := dashboardData{
		Title: "Settings",
		Principal: &Principal{
			UserID:   uuid.MustParse("22222222-2222-4222-8222-222222222222"),
			TenantID: uuid.MustParse("11111111-1111-4111-8111-111111111111"),
			Role:     "owner", CSRFToken: "csrf",
		},
		Integrations: []integrationView{{
			ID: uuid.MustParse("99999999-9999-4999-8999-999999999999"), Provider: "mock",
			ExternalAccountID: "mock-account", Status: "active", LastSyncedAt: &at,
		}},
	}
	var b strings.Builder
	if err := tmpls["settings.html"].ExecuteTemplate(&b, "settings.html", data); err != nil {
		t.Fatal(err)
	}
	body := b.String()
	if !strings.Contains(body, "Jun 15, 12:00 UTC") {
		t.Fatalf("last synced must show a labeled UTC time, body:\n%s", body)
	}
}

func TestAuditLabelReadable(t *testing.T) {
	propID := uuid.MustParse("55555555-5555-4555-8555-555555555555")
	unknownProp := uuid.MustParse("66666666-6666-4666-8666-666666666666")
	draftID := uuid.MustParse("44444444-4444-4444-8444-444444444444")
	names := map[string]string{propID.String(): "Harbor View Apartment"}
	cases := []struct {
		action string
		target string
		want   string
	}{
		{"property.updated", propID.String(), "Harbor View Apartment"},
		{"property.access.update", unknownProp.String(), "Property"},
		{"draft.approved", draftID.String(), "Draft"},
		{"reply.sent", draftID.String(), "Reply"},
		{"message.retry", draftID.String(), "Message"},
		{"conversation.property.set", draftID.String(), "Conversation"},
		{"testchat.link_created", draftID.String(), "Simulation"},
		{"action_item.resolved", draftID.String(), "Action item"},
		{"knowledge.section_created", draftID.String(), "Knowledge"},
		{"settings.tone", draftID.String(), "Settings"},
	}
	entries := make([]workflow.AuditEntryView, 0, len(cases))
	labels := map[string]string{}
	for _, tc := range cases {
		en := workflow.AuditEntryView{
			ID: uuid.New(), Action: tc.action, Target: tc.target, CreatedAt: time.Now(),
		}
		if got := auditLabel(en, names); got != tc.want {
			t.Errorf("auditLabel(%q) = %q, want %q", tc.action, got, tc.want)
		}
		entries = append(entries, en)
		labels[en.ID.String()] = auditLabel(en, names)
	}
	tmpls, err := dashboardTemplates()
	if err != nil {
		t.Fatal(err)
	}
	data := dashboardData{
		Title:     "Settings",
		Principal: &Principal{UserID: uuid.MustParse("22222222-2222-4222-8222-222222222222"), TenantID: uuid.MustParse("11111111-1111-4111-8111-111111111111"), Role: "owner", CSRFToken: "csrf"},
		Audit:     entries, AuditTargets: labels,
	}
	var b strings.Builder
	if err := tmpls["settings.html"].ExecuteTemplate(&b, "settings.html", data); err != nil {
		t.Fatal(err)
	}
	body := b.String()
	for _, tc := range cases {
		if strings.Contains(body, tc.target) {
			t.Fatalf("audit table leaked raw target %q", tc.target)
		}
	}
	for _, want := range []string{"Harbor View Apartment", "Draft", "Simulation", "Knowledge", "Action item", "Settings"} {
		if !strings.Contains(body, want) {
			t.Fatalf("audit table missing readable target %q", want)
		}
	}
}

func TestGuestFeedKeysMatchTemplate(t *testing.T) {
	raw, err := templatesFS.ReadFile("templates/guest_chat.html")
	if err != nil {
		t.Fatal(err)
	}
	var sample guestMessage
	encoded, err := json.Marshal(sample)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	// Every m.<key> the polling script reads must be a real feed key,
	// otherwise new messages render as empty bubbles after the first poll.
	seen := map[string]bool{}
	for _, m := range guestFeedKeyRe.FindAllSubmatch(raw, -1) {
		key := string(m[1])
		seen[key] = true
		if _, ok := decoded[key]; !ok {
			t.Fatalf("guest poll reads m.%s, but the feed JSON has keys %s", key, string(encoded))
		}
	}
	for _, want := range []string{"id", "from", "body", "at"} {
		if !seen[want] {
			t.Fatalf("guest poll never reads m.%s", want)
		}
	}
}

var guestFeedKeyRe = regexp.MustCompile(`\bm\.([A-Za-z_][A-Za-z0-9_]*)`)

func TestGuestTemplatesHaveNoInternalContent(t *testing.T) {
	for _, name := range []string{"guest_chat.html", "guest_signin.html"} {
		raw, err := templatesFS.ReadFile("templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		lower := strings.ToLower(string(raw))
		for _, leak := range []string{"draft", "csrf", "csrf_token", "dashboard", "inbox", "hx-post", "hx-get"} {
			if strings.Contains(lower, leak) {
				t.Fatalf("%s contains %q, guest pages must stay standalone", name, leak)
			}
		}
	}
	for _, name := range []string{"guest_chat.html", "guest_signin.html"} {
		raw, err := templatesFS.ReadFile("templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "noindex") || !strings.Contains(string(raw), "no-referrer") {
			t.Fatalf("%s must carry noindex and a no-referrer policy", name)
		}
	}
}
