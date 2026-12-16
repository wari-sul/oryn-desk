package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wari-sul/oryn-desk/internal/channels"
	"github.com/wari-sul/oryn-desk/internal/config"
	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/properties"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/web"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

var errBoom = errors.New("boom: test failure")

// Mocks for the properties UI lane. The mock services only resolve
// testTenantID: any other tenant gets ErrNotFound, mirroring RLS isolation.

var otherTenantID = uuid.MustParse("99999999-9999-4999-8999-999999999999")

type mockProps struct {
	mu       sync.Mutex
	props    map[uuid.UUID]store.Property
	created  []properties.CreateInput
	replies  int
	basics   int
	archived []uuid.UUID
}

func newMockProps() *mockProps {
	m := &mockProps{props: map[uuid.UUID]store.Property{}}
	m.props[testPropID] = store.Property{
		ID: testPropID, TenantID: testTenantID, Name: "Harbor View Apartment",
		Address: "12 Harbor Lane", Timezone: "America/New_York",
		CheckInTime: "15:00", CheckOutTime: "11:00", PreCheckinWindowHours: 24,
		DoorCodeMode: "fixed", AIRepliesEnabled: true, HostTone: "warm_professional",
		WifiName: "HarborWifi", WifiPassword: "secret-pass", DoorCode: "4242",
		AccessInstructions: "Side gate, code on the keypad.",
	}
	return m
}

func (m *mockProps) checkTenant(tenantID uuid.UUID) error {
	if tenantID != testTenantID {
		return properties.ErrNotFound
	}
	return nil
}

func (m *mockProps) CreateProperty(_ context.Context, tenantID, _ uuid.UUID, in properties.CreateInput) (store.Property, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkTenant(tenantID); err != nil {
		return store.Property{}, err
	}
	if strings.TrimSpace(in.Name) == "" {
		return store.Property{}, properties.ErrValidation
	}
	p := store.Property{
		ID: uuid.New(), TenantID: tenantID, Name: strings.TrimSpace(in.Name),
		Address: in.Address, Timezone: in.Timezone,
		CheckInTime: in.CheckInTime, CheckOutTime: in.CheckOutTime,
		PreCheckinWindowHours: int32(in.PreCheckinWindowHours),
		DoorCodeMode:          "fixed", AIRepliesEnabled: true,
	}
	m.props[p.ID] = p
	m.created = append(m.created, in)
	return p, nil
}

func (m *mockProps) GetProperty(_ context.Context, tenantID, id uuid.UUID) (store.Property, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkTenant(tenantID); err != nil {
		return store.Property{}, err
	}
	p, ok := m.props[id]
	if !ok {
		return store.Property{}, properties.ErrNotFound
	}
	return p, nil
}

func (m *mockProps) ListProperties(_ context.Context, tenantID uuid.UUID) ([]store.Property, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkTenant(tenantID); err != nil {
		return nil, err
	}
	out := make([]store.Property, 0, len(m.props))
	for _, p := range m.props {
		out = append(out, p)
	}
	return out, nil
}

func (m *mockProps) UpdateBasics(_ context.Context, tenantID, id, _ uuid.UUID, in properties.UpdateBasicsInput) (store.Property, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkTenant(tenantID); err != nil {
		return store.Property{}, err
	}
	p, ok := m.props[id]
	if !ok {
		return store.Property{}, properties.ErrNotFound
	}
	if in.Name != nil {
		p.Name = *in.Name
	}
	if in.Address != nil {
		p.Address = *in.Address
	}
	if in.Timezone != nil {
		p.Timezone = *in.Timezone
	}
	if in.CheckInTime != nil {
		p.CheckInTime = *in.CheckInTime
	}
	if in.CheckOutTime != nil {
		p.CheckOutTime = *in.CheckOutTime
	}
	if in.PreCheckinWindowHours != nil {
		p.PreCheckinWindowHours = int32(*in.PreCheckinWindowHours)
	}
	m.props[id] = p
	m.basics++
	return p, nil
}

func (m *mockProps) UpdateReplySettings(_ context.Context, tenantID, id, _ uuid.UUID, in properties.ReplySettingsInput) (store.Property, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkTenant(tenantID); err != nil {
		return store.Property{}, err
	}
	p, ok := m.props[id]
	if !ok {
		return store.Property{}, properties.ErrNotFound
	}
	if in.AIRepliesEnabled != nil {
		p.AIRepliesEnabled = *in.AIRepliesEnabled
	}
	if in.HostTone != nil {
		p.HostTone = *in.HostTone
	}
	if in.ReplyInstructions != nil {
		p.ReplyInstructions = *in.ReplyInstructions
	}
	if in.DoorCodeMode != nil {
		p.DoorCodeMode = *in.DoorCodeMode
	}
	if in.HoldTopics != nil {
		seen := make(map[string]bool, len(*in.HoldTopics))
		for _, raw := range *in.HoldTopics {
			v := strings.ToLower(strings.TrimSpace(raw))
			if !events.IsHoldTopic(v) {
				return store.Property{}, properties.ErrValidation
			}
			seen[v] = true
		}
		out := make([]string, 0, len(seen))
		for _, canonical := range events.HoldTopics {
			if seen[canonical] {
				out = append(out, canonical)
			}
		}
		p.HoldTopics = out
	}
	m.props[id] = p
	m.replies++
	return p, nil
}

func (m *mockProps) ArchiveProperty(_ context.Context, tenantID, id, _ uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkTenant(tenantID); err != nil {
		return err
	}
	if _, ok := m.props[id]; !ok {
		return properties.ErrNotFound
	}
	m.archived = append(m.archived, id)
	return nil
}

type mockSections struct {
	mu   sync.Mutex
	secs map[uuid.UUID][]knowledge.Section
}

func newMockSections() *mockSections {
	return &mockSections{secs: map[uuid.UUID][]knowledge.Section{}}
}

func (m *mockSections) checkTenant(tenantID uuid.UUID) error {
	if tenantID != testTenantID {
		return knowledge.ErrNotFound
	}
	return nil
}

func (m *mockSections) ListSections(_ context.Context, tenantID, propertyID uuid.UUID) ([]knowledge.Section, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkTenant(tenantID); err != nil {
		return nil, err
	}
	return append([]knowledge.Section{}, m.secs[propertyID]...), nil
}

func (m *mockSections) CreateSection(_ context.Context, tenantID, propertyID, _ uuid.UUID, in knowledge.CreateSectionInput) (knowledge.Section, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkTenant(tenantID); err != nil {
		return knowledge.Section{}, err
	}
	if strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Body) == "" {
		return knowledge.Section{}, knowledge.ErrValidation
	}
	vis := in.Visibility
	if vis == "" {
		vis = knowledge.VisibilityGuest
	}
	sec := knowledge.Section{
		ID: uuid.New(), PropertyID: propertyID,
		Title: strings.TrimSpace(in.Title), Body: strings.TrimSpace(in.Body),
		Visibility: vis, Position: len(m.secs[propertyID]) + 1,
	}
	m.secs[propertyID] = append(m.secs[propertyID], sec)
	return sec, nil
}

func (m *mockSections) UpdateSection(_ context.Context, tenantID, propertyID, sectionID, _ uuid.UUID, in knowledge.UpdateSectionInput) (knowledge.Section, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkTenant(tenantID); err != nil {
		return knowledge.Section{}, err
	}
	for i, sec := range m.secs[propertyID] {
		if sec.ID != sectionID {
			continue
		}
		if in.Title != nil {
			if strings.TrimSpace(*in.Title) == "" {
				return knowledge.Section{}, knowledge.ErrValidation
			}
			sec.Title = strings.TrimSpace(*in.Title)
		}
		if in.Body != nil {
			sec.Body = strings.TrimSpace(*in.Body)
		}
		if in.Visibility != nil {
			sec.Visibility = *in.Visibility
		}
		m.secs[propertyID][i] = sec
		return sec, nil
	}
	return knowledge.Section{}, knowledge.ErrNotFound
}

func (m *mockSections) DeleteSection(_ context.Context, tenantID, propertyID, sectionID, _ uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkTenant(tenantID); err != nil {
		return err
	}
	kept := m.secs[propertyID][:0]
	found := false
	for _, sec := range m.secs[propertyID] {
		if sec.ID == sectionID {
			found = true
			continue
		}
		kept = append(kept, sec)
	}
	if !found {
		return knowledge.ErrNotFound
	}
	m.secs[propertyID] = kept
	return nil
}

func (m *mockSections) ReorderSections(_ context.Context, tenantID, propertyID, _ uuid.UUID, orderedIDs []uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkTenant(tenantID); err != nil {
		return err
	}
	if len(orderedIDs) != len(m.secs[propertyID]) {
		return knowledge.ErrValidation
	}
	byID := map[uuid.UUID]knowledge.Section{}
	for _, sec := range m.secs[propertyID] {
		byID[sec.ID] = sec
	}
	out := make([]knowledge.Section, 0, len(orderedIDs))
	for i, id := range orderedIDs {
		sec, ok := byID[id]
		if !ok {
			return knowledge.ErrValidation
		}
		sec.Position = i + 1
		out = append(out, sec)
	}
	m.secs[propertyID] = out
	return nil
}

func (m *mockSections) SaveImportedSections(_ context.Context, tenantID, propertyID, _ uuid.UUID, chosen []knowledge.ParsedSection) ([]knowledge.Section, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkTenant(tenantID); err != nil {
		return nil, err
	}
	if len(chosen) == 0 {
		return nil, knowledge.ErrValidation
	}
	created := make([]knowledge.Section, 0, len(chosen))
	for _, c := range chosen {
		sec := knowledge.Section{
			ID: uuid.New(), PropertyID: propertyID, Title: c.Title, Body: c.Body,
			Visibility: knowledge.VisibilityHost, Position: len(m.secs[propertyID]) + 1,
		}
		m.secs[propertyID] = append(m.secs[propertyID], sec)
		created = append(created, sec)
	}
	return created, nil
}

const validTestToken = "SEAS-1DE2-021X"

type mockTestChat struct {
	mu      sync.Mutex
	thread  workflow.TestThread
	links   map[uuid.UUID][]workflow.TestLinkView
	created []workflow.CreateTestBookingInput
	revoked []uuid.UUID
	listErr error
	postErr error
}

func testThreadMessage(direction, author, body, status string, at time.Time) workflow.TestThreadMessage {
	return workflow.TestThreadMessage{
		ID: testMsgID, Direction: direction, Author: author,
		Body: body, Language: "en", Status: status, CreatedAt: at,
	}
}

func newMockTestChat() *mockTestChat {
	checkIn := time.Date(2026, 6, 20, 15, 0, 0, 0, time.UTC)
	checkOut := time.Date(2026, 6, 22, 11, 0, 0, 0, time.UTC)
	m := &mockTestChat{links: map[uuid.UUID][]workflow.TestLinkView{}}
	m.thread = workflow.TestThread{
		ConversationID: testConvID, PropertyName: "Harbor View Apartment",
		Channel: "airbnb", Timezone: "America/New_York",
		ReservationStatus: "confirmed", CheckIn: &checkIn, CheckOut: &checkOut,
		Messages: []workflow.TestThreadMessage{
			testThreadMessage("inbound", "guest", "What time is check-in?", "received", time.Date(2026, 6, 20, 19, 0, 0, 0, time.UTC)),
			{ID: uuid.MustParse("88888888-8888-4888-8888-888888888888"), Direction: "outbound", Author: "host", Body: "Check-in is at 15:00.", Language: "en", Status: "sent", CreatedAt: time.Date(2026, 6, 20, 19, 5, 0, 0, time.UTC)},
		},
	}
	m.links[testConvID] = []workflow.TestLinkView{{
		ID: uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"), ConversationID: testConvID,
		ReservationID: testPropID, ExpiresAt: time.Now().Add(7 * 24 * time.Hour), CreatedAt: time.Now(),
	}}
	return m
}

func (m *mockTestChat) CreateTestBooking(_ context.Context, tenantID, _ uuid.UUID, in workflow.CreateTestBookingInput) (workflow.CreatedTestBooking, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tenantID != testTenantID {
		return workflow.CreatedTestBooking{}, workflow.ErrNotFound
	}
	if strings.TrimSpace(in.GuestName) == "" {
		return workflow.CreatedTestBooking{}, workflow.ErrValidation
	}
	if in.Status != "inquiry" && in.Status != "confirmed" {
		return workflow.CreatedTestBooking{}, workflow.ErrValidation
	}
	if _, ok := channels.Canonical(in.Channel); !ok {
		return workflow.CreatedTestBooking{}, workflow.ErrValidation
	}
	m.created = append(m.created, in)
	return workflow.CreatedTestBooking{
		LinkID: uuid.New(), ConversationID: testConvID, Token: validTestToken,
		ExpiresAt: time.Now().Add(7 * 24 * time.Hour), Status: in.Status,
	}, nil
}

func (m *mockTestChat) PostGuestMessage(_ context.Context, token, body, _ string) (uuid.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if token != validTestToken {
		return uuid.Nil, workflow.ErrTestLinkNotFound
	}
	if strings.TrimSpace(body) == "" {
		return uuid.Nil, workflow.ErrValidation
	}
	if m.postErr != nil {
		return uuid.Nil, m.postErr
	}
	return testMsgID, nil
}

func (m *mockTestChat) ListTestThread(_ context.Context, token string) (workflow.TestThread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.listErr != nil {
		return workflow.TestThread{}, m.listErr
	}
	if token != validTestToken {
		return workflow.TestThread{}, workflow.ErrTestLinkNotFound
	}
	return m.thread, nil
}

func (m *mockTestChat) RevokeTestLink(_ context.Context, tenantID, linkID, _ uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tenantID != testTenantID {
		return workflow.ErrNotFound
	}
	for _, links := range m.links {
		for _, l := range links {
			if l.ID == linkID {
				m.revoked = append(m.revoked, linkID)
				return nil
			}
		}
	}
	return workflow.ErrNotFound
}

func (m *mockTestChat) ListTestLinks(_ context.Context, tenantID, conversationID uuid.UUID) ([]workflow.TestLinkView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tenantID != testTenantID {
		return nil, workflow.ErrNotFound
	}
	return append([]workflow.TestLinkView{}, m.links[conversationID]...), nil
}

type mockFixedActions struct {
	mu      sync.Mutex
	items   []workflow.ActionItemView
	resolve int
	reopen  int
}

func newMockFixedActions() *mockFixedActions {
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	return &mockFixedActions{items: []workflow.ActionItemView{{
		ID: testActionID, PropertyID: &[]uuid.UUID{testPropID}[0], PropertyName: "Harbor View Apartment",
		Channel: "vrbo",
		Kind:    "damage", Title: "Check bathroom damage", Priority: "high", Status: "open", CreatedAt: at,
	}}}
}

func (m *mockFixedActions) ListActionItems(context.Context, uuid.UUID, bool) ([]workflow.ActionItemView, error) {
	return append([]workflow.ActionItemView{}, m.items...), nil
}
func (m *mockFixedActions) CreateActionItem(context.Context, uuid.UUID, uuid.UUID, *uuid.UUID, *uuid.UUID, string, string, string, string) (uuid.UUID, error) {
	return testActionID, nil
}
func (m *mockFixedActions) ResolveActionItem(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resolve++
	return nil
}
func (m *mockFixedActions) ReopenActionItem(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reopen++
	return nil
}

type mockSessionAuth struct {
	owner *web.Principal
	agent *web.Principal
	other *web.Principal
}

func newMockSessionAuth() *mockSessionAuth {
	agent := ownerPrincipal()
	agent.Role = "agent"
	agent.Email = "agent@example.com"
	other := ownerPrincipal()
	other.TenantID = otherTenantID
	other.Email = "other@example.com"
	return &mockSessionAuth{owner: ownerPrincipal(), agent: agent, other: other}
}

func (m *mockSessionAuth) Login(context.Context, string, string) (*web.Principal, string, error) {
	return m.owner, "owner-session", nil
}

func (m *mockSessionAuth) PrincipalForToken(_ context.Context, token string) (*web.Principal, error) {
	switch token {
	case "agent-session":
		return m.agent, nil
	case "other-session":
		return m.other, nil
	default:
		return m.owner, nil
	}
}

func (m *mockSessionAuth) Logout(context.Context, string) error { return nil }

func (m *mockSessionAuth) ListMemberships(context.Context, uuid.UUID) ([]web.MembershipInfo, error) {
	return []web.MembershipInfo{
		{TenantID: testTenantID, TenantName: "Demo Homes", TenantSlug: "demo-homes", Role: "owner"},
	}, nil
}

func (m *mockSessionAuth) SwitchTenant(context.Context, string, uuid.UUID) (*web.Principal, string, error) {
	return m.owner, "owner-session", nil
}

type propsHarness struct {
	handler   http.Handler
	props     *mockProps
	sections  *mockSections
	testchat  *mockTestChat
	knowledge *mockKnowledge
	drafts    *mockDrafts
	reply     *mockReply
	actions   *mockFixedActions
	log       *bytes.Buffer
}

func newPropsHarness(t *testing.T) *propsHarness {
	t.Helper()
	h := &propsHarness{
		props: newMockProps(), sections: newMockSections(), testchat: newMockTestChat(),
		knowledge: &mockKnowledge{}, drafts: &mockDrafts{}, reply: &mockReply{},
		actions: newMockFixedActions(), log: &bytes.Buffer{},
	}
	srv, err := web.NewServer(web.Deps{
		Config:    config.Config{MockPMSEnabled: true, PreCheckinDefaultHrs: 24},
		Auth:      newMockSessionAuth(),
		PMS:       mockRegistry{},
		Knowledge: h.knowledge,
		Sync:      &mockSync{},
		AI:        &mockAI{},
		Messaging: &mockMessaging{},
		Drafts:    h.drafts,
		Actions:   h.actions,
		Autopilot: &mockAutopilot{},
		Audit:     &mockAudit{},
		Inbox:     &mockInbox{},
		Reply:     h.reply,
		Props:     h.props,
		Sections:  h.sections,
		TestChat:  h.testchat,
		Logger:    slog.New(slog.NewJSONHandler(h.log, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.handler = srv.Handler()
	return h
}

func authedRequest(t *testing.T, method, path string, p *web.Principal, form url.Values) *http.Request {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	req.Host = "example.com"
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if p != nil {
		session := "owner-session"
		if p.TenantID == otherTenantID {
			session = "other-session"
		} else if p.Role == "agent" {
			session = "agent-session"
		}
		req.AddCookie(&http.Cookie{Name: "oryn_desk_session", Value: session})
		if method != http.MethodGet && method != http.MethodHead {
			req.Header.Set("Origin", "http://example.com")
			req.Header.Set("X-CSRF-Token", p.CSRFToken)
		}
	}
	return req
}

func serveRequest(h *propsHarness, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

func TestPropertiesCreate(t *testing.T) {
	owner := ownerPrincipal()
	agent := agentPrincipal()

	t.Run("owner creates and opens detail", func(t *testing.T) {
		h := newPropsHarness(t)
		form := url.Values{
			"name": {"Seaside Studio"}, "address": {"1 Beach Rd"},
			"timezone": {"America/New_York"}, "check_in_time": {"15:00"},
			"check_out_time": {"11:00"}, "pre_checkin_window_hours": {"24"},
		}
		rec := serveRequest(h, authedRequest(t, "POST", "/properties", owner, form))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("create = %d body=%s", rec.Code, rec.Body.String())
		}
		loc := rec.Header().Get("Location")
		if !strings.HasPrefix(loc, "/properties/") {
			t.Fatalf("location = %q, want /properties/<id>", loc)
		}
		if len(h.props.created) != 1 || h.props.created[0].Name != "Seaside Studio" {
			t.Fatalf("created = %+v", h.props.created)
		}
	})

	t.Run("empty name is a readable 400", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := serveRequest(h, authedRequest(t, "POST", "/properties", owner, url.Values{"name": {"  "}}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("empty name = %d, want 400", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "Add property") {
			t.Fatalf("400 page must re-render the list with the create form")
		}
	})

	t.Run("agent cannot create", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := serveRequest(h, authedRequest(t, "POST", "/properties", agent, url.Values{"name": {"X"}}))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("agent create = %d, want 403", rec.Code)
		}
	})

	t.Run("missing csrf is rejected", func(t *testing.T) {
		h := newPropsHarness(t)
		req := httptest.NewRequest("POST", "/properties", strings.NewReader(url.Values{"name": {"X"}}.Encode()))
		req.Host = "example.com"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: "oryn_desk_session", Value: "test-session"})
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("no csrf = %d, want 403", rec.Code)
		}
	})

	t.Run("anonymous is redirected to login", func(t *testing.T) {
		h := newPropsHarness(t)
		req := httptest.NewRequest("GET", "/properties", nil)
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("anon = %d, want 303", rec.Code)
		}
	})
}

func TestPropertyDetail(t *testing.T) {
	owner := ownerPrincipal()
	agent := agentPrincipal()
	path := "/properties/" + testPropID.String()

	t.Run("knowledge tab renders topics, filters, suggested topics, and legacy entries", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := serveRequest(h, authedRequest(t, "GET", path, owner, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("detail = %d body=%s", rec.Code, rec.Body.String()[:min(300, len(rec.Body.String()))])
		}
		body := rec.Body.String()
		for _, want := range []string{
			"Harbor View Apartment",
			`href="/properties/` + testPropID.String() + `"`,
			`href="/properties/` + testPropID.String() + `/access"`,
			`href="/properties/` + testPropID.String() + `/replies"`,
			`href="/properties/` + testPropID.String() + `/simulate"`,
			`href="/properties/` + testPropID.String() + `/details"`,
			"Missing:", "Import file", "+ Add topic",
			"Read-only", "Earlier form", "Earlier notes",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("knowledge tab missing %q", want)
			}
		}
		for _, removed := range []string{"Structured knowledge", "Free-text SOP", "Knowledge history", "Import from PMS"} {
			if strings.Contains(body, removed) {
				t.Fatalf("knowledge tab without integration must not contain %q", removed)
			}
		}
	})

	t.Run("pms button appears only when integration is linked", func(t *testing.T) {
		h := newPropsHarness(t)
		integID := uuid.New()
		p := h.props.props[testPropID]
		p.IntegrationID = &integID
		h.props.props[testPropID] = p
		rec := serveRequest(h, authedRequest(t, "GET", path, owner, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Import from PMS") {
			t.Fatalf("linked property missing Import from PMS button: %d", rec.Code)
		}
	})

	t.Run("each tab renders its own URL", func(t *testing.T) {
		h := newPropsHarness(t)
		cases := []struct {
			suffix string
			wants  []string
		}{
			{"/import", []string{"Import topics from Markdown", "200 KB limit", "Preview topics"}},
			{"/access", []string{"door_code_mode", "wifi_password", "pre_checkin_window_hours", "Only confirmed guests inside the pre-check-in window get these."}},
			{"/replies", []string{
				"AI replies", "Draft for me to review", "Send automatically", "reply_instructions",
				"Always ask me first", "Early check-in / late checkout", "Pricing &amp; fees", "Pets", "Cancellation",
				"Questions matching these wait for your approval",
				"Always comes to you", "Complaints", "Refunds",
			}},
			{"/simulate", []string{"test-links", "Simulate as", "Simulate as Airbnb guest", "Airbnb", "Booking.com", "Vrbo", "Marriott", "Expedia", "Direct"}},
			{"/details", []string{"Save details", "Archive property", "cannot be undone"}},
		}
		for _, tc := range cases {
			rec := serveRequest(h, authedRequest(t, "GET", path+tc.suffix, owner, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d", tc.suffix, rec.Code)
			}
			body := rec.Body.String()
			for _, want := range tc.wants {
				if !strings.Contains(body, want) {
					t.Fatalf("GET %s missing %q", tc.suffix, want)
				}
			}
		}
	})

	t.Run("agent sees no credentials and cannot open import", func(t *testing.T) {
		h := newPropsHarness(t)
		for _, suffix := range []string{"", "/access", "/replies", "/simulate", "/details"} {
			rec := serveRequest(h, authedRequest(t, "GET", path+suffix, agent, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("agent GET %s = %d", suffix, rec.Code)
			}
			body := rec.Body.String()
			for _, leak := range []string{"secret-pass", "4242", "Side gate"} {
				if strings.Contains(body, leak) {
					t.Fatalf("agent %s leaked %q", suffix, leak)
				}
			}
		}
		rec := serveRequest(h, authedRequest(t, "GET", path+"/import", agent, nil))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("agent GET /import = %d, want 403", rec.Code)
		}
	})

	t.Run("removed routes return 404 or 405", func(t *testing.T) {
		h := newPropsHarness(t)
		for _, removed := range []string{"/knowledge/form", "/knowledge/text", "/autopilot"} {
			rec := serveRequest(h, authedRequest(t, "POST", path+removed, owner, url.Values{}))
			if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("removed route %s = %d, want 404/405", removed, rec.Code)
			}
		}
	})

	t.Run("unknown property is a clean 404 across tabs", func(t *testing.T) {
		h := newPropsHarness(t)
		missing := "/properties/12121212-1212-4121-8121-121212121212"
		for _, suffix := range []string{"", "/import", "/access", "/replies", "/simulate", "/details"} {
			rec := serveRequest(h, authedRequest(t, "GET", missing+suffix, owner, nil))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("missing %s = %d, want 404", suffix, rec.Code)
			}
			if strings.Contains(rec.Body.String(), "Harbor View") {
				t.Fatalf("404 leaked property content")
			}
		}
	})
}

func TestBasicsReplyAccessArchive(t *testing.T) {
	owner := ownerPrincipal()
	agent := agentPrincipal()
	base := "/properties/" + testPropID.String()

	t.Run("details save preserves window when omitted", func(t *testing.T) {
		h := newPropsHarness(t)
		form := url.Values{
			"name": {"Harbor View Apartment"}, "address": {"12 Harbor Lane"},
			"timezone": {"America/New_York"}, "check_in_time": {"16:00"},
			"check_out_time": {"10:00"},
		}
		rec := serveRequest(h, authedRequest(t, "POST", base+"/basics", owner, form))
		if rec.Code != http.StatusSeeOther || h.props.basics != 1 {
			t.Fatalf("basics = %d basics=%d body=%s", rec.Code, h.props.basics, rec.Body.String())
		}
		if loc := rec.Header().Get("Location"); loc != base+"/details?saved=basics" {
			t.Fatalf("location = %q", loc)
		}
		if h.props.props[testPropID].PreCheckinWindowHours != 24 {
			t.Fatalf("window = %d, want preserved 24", h.props.props[testPropID].PreCheckinWindowHours)
		}
		rec = serveRequest(h, authedRequest(t, "GET", base+"/details?saved=basics", owner, nil))
		if !strings.Contains(rec.Body.String(), "Property details saved.") {
			t.Fatalf("basics flash missing")
		}
	})

	t.Run("reply save and hold topics", func(t *testing.T) {
		h := newPropsHarness(t)
		form := url.Values{
			"ai_replies_enabled": {"true"}, "autopilot_enabled": {"false"},
			"host_tone": {"concise_friendly"}, "reply_instructions": {"Greet by name."},
			"hold_topics": {"early_late", "pets"},
		}
		rec := serveRequest(h, authedRequest(t, "POST", base+"/reply", owner, form))
		if rec.Code != http.StatusSeeOther || h.props.replies != 1 {
			t.Fatalf("reply = %d replies=%d body=%s", rec.Code, h.props.replies, rec.Body.String())
		}
		if loc := rec.Header().Get("Location"); loc != base+"/replies?saved=reply" {
			t.Fatalf("location = %q", loc)
		}
		got := h.props.props[testPropID].HoldTopics
		if len(got) != 2 || got[0] != "early_late" || got[1] != "pets" {
			t.Fatalf("saved hold_topics = %v, want [early_late pets]", got)
		}
		rec = serveRequest(h, authedRequest(t, "GET", base+"/replies", owner, nil))
		body := rec.Body.String()
		if !strings.Contains(body, `value="early_late" checked`) || !strings.Contains(body, `value="pets" checked`) {
			t.Fatalf("replies GET missing checked hold topics")
		}
		if strings.Contains(body, `value="pricing_fees" checked`) || strings.Contains(body, `value="cancellation" checked`) {
			t.Fatalf("replies GET checked unselected hold topics")
		}

		// Submitting the replies form with no checkboxes ticked clears hold_topics.
		clearForm := url.Values{
			"ai_replies_enabled": {"true"}, "autopilot_enabled": {"false"},
			"host_tone": {"concise_friendly"}, "reply_instructions": {"Greet by name."},
		}
		rec = serveRequest(h, authedRequest(t, "POST", base+"/reply", owner, clearForm))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("clear hold_topics = %d", rec.Code)
		}
		if got := h.props.props[testPropID].HoldTopics; len(got) != 0 {
			t.Fatalf("hold_topics after clearing = %v, want empty", got)
		}

		// Invalid hold topic is rejected with 400.
		badForm := url.Values{"hold_topics": {"not_a_real_topic"}}
		rec = serveRequest(h, authedRequest(t, "POST", base+"/reply", owner, badForm))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid hold_topics = %d, want 400", rec.Code)
		}
	})

	t.Run("agent cannot write", func(t *testing.T) {
		for _, p := range []string{"/basics", "/reply", "/access", "/archive", "/sections", "/sections/bulk-visibility"} {
			h := newPropsHarness(t)
			rec := serveRequest(h, authedRequest(t, "POST", base+p, agent, url.Values{"confirm": {"yes"}, "visibility": {"guest"}}))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("agent POST %s = %d, want 403", p, rec.Code)
			}
		}
	})

	t.Run("access rejects bad door mode", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := serveRequest(h, authedRequest(t, "POST", base+"/access", owner, url.Values{"door_code_mode": {"brain"}}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad door mode = %d, want 400", rec.Code)
		}
	})

	t.Run("access saves with door mode", func(t *testing.T) {
		h := newPropsHarness(t)
		form := url.Values{
			"wifi_name": {"HarborWifi"}, "access_instructions": {"Side gate."},
			"door_code_mode": {"phone_last4"}, "pre_checkin_window_hours": {"12"},
		}
		rec := serveRequest(h, authedRequest(t, "POST", base+"/access", owner, form))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("access = %d body=%s", rec.Code, rec.Body.String())
		}
		if loc := rec.Header().Get("Location"); loc != base+"/access?saved=access" {
			t.Fatalf("location = %q", loc)
		}
	})

	t.Run("archive needs confirmation and redirects to the list", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := serveRequest(h, authedRequest(t, "POST", base+"/archive", owner, url.Values{}))
		if rec.Code != http.StatusBadRequest || len(h.props.archived) != 0 {
			t.Fatalf("unconfirmed archive = %d archived=%d, want 400/0", rec.Code, len(h.props.archived))
		}
		rec = serveRequest(h, authedRequest(t, "POST", base+"/archive", owner, url.Values{"confirm": {"yes"}}))
		if rec.Code != http.StatusSeeOther || len(h.props.archived) != 1 {
			t.Fatalf("archive = %d archived=%d", rec.Code, len(h.props.archived))
		}
		if loc := rec.Header().Get("Location"); loc != "/properties?saved=archived" {
			t.Fatalf("location = %q", loc)
		}
	})
}

func TestSectionsCRUD(t *testing.T) {
	owner := ownerPrincipal()
	base := "/properties/" + testPropID.String()

	sectionID := func(t *testing.T, h *propsHarness, n int) uuid.UUID {
		t.Helper()
		secs := h.sections.secs[testPropID]
		if len(secs) <= n {
			t.Fatalf("only %d sections, want %d", len(secs), n+1)
		}
		return secs[n].ID
	}

	t.Run("create defaults to host only", func(t *testing.T) {
		h := newPropsHarness(t)
		form := url.Values{"title": {"House rules"}, "body": {"No smoking.\nQuiet after 22:00."}}
		rec := serveRequest(h, authedRequest(t, "POST", base+"/sections", owner, form))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("create = %d body=%s", rec.Code, rec.Body.String())
		}
		id := sectionID(t, h, 0)
		if h.sections.secs[testPropID][0].Visibility != knowledge.VisibilityHost {
			t.Fatalf("new section must default to host only")
		}
		if loc := rec.Header().Get("Location"); !strings.Contains(loc, "topic="+id.String()) {
			t.Fatalf("create redirect = %q, want selected topic", loc)
		}
	})

	t.Run("empty title is a 400", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := serveRequest(h, authedRequest(t, "POST", base+"/sections", owner, url.Values{"title": {"  "}, "body": {"x"}}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("empty title = %d, want 400", rec.Code)
		}
	})

	t.Run("update edit, visibility toggle, bulk visibility, reorder, and delete", func(t *testing.T) {
		h := newPropsHarness(t)
		for _, title := range []string{"First", "Second", "Third"} {
			rec := serveRequest(h, authedRequest(t, "POST", base+"/sections", owner, url.Values{"title": {title}, "body": {"Body " + title}}))
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("create %s = %d", title, rec.Code)
			}
		}
		first, second, third := sectionID(t, h, 0), sectionID(t, h, 1), sectionID(t, h, 2)
		rec := serveRequest(h, authedRequest(t, "POST", base+"/sections/"+first.String(), owner,
			url.Values{"title": {"First edited"}, "body": {"New body"}, "visibility": {"guest"}}))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("update = %d", rec.Code)
		}
		if got := h.sections.secs[testPropID][0]; got.Title != "First edited" || got.Visibility != "guest" {
			t.Fatalf("updated = %+v", got)
		}

		// One-click visibility toggle flips second to guest and back to host.
		rec = serveRequest(h, authedRequest(t, "POST", base+"/sections/"+second.String()+"/visibility", owner,
			url.Values{"visibility": {"guest"}}))
		if rec.Code != http.StatusSeeOther || h.sections.secs[testPropID][1].Visibility != "guest" {
			t.Fatalf("toggle guest = %d vis=%q", rec.Code, h.sections.secs[testPropID][1].Visibility)
		}
		rec = serveRequest(h, authedRequest(t, "POST", base+"/sections/"+second.String()+"/visibility", owner,
			url.Values{"visibility": {"host"}}))
		if rec.Code != http.StatusSeeOther || h.sections.secs[testPropID][1].Visibility != "host" {
			t.Fatalf("toggle host = %d vis=%q", rec.Code, h.sections.secs[testPropID][1].Visibility)
		}

		// Bulk visibility updates only selected IDs; unselected third stays host.
		bulk := url.Values{"visibility": {"guest"}, "section_ids": {first.String(), second.String()}}
		rec = serveRequest(h, authedRequest(t, "POST", base+"/sections/bulk-visibility", owner, bulk))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("bulk guest = %d body=%s", rec.Code, rec.Body.String())
		}
		if h.sections.secs[testPropID][1].Visibility != "guest" || h.sections.secs[testPropID][2].Visibility != "host" {
			t.Fatalf("bulk visibility leaked to unselected row: %+v", h.sections.secs[testPropID])
		}
		rec = serveRequest(h, authedRequest(t, "POST", base+"/sections/bulk-visibility", owner, url.Values{"visibility": {"guest"}}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("empty bulk selection = %d, want 400", rec.Code)
		}

		rec = serveRequest(h, authedRequest(t, "POST", base+"/sections/move", owner,
			url.Values{"section_id": {second.String()}, "direction": {"up"}}))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("move = %d", rec.Code)
		}
		if got := h.sections.secs[testPropID][0].ID; got != second {
			t.Fatalf("second section did not move up")
		}
		rec = serveRequest(h, authedRequest(t, "POST", base+"/sections/"+first.String()+"/delete", owner, url.Values{}))
		if rec.Code != http.StatusSeeOther || len(h.sections.secs[testPropID]) != 2 {
			t.Fatalf("delete = %d remaining=%d", rec.Code, len(h.sections.secs[testPropID]))
		}
		_ = third
		rec = serveRequest(h, authedRequest(t, "POST", base+"/sections/move", owner,
			url.Values{"section_id": {second.String()}, "direction": {"sideways"}}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad direction = %d, want 400", rec.Code)
		}
	})

	t.Run("host-only topics never become guest visible through any action", func(t *testing.T) {
		h := newPropsHarness(t)
		// Create host-only topic without explicit visibility.
		rec := serveRequest(h, authedRequest(t, "POST", base+"/sections", owner, url.Values{
			"title": {"Owner alarm"}, "body": {"Panel is behind coat closet."},
		}))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("create host topic = %d", rec.Code)
		}
		// Create a second guest topic so reorder and bulk actions have another target.
		rec = serveRequest(h, authedRequest(t, "POST", base+"/sections", owner, url.Values{
			"title": {"Parking"}, "body": {"Spot 4."}, "visibility": {"guest"},
		}))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("create guest topic = %d", rec.Code)
		}
		hostID, guestID := sectionID(t, h, 0), sectionID(t, h, 1)

		// Updating title/body without visibility MUST preserve host visibility.
		rec = serveRequest(h, authedRequest(t, "POST", base+"/sections/"+hostID.String(), owner, url.Values{
			"title": {"Owner alarm updated"}, "body": {"Still internal."},
		}))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("update without visibility = %d", rec.Code)
		}
		if h.sections.secs[testPropID][0].Visibility != knowledge.VisibilityHost {
			t.Fatalf("update without visibility flipped host-only topic to %q", h.sections.secs[testPropID][0].Visibility)
		}

		// Reorder must preserve host visibility.
		rec = serveRequest(h, authedRequest(t, "POST", base+"/sections/move", owner, url.Values{
			"section_id": {hostID.String()}, "direction": {"down"},
		}))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("move = %d", rec.Code)
		}
		for _, sec := range h.sections.secs[testPropID] {
			if sec.ID == hostID && sec.Visibility != knowledge.VisibilityHost {
				t.Fatalf("reorder flipped host-only topic to %q", sec.Visibility)
			}
		}

		// Bulk visibility on the guest topic must leave the host topic untouched.
		rec = serveRequest(h, authedRequest(t, "POST", base+"/sections/bulk-visibility", owner, url.Values{
			"visibility": {"guest"}, "section_ids": {guestID.String()},
		}))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("bulk = %d", rec.Code)
		}
		for _, sec := range h.sections.secs[testPropID] {
			if sec.ID == hostID && sec.Visibility != knowledge.VisibilityHost {
				t.Fatalf("bulk action flipped unselected host-only topic to %q", sec.Visibility)
			}
		}

		// One-click toggle rejects empty or bogus visibility values.
		for _, bad := range []string{"", "public", "all"} {
			rec = serveRequest(h, authedRequest(t, "POST", base+"/sections/"+hostID.String()+"/visibility", owner, url.Values{
				"visibility": {bad},
			}))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("bad visibility %q = %d, want 400", bad, rec.Code)
			}
			for _, sec := range h.sections.secs[testPropID] {
				if sec.ID == hostID && sec.Visibility != knowledge.VisibilityHost {
					t.Fatalf("bad visibility request flipped host-only topic to %q", sec.Visibility)
				}
			}
		}

		// Import without ticking guest keeps imported topics host-only.
		rec = serveRequest(h, authedRequest(t, "POST", base+"/knowledge/import/save", owner, url.Values{
			"markdown": {"## Staff notes\nSpare key with building desk."}, "include": {"0"},
		}))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("import save = %d", rec.Code)
		}
		for _, sec := range h.sections.secs[testPropID] {
			if sec.Title == "Staff notes" && sec.Visibility != knowledge.VisibilityHost {
				t.Fatalf("imported topic without guest tick became %q", sec.Visibility)
			}
		}
	})

	t.Run("cross-tenant isolation and missing csrf rejected", func(t *testing.T) {
		h := newPropsHarness(t)
		other := ownerPrincipal()
		other.TenantID = otherTenantID

		// Other tenant cannot view property tabs.
		for _, suffix := range []string{"", "/access", "/replies", "/simulate", "/details"} {
			rec := serveRequest(h, authedRequest(t, "GET", base+suffix, other, nil))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("other tenant GET %s = %d, want 404", suffix, rec.Code)
			}
		}
		// Other tenant cannot mutate topics.
		rec := serveRequest(h, authedRequest(t, "POST", base+"/sections", other, url.Values{"title": {"X"}, "body": {"Y"}}))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("other tenant POST /sections = %d, want 404", rec.Code)
		}
		// Missing CSRF is rejected on write routes.
		for _, path := range []string{"/sections", "/sections/bulk-visibility", "/access", "/reply", "/basics"} {
			req := httptest.NewRequest("POST", base+path, strings.NewReader("title=x&body=y"))
			req.Host = "example.com"
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", "http://example.com")
			req.AddCookie(&http.Cookie{Name: "oryn_desk_session", Value: "owner-session"})
			rec := httptest.NewRecorder()
			h.handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("missing csrf POST %s = %d, want 403", path, rec.Code)
			}
		}
		// A host-only topic body never prefills ?new=1 or gets saved into a guest-visible row.
		const secretBody = "INTERNAL-ALARM-9944-NEVER-GUEST"
		rec = serveRequest(h, authedRequest(t, "POST", base+"/sections", owner, url.Values{
			"title": {"Alarm panel"}, "body": {secretBody},
		}))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("create alarm topic = %d", rec.Code)
		}
		rec = serveRequest(h, authedRequest(t, "GET", base+"?new=1", owner, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("new topic page = %d", rec.Code)
		}
		seg := rec.Body.String()
		if i := strings.Index(seg, `id="topic-editor-form"`); i >= 0 {
			formHTML := seg[i:]
			if j := strings.Index(formHTML, "</form>"); j >= 0 {
				formHTML = formHTML[:j]
			}
			if strings.Contains(formHTML, secretBody) {
				t.Fatalf("new topic editor prefilled host-only section body")
			}
		} else {
			t.Fatalf("new topic editor missing")
		}
		// Creating a new guest-visible topic never copies or leaks the host-only section body.
		rec = serveRequest(h, authedRequest(t, "POST", base+"/sections", owner, url.Values{
			"title": {"Pool hours"}, "body": {"Open 08:00 to 21:00."}, "visibility": {"guest"},
		}))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("create guest topic = %d", rec.Code)
		}
		for _, sec := range h.sections.secs[testPropID] {
			if sec.Visibility == knowledge.VisibilityGuest && strings.Contains(sec.Body, secretBody) {
				t.Fatalf("host-only section body saved into guest-visible row: %+v", sec)
			}
		}
	})
}

func TestImportPreviewAndSave(t *testing.T) {
	owner := ownerPrincipal()
	agent := agentPrincipal()
	base := "/properties/" + testPropID.String()
	doc := "## House rules\nNo smoking inside.\n\n## Wi-Fi\nWi-Fi password: Seaside2024\n"

	t.Run("preview highlights suspects and keeps line breaks", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := serveRequest(h, authedRequest(t, "POST", base+"/knowledge/import/preview", owner, url.Values{"markdown": {doc}}))
		if rec.Code != http.StatusOK {
			t.Fatalf("preview = %d body=%s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		for _, want := range []string{"House rules", "Wi-Fi", "Seaside2024", "Put this in Access instead", "Guests can see", "Import 2 topics"} {
			if !strings.Contains(body, want) {
				t.Fatalf("preview missing %q", want)
			}
		}
		if strings.Contains(body, `name="guest_0" value="1" checked`) || strings.Contains(body, `name="guest_1" value="1" checked`) {
			t.Fatalf("Guests can see must be off by default in import preview")
		}
		if strings.Contains(body, `checked`) && !strings.Contains(body, `name="include"`) {
			t.Fatalf("preview must carry include checkboxes")
		}
	})

	t.Run("upload .md file previews the same way", func(t *testing.T) {
		h := newPropsHarness(t)
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		fw, err := w.CreateFormFile("md_file", "listing.md")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(fw, doc); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", base+"/knowledge/import/preview", &buf)
		req.Host = "example.com"
		req.Header.Set("Content-Type", w.FormDataContentType())
		req.AddCookie(&http.Cookie{Name: "oryn_desk_session", Value: "owner-session"})
		req.Header.Set("Origin", "http://example.com")
		req.Header.Set("X-CSRF-Token", "test-csrf-token")
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("upload preview = %d body=%s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "Put this in Access instead") {
			t.Fatalf("upload preview must flag suspect lines")
		}
	})
	t.Run("multipart field token passes csrf without a header", func(t *testing.T) {
		h := newPropsHarness(t)
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		if err := w.WriteField("csrf_token", "test-csrf-token"); err != nil {
			t.Fatal(err)
		}
		if err := w.WriteField("markdown", doc); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", base+"/knowledge/import/preview", &buf)
		req.Host = "example.com"
		req.Header.Set("Content-Type", w.FormDataContentType())
		req.Header.Set("Origin", "http://example.com")
		req.AddCookie(&http.Cookie{Name: "oryn_desk_session", Value: "owner-session"})
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("multipart field token = %d, want 200 (CSRF must accept field tokens on uploads)", rec.Code)
		}
	})
	t.Run("empty file part does not shadow pasted text", func(t *testing.T) {
		h := newPropsHarness(t)
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		if _, err := w.CreateFormFile("md_file", ""); err != nil {
			t.Fatal(err)
		}
		if err := w.WriteField("markdown", doc); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", base+"/knowledge/import/preview", &buf)
		req.Host = "example.com"
		req.Header.Set("Content-Type", w.FormDataContentType())
		req.AddCookie(&http.Cookie{Name: "oryn_desk_session", Value: "owner-session"})
		req.Header.Set("Origin", "http://example.com")
		req.Header.Set("X-CSRF-Token", "test-csrf-token")
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("pasted-text preview = %d body=%s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "Put this in Access instead") {
			t.Fatalf("pasted text must win over the empty file part")
		}
	})

	t.Run("empty document is a 400", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := serveRequest(h, authedRequest(t, "POST", base+"/knowledge/import/preview", owner, url.Values{"markdown": {"   "}}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("empty = %d, want 400", rec.Code)
		}
	})

	t.Run("oversized document gets a readable error", func(t *testing.T) {
		h := newPropsHarness(t)
		big := "## Big\n" + strings.Repeat("x", 200*1024)
		rec := serveRequest(h, authedRequest(t, "POST", base+"/knowledge/import/preview", owner, url.Values{"markdown": {big}}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("oversized = %d, want 400", rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "200 KB") || !strings.Contains(strings.ToLower(body), "trim") {
			t.Fatalf("oversized error must name the limit and how to fix it: %s", body[:min(300, len(body))])
		}
	})

	t.Run("save stores chosen sections host only unless ticked guest", func(t *testing.T) {
		h := newPropsHarness(t)
		form := url.Values{"markdown": {doc}, "include": {"0"}, "guest_0": {"1"}}
		rec := serveRequest(h, authedRequest(t, "POST", base+"/knowledge/import/save", owner, form))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("save = %d body=%s", rec.Code, rec.Body.String())
		}
		secs := h.sections.secs[testPropID]
		if len(secs) != 1 || secs[0].Title != "House rules" {
			t.Fatalf("imported = %+v", secs)
		}
		if secs[0].Visibility != knowledge.VisibilityGuest {
			t.Fatalf("ticked section must be guest visible, got %q", secs[0].Visibility)
		}
	})

	t.Run("save with nothing ticked is a 400", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := serveRequest(h, authedRequest(t, "POST", base+"/knowledge/import/save", owner, url.Values{"markdown": {doc}}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("unticked save = %d, want 400", rec.Code)
		}
	})

	t.Run("agent cannot import", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := serveRequest(h, authedRequest(t, "POST", base+"/knowledge/import/preview", agent, url.Values{"markdown": {doc}}))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("agent preview = %d, want 403", rec.Code)
		}
		rec = serveRequest(h, authedRequest(t, "POST", base+"/knowledge/import/save", agent, url.Values{"markdown": {doc}, "include": {"0"}}))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("agent save = %d, want 403", rec.Code)
		}
	})
}

func TestTestBookingAndRevoke(t *testing.T) {
	owner := ownerPrincipal()
	base := "/properties/" + testPropID.String()

	bookingForm := url.Values{
		"channel":    {"booking"},
		"guest_name": {"Test Guest"}, "guest_phone": {"+1 555 0100"},
		"check_in": {"2026-06-20T15:00"}, "check_out": {"2026-06-22T11:00"},
		"status": {"inquiry"}, "language": {"en"},
	}

	t.Run("inquiry shows the access code and guest sign-in address once without warnings", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := serveRequest(h, authedRequest(t, "POST", base+"/test-links", owner, bookingForm))
		if rec.Code != http.StatusOK {
			t.Fatalf("booking = %d body=%s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		for _, want := range []string{validTestToken, "Copy", "/guest", "Booking.com"} {
			if !strings.Contains(body, want) {
				t.Fatalf("one-time code box missing %q", want)
			}
		}
		if strings.Contains(body, "/t/"+validTestToken) {
			t.Fatalf("simulate result must not show legacy /t/ token path")
		}
		if strings.Contains(body, "real Wi-Fi password") {
			t.Fatalf("inquiry must not carry the confirmed warning")
		}
		if len(h.testchat.created) != 1 || h.testchat.created[0].GuestName != "Test Guest" || h.testchat.created[0].Channel != "booking" {
			t.Fatalf("created = %+v", h.testchat.created)
		}
	})

	t.Run("confirmed warns about real credentials", func(t *testing.T) {
		h := newPropsHarness(t)
		form := url.Values{
			"channel": {"airbnb"}, "guest_name": {"Test Guest"}, "check_in": {"2026-06-20T15:00"},
			"check_out": {"2026-06-22T11:00"}, "status": {"confirmed"},
		}
		rec := serveRequest(h, authedRequest(t, "POST", base+"/test-links", owner, form))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "real Wi-Fi password") {
			t.Fatalf("confirmed = %d, want the credential warning", rec.Code)
		}
	})

	t.Run("bad input is a 400", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := serveRequest(h, authedRequest(t, "POST", base+"/test-links", owner, url.Values{
			"channel": {"airbnb"}, "guest_name": {"  "}, "check_in": {"2026-06-20T15:00"}, "check_out": {"2026-06-22T11:00"},
		}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("empty name = %d, want 400", rec.Code)
		}
		rec = serveRequest(h, authedRequest(t, "POST", base+"/test-links", owner, url.Values{
			"channel": {"airbnb"}, "guest_name": {"T"}, "check_in": {"not-a-date"}, "check_out": {"2026-06-22T11:00"},
		}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad date = %d, want 400", rec.Code)
		}
		rec = serveRequest(h, authedRequest(t, "POST", base+"/test-links", owner, url.Values{
			"guest_name": {"T"}, "check_in": {"2026-06-20T15:00"}, "check_out": {"2026-06-22T11:00"},
		}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("missing channel = %d, want 400", rec.Code)
		}
		rec = serveRequest(h, authedRequest(t, "POST", base+"/test-links", owner, url.Values{
			"channel": {"carrier_pigeon"}, "guest_name": {"T"}, "check_in": {"2026-06-20T15:00"}, "check_out": {"2026-06-22T11:00"},
		}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid channel = %d, want 400", rec.Code)
		}
	})

	t.Run("links list in thread details and revoke", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := serveRequest(h, authedRequest(t, "GET", "/inbox/"+testConvID.String(), owner, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Simulation codes") {
			t.Fatalf("thread details must list simulation codes: %d", rec.Code)
		}
		linkID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		rec = serveRequest(h, authedRequest(t, "POST", "/inbox/"+testConvID.String()+"/test-links/"+linkID+"/revoke", owner, url.Values{}))
		if rec.Code != http.StatusSeeOther || len(h.testchat.revoked) != 1 {
			t.Fatalf("revoke = %d revoked=%d", rec.Code, len(h.testchat.revoked))
		}
		rec = serveRequest(h, authedRequest(t, "POST", "/inbox/"+testConvID.String()+"/test-links/12121212-1212-4121-8121-121212121212/revoke", owner, url.Values{}))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("unknown link revoke = %d, want 404", rec.Code)
		}
	})
}

func guestAuthedRequest(method, path, code string, form url.Values) *http.Request {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	req.Host = "example.com"
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if code != "" {
		req.AddCookie(&http.Cookie{Name: "oryn_guest_code", Value: code})
	}
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Origin", "http://example.com")
	}
	return req
}

func guestCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == "oryn_guest_code" {
			return c
		}
	}
	t.Fatalf("no guest cookie in response")
	return nil
}

func TestGuestSignIn(t *testing.T) {
	t.Run("sign-in page shows without a cookie", func(t *testing.T) {
		h := newPropsHarness(t)
		req := httptest.NewRequest("GET", "/guest", nil)
		req.Host = "example.com"
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("guest page = %d", rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{"Simulate a guest", "Access code", "guest-code"} {
			if !strings.Contains(body, want) {
				t.Fatalf("sign-in page missing %q", want)
			}
		}
		if strings.Contains(body, "guest-body") {
			t.Fatalf("chat must not render without a code")
		}
		assertGuestHeaders(t, rec)
	})

	t.Run("wrong expired and revoked codes share one error", func(t *testing.T) {
		for _, code := range []string{"wrong-code", "expired-code", "revoked-code"} {
			h := newPropsHarness(t)
			rec := httptest.NewRecorder()
			h.handler.ServeHTTP(rec, guestAuthedRequest("POST", "/guest/sign-in", "", url.Values{"code": {code}}))
			if rec.Code != http.StatusOK {
				t.Fatalf("bad code %q = %d, want the sign-in page again", code, rec.Code)
			}
			if !strings.Contains(rec.Body.String(), "not valid") {
				t.Fatalf("bad code %q must show the generic error", code)
			}
			for _, c := range rec.Result().Cookies() {
				if c.Name == "oryn_guest_code" && c.Value != "" && c.MaxAge >= 0 {
					t.Fatalf("bad code %q must not set a session cookie", code)
				}
			}
		}
	})

	t.Run("valid code sets a scoped cookie", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, guestAuthedRequest("POST", "/guest/sign-in", "", url.Values{"code": {validTestToken}}))
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/guest" {
			t.Fatalf("sign-in = %d loc=%q, want 303 /guest", rec.Code, rec.Header().Get("Location"))
		}
		c := guestCookie(t, rec)
		if c.Path != "/guest" {
			t.Fatalf("cookie path = %q, want /guest", c.Path)
		}
		if !c.HttpOnly {
			t.Fatalf("guest cookie must be HttpOnly")
		}
		if c.SameSite != http.SameSiteLaxMode {
			t.Fatalf("guest cookie SameSite = %v, want Lax", c.SameSite)
		}
	})

	t.Run("sign-in rate limits repeated guesses", func(t *testing.T) {
		h := newPropsHarness(t)
		var rec *httptest.ResponseRecorder
		for i := 0; i < 11; i++ {
			rec = httptest.NewRecorder()
			h.handler.ServeHTTP(rec, guestAuthedRequest("POST", "/guest/sign-in", "", url.Values{"code": {"nope-guess"}}))
		}
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Too many attempts") {
			t.Fatalf("11th guess = %d, want the rate limit page", rec.Code)
		}
		if !strings.Contains(rec.Header().Get("Retry-After"), "60") {
			t.Fatalf("rate limit must carry Retry-After")
		}
	})

	t.Run("confusable letters map to digits", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, guestAuthedRequest("POST", "/guest/sign-in", "", url.Values{"code": {"seas-ide2-o21x"}}))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("confusable code = %d, want 303 after O/0 and I/1 mapping", rec.Code)
		}
		if got := guestCookie(t, rec).Value; got != validTestToken {
			t.Fatalf("cookie = %q, want normalized %q", got, validTestToken)
		}
	})

	t.Run("sign-out clears the cookie", func(t *testing.T) {
		h := newPropsHarness(t)
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, guestAuthedRequest("POST", "/guest/sign-out", validTestToken, url.Values{}))
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/guest" {
			t.Fatalf("sign-out = %d loc=%q", rec.Code, rec.Header().Get("Location"))
		}
		c := guestCookie(t, rec)
		if c.MaxAge >= 0 || c.Path != "/guest" {
			t.Fatalf("sign-out must clear the scoped cookie: %+v", c)
		}
	})
}

func TestGuestChat(t *testing.T) {
	t.Run("chat shows inbound and sent only", func(t *testing.T) {
		h := newPropsHarness(t)
		req := guestAuthedRequest("GET", "/guest", validTestToken, nil)
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("guest page = %d", rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{
			"Simulating a guest on Airbnb", "Harbor View Apartment",
			"What time is check-in?", "Check-in is at 15:00.",
			"The host will reply", "guest-body", "setInterval", "noindex",
			"Sign out",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("guest page missing %q", want)
			}
		}
		for _, leak := range []string{"/t/", "csrf", "draft", "hx-post", "/inbox", "tabler.min.js", "layout"} {
			if strings.Contains(strings.ToLower(body), leak) {
				t.Fatalf("guest page leaked dashboard content %q", leak)
			}
		}
		assertGuestHeaders(t, rec)
	})

	t.Run("bad cookie returns to sign-in with one error", func(t *testing.T) {
		h := newPropsHarness(t)
		req := guestAuthedRequest("GET", "/guest", "stale-code", nil)
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "not valid") {
			t.Fatalf("stale cookie = %d, want the generic sign-in error", rec.Code)
		}
	})

	t.Run("feed is messages only", func(t *testing.T) {
		h := newPropsHarness(t)
		req := guestAuthedRequest("GET", "/guest/feed", validTestToken, nil)
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("feed = %d", rec.Code)
		}
		var out struct {
			Messages []map[string]any `json:"messages"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("feed json: %v", err)
		}
		if len(out.Messages) != 2 {
			t.Fatalf("feed messages = %d, want 2", len(out.Messages))
		}
		for _, m := range out.Messages {
			if len(m) != 4 {
				t.Fatalf("feed message carries extra keys: %v", m)
			}
			for _, k := range []string{"id", "from", "body", "at"} {
				if _, ok := m[k]; !ok {
					t.Fatalf("feed message missing %q: %v", k, m)
				}
			}
		}
		if out.Messages[0]["at"] != "Jun 20, 15:00" {
			t.Fatalf("feed time = %v, want property-zone Jun 20, 15:00", out.Messages[0]["at"])
		}
		assertGuestHeaders(t, rec)
	})

	t.Run("feed without a cookie is a 404", func(t *testing.T) {
		h := newPropsHarness(t)
		req := guestAuthedRequest("GET", "/guest/feed", "", nil)
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("anonymous feed = %d, want 404", rec.Code)
		}
	})

	t.Run("cross-site post is rejected", func(t *testing.T) {
		for name, setup := range map[string]func(*http.Request){
			"no origin": func(r *http.Request) {
				r.Header.Del("Origin")
			},
			"null origin without metadata": func(r *http.Request) {
				r.Header.Set("Origin", "null")
			},
			"cross-site": func(r *http.Request) {
				r.Header.Set("Origin", "https://evil.example")
			},
			"fetch cross-site": func(r *http.Request) {
				r.Header.Set("Origin", "http://example.com")
				r.Header.Set("Sec-Fetch-Site", "cross-site")
			},
		} {
			t.Run(name, func(t *testing.T) {
				h := newPropsHarness(t)
				req := guestAuthedRequest("POST", "/guest/messages", validTestToken, url.Values{"body": {"hello"}})
				setup(req)
				rec := httptest.NewRecorder()
				h.handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("%s post = %d, want 403", name, rec.Code)
				}
			})
		}
	})

	t.Run("post without a cookie redirects to sign-in", func(t *testing.T) {
		h := newPropsHarness(t)
		req := guestAuthedRequest("POST", "/guest/messages", "", url.Values{"body": {"hello"}})
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/guest" {
			t.Fatalf("anonymous post = %d loc=%q, want 303 /guest", rec.Code, rec.Header().Get("Location"))
		}
	})

	t.Run("same-origin post sends and redirects", func(t *testing.T) {
		h := newPropsHarness(t)
		req := guestAuthedRequest("POST", "/guest/messages", validTestToken, url.Values{"body": {"hello there"}})
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/guest" {
			t.Fatalf("post = %d loc=%q, want 303 to the chat", rec.Code, rec.Header().Get("Location"))
		}
	})

	t.Run("null origin with same-origin fetch metadata is accepted", func(t *testing.T) {
		h := newPropsHarness(t)
		req := guestAuthedRequest("POST", "/guest/messages", validTestToken, url.Values{"body": {"quirky browser"}})
		req.Header.Set("Origin", "null")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("null origin same-origin post = %d, want 303", rec.Code)
		}
	})

	t.Run("empty and rate limited posts are kind", func(t *testing.T) {
		h := newPropsHarness(t)
		req := guestAuthedRequest("POST", "/guest/messages", validTestToken, url.Values{"body": {"   "}})
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Write a message first.") {
			t.Fatalf("empty post = %d, want a friendly 400", rec.Code)
		}
		h.testchat.postErr = workflow.ErrRateLimited
		req = guestAuthedRequest("POST", "/guest/messages", validTestToken, url.Values{"body": {"again"}})
		rec = httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
			t.Fatalf("limited post = %d, want 429 with Retry-After", rec.Code)
		}
		if !strings.Contains(strings.ToLower(rec.Body.String()), "wait") {
			t.Fatalf("rate limit page must tell the guest to wait")
		}
	})

	t.Run("backend errors never leak the code into logs", func(t *testing.T) {
		h := newPropsHarness(t)
		h.testchat.listErr = errBoom
		req := guestAuthedRequest("GET", "/guest", validTestToken, nil)
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("error page = %d, want 500", rec.Code)
		}
		if strings.Contains(h.log.String(), validTestToken) {
			t.Fatalf("log leaked the access code: %s", h.log.String())
		}
	})
}

func assertGuestHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}
	if got := rec.Header().Get("X-Robots-Tag"); !strings.Contains(got, "noindex") {
		t.Fatalf("X-Robots-Tag = %q, want noindex", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if csp == "" || strings.Contains(csp, "https:") {
		t.Fatalf("guest page must keep the locked-down CSP, got %q", csp)
	}
}

func TestInboxChannelBadges(t *testing.T) {
	owner := ownerPrincipal()
	h := newPropsHarness(t)

	t.Run("list shows the channel", func(t *testing.T) {
		rec := serveRequest(h, authedRequest(t, "GET", "/inbox", owner, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Airbnb") {
			t.Fatalf("inbox list = %d, want the Airbnb badge", rec.Code)
		}
	})

	t.Run("thread header and details show the channel", func(t *testing.T) {
		rec := serveRequest(h, authedRequest(t, "GET", "/inbox/"+testConvID.String(), owner, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("thread = %d", rec.Code)
		}
		if got := strings.Count(rec.Body.String(), "Airbnb"); got < 2 {
			t.Fatalf("thread shows Airbnb %d times, want header plus details", got)
		}
	})
}

func TestActionItemsPropertyTimezone(t *testing.T) {
	h := newPropsHarness(t)
	rec := serveRequest(h, authedRequest(t, "GET", "/action-items", ownerPrincipal(), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("action items = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Jun 15, 08:00") {
		t.Fatalf("item time must render in America/New_York, body:\n%s", body[:min(800, len(body))])
	}
	if strings.Contains(body, "Jun 15, 12:00 UTC") {
		t.Fatalf("item time must not render as bare UTC")
	}
}

func TestDashboardActionChannelBadges(t *testing.T) {
	h := newPropsHarness(t)
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "example.com"
	req.AddCookie(&http.Cookie{Name: "oryn_desk_session", Value: "owner-session"})
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Vrbo") {
		t.Fatalf("dashboard open action items must show the channel badge")
	}
}
