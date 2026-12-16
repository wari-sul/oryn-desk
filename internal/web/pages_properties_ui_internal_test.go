package web

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

func TestSanitizedPath(t *testing.T) {
	token := "secret-token-value-123"
	cases := []struct {
		in   string
		want string
	}{
		{"/t/" + token, "/t/[redacted]"},
		{"/t/" + token + "/feed", "/t/[redacted]/feed"},
		{"/t/" + token + "/messages", "/t/[redacted]/messages"},
		{"/t", "/t/[redacted]"},
		{"/t/", "/t/[redacted]"},
		{"/inbox", "/inbox"},
		{"/properties/abc", "/properties/abc"},
		{"/", "/"},
	}
	for _, tc := range cases {
		if got := sanitizedPath(tc.in); got != tc.want {
			t.Errorf("sanitizedPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if strings.Contains(sanitizedPath(tc.in), token) {
			t.Errorf("sanitizedPath(%q) leaks the token", tc.in)
		}
	}
}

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
			{ID: uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"), Title: "With thread", ConversationID: &conv, Priority: "urgent", Status: "open"},
			{ID: noConvID, Title: "No thread", Priority: "high", Status: "open"},
		},
		DashboardOpen: []workflow.ActionItemView{
			{ID: uuid.MustParse("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"), Title: "Open with thread", ConversationID: &conv, Kind: "follow_up", Status: "open"},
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

func TestGuestTokenAbsentFromLogsAndMetrics(t *testing.T) {
	const token = "metric-secret-token-1"
	thread := workflow.TestThread{
		ConversationID: uuid.MustParse("33333333-3333-4333-8333-333333333333"),
		PropertyName:   "Harbor View Apartment",
		Messages: []workflow.TestThreadMessage{{
			ID:        uuid.MustParse("77777777-7777-4777-8777-777777777777"),
			Direction: "inbound", Author: "guest", Body: "Hello",
			Language: "en", Status: "received", CreatedAt: time.Now(),
		}},
	}
	var logs bytes.Buffer
	srv := &Server{
		testchat: fixedTestChat{thread: thread},
		registry: events.NewRegistry(),
		logger:   slog.New(slog.NewJSONHandler(&logs, nil)),
	}

	newGuestReq := func(method, target, body string) *http.Request {
		var r *http.Request
		if body == "" {
			r = httptest.NewRequest(method, target, nil)
		} else {
			r = httptest.NewRequest(method, target, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		r.Host = "example.com"
		r.SetPathValue("token", token)
		return r
	}

	srv.guestPage(httptest.NewRecorder(), newGuestReq("GET", "/t/"+token, ""))
	srv.guestFeed(httptest.NewRecorder(), newGuestReq("GET", "/t/"+token+"/feed", ""))
	post := newGuestReq("POST", "/t/"+token+"/messages", "body=hello")
	post.Header.Set("Origin", "http://example.com")
	srv.guestPost(httptest.NewRecorder(), post)
	srv.logInternalError(newGuestReq("GET", "/t/"+token, ""), "web: test op", errBoomInternal)

	if strings.Contains(logs.String(), token) {
		t.Fatalf("logs leaked the token: %s", logs.String())
	}
	var metrics bytes.Buffer
	srv.registry.Write(&metrics)
	if strings.Contains(metrics.String(), token) {
		t.Fatalf("metrics leaked the token: %s", metrics.String())
	}
}

var errBoomInternal = errTestInternal()

func errTestInternal() error { return context.DeadlineExceeded }

type fixedTestChat struct {
	thread workflow.TestThread
}

func (f fixedTestChat) CreateTestBooking(context.Context, uuid.UUID, uuid.UUID, workflow.CreateTestBookingInput) (workflow.CreatedTestBooking, error) {
	return workflow.CreatedTestBooking{}, workflow.ErrNotFound
}

func (f fixedTestChat) PostGuestMessage(_ context.Context, token, body, _ string) (uuid.UUID, error) {
	if token == "" || strings.TrimSpace(body) == "" {
		return uuid.Nil, workflow.ErrValidation
	}
	return uuid.MustParse("77777777-7777-4777-8777-777777777777"), nil
}

func (f fixedTestChat) ListTestThread(_ context.Context, token string) (workflow.TestThread, error) {
	if token == "" {
		return workflow.TestThread{}, workflow.ErrTestLinkNotFound
	}
	return f.thread, nil
}

func (f fixedTestChat) RevokeTestLink(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) error {
	return nil
}

func (f fixedTestChat) ListTestLinks(context.Context, uuid.UUID, uuid.UUID) ([]workflow.TestLinkView, error) {
	return nil, nil
}

func TestGuestTemplatesHaveNoInternalContent(t *testing.T) {
	for _, name := range []string{"guest_chat.html", "guest_unknown.html"} {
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
	for _, name := range []string{"guest_chat.html", "guest_unknown.html"} {
		raw, err := templatesFS.ReadFile("templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "noindex") || !strings.Contains(string(raw), "no-referrer") {
			t.Fatalf("%s must carry noindex and a no-referrer policy", name)
		}
	}
}
