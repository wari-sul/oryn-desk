package web_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/ai"
	"github.com/wari-sul/oryn-desk/internal/config"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/pms"
	"github.com/wari-sul/oryn-desk/internal/queue"
	syncsvc "github.com/wari-sul/oryn-desk/internal/sync"
	"github.com/wari-sul/oryn-desk/internal/web"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

var (
	testTenantID = uuid.MustParse("11111111-1111-4111-8111-111111111111")
	testUserID   = uuid.MustParse("22222222-2222-4222-8222-222222222222")
	testConvID   = uuid.MustParse("33333333-3333-4333-8333-333333333333")
	testDraftID  = uuid.MustParse("44444444-4444-4444-8444-444444444444")
	testPropID   = uuid.MustParse("55555555-5555-4555-8555-555555555555")
	testActionID = uuid.MustParse("66666666-6666-4666-8666-666666666666")
	testMsgID    = uuid.MustParse("77777777-7777-4777-8777-777777777777")
)

func ownerPrincipal() *web.Principal {
	return &web.Principal{
		UserID: testUserID, TenantID: testTenantID,
		TenantName: "Demo Homes", TenantSlug: "demo-homes",
		Email: "owner@example.com", Name: "Olivia Owner",
		Role: "owner", CSRFToken: "test-csrf-token",
	}
}
func agentPrincipal() *web.Principal {
	p := ownerPrincipal()
	p.Role = "agent"
	p.Email = "agent@example.com"
	return p
}

// Mocks

type mockAuth struct {
	fail    bool
	block   chan struct{}
	entered chan struct{}
}

func (m *mockAuth) Login(context.Context, string, string) (*web.Principal, string, error) {
	if m != nil && m.block != nil {
		if m.entered != nil {
			select {
			case m.entered <- struct{}{}:
			default:
			}
		}
		<-m.block
	}
	if m != nil && m.fail {
		return nil, "", web.ErrInvalidCredentials
	}
	return ownerPrincipal(), "tok", nil
}
func (m *mockAuth) PrincipalForToken(context.Context, string) (*web.Principal, error) {
	return ownerPrincipal(), nil
}
func (m *mockAuth) Logout(context.Context, string) error { return nil }
func (m *mockAuth) ListMemberships(context.Context, uuid.UUID) ([]web.MembershipInfo, error) {
	return []web.MembershipInfo{
		{TenantID: testTenantID, TenantName: "Demo Homes", TenantSlug: "demo-homes", Role: "owner"},
		{TenantID: uuid.MustParse("88888888-8888-4888-8888-888888888888"), TenantName: "Second Homes", TenantSlug: "second-homes", Role: "manager"},
	}, nil
}
func (m *mockAuth) SwitchTenant(context.Context, string, uuid.UUID) (*web.Principal, string, error) {
	return ownerPrincipal(), "tok2", nil
}

type mockAdapter struct{}

func (mockAdapter) Provider() string { return "mock" }
func (mockAdapter) FetchProperties(context.Context, map[string]any) ([]pms.PMSProperty, map[string]any, error) {
	return nil, nil, nil
}
func (mockAdapter) FetchReservations(context.Context, map[string]any) ([]pms.PMSReservation, map[string]any, error) {
	return nil, nil, nil
}
func (mockAdapter) FetchGuests(context.Context, map[string]any) ([]pms.PMSGuest, map[string]any, error) {
	return nil, nil, nil
}
func (mockAdapter) FetchMessages(context.Context, map[string]any) ([]pms.PMSMessage, map[string]any, error) {
	return nil, nil, nil
}
func (mockAdapter) SendMessage(context.Context, pms.SendMessageRequest) (pms.SendMessageResponse, error) {
	return pms.SendMessageResponse{ExternalID: "ext-1"}, nil
}
func (mockAdapter) VerifyWebhook(context.Context, []byte, string, string) (bool, error) {
	return true, nil
}
func (mockAdapter) ParseWebhook(context.Context, []byte) (pms.WebhookEvent, error) {
	return pms.WebhookEvent{}, nil
}

type mockRegistry struct{}

func (mockRegistry) Get(string) (pms.PMSAdapter, error) { return mockAdapter{}, nil }

type mockKnowledge struct {
	mu            sync.Mutex
	formCalls     int
	textCalls     int
	importCalls   int
	lastFreeText  string
	lastFormField string
	// redacted mimics PG AssembleContext outside the window: no access fields.
	redacted      bool
	sandboxAccess knowledge.AccessDetails
	// customBundle, when set, replaces the canned GetBundle response.
	customBundle *knowledge.KnowledgeBundle
}

func (m *mockKnowledge) GetBundle(context.Context, uuid.UUID, uuid.UUID) (knowledge.KnowledgeBundle, error) {
	if m.customBundle != nil {
		return *m.customBundle, nil
	}
	fields, _ := json.Marshal(map[string]string{
		"quiet_hours": "22:00-08:00", "parking": "Garage spot 1", "pets": "No pets",
		"check_in_notes": "Use side door", "amenities": "Pool, kitchen",
		"trash": "Bins at the curb", "early_checkin": "$35 fee subject to availability",
	})
	return knowledge.KnowledgeBundle{
		PropertyID: testPropID,
		Items: []knowledge.StructuredKnowledge{
			{Source: "form", Fields: fields, UpdatedAt: time.Now()},
			{Source: "free_text", FreeText: "SOP: greet guests at arrival.", UpdatedAt: time.Now()},
		},
	}, nil
}
func (m *mockKnowledge) UpsertForm(_ context.Context, _, _ uuid.UUID, fields json.RawMessage, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.formCalls++
	m.lastFormField = string(fields)
	return nil
}
func (m *mockKnowledge) UpsertFreeText(_ context.Context, _, _ uuid.UUID, freeText, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.textCalls++
	m.lastFreeText = freeText
	return nil
}
func (m *mockKnowledge) ImportFromPMS(context.Context, uuid.UUID, uuid.UUID, json.RawMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.importCalls++
	return nil
}
func (m *mockKnowledge) AssembleContext(_ context.Context, _ uuid.UUID, propID uuid.UUID, _ *uuid.UUID, _ time.Time) (knowledge.PropertyContext, error) {
	if m.redacted {
		return knowledge.PropertyContext{
			PropertyID: propID, PropertyName: "Test Villa", HostTone: "warm_professional",
			GuestLanguage: "en", AccessEligible: false, AccessDeniedReason: "outside_pre_checkin_window",
		}, nil
	}
	return knowledge.PropertyContext{
		PropertyID: propID, PropertyName: "Test Villa", HostTone: "warm_professional",
		GuestLanguage: "en", AccessEligible: true, DoorCode: "4242",
		WifiName: "VillaWifi", WifiPassword: "secret-wifi", AccessInstructions: "Side gate",
	}, nil
}
func (m *mockKnowledge) SandboxAccessDetails(context.Context, uuid.UUID, uuid.UUID) (knowledge.AccessDetails, error) {
	return m.sandboxAccess, nil
}

func (m *mockKnowledge) SandboxAccessDetailsForReservation(context.Context, uuid.UUID, uuid.UUID, *uuid.UUID) (knowledge.AccessDetails, error) {
	return m.sandboxAccess, nil
}

type mockSync struct {
	mu    sync.Mutex
	calls int
}

func (m *mockSync) SyncIntegration(context.Context, uuid.UUID, uuid.UUID) (syncsvc.SyncReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	return syncsvc.SyncReport{Properties: 2, Reservations: 3, Guests: 2, Messages: 4, Skipped: 1}, nil
}
func (m *mockSync) ReconcileAll(context.Context) ([]syncsvc.SyncReport, error) {
	return []syncsvc.SyncReport{{Properties: 2}}, nil
}

type mockAI struct {
	mu      sync.Mutex
	lastReq ai.TurnRequest
	runs    int
	evals   int
}

func (m *mockAI) RunTurn(_ context.Context, req ai.TurnRequest) (ai.TurnResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs++
	m.lastReq = req
	escalated := strings.Contains(strings.ToLower(req.GuestMessage), "damage")
	cat := ""
	if escalated {
		cat = "damage"
	}
	return ai.TurnResult{
		DraftBody: "Thanks for your message. Check-in is at 15:00 from the property notes.",
		Model:     "fake-model", LatencyMs: 12, PromptTokens: 20, CompletionTokens: 8,
		Guardrail:          ai.GuardrailResult{Allowed: true, Escalated: escalated, EscalationCategory: cat},
		Escalated:          escalated,
		EscalationCategory: cat,
	}, nil
}
func (m *mockAI) RunEval(_ context.Context, cases []ai.EvalCase) ([]ai.EvalResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.evals++
	var out []ai.EvalResult
	for _, c := range cases {
		out = append(out, ai.EvalResult{
			Case: c, Passed: true, Detail: "passed",
			Turn: ai.TurnResult{DraftBody: "Grounded draft for " + c.Name, Model: "fake-model"},
		})
	}
	return out, nil
}

type mockMessaging struct {
	mu         sync.Mutex
	simCalls   int
	lastBody   string
	lastLang   string
	webhookOK  bool
	webhookErr error
	simErr     error
}

func (m *mockMessaging) HandleWebhook(_ context.Context, _, sig string, _ []byte) (workflow.IngestResult, error) {
	if sig != "valid-sig" {
		return workflow.IngestResult{}, fmt.Errorf("workflow: verify webhook: %w", workflow.ErrInvalidSignature)
	}
	if m.webhookErr != nil {
		return workflow.IngestResult{}, m.webhookErr
	}
	return workflow.IngestResult{MessageID: testMsgID, ConversationID: testConvID, Duplicate: false}, nil
}
func (m *mockMessaging) IngestWebhook(context.Context, uuid.UUID, pms.WebhookEvent) error { return nil }
func (m *mockMessaging) SimulateGuestMessage(_ context.Context, _, _ uuid.UUID, body, lang string) (uuid.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastBody = body
	m.lastLang = lang
	if m.simErr != nil {
		return uuid.Nil, m.simErr
	}
	m.simCalls++
	return testMsgID, nil
}
func (m *mockMessaging) HandleGenerateDraftJob(context.Context, pgx.Tx, queue.Job) error { return nil }
func (m *mockMessaging) HandleSendMessageJob(context.Context, pgx.Tx, queue.Job) error   { return nil }
func (m *mockMessaging) HandleSyncIntegrationJob(context.Context, pgx.Tx, queue.Job) error {
	return nil
}

type mockDrafts struct {
	mu         sync.Mutex
	edits      int
	approves   int
	rejects    int
	lastBody   string
	editErr    error
	approveErr error
	rejectErr  error
}

func (m *mockDrafts) ListDrafts(_ context.Context, _, conversationID uuid.UUID) ([]workflow.DraftView, error) {
	if conversationID == testConvID {
		return []workflow.DraftView{{ID: testDraftID, ConversationID: testConvID, Status: "draft"}}, nil
	}
	return nil, nil
}
func (m *mockDrafts) UpdateDraftBody(_ context.Context, _, _, _ uuid.UUID, body string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.editErr != nil {
		return m.editErr
	}
	m.edits++
	m.lastBody = body
	return nil
}
func (m *mockDrafts) ApproveAndEnqueueSend(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.approveErr != nil {
		return m.approveErr
	}
	m.approves++
	return nil
}
func (m *mockDrafts) RejectDraft(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rejectErr != nil {
		return m.rejectErr
	}
	m.rejects++
	return nil
}

type mockActions struct {
	mu         sync.Mutex
	resolves   int
	reopens    int
	resolveErr error
	reopenErr  error
}

func (m *mockActions) ListActionItems(_ context.Context, _ uuid.UUID, openOnly bool) ([]workflow.ActionItemView, error) {
	items := []workflow.ActionItemView{{
		ID: testActionID, PropertyName: "Test Villa", Kind: "damage", Title: "Check bathroom damage",
		Details: "Guest reported damage", Priority: "high", Status: "open", CreatedAt: time.Now(),
	}}
	if !openOnly {
		items = append(items, workflow.ActionItemView{
			ID: uuid.MustParse("99999999-9999-4999-8999-999999999999"), Title: "Old resolved item",
			Priority: "low", Status: "done", CreatedAt: time.Now(),
		})
	}
	return items, nil
}
func (m *mockActions) CreateActionItem(context.Context, uuid.UUID, uuid.UUID, *uuid.UUID, *uuid.UUID, string, string, string, string) (uuid.UUID, error) {
	return testActionID, nil
}
func (m *mockActions) ResolveActionItem(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.resolveErr != nil {
		return m.resolveErr
	}
	m.resolves++
	return nil
}
func (m *mockActions) ReopenActionItem(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.reopenErr != nil {
		return m.reopenErr
	}
	m.reopens++
	return nil
}

type mockAutopilot struct {
	mu      sync.Mutex
	calls   int
	enabled bool
	setErr  error
}

func (m *mockAutopilot) SetAutopilot(_ context.Context, _, _, _ uuid.UUID, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.setErr != nil {
		return m.setErr
	}
	m.calls++
	m.enabled = enabled
	return nil
}

type mockAudit struct {
	mu           sync.Mutex
	records      int
	lastAction   string
	lastTarget   string
	lastMetadata string
}

func (m *mockAudit) Record(_ context.Context, _ uuid.UUID, _ *uuid.UUID, action, target string, metadata json.RawMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records++
	m.lastAction = action
	m.lastTarget = target
	m.lastMetadata = string(metadata)
	return nil
}
func (m *mockAudit) ListAudit(context.Context, uuid.UUID, int) ([]workflow.AuditEntryView, error) {
	return []workflow.AuditEntryView{{
		ID: uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"), Action: "settings.tone",
		Target: "tenant", CreatedAt: time.Now(), Metadata: json.RawMessage(`{}`),
	}}, nil
}

type mockInbox struct {
	failNotFound bool
}

func (m *mockInbox) ListConversations(context.Context, uuid.UUID) ([]workflow.ConversationSummary, error) {
	return []workflow.ConversationSummary{{
		ID: testConvID, PropertyName: "Test Villa", GuestName: "Alex Guest", Status: "open",
		Channel:     "airbnb",
		LastMessage: "What time is check-in?", PendingDrafts: 1, OpenActionItems: 1,
	}}, nil
}
func (m *mockInbox) GetConversation(context.Context, uuid.UUID, uuid.UUID) (workflow.ConversationDetail, error) {
	if m != nil && m.failNotFound {
		return workflow.ConversationDetail{}, workflow.ErrNotFound
	}
	checkIn := time.Now().Add(24 * time.Hour)
	checkOut := checkIn.Add(48 * time.Hour)
	return workflow.ConversationDetail{
		Conversation: workflow.ConversationSummary{
			ID: testConvID, PropertyName: "Test Villa", GuestName: "Alex Guest", Status: "open",
			Channel: "airbnb",
		},
		PropertyID: testPropID, ReservationStatus: "confirmed", CheckIn: &checkIn, CheckOut: &checkOut,
		Messages: []workflow.MessageView{{
			ID: testMsgID, Direction: "inbound", Author: "guest", Body: "What time is check-in?",
			Language: "en", CreatedAt: time.Now(),
		}},
		Drafts: []workflow.DraftView{{
			ID: testDraftID, ConversationID: testConvID, Status: "draft",
			Body: "Check-in is at 15:00.", Model: "fake-model", CreatedBy: "ai",
			Escalated: true, EscalationCategory: "damage", GuardrailTripped: true, CreatedAt: time.Now(),
		}},
		Actions: []workflow.ActionItemView{{
			ID: testActionID, Title: "Check bathroom damage", Priority: "high", Status: "open",
		}},
	}, nil
}

// Middleware mirrors L1 expectations for tests.
func testRequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if web.PrincipalFromContext(r.Context()) == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
func testRequireRole(roles ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := web.PrincipalFromContext(r.Context())
			if p == nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			for _, role := range roles {
				if p.Role == role {
					next.ServeHTTP(w, r)
					return
				}
			}
			http.Error(w, "forbidden", http.StatusForbidden)
		})
	}
}
func testRequireCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := web.PrincipalFromContext(r.Context())
		if p == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		tok := r.Header.Get("X-CSRF-Token")
		if tok == "" {
			tok = r.FormValue("csrf_token")
		}
		if tok == "" || tok != p.CSRFToken {
			http.Error(w, "csrf", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type mockReply struct {
	mu         sync.Mutex
	sentDraft  int
	lastBody   string
	manual     int
	manualBody string
	retries    int
	propSets   int
	replyErr   error
}

func (m *mockReply) SendDraftReply(_ context.Context, _, _, _ uuid.UUID, _ uuid.UUID, body string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.replyErr != nil {
		return m.replyErr
	}
	m.sentDraft++
	m.lastBody = body
	return nil
}

func (m *mockReply) SendManualReply(_ context.Context, _, _, _ uuid.UUID, body, _ string) (uuid.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.replyErr != nil {
		return uuid.Nil, m.replyErr
	}
	m.manual++
	m.manualBody = body
	return testMsgID, nil
}

func (m *mockReply) SetConversationProperty(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.replyErr != nil {
		return m.replyErr
	}
	m.propSets++
	return nil
}

func (m *mockReply) RetryFailedMessage(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.replyErr != nil {
		return m.replyErr
	}
	m.retries++
	return nil
}

type harness struct {
	handler   http.Handler
	knowledge *mockKnowledge
	sync      *mockSync
	ai        *mockAI
	messaging *mockMessaging
	drafts    *mockDrafts
	actions   *mockActions
	autopilot *mockAutopilot
	audit     *mockAudit
	inbox     *mockInbox
	reply     *mockReply
}

func newHarness(t *testing.T, mockEnabled bool) *harness {
	t.Helper()
	h := &harness{
		knowledge: &mockKnowledge{}, sync: &mockSync{}, ai: &mockAI{},
		messaging: &mockMessaging{}, drafts: &mockDrafts{}, actions: &mockActions{},
		autopilot: &mockAutopilot{}, audit: &mockAudit{}, inbox: &mockInbox{},
		reply: &mockReply{},
	}
	srv, err := web.NewServer(web.Deps{
		Config:    config.Config{MockPMSEnabled: mockEnabled, PreCheckinDefaultHrs: 24},
		Auth:      &mockAuth{},
		PMS:       mockRegistry{},
		Knowledge: h.knowledge,
		Sync:      h.sync,
		AI:        h.ai,
		Messaging: h.messaging,
		Drafts:    h.drafts,
		Actions:   h.actions,
		Autopilot: h.autopilot,
		Audit:     h.audit,
		Inbox:     h.inbox,
		Reply:     h.reply,
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	srv.RegisterDashboardRoutes(mux, testRequireAuth, testRequireRole, testRequireCSRF)
	h.handler = mux
	return h
}

func (h *harness) do(t *testing.T, method, path string, p *web.Principal, form url.Values, csrf bool, htmx bool) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if p != nil {
		req = req.WithContext(web.WithPrincipal(req.Context(), p))
		if csrf {
			req.Header.Set("X-CSRF-Token", p.CSRFToken)
		}
	}
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

func formWithCSRF(vals url.Values) url.Values {
	if vals == nil {
		vals = url.Values{}
	}
	vals.Set("csrf_token", "test-csrf-token")
	return vals
}

func TestDashboardPagesRender(t *testing.T) {
	h := newHarness(t, true)
	p := ownerPrincipal()
	cases := []struct {
		path string
		want string
	}{
		{"/inbox", "Alex Guest"},
		{"/inbox/" + testConvID.String(), "Send"},
		{"/properties", "Properties"},
		{"/properties/" + testPropID.String(), "quiet_hours"},
		{"/properties/" + testPropID.String(), "Reply settings"},
		{"/action-items", "Check bathroom damage"},
		{"/action-items?filter=all", "Old resolved item"},
		{"/settings", "warm_professional"},
		{"/settings", "Settings Tone"},
		{"/sandbox", "Run Offline Eval Suite"},
	}
	for _, tc := range cases {
		rec := h.do(t, "GET", tc.path, p, nil, false, false)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d body=%s", tc.path, rec.Code, rec.Body.String()[:min(400, len(rec.Body.String()))])
		}
		body := rec.Body.String()
		for _, want := range []string{`hx-headers:inherited='{"X-CSRF-Token":`, `name="csrf_token"`, "tabler.min.css", tc.want} {
			if !strings.Contains(body, want) {
				t.Fatalf("GET %s missing %q", tc.path, want)
			}
		}
	}
	// Unauthenticated is rejected by requireAuth wiring.
	rec := h.do(t, "GET", "/inbox", nil, nil, false, false)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth inbox = %d, want 401", rec.Code)
	}
}

func TestDashboardPostsCSRFAndRoles(t *testing.T) {
	owner := ownerPrincipal()
	agent := agentPrincipal()

	t.Run("approve rejects missing csrf", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "POST", "/inbox/"+testConvID.String()+"/drafts/"+testDraftID.String()+"/approve", owner, url.Values{}, false, false)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("code=%d want 403 body=%s", rec.Code, rec.Body.String())
		}
		if h.drafts.approves != 0 {
			t.Fatalf("approve called %d times", h.drafts.approves)
		}
	})
	t.Run("approve succeeds plain and htmx", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "POST", "/inbox/"+testConvID.String()+"/drafts/"+testDraftID.String()+"/approve", owner, formWithCSRF(nil), false, false)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("plain approve=%d body=%s", rec.Code, rec.Body.String())
		}
		if h.drafts.approves != 1 {
			t.Fatalf("approves=%d", h.drafts.approves)
		}
		rec = h.do(t, "POST", "/inbox/"+testConvID.String()+"/drafts/"+testDraftID.String()+"/approve", owner, formWithCSRF(nil), false, true)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Guardrail warning") {
			t.Fatalf("htmx approve=%d body=%s", rec.Code, rec.Body.String()[:min(300, len(rec.Body.String()))])
		}
	})
	t.Run("edit reject simulate", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "POST", "/inbox/"+testConvID.String()+"/drafts/"+testDraftID.String()+"/edit", owner, formWithCSRF(url.Values{"body": {"Edited reply"}}), false, false)
		if rec.Code != http.StatusSeeOther || h.drafts.lastBody != "Edited reply" {
			t.Fatalf("edit=%d last=%q", rec.Code, h.drafts.lastBody)
		}
		rec = h.do(t, "POST", "/inbox/"+testConvID.String()+"/drafts/"+testDraftID.String()+"/reject", owner, formWithCSRF(nil), false, false)
		if rec.Code != http.StatusSeeOther || h.drafts.rejects != 1 {
			t.Fatalf("reject=%d rejects=%d", rec.Code, h.drafts.rejects)
		}
		rec = h.do(t, "POST", "/inbox/"+testConvID.String()+"/simulate", owner, formWithCSRF(url.Values{"message": {"Hola"}, "language": {"es"}}), false, false)
		if rec.Code != http.StatusSeeOther || h.messaging.simCalls != 1 || h.messaging.lastLang != "es" {
			t.Fatalf("simulate=%d calls=%d lang=%q", rec.Code, h.messaging.simCalls, h.messaging.lastLang)
		}
	})
	t.Run("autopilot role gate", func(t *testing.T) {
		h := newHarness(t, true)
		path := "/properties/" + testPropID.String() + "/autopilot"
		rec := h.do(t, "POST", path, agent, formWithCSRF(url.Values{"enabled": {"true"}}), false, false)
		if rec.Code != http.StatusForbidden || h.autopilot.calls != 0 {
			t.Fatalf("agent autopilot=%d calls=%d", rec.Code, h.autopilot.calls)
		}
		rec = h.do(t, "POST", path, owner, formWithCSRF(url.Values{"enabled": {"true"}}), false, false)
		if rec.Code != http.StatusSeeOther || h.autopilot.calls != 1 || !h.autopilot.enabled {
			t.Fatalf("owner autopilot=%d calls=%d enabled=%v", rec.Code, h.autopilot.calls, h.autopilot.enabled)
		}
	})
	t.Run("knowledge access and settings posts", func(t *testing.T) {
		h := newHarness(t, true)
		base := "/properties/" + testPropID.String()
		rec := h.do(t, "POST", base+"/knowledge/form", owner, formWithCSRF(url.Values{"quiet_hours": {"22:00-08:00"}}), false, false)
		if rec.Code != http.StatusSeeOther || h.knowledge.formCalls != 1 {
			t.Fatalf("knowledge form=%d calls=%d", rec.Code, h.knowledge.formCalls)
		}
		rec = h.do(t, "POST", base+"/knowledge/text", owner, formWithCSRF(url.Values{"free_text": {"SOP text"}}), false, false)
		if rec.Code != http.StatusSeeOther || h.knowledge.lastFreeText != "SOP text" {
			t.Fatalf("knowledge text=%d last=%q", rec.Code, h.knowledge.lastFreeText)
		}
		rec = h.do(t, "POST", base+"/knowledge/import", owner, formWithCSRF(nil), false, false)
		if rec.Code != http.StatusSeeOther || h.knowledge.importCalls != 0 || h.sync.calls != 0 {
			t.Fatalf("knowledge import=%d calls=%d sync=%d, want 303 with no placeholder write and no sync without integration", rec.Code, h.knowledge.importCalls, h.sync.calls)
		}
		rec = h.do(t, "POST", base+"/access", agent, formWithCSRF(url.Values{"wifi_name": {"Villa"}}), false, false)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("agent access=%d want 403", rec.Code)
		}
		rec = h.do(t, "POST", base+"/access", owner, formWithCSRF(url.Values{"wifi_name": {"Villa"}, "pre_checkin_window_hours": {"12"}}), false, false)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("access=%d body=%s", rec.Code, rec.Body.String())
		}
		rec = h.do(t, "POST", "/settings/sync", agent, formWithCSRF(nil), false, false)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("agent sync=%d want 403", rec.Code)
		}
		rec = h.do(t, "POST", "/settings/sync", owner, formWithCSRF(nil), false, false)
		if rec.Code != http.StatusSeeOther || h.sync.calls != 1 {
			t.Fatalf("sync=%d calls=%d", rec.Code, h.sync.calls)
		}
		rec = h.do(t, "POST", "/settings/tone", agent, formWithCSRF(url.Values{"host_tone": {"concise_friendly"}}), false, false)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("agent tone=%d want 403", rec.Code)
		}
		rec = h.do(t, "POST", "/settings/tone", owner, formWithCSRF(url.Values{"host_tone": {"concise_friendly"}}), false, false)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("tone=%d", rec.Code)
		}
	})
	t.Run("action items resolve reopen", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "POST", "/action-items/"+testActionID.String()+"/resolve", agent, formWithCSRF(nil), false, false)
		if rec.Code != http.StatusSeeOther || h.actions.resolves != 1 {
			t.Fatalf("resolve=%d resolves=%d", rec.Code, h.actions.resolves)
		}
		rec = h.do(t, "POST", "/action-items/"+testActionID.String()+"/reopen", agent, formWithCSRF(nil), false, true)
		if rec.Code != http.StatusOK || h.actions.reopens != 1 {
			t.Fatalf("reopen htmx=%d reopens=%d", rec.Code, h.actions.reopens)
		}
		// Filter=all is preserved through an HTMX resolve: the done seed item stays listed.
		rec = h.do(t, "POST", "/action-items/"+testActionID.String()+"/resolve", agent, formWithCSRF(url.Values{"filter": {"all"}}), false, true)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Old resolved item") {
			t.Fatalf("resolve filter=all htmx=%d body=%s", rec.Code, rec.Body.String()[:min(300, len(rec.Body.String()))])
		}
		if !strings.Contains(rec.Body.String(), `name="filter" value="all"`) {
			t.Fatalf("resolve filter=all partial missing preserved filter field")
		}
	})
	t.Run("sandbox run and eval", func(t *testing.T) {
		h := newHarness(t, true)
		form := formWithCSRF(url.Values{
			"property_id": {testPropID.String()}, "message": {"What time is check-in?"},
			"language": {"es"}, "host_tone": {"warm_professional"}, "pre_checkin": {"true"},
		})
		rec := h.do(t, "POST", "/sandbox/run", owner, form, false, false)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Grounded draft") {
			t.Fatalf("sandbox run=%d body=%s", rec.Code, rec.Body.String()[:min(500, len(rec.Body.String()))])
		}
		if !h.ai.lastReq.Context.AccessEligible {
			t.Fatalf("pre_checkin toggle did not set AccessEligible")
		}
		// Outside window clears access fields passed to the engine.
		form2 := formWithCSRF(url.Values{"property_id": {testPropID.String()}, "message": {"door code?"}})
		rec = h.do(t, "POST", "/sandbox/run", owner, form2, false, true)
		if rec.Code != http.StatusOK {
			t.Fatalf("sandbox htmx=%d", rec.Code)
		}
		if h.ai.lastReq.Context.AccessEligible || h.ai.lastReq.Context.DoorCode != "" {
			t.Fatalf("outside window leaked access: eligible=%v code=%q", h.ai.lastReq.Context.AccessEligible, h.ai.lastReq.Context.DoorCode)
		}
		rec = h.do(t, "POST", "/sandbox/eval", owner, formWithCSRF(nil), false, false)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Pass") || h.ai.evals != 1 {
			t.Fatalf("eval=%d evals=%d body=%s", rec.Code, h.ai.evals, rec.Body.String()[:min(400, len(rec.Body.String()))])
		}
	})
}

func TestMockWebhook(t *testing.T) {
	owner := ownerPrincipal()
	_ = owner
	t.Run("disabled returns 404", func(t *testing.T) {
		h := newHarness(t, false)
		req := httptest.NewRequest("POST", "/webhooks/pms/mock", strings.NewReader(`{"type":"message"}`))
		req.Header.Set("X-ORYN-Signature", "valid-sig")
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("code=%d want 404", rec.Code)
		}
	})
	t.Run("bad signature 401", func(t *testing.T) {
		h := newHarness(t, true)
		req := httptest.NewRequest("POST", "/webhooks/pms/mock", strings.NewReader(`{"type":"message"}`))
		req.Header.Set("X-ORYN-Signature", "bad")
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("code=%d want 401 body=%s", rec.Code, rec.Body.String())
		}
	})
	t.Run("valid signature 202 json", func(t *testing.T) {
		h := newHarness(t, true)
		req := httptest.NewRequest("POST", "/webhooks/pms/mock", strings.NewReader(`{"type":"message","body":"hi"}`))
		req.Header.Set("X-ORYN-Signature", "valid-sig")
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("code=%d want 202 body=%s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("json: %v body=%s", err, rec.Body.String())
		}
		if out["message_id"] != testMsgID.String() || out["conversation_id"] != testConvID.String() || out["duplicate"] != false {
			t.Fatalf("unexpected json %v", out)
		}
	})
	t.Run("oversized body 413", func(t *testing.T) {
		h := newHarness(t, true)
		req := httptest.NewRequest("POST", "/webhooks/pms/mock", strings.NewReader(strings.Repeat("x", (10<<20)+1)))
		req.Header.Set("X-ORYN-Signature", "valid-sig")
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("code=%d want 413", rec.Code)
		}
	})
	t.Run("sentinel error mapping", func(t *testing.T) {
		cases := []struct {
			name     string
			err      error
			wantCode int
			wantBody string
		}{
			{"malformed payload", fmt.Errorf("workflow: parse webhook: %w", pms.ErrInvalidWebhookPayload), http.StatusBadRequest, "invalid payload"},
			{"invalid signature", fmt.Errorf("workflow: verify webhook: %w", pms.ErrInvalidWebhookSignature), http.StatusUnauthorized, "invalid signature"},
			{"missing signature", fmt.Errorf("workflow: verify webhook: %w", pms.ErrEmptyWebhookSignature), http.StatusUnauthorized, "invalid signature"},
			{"integration not found", workflow.ErrIntegrationNotFound, http.StatusNotFound, "not found"},
			{"integration inactive", workflow.ErrIntegrationInactive, http.StatusNotFound, "not found"},
			{"unknown provider", fmt.Errorf("workflow: get adapter %q: %w", "mock", pms.ErrUnknownProvider), http.StatusNotFound, "not found"},
			{"generic error", errors.New("boom"), http.StatusInternalServerError, "internal error"},
		}
		bodies := map[string]string{}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h := newHarness(t, true)
				h.messaging.webhookErr = tc.err
				payload := `{"type":"message","body":"secret-marker-payload"}`
				req := httptest.NewRequest("POST", "/webhooks/pms/mock", strings.NewReader(payload))
				req.Header.Set("X-ORYN-Signature", "valid-sig")
				rec := httptest.NewRecorder()
				h.handler.ServeHTTP(rec, req)
				if rec.Code != tc.wantCode {
					t.Fatalf("code=%d want %d body=%s", rec.Code, tc.wantCode, rec.Body.String())
				}
				if !strings.Contains(rec.Body.String(), tc.wantBody) {
					t.Fatalf("body=%q want containing %q", rec.Body.String(), tc.wantBody)
				}
				if strings.Contains(rec.Body.String(), "secret-marker-payload") {
					t.Fatalf("error response echoed payload: %s", rec.Body.String())
				}
				bodies[tc.name] = rec.Body.String()
			})
		}
		// Unknown and inactive must be indistinguishable (account enumeration).
		if bodies["integration not found"] != bodies["integration inactive"] || bodies["integration not found"] != bodies["unknown provider"] {
			t.Fatalf("404 bodies differ: notfound=%q inactive=%q unknown=%q",
				bodies["integration not found"], bodies["integration inactive"], bodies["unknown provider"])
		}
	})
}

func TestSandboxPreCheckinSimulation(t *testing.T) {
	owner := ownerPrincipal()
	inquiryRes := uuid.MustParse("99999999-9999-4999-8999-999999999999")

	newRedacted := func(t *testing.T) *harness {
		t.Helper()
		h := newHarness(t, true)
		h.knowledge.redacted = true
		h.knowledge.sandboxAccess = knowledge.AccessDetails{
			DoorCode: "9876", WifiName: "HomeWifi", WifiPassword: "wifi-secret-pass",
			AccessInstructions: "Keypad on the left.",
		}
		return h
	}

	t.Run("inside window fills access from property record", func(t *testing.T) {
		h := newRedacted(t)
		form := formWithCSRF(url.Values{
			"property_id": {testPropID.String()}, "reservation_id": {inquiryRes.String()},
			"message": {"What is the door code?"}, "pre_checkin": {"true"},
		})
		rec := h.do(t, "POST", "/sandbox/run", owner, form, false, false)
		if rec.Code != http.StatusOK {
			t.Fatalf("sandbox=%d body=%s", rec.Code, rec.Body.String()[:min(400, len(rec.Body.String()))])
		}
		ctx := h.ai.lastReq.Context
		if !h.ai.lastReq.Sandbox {
			t.Fatalf("Sandbox=false, want true")
		}
		if !ctx.AccessEligible || ctx.AccessDeniedReason != "" {
			t.Fatalf("eligible=%v reason=%q, want true with empty reason", ctx.AccessEligible, ctx.AccessDeniedReason)
		}
		if ctx.DoorCode != "9876" || ctx.WifiName != "HomeWifi" || ctx.WifiPassword != "wifi-secret-pass" || ctx.AccessInstructions != "Keypad on the left." {
			t.Fatalf("access fields = code=%q wifi=%q pass=%q inst=%q", ctx.DoorCode, ctx.WifiName, ctx.WifiPassword, ctx.AccessInstructions)
		}
	})

	t.Run("inside window via within_pre_checkin_window alias", func(t *testing.T) {
		h := newRedacted(t)
		form := formWithCSRF(url.Values{
			"property_id": {testPropID.String()}, "message": {"door code?"},
			"within_pre_checkin_window": {"true"},
		})
		rec := h.do(t, "POST", "/sandbox/run", owner, form, false, false)
		if rec.Code != http.StatusOK {
			t.Fatalf("sandbox=%d", rec.Code)
		}
		ctx := h.ai.lastReq.Context
		if !ctx.AccessEligible || ctx.DoorCode != "9876" || ctx.WifiPassword != "wifi-secret-pass" {
			t.Fatalf("eligible=%v code=%q pass=%q", ctx.AccessEligible, ctx.DoorCode, ctx.WifiPassword)
		}
	})

	for name, extra := range map[string]url.Values{
		"absent checkbox": {"property_id": {testPropID.String()}, "message": {"door code?"}},
		"unchecked checkbox": {
			"property_id": {testPropID.String()}, "message": {"door code?"}, "pre_checkin": {"false"},
		},
	} {
		t.Run("outside window clears access: "+name, func(t *testing.T) {
			h := newRedacted(t)
			// Even with a knowledge layer that would return access, the
			// outside-window sandbox context must stay empty.
			form := formWithCSRF(extra)
			rec := h.do(t, "POST", "/sandbox/run", owner, form, false, false)
			if rec.Code != http.StatusOK {
				t.Fatalf("sandbox=%d", rec.Code)
			}
			ctx := h.ai.lastReq.Context
			if ctx.AccessEligible {
				t.Fatalf("AccessEligible=true, want false")
			}
			if ctx.DoorCode != "" || ctx.WifiName != "" || ctx.WifiPassword != "" || ctx.AccessInstructions != "" {
				t.Fatalf("access leaked: code=%q wifi=%q pass=%q inst=%q", ctx.DoorCode, ctx.WifiName, ctx.WifiPassword, ctx.AccessInstructions)
			}
		})
	}

	t.Run("outside window clears populated context", func(t *testing.T) {
		h := newHarness(t, true) // AssembleContext returns populated eligible access.
		form := formWithCSRF(url.Values{"property_id": {testPropID.String()}, "message": {"door code?"}})
		rec := h.do(t, "POST", "/sandbox/run", owner, form, false, false)
		if rec.Code != http.StatusOK {
			t.Fatalf("sandbox=%d", rec.Code)
		}
		ctx := h.ai.lastReq.Context
		if ctx.AccessEligible || ctx.DoorCode != "" || ctx.WifiName != "" || ctx.WifiPassword != "" || ctx.AccessInstructions != "" {
			t.Fatalf("populated access leaked: eligible=%v code=%q wifi=%q pass=%q inst=%q",
				ctx.AccessEligible, ctx.DoorCode, ctx.WifiName, ctx.WifiPassword, ctx.AccessInstructions)
		}
	})
}

func TestAgentRoleGates(t *testing.T) {
	owner := ownerPrincipal()
	agent := agentPrincipal()
	base := "/properties/" + testPropID.String()

	t.Run("agent cannot mutate knowledge", func(t *testing.T) {
		h := newHarness(t, true)
		for _, tc := range []struct {
			path string
			form url.Values
		}{
			{base + "/knowledge/form", url.Values{"quiet_hours": {"22:00-08:00"}}},
			{base + "/knowledge/text", url.Values{"free_text": {"SOP"}}},
			{base + "/knowledge/import", url.Values{}},
		} {
			rec := h.do(t, "POST", tc.path, agent, formWithCSRF(tc.form), false, false)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("agent POST %s = %d, want 403", tc.path, rec.Code)
			}
		}
		if h.knowledge.formCalls != 0 || h.knowledge.textCalls != 0 || h.knowledge.importCalls != 0 {
			t.Fatalf("agent knowledge mutations ran: form=%d text=%d import=%d", h.knowledge.formCalls, h.knowledge.textCalls, h.knowledge.importCalls)
		}
	})

	t.Run("agent cannot run sandbox", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "POST", "/sandbox/run", agent, formWithCSRF(url.Values{"message": {"hi"}}), false, false)
		if rec.Code != http.StatusForbidden || h.ai.runs != 0 {
			t.Fatalf("agent sandbox run = %d runs=%d, want 403/0", rec.Code, h.ai.runs)
		}
		rec = h.do(t, "POST", "/sandbox/eval", agent, formWithCSRF(nil), false, false)
		if rec.Code != http.StatusForbidden || h.ai.evals != 0 {
			t.Fatalf("agent sandbox eval = %d evals=%d, want 403/0", rec.Code, h.ai.evals)
		}
		rec = h.do(t, "POST", "/sandbox/run", owner, formWithCSRF(url.Values{"message": {"hi"}}), false, false)
		if rec.Code != http.StatusOK || h.ai.runs != 1 {
			t.Fatalf("owner sandbox run = %d runs=%d, want 200/1", rec.Code, h.ai.runs)
		}
	})
}

func TestKnowledgeFormMergeAndTextValidation(t *testing.T) {
	owner := ownerPrincipal()
	base := "/properties/" + testPropID.String()

	t.Run("form save preserves unsubmitted keys", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "POST", base+"/knowledge/form", owner, formWithCSRF(url.Values{"quiet_hours": {"23:00-07:00"}}), false, false)
		if rec.Code != http.StatusSeeOther || h.knowledge.formCalls != 1 {
			t.Fatalf("form=%d calls=%d", rec.Code, h.knowledge.formCalls)
		}
		var merged map[string]string
		if err := json.Unmarshal([]byte(h.knowledge.lastFormField), &merged); err != nil {
			t.Fatalf("merged fields json: %v (%s)", err, h.knowledge.lastFormField)
		}
		if merged["quiet_hours"] != "23:00-07:00" {
			t.Fatalf("quiet_hours = %q, want submitted value", merged["quiet_hours"])
		}
		if merged["trash"] != "Bins at the curb" || merged["early_checkin"] != "$35 fee subject to availability" {
			t.Fatalf("unsubmitted keys lost: %v", merged)
		}
		if merged["parking"] != "Garage spot 1" {
			t.Fatalf("unsubmitted parking = %q, want preserved", merged["parking"])
		}
	})

	t.Run("empty free text rejected", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "POST", base+"/knowledge/text", owner, formWithCSRF(url.Values{"free_text": {"   "}}), false, false)
		if rec.Code != http.StatusBadRequest || h.knowledge.textCalls != 0 {
			t.Fatalf("empty text=%d calls=%d, want 400/0", rec.Code, h.knowledge.textCalls)
		}
	})
}

func TestPropertyAccessValidationAndAudit(t *testing.T) {
	owner := ownerPrincipal()
	base := "/properties/" + testPropID.String() + "/access"

	t.Run("invalid clock times and hours rejected", func(t *testing.T) {
		h := newHarness(t, true)
		for name, form := range map[string]url.Values{
			"bad check-in":  {"check_in_time": {"25:00"}},
			"bad check-out": {"check_out_time": {"9:99"}},
			"hours too big": {"pre_checkin_window_hours": {"721"}},
			"hours huge":    {"pre_checkin_window_hours": {"999999999"}},
		} {
			rec := h.do(t, "POST", base, owner, formWithCSRF(form), false, false)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s = %d, want 400 body=%s", name, rec.Code, rec.Body.String())
			}
		}
		if h.audit.records != 0 {
			t.Fatalf("audit records=%d after rejected updates, want 0", h.audit.records)
		}
	})

	t.Run("valid update writes audit without secret values", func(t *testing.T) {
		h := newHarness(t, true)
		form := formWithCSRF(url.Values{
			"wifi_name": {"Villa"}, "wifi_password": {"new-secret-pass"}, "door_code": {"1111"},
			"pre_checkin_window_hours": {"12"}, "check_in_time": {"16:00"},
		})
		rec := h.do(t, "POST", base, owner, form, false, false)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("access=%d body=%s", rec.Code, rec.Body.String())
		}
		if h.audit.records != 1 || h.audit.lastAction != "property.access.update" || h.audit.lastTarget != testPropID.String() {
			t.Fatalf("audit = records=%d action=%q target=%q", h.audit.records, h.audit.lastAction, h.audit.lastTarget)
		}
		if strings.Contains(h.audit.lastMetadata, "new-secret-pass") || strings.Contains(h.audit.lastMetadata, "1111") || strings.Contains(h.audit.lastMetadata, "Villa") {
			t.Fatalf("audit metadata contains secret values: %s", h.audit.lastMetadata)
		}
		if !strings.Contains(h.audit.lastMetadata, "wifi_password") {
			t.Fatalf("audit metadata missing changed field names: %s", h.audit.lastMetadata)
		}
	})
}

func TestDraftConversationOwnership(t *testing.T) {
	owner := ownerPrincipal()
	otherConv := uuid.MustParse("12121212-1212-4121-8121-121212121212")
	otherDraft := uuid.MustParse("34343434-3434-4343-8343-343434343434")

	t.Run("mismatched draft rejected for edit approve reject", func(t *testing.T) {
		h := newHarness(t, true)
		for _, action := range []string{"edit", "approve", "reject"} {
			form := formWithCSRF(url.Values{"body": {"tampered"}})
			rec := h.do(t, "POST", "/inbox/"+testConvID.String()+"/drafts/"+otherDraft.String()+"/"+action, owner, form, false, false)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s mismatched draft = %d, want 404", action, rec.Code)
			}
		}
		if h.drafts.edits != 0 || h.drafts.approves != 0 || h.drafts.rejects != 0 {
			t.Fatalf("mismatched draft actions ran: edits=%d approves=%d rejects=%d", h.drafts.edits, h.drafts.approves, h.drafts.rejects)
		}
	})

	t.Run("draft under wrong conversation rejected", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "POST", "/inbox/"+otherConv.String()+"/drafts/"+testDraftID.String()+"/approve", owner, formWithCSRF(nil), false, false)
		if rec.Code != http.StatusNotFound || h.drafts.approves != 0 {
			t.Fatalf("wrong conversation approve = %d approves=%d, want 404/0", rec.Code, h.drafts.approves)
		}
	})

	t.Run("matching draft still works", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "POST", "/inbox/"+testConvID.String()+"/drafts/"+testDraftID.String()+"/approve", owner, formWithCSRF(nil), false, false)
		if rec.Code != http.StatusSeeOther || h.drafts.approves != 1 {
			t.Fatalf("matching approve = %d approves=%d, want 303/1", rec.Code, h.drafts.approves)
		}
	})
}

func TestFormBodyLimit(t *testing.T) {
	owner := ownerPrincipal()
	h := newHarness(t, true)
	big := strings.Repeat("x", (1<<20)+1)
	form := formWithCSRF(url.Values{"quiet_hours": {big}})
	rec := h.do(t, "POST", "/properties/"+testPropID.String()+"/knowledge/form", owner, form, false, false)
	if rec.Code == http.StatusSeeOther || h.knowledge.formCalls != 0 {
		t.Fatalf("oversized form = %d calls=%d, want rejection with no save", rec.Code, h.knowledge.formCalls)
	}
}

func TestPropertySaveFlash(t *testing.T) {
	owner := ownerPrincipal()
	base := "/properties/" + testPropID.String()
	cases := []struct {
		name string
		path string
		form url.Values
		key  string
		want string
	}{
		{"knowledge form", base + "/knowledge/form", url.Values{"quiet_hours": {"22:00-08:00"}}, "knowledge", "Structured knowledge saved."},
		{"knowledge text", base + "/knowledge/text", url.Values{"free_text": {"SOP text"}}, "sop", "SOP notes saved."},
		{"knowledge import", base + "/knowledge/import", url.Values{}, "import", "PMS import finished."},
		{"access", base + "/access", url.Values{"wifi_name": {"Villa"}}, "access", "Access settings saved."},
		{"autopilot", base + "/autopilot", url.Values{"enabled": {"true"}}, "autopilot", "Autopilot setting saved."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, true)
			rec := h.do(t, "POST", tc.path, owner, formWithCSRF(tc.form), false, false)
			wantLoc := base + "?saved=" + tc.key
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != wantLoc {
				t.Fatalf("POST %s = %d loc=%q, want 303 %q", tc.path, rec.Code, rec.Header().Get("Location"), wantLoc)
			}
			rec = h.do(t, "GET", wantLoc, owner, nil, false, false)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("follow-up GET %s = %d missing %q body=%s", wantLoc, rec.Code, tc.want, rec.Body.String()[:min(400, len(rec.Body.String()))])
			}
		})
	}
	t.Run("htmx redirect carries flash", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "POST", base+"/autopilot", owner, formWithCSRF(url.Values{"enabled": {"true"}}), false, true)
		if rec.Code != http.StatusNoContent || rec.Header().Get("HX-Redirect") != base+"?saved=autopilot" {
			t.Fatalf("htmx autopilot = %d hx=%q", rec.Code, rec.Header().Get("HX-Redirect"))
		}
	})
	t.Run("unknown flash key is not echoed", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "GET", base+"?saved=notarealkey123", owner, nil, false, false)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET unknown flash = %d", rec.Code)
		}
		if strings.Contains(rec.Body.String(), "notarealkey123") {
			t.Fatalf("unknown flash key echoed into page")
		}
		if strings.Contains(rec.Body.String(), "Access settings saved.") {
			t.Fatalf("unknown flash key rendered a confirmation")
		}
	})
}

func TestInboxRefreshMain(t *testing.T) {
	owner := ownerPrincipal()
	convPath := "/inbox/" + testConvID.String()
	draftPath := convPath + "/drafts/" + testDraftID.String()

	t.Run("composer targets inbox-main", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "GET", convPath, owner, nil, false, false)
		body := rec.Body.String()
		for _, want := range []string{
			`hx-post="` + draftPath + `/approve" hx-target="#inbox-main"`,
			`hx-post="` + draftPath + `/discard" hx-target="#inbox-main"`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("composer missing %q", want)
			}
		}
		if strings.Contains(body, "Simulate guest message") {
			t.Fatalf("thread must not contain the simulator; it lives on Sandbox")
		}
		if !strings.Contains(body, "AI draft") {
			t.Fatalf("composer missing AI draft marker")
		}
	})

	htmxPost := func(t *testing.T, path string, form url.Values) string {
		t.Helper()
		h := newHarness(t, true)
		rec := h.do(t, "POST", path, owner, formWithCSRF(form), false, true)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s htmx = %d body=%s", path, rec.Code, rec.Body.String()[:min(300, len(rec.Body.String()))])
		}
		return rec.Body.String()
	}
	for name, tc := range map[string]struct {
		path string
		form url.Values
	}{
		"edit":         {draftPath + "/edit", url.Values{"body": {"Edited reply"}}},
		"approve":      {draftPath + "/approve", url.Values{}},
		"reject":       {draftPath + "/reject", url.Values{}},
		"reply":        {convPath + "/reply", url.Values{"body": {"Thanks!"}}},
		"discard":      {draftPath + "/discard", url.Values{}},
		"retry":        {convPath + "/messages/" + testMsgID.String() + "/retry", url.Values{}},
		"set-property": {convPath + "/property", url.Values{"property_id": {testPropID.String()}}},
	} {
		t.Run(name+" htmx refreshes inbox_main", func(t *testing.T) {
			body := htmxPost(t, tc.path, tc.form)
			if !strings.Contains(body, `id="inbox-main"`) || !strings.Contains(body, `id="conversation-list"`) {
				t.Fatalf("%s htmx response missing refreshed main/list", name)
			}
		})
	}

	t.Run("approve with edited body uses reply service", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "POST", draftPath+"/approve", owner, formWithCSRF(url.Values{"body": {"Edited in box"}}), false, true)
		if rec.Code != http.StatusOK {
			t.Fatalf("approve with body = %d", rec.Code)
		}
		if h.reply.sentDraft != 1 || h.reply.lastBody != "Edited in box" {
			t.Fatalf("reply service not used: sent=%d body=%q", h.reply.sentDraft, h.reply.lastBody)
		}
		if h.drafts.approves != 0 {
			t.Fatalf("legacy approve ran %d times, want 0 when body present", h.drafts.approves)
		}
	})

	t.Run("sandbox simulate queues draft", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "POST", "/sandbox/simulate", owner, formWithCSRF(url.Values{"conversation_id": {testConvID.String()}, "message": {"Hola"}}), false, false)
		if rec.Code != http.StatusSeeOther || h.messaging.simCalls != 1 {
			t.Fatalf("sandbox simulate = %d calls=%d", rec.Code, h.messaging.simCalls)
		}
	})

	t.Run("detail htmx honors inbox-main target", func(t *testing.T) {
		h := newHarness(t, true)
		req := httptest.NewRequest("GET", convPath, nil)
		req = req.WithContext(web.WithPrincipal(req.Context(), owner))
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", "inbox-main")
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="conversation-list"`) {
			t.Fatalf("detail inbox-main htmx = %d missing list", rec.Code)
		}
		rec = h.do(t, "GET", convPath, owner, nil, false, true)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `id="conversation-list"`) {
			t.Fatalf("detail thread htmx = %d, want thread only", rec.Code)
		}
	})
}

func TestInboxDetailNotFound(t *testing.T) {
	owner := ownerPrincipal()
	missing := "/inbox/12121212-1212-4121-8121-121212121212"

	t.Run("non-htmx returns 404", func(t *testing.T) {
		h := newHarness(t, true)
		h.inbox.failNotFound = true
		rec := h.do(t, "GET", missing, owner, nil, false, false)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET missing = %d body=%s", rec.Code, rec.Body.String()[:min(200, len(rec.Body.String()))])
		}
	})

	t.Run("htmx keeps error UI with 200", func(t *testing.T) {
		h := newHarness(t, true)
		h.inbox.failNotFound = true
		rec := h.do(t, "GET", missing, owner, nil, false, true)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Conversation is unavailable right now.") {
			t.Fatalf("HTMX missing = %d body=%s", rec.Code, rec.Body.String()[:min(300, len(rec.Body.String()))])
		}
	})
}

func TestSandboxEmptyMessage(t *testing.T) {
	owner := ownerPrincipal()
	for name, form := range map[string]url.Values{
		"whitespace message":       {"message": {"   "}},
		"whitespace guest_message": {"guest_message": {" \t "}},
		"missing message":          {},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, true)
			rec := h.do(t, "POST", "/sandbox/run", owner, formWithCSRF(form), false, false)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "guest message is required") {
				t.Fatalf("empty sandbox = %d body=%s", rec.Code, rec.Body.String())
			}
			if h.ai.runs != 0 {
				t.Fatalf("AI ran %d times on empty message, want 0", h.ai.runs)
			}
		})
	}
	t.Run("htmx whitespace rejected", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "POST", "/sandbox/run", owner, formWithCSRF(url.Values{"message": {"  "}}), false, true)
		if rec.Code != http.StatusBadRequest || h.ai.runs != 0 {
			t.Fatalf("htmx empty sandbox = %d runs=%d", rec.Code, h.ai.runs)
		}
	})
}

func TestPropertyAccessUIByRole(t *testing.T) {
	owner := ownerPrincipal()
	manager := ownerPrincipal()
	manager.Role = "manager"
	agent := agentPrincipal()
	base := "/properties/" + testPropID.String()

	for name, p := range map[string]*web.Principal{"owner": owner, "manager": manager} {
		t.Run(name+" sees access form with blank password", func(t *testing.T) {
			h := newHarness(t, true)
			rec := h.do(t, "GET", base, p, nil, false, false)
			body := rec.Body.String()
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d", name, rec.Code)
			}
			if !strings.Contains(body, `name="wifi_password"`) || !strings.Contains(body, "Leave blank to keep the current password.") {
				t.Fatalf("%s missing wifi password field or hint", name)
			}
			if !strings.Contains(body, `id="wifi_password" name="wifi_password" type="password" autocomplete="off" placeholder="Leave blank to keep current password"`) {
				t.Fatalf("%s wifi password input is not blank/no-value", name)
			}
			if !strings.Contains(body, `name="door_code"`) {
				t.Fatalf("%s missing door code field", name)
			}
		})
	}

	t.Run("agent sees restricted messaging without credential form", func(t *testing.T) {
		h := newHarness(t, true)
		rec := h.do(t, "GET", base, agent, nil, false, false)
		body := rec.Body.String()
		if rec.Code != http.StatusOK {
			t.Fatalf("agent GET = %d", rec.Code)
		}
		if !strings.Contains(body, "Access credentials are restricted to owners and managers.") {
			t.Fatalf("agent missing restricted messaging")
		}
		for _, banned := range []string{`name="wifi_password"`, `name="wifi_name"`, `name="door_code"`, `name="access_instructions"`, `action="` + base + `/access"`} {
			if strings.Contains(body, banned) {
				t.Fatalf("agent page contains credential form element %q", banned)
			}
		}
		if !strings.Contains(body, "Check-in time") {
			t.Fatalf("agent missing read-only check-in info")
		}
	})
}

func TestWorkflowErrorStatusMapping(t *testing.T) {
	owner := ownerPrincipal()
	convPath := "/inbox/" + testConvID.String()
	draftPath := convPath + "/drafts/" + testDraftID.String()
	propPath := "/properties/" + testPropID.String() + "/autopilot"
	actionPath := "/action-items/" + testActionID.String()

	t.Run("conflict maps to 409", func(t *testing.T) {
		h := newHarness(t, true)
		h.drafts.editErr = fmt.Errorf("workflow: update draft: %w", workflow.ErrConflict)
		rec := h.do(t, "POST", draftPath+"/edit", owner, formWithCSRF(url.Values{"body": {"edited"}}), false, true)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "conflict") {
			t.Fatalf("draft conflict = %d body=%q, want 409 conflict", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "internal error") {
			t.Fatalf("draft conflict leaked generic internal error: %q", rec.Body.String())
		}

		h = newHarness(t, true)
		h.drafts.approveErr = workflow.ErrConflict
		rec = h.do(t, "POST", draftPath+"/approve", owner, formWithCSRF(nil), false, false)
		if rec.Code != http.StatusConflict {
			t.Fatalf("approve conflict = %d, want 409", rec.Code)
		}

		h = newHarness(t, true)
		h.drafts.rejectErr = workflow.ErrConflict
		rec = h.do(t, "POST", draftPath+"/reject", owner, formWithCSRF(nil), false, false)
		if rec.Code != http.StatusConflict {
			t.Fatalf("reject conflict = %d, want 409", rec.Code)
		}

		h = newHarness(t, true)
		h.actions.resolveErr = workflow.ErrConflict
		rec = h.do(t, "POST", actionPath+"/resolve", owner, formWithCSRF(nil), false, false)
		if rec.Code != http.StatusConflict {
			t.Fatalf("resolve conflict = %d, want 409", rec.Code)
		}
	})

	t.Run("validation maps to 400", func(t *testing.T) {
		h := newHarness(t, true)
		h.drafts.editErr = fmt.Errorf("workflow: draft body must not be empty: %w", workflow.ErrValidation)
		rec := h.do(t, "POST", draftPath+"/edit", owner, formWithCSRF(url.Values{"body": {""}}), false, false)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("draft validation = %d, want 400", rec.Code)
		}
	})

	t.Run("not found maps to 404", func(t *testing.T) {
		cases := []struct {
			name  string
			setup func(*harness)
			path  string
		}{
			{
				name:  "simulate conversation",
				setup: func(h *harness) { h.messaging.simErr = workflow.ErrConversationNotFound },
				path:  convPath + "/simulate",
			},
			{
				name:  "edit draft",
				setup: func(h *harness) { h.drafts.editErr = workflow.ErrNotFound },
				path:  draftPath + "/edit",
			},
			{
				name:  "approve draft",
				setup: func(h *harness) { h.drafts.approveErr = workflow.ErrNotFound; h.reply.replyErr = workflow.ErrNotFound },
				path:  draftPath + "/approve",
			},
			{
				name:  "reject draft",
				setup: func(h *harness) { h.drafts.rejectErr = workflow.ErrNotFound },
				path:  draftPath + "/reject",
			},
			{
				name:  "resolve action",
				setup: func(h *harness) { h.actions.resolveErr = workflow.ErrNotFound },
				path:  actionPath + "/resolve",
			},
			{
				name:  "reopen action",
				setup: func(h *harness) { h.actions.reopenErr = workflow.ErrNotFound },
				path:  actionPath + "/reopen",
			},
			{
				name:  "autopilot property",
				setup: func(h *harness) { h.autopilot.setErr = workflow.ErrNotFound },
				path:  propPath,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h := newHarness(t, true)
				tc.setup(h)
				form := url.Values{"body": {"edited"}, "message": {"hi"}, "enabled": {"true"}}
				rec := h.do(t, "POST", tc.path, owner, formWithCSRF(form), false, false)
				if rec.Code != http.StatusNotFound {
					t.Fatalf("%s = %d body=%q, want 404", tc.name, rec.Code, rec.Body.String())
				}
			})
		}
	})
}

func TestSimulatorGateDisabled(t *testing.T) {
	owner := ownerPrincipal()
	h := newHarness(t, false)
	rec := h.do(t, "POST", "/inbox/"+testConvID.String()+"/simulate", owner, formWithCSRF(url.Values{"message": {"Hola"}}), false, false)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("simulate with mock disabled = %d body=%q, want 404", rec.Code, rec.Body.String())
	}
	if h.messaging.simCalls != 0 {
		t.Fatalf("simulate called %d times with mock disabled, want 0", h.messaging.simCalls)
	}

	htmx := newHarness(t, false)
	rec = htmx.do(t, "POST", "/inbox/"+testConvID.String()+"/simulate", owner, formWithCSRF(url.Values{"message": {"Hola"}}), false, true)
	if rec.Code != http.StatusNotFound || htmx.messaging.simCalls != 0 {
		t.Fatalf("htmx simulate with mock disabled = %d calls=%d, want 404/0", rec.Code, htmx.messaging.simCalls)
	}
}
