package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/ai"
	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/pms"
	"github.com/wari-sul/oryn-desk/internal/queue"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/store/storetest"
	syncsvc "github.com/wari-sul/oryn-desk/internal/sync"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

var (
	msgTenantA = uuid.MustParse("a1111111-1111-4111-8111-111111111111")
	msgTenantB = uuid.MustParse("b2222222-2222-4222-8222-222222222222")
)

type env struct {
	ctx       context.Context
	pool      *pgxpool.Pool
	ownerPool *pgxpool.Pool
}

func setupEnv(t *testing.T, owner storetest.Owner) env {
	t.Helper()
	ctx := context.Background()
	d := storetest.NewDB(t, owner)
	pool, err := store.NewPool(ctx, d.OwnerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ownerPool, err := pgxpool.New(ctx, d.OwnerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ownerPool.Close)
	e := env{ctx: ctx, pool: pool, ownerPool: ownerPool}
	for _, tenant := range []uuid.UUID{msgTenantA, msgTenantB} {
		err := pgx.BeginFunc(ctx, ownerPool, func(tx pgx.Tx) error {
			if err := store.ScopeTenant(ctx, tx, tenant); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
				tenant, "Tenant "+tenant.String()[:4], "t-"+tenant.String()[:4])
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func msgEachOwner(t *testing.T, fn func(t *testing.T, e env)) {
	t.Helper()
	for _, o := range storetest.Owners() {
		t.Run(string(o), func(t *testing.T) {
			fn(t, setupEnv(t, o))
		})
	}
}

type seedOpts struct {
	autopilot         bool
	integrationStatus string
	webhookHash       string
	withIntegration   bool
	withConversation  bool
}

type msgSeeded struct {
	tenant       uuid.UUID
	integration  uuid.UUID
	property     uuid.UUID
	guest        uuid.UUID
	reservation  uuid.UUID
	conversation uuid.UUID
	account      string
	thread       string
}

func seedGraph(t *testing.T, e env, tenant uuid.UUID, tag string, o seedOpts) msgSeeded {
	t.Helper()
	s := msgSeeded{
		tenant:       tenant,
		integration:  uuid.New(),
		property:     uuid.New(),
		guest:        uuid.New(),
		reservation:  uuid.New(),
		conversation: uuid.New(),
		account:      "acct-" + tag,
		thread:       "thread-" + tag,
	}
	status := o.integrationStatus
	if status == "" {
		status = "active"
	}
	checkIn := time.Now().UTC().Add(24 * time.Hour)
	checkOut := checkIn.Add(48 * time.Hour)
	err := pgx.BeginFunc(e.ctx, e.ownerPool, func(tx pgx.Tx) error {
		if err := store.ScopeTenant(e.ctx, tx, tenant); err != nil {
			return err
		}
		stmts := []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO properties (id, tenant_id, integration_id, external_id, name, autopilot_enabled, host_tone)
			  VALUES ($1, $2, $3, $4, 'Sunny Loft', $5, '')`,
				[]any{s.property, tenant, nullableArg(o.withIntegration, s.integration), "prop-" + tag, o.autopilot}},
			{`INSERT INTO guests (id, tenant_id, external_id, name, language)
			  VALUES ($1, $2, $3, 'Test Guest', 'en')`, []any{s.guest, tenant, "guest-" + tag}},
			{`INSERT INTO reservations (id, tenant_id, property_id, guest_id, external_id, status, check_in, check_out)
			  VALUES ($1, $2, $3, $4, $5, 'confirmed', $6, $7)`,
				[]any{s.reservation, tenant, s.property, s.guest, "res-" + tag, checkIn, checkOut}},
		}
		if o.withIntegration {
			stmts = append([]struct {
				sql  string
				args []any
			}{{`INSERT INTO integrations (id, tenant_id, provider, external_account_id, webhook_secret_hash, status)
			    VALUES ($1, $2, 'mock', $3, $4, $5)`,
				[]any{s.integration, tenant, s.account, o.webhookHash, status}}}, stmts...)
		}
		if o.withConversation {
			stmts = append(stmts, struct {
				sql  string
				args []any
			}{`INSERT INTO conversations (id, tenant_id, property_id, guest_id, reservation_id, integration_id, external_thread_id, channel, status)
			   VALUES ($1, $2, $3, $4, $5, $6, $7, 'mock', 'open')`,
				[]any{s.conversation, tenant, s.property, s.guest, s.reservation, nullableArg(o.withIntegration, s.integration), s.thread}})
		}
		for _, st := range stmts {
			if _, err := tx.Exec(e.ctx, st.sql, st.args...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !o.withIntegration {
		s.integration = uuid.Nil
	}
	if !o.withConversation {
		s.conversation = uuid.Nil
	}
	return s
}

func nullableArg(ok bool, id uuid.UUID) any {
	if !ok {
		return nil
	}
	return id
}

func countRows(t *testing.T, e env, tenant uuid.UUID, query string, args ...any) int {
	t.Helper()
	var n int
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(e.ctx, query, args...).Scan(&n)
	})
	if err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func fetchJob(t *testing.T, e env, tenant uuid.UUID, kind string) (int64, json.RawMessage) {
	t.Helper()
	var id int64
	var payload json.RawMessage
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(e.ctx, `SELECT id, payload FROM jobs WHERE kind = $1 ORDER BY id ASC LIMIT 1`, kind).Scan(&id, &payload)
	})
	if err != nil {
		t.Fatalf("fetch job %s: %v", kind, err)
	}
	return id, payload
}

func fetchJobs(t *testing.T, e env, tenant uuid.UUID, kind string) []json.RawMessage {
	t.Helper()
	var out []json.RawMessage
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(e.ctx, `SELECT payload FROM jobs WHERE kind = $1 ORDER BY id`, kind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw json.RawMessage
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			out = append(out, raw)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatalf("fetch jobs %s: %v", kind, err)
	}
	return out
}

func jobState(t *testing.T, e env, tenant uuid.UUID, id int64) (string, int32) {
	t.Helper()
	var status string
	var attempts int32
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(e.ctx, `SELECT status, attempts FROM jobs WHERE id = $1`, id).Scan(&status, &attempts)
	})
	if err != nil {
		t.Fatalf("job state: %v", err)
	}
	return status, attempts
}

type draftRow struct {
	id             uuid.UUID
	status         string
	body           string
	model          string
	language       string
	escalated      bool
	category       string
	guardrail      bool
	createdBy      string
	sentMessageID  pgtype.UUID
	conversationID uuid.UUID
}

func fetchDraft(t *testing.T, e env, tenant uuid.UUID) draftRow {
	t.Helper()
	var d draftRow
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(e.ctx, `
			SELECT id, conversation_id, status, body, model, language, escalated, escalation_category, guardrail_tripped, created_by, sent_message_id
			FROM drafts ORDER BY created_at DESC LIMIT 1`).
			Scan(&d.id, &d.conversationID, &d.status, &d.body, &d.model, &d.language, &d.escalated, &d.category, &d.guardrail, &d.createdBy, &d.sentMessageID)
	})
	if err != nil {
		t.Fatalf("fetch draft: %v", err)
	}
	return d
}

func conversationStatus(t *testing.T, e env, tenant, convID uuid.UUID) string {
	t.Helper()
	var status string
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(e.ctx, `SELECT status FROM conversations WHERE tenant_id = $1 AND id = $2`, tenant, convID).Scan(&status)
	})
	if err != nil {
		t.Fatalf("conversation status: %v", err)
	}
	return status
}

type outboundRow struct {
	id             uuid.UUID
	status         string
	body           string
	author         string
	idempotencyKey pgtype.Text
	externalID     pgtype.Text
	sentAt         pgtype.Timestamptz
}

func fetchOutbound(t *testing.T, e env, tenant uuid.UUID) outboundRow {
	t.Helper()
	var o outboundRow
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(e.ctx, `
			SELECT id, status, body, author, idempotency_key, external_id, sent_at
			FROM messages WHERE direction = 'outbound' ORDER BY created_at DESC LIMIT 1`).
			Scan(&o.id, &o.status, &o.body, &o.author, &o.idempotencyKey, &o.externalID, &o.sentAt)
	})
	if err != nil {
		t.Fatalf("fetch outbound: %v", err)
	}
	return o
}

func runGenerate(t *testing.T, e env, svc *workflow.PGMessagingService, tenant uuid.UUID, payload json.RawMessage) {
	t.Helper()
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		return svc.HandleGenerateDraftJob(e.ctx, tx, queue.Job{TenantID: tenant, Kind: events.JobGenerateDraft, Payload: payload})
	})
	if err != nil {
		t.Fatalf("generate draft job: %v", err)
	}
}

func newConsumer(t *testing.T, e env) *queue.Consumer {
	t.Helper()
	c, err := queue.NewConsumer(e.pool, queue.Config{
		Worker: "workflow-test", Lease: 300 * time.Millisecond, Poll: 5 * time.Millisecond,
		Timeout: 5 * time.Second, MaxAttempts: 5,
		Backoff: func(int32) time.Duration { return 10 * time.Millisecond },
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func runSendUntil(t *testing.T, e env, c *queue.Consumer, h queue.Handler, tenant uuid.UUID, jobID int64, want string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if _, err := c.RunOnce(e.ctx, events.JobSendMessage, h); err != nil {
			t.Fatal(err)
		}
		if status, _ := jobState(t, e, tenant, jobID); status == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	status, _ := jobState(t, e, tenant, jobID)
	t.Fatalf("send job status = %q, want %q", status, want)
}

func expediteJob(t *testing.T, e env, tenant uuid.UUID, id int64) {
	t.Helper()
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, `UPDATE jobs SET run_at = now() WHERE id = $1`, id)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

type fakeAdapter struct {
	mu         sync.Mutex
	sendErr    error
	sendCalls  []pms.SendMessageRequest
	lastSecret string
}

func (f *fakeAdapter) Provider() string { return "mock" }
func (f *fakeAdapter) FetchProperties(context.Context, map[string]any) ([]pms.PMSProperty, map[string]any, error) {
	return nil, nil, nil
}
func (f *fakeAdapter) FetchReservations(context.Context, map[string]any) ([]pms.PMSReservation, map[string]any, error) {
	return nil, nil, nil
}
func (f *fakeAdapter) FetchGuests(context.Context, map[string]any) ([]pms.PMSGuest, map[string]any, error) {
	return nil, nil, nil
}
func (f *fakeAdapter) FetchMessages(context.Context, map[string]any) ([]pms.PMSMessage, map[string]any, error) {
	return nil, nil, nil
}
func (f *fakeAdapter) SendMessage(_ context.Context, req pms.SendMessageRequest) (pms.SendMessageResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendCalls = append(f.sendCalls, req)
	if f.sendErr != nil {
		return pms.SendMessageResponse{}, f.sendErr
	}
	return pms.SendMessageResponse{ExternalID: fmt.Sprintf("ext-send-%d", len(f.sendCalls))}, nil
}
func (f *fakeAdapter) VerifyWebhook(_ context.Context, _ []byte, signature, secret string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastSecret = secret
	return signature == "good", nil
}
func (f *fakeAdapter) ParseWebhook(_ context.Context, payload []byte) (pms.WebhookEvent, error) {
	var raw struct {
		Type              string `json:"type"`
		Provider          string `json:"provider"`
		ExternalAccountID string `json:"external_account_id"`
		ExternalThreadID  string `json:"external_thread_id"`
		ExternalMessageID string `json:"external_message_id"`
		Body              string `json:"body"`
		Language          string `json:"language"`
		Author            string `json:"author"`
	}
	if err := json.Unmarshal(payload, &raw); err != nil {
		return pms.WebhookEvent{}, err
	}
	provider := raw.Provider
	if provider == "" {
		provider = "mock"
	}
	return pms.WebhookEvent{
		Type: raw.Type, Provider: provider, ExternalAccountID: raw.ExternalAccountID,
		ExternalThreadID: raw.ExternalThreadID, ExternalMessageID: raw.ExternalMessageID,
		Body: raw.Body, Language: raw.Language, Author: raw.Author, Raw: json.RawMessage(payload),
	}, nil
}
func (f *fakeAdapter) setSendErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendErr = err
}
func (f *fakeAdapter) calls() []pms.SendMessageRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]pms.SendMessageRequest, len(f.sendCalls))
	copy(out, f.sendCalls)
	return out
}
func (f *fakeAdapter) secretSeen() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastSecret
}

type fakeRegistry struct {
	adapters map[string]pms.PMSAdapter
}

func (r fakeRegistry) Get(provider string) (pms.PMSAdapter, error) {
	a, ok := r.adapters[provider]
	if !ok {
		return nil, fmt.Errorf("pms: unknown provider %q", provider)
	}
	return a, nil
}

type fakeKnowledge struct {
	mu              sync.Mutex
	ctx             knowledge.PropertyContext
	err             error
	calls           int
	lastTenant      uuid.UUID
	lastProperty    uuid.UUID
	lastReservation *uuid.UUID
}

func (f *fakeKnowledge) GetBundle(_ context.Context, _, propertyID uuid.UUID) (knowledge.KnowledgeBundle, error) {
	return knowledge.KnowledgeBundle{PropertyID: propertyID}, nil
}
func (f *fakeKnowledge) UpsertForm(context.Context, uuid.UUID, uuid.UUID, json.RawMessage, string) error {
	return nil
}
func (f *fakeKnowledge) UpsertFreeText(context.Context, uuid.UUID, uuid.UUID, string, string) error {
	return nil
}
func (f *fakeKnowledge) ImportFromPMS(context.Context, uuid.UUID, uuid.UUID, json.RawMessage) error {
	return nil
}
func (f *fakeKnowledge) AssembleContext(_ context.Context, tenantID, propertyID uuid.UUID, reservationID *uuid.UUID, _ time.Time) (knowledge.PropertyContext, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.lastTenant = tenantID
	f.lastProperty = propertyID
	if reservationID != nil {
		r := *reservationID
		f.lastReservation = &r
	} else {
		f.lastReservation = nil
	}
	if f.err != nil {
		return knowledge.PropertyContext{}, f.err
	}
	c := f.ctx
	if c.PropertyID == uuid.Nil {
		c.PropertyID = propertyID
	}
	return c, nil
}

type syncCall struct {
	tenant      uuid.UUID
	integration uuid.UUID
}

type fakeSync struct {
	mu    sync.Mutex
	err   error
	calls []syncCall
}

func (f *fakeSync) SyncIntegration(_ context.Context, tenantID, integrationID uuid.UUID) (syncsvc.SyncReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, syncCall{tenant: tenantID, integration: integrationID})
	if f.err != nil {
		return syncsvc.SyncReport{}, f.err
	}
	return syncsvc.SyncReport{IntegrationID: integrationID}, nil
}
func (f *fakeSync) ReconcileAll(context.Context) ([]syncsvc.SyncReport, error) { return nil, nil }
func (f *fakeSync) recorded() []syncCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]syncCall, len(f.calls))
	copy(out, f.calls)
	return out
}
func (f *fakeSync) setErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

type fakeAI struct {
	mu     sync.Mutex
	result ai.TurnResult
	err    error
	calls  []ai.TurnRequest
	onRun  func(ai.TurnRequest)
}

func (f *fakeAI) RunTurn(_ context.Context, req ai.TurnRequest) (ai.TurnResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	result, err, hook := f.result, f.err, f.onRun
	f.mu.Unlock()
	if hook != nil {
		hook(req)
	}
	return result, err
}
func (f *fakeAI) RunEval(context.Context, []ai.EvalCase) ([]ai.EvalResult, error) { return nil, nil }
func (f *fakeAI) recorded() []ai.TurnRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]ai.TurnRequest, len(f.calls))
	copy(out, f.calls)
	return out
}

func safeTurn(body string) ai.TurnResult {
	return ai.TurnResult{
		DraftBody: body,
		Model:     "fake-model",
		Guardrail: ai.GuardrailResult{Allowed: true},
	}
}

func newSvc(pool *pgxpool.Pool, adapter *fakeAdapter, know *fakeKnowledge, syncFake *fakeSync, engine *fakeAI) *workflow.PGMessagingService {
	reg := fakeRegistry{adapters: map[string]pms.PMSAdapter{"mock": adapter}}
	return workflow.NewMessagingService(pool, reg, know, syncFake, engine, "mock-secret")
}

func webhookPayload(account, thread, msgID, body string) []byte {
	b, _ := json.Marshal(map[string]any{
		"type": "message.created", "provider": "mock",
		"external_account_id": account, "external_thread_id": thread,
		"external_message_id": msgID, "body": body, "language": "en", "author": "guest",
	})
	return b
}

func TestWebhookInvalidSignatureRejected(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true})
		adapter := &fakeAdapter{}
		svc := newSvc(e.pool, adapter, &fakeKnowledge{}, &fakeSync{}, &fakeAI{result: safeTurn("hi")})
		payload := webhookPayload(s.account, "thread-new", "msg-1", "Hello there")

		_, err := svc.HandleWebhook(e.ctx, "mock", "bad", payload)
		if !errors.Is(err, workflow.ErrInvalidSignature) {
			t.Fatalf("err = %v, want ErrInvalidSignature", err)
		}
		if got := adapter.secretSeen(); got != "mock-secret" {
			t.Fatalf("verify secret = %q, want mock fallback secret", got)
		}
		for name, q := range map[string]string{
			"messages":      `SELECT count(*) FROM messages`,
			"conversations": `SELECT count(*) FROM conversations`,
			"jobs":          `SELECT count(*) FROM jobs`,
		} {
			if n := countRows(t, e, msgTenantA, q); n != 0 {
				t.Errorf("%s = %d after bad signature, want 0", name, n)
			}
		}

		res, err := svc.HandleWebhook(e.ctx, "mock", "good", payload)
		if err != nil {
			t.Fatalf("good signature: %v", err)
		}
		if res.Duplicate || res.MessageID == uuid.Nil || res.ConversationID == uuid.Nil {
			t.Fatalf("result = %+v, want new message and conversation", res)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM messages WHERE external_id = 'msg-1'`); n != 1 {
			t.Errorf("messages = %d, want 1", n)
		}
	})
}

func TestWebhookDuplicateDedupes(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true})
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, &fakeAI{result: safeTurn("hi")})
		payload := webhookPayload(s.account, "thread-dup", "msg-dup", "Same message")

		first, err := svc.HandleWebhook(e.ctx, "mock", "good", payload)
		if err != nil {
			t.Fatal(err)
		}
		second, err := svc.HandleWebhook(e.ctx, "mock", "good", payload)
		if err != nil {
			t.Fatal(err)
		}
		if first.Duplicate {
			t.Error("first ingest marked duplicate")
		}
		if !second.Duplicate {
			t.Error("second ingest not marked duplicate")
		}
		if second.MessageID != first.MessageID || second.ConversationID != first.ConversationID {
			t.Errorf("duplicate ids = %s/%s, want %s/%s", second.MessageID, second.ConversationID, first.MessageID, first.ConversationID)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM messages`); n != 1 {
			t.Errorf("messages = %d, want 1", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM conversations`); n != 1 {
			t.Errorf("conversations = %d, want 1", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobGenerateDraft); n != 1 {
			t.Errorf("generate jobs = %d, want 1", n)
		}
	})
}

func TestWebhookRejectsPausedAndUnknown(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true, integrationStatus: "paused"})
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, &fakeAI{result: safeTurn("hi")})

		_, err := svc.HandleWebhook(e.ctx, "mock", "good", webhookPayload(s.account, "thread-p", "msg-p", "hi"))
		if !errors.Is(err, workflow.ErrIntegrationInactive) {
			t.Fatalf("paused err = %v, want ErrIntegrationInactive", err)
		}
		_, err = svc.HandleWebhook(e.ctx, "mock", "good", webhookPayload("acct-nope", "thread-p", "msg-p", "hi"))
		if !errors.Is(err, workflow.ErrIntegrationNotFound) {
			t.Fatalf("unknown err = %v, want ErrIntegrationNotFound", err)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM messages`); n != 0 {
			t.Errorf("messages = %d, want 0", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM jobs`); n != 0 {
			t.Errorf("jobs = %d, want 0", n)
		}
	})
}

func TestIngestWebhookCreatesAndDedupes(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		a := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true})
		b := seedGraph(t, e, msgTenantB, "b", seedOpts{withIntegration: false})
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, &fakeAI{result: safeTurn("hi")})

		evA := pms.WebhookEvent{Provider: "mock", ExternalAccountID: a.account, ExternalThreadID: "thread-ingest", ExternalMessageID: "msg-ingest", Body: "Ingested", Language: "en", Author: "guest"}
		if err := svc.IngestWebhook(e.ctx, msgTenantA, evA); err != nil {
			t.Fatal(err)
		}
		if err := svc.IngestWebhook(e.ctx, msgTenantA, evA); err != nil {
			t.Fatal(err)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM messages`); n != 1 {
			t.Errorf("A messages = %d, want 1", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobGenerateDraft); n != 1 {
			t.Errorf("A generate jobs = %d, want 1", n)
		}
		var convProperty, convIntegration pgtype.UUID
		err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT property_id, integration_id FROM conversations WHERE external_thread_id = 'thread-ingest'`).
				Scan(&convProperty, &convIntegration)
		})
		if err != nil {
			t.Fatal(err)
		}
		if !convProperty.Valid || uuid.UUID(convProperty.Bytes) != a.property {
			t.Errorf("A conversation property = %v, want seeded property", convProperty)
		}
		if !convIntegration.Valid || uuid.UUID(convIntegration.Bytes) != a.integration {
			t.Errorf("A conversation integration = %v, want seeded integration", convIntegration)
		}

		evB := pms.WebhookEvent{Provider: "mock", ExternalThreadID: "thread-b", ExternalMessageID: "msg-b", Body: "No integration", Language: "en", Author: "guest"}
		if err := svc.IngestWebhook(e.ctx, msgTenantB, evB); err != nil {
			t.Fatal(err)
		}
		if n := countRows(t, e, msgTenantB, `SELECT count(*) FROM messages`); n != 1 {
			t.Errorf("B messages = %d, want 1", n)
		}
		var bProperty pgtype.UUID
		err = store.WithTenantTx(e.ctx, e.pool, msgTenantB, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT property_id FROM conversations WHERE external_thread_id = 'thread-b'`).Scan(&bProperty)
		})
		if err != nil {
			t.Fatal(err)
		}
		if !bProperty.Valid || uuid.UUID(bProperty.Bytes) != b.property {
			t.Errorf("B conversation property = %v, want first property %s", bProperty, b.property)
		}
	})
}

func TestSimulateThenGenerateDraft(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true, withConversation: true})
		now := time.Now().UTC()
		err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			stmts := []struct {
				sql  string
				args []any
			}{
				{`INSERT INTO messages (tenant_id, conversation_id, external_id, direction, author, body, language, status, created_at)
				  VALUES ($1, $2, 'prior-1', 'inbound', 'guest', 'Earlier question', 'en', 'received', $3)`, []any{msgTenantA, s.conversation, now.Add(-2 * time.Minute)}},
				{`INSERT INTO messages (tenant_id, conversation_id, external_id, direction, author, body, language, status, created_at)
				  VALUES ($1, $2, 'prior-2', 'outbound', 'host', 'Earlier answer', 'en', 'sent', $3)`, []any{msgTenantA, s.conversation, now.Add(-time.Minute)}},
			}
			for _, st := range stmts {
				if _, err := tx.Exec(e.ctx, st.sql, st.args...); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		know := &fakeKnowledge{}
		engine := &fakeAI{result: safeTurn("Check-in is at 15:00.")}
		svc := newSvc(e.pool, &fakeAdapter{}, know, &fakeSync{}, engine)

		msgID, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "What time is check-in?", "en")
		if err != nil {
			t.Fatal(err)
		}
		_, payload := fetchJob(t, e, msgTenantA, events.JobGenerateDraft)
		runGenerate(t, e, svc, msgTenantA, payload)

		d := fetchDraft(t, e, msgTenantA)
		if d.status != "draft" || d.body != "Check-in is at 15:00." || d.model != "fake-model" ||
			d.escalated || d.guardrail || d.createdBy != "ai" || d.language != "en" {
			t.Fatalf("draft = %+v, want safe draft", d)
		}
		if d.conversationID != s.conversation {
			t.Errorf("draft conversation = %s, want %s", d.conversationID, s.conversation)
		}
		calls := engine.recorded()
		if len(calls) != 1 {
			t.Fatalf("ai calls = %d, want 1", len(calls))
		}
		if calls[0].GuestMessage != "What time is check-in?" || calls[0].TriggerMessageID != msgID {
			t.Errorf("turn request = %+v", calls[0])
		}
		if len(calls[0].History) != 2 {
			t.Fatalf("history len = %d, want 2 without trigger (%+v)", len(calls[0].History), calls[0].History)
		}
		if calls[0].History[0].Role != "user" || calls[0].History[1].Role != "assistant" ||
			calls[0].History[1].Content != "Earlier answer" {
			t.Errorf("history = %+v", calls[0].History)
		}
		know.mu.Lock()
		gotCalls, gotProp, gotRes, gotTenant := know.calls, know.lastProperty, know.lastReservation, know.lastTenant
		know.mu.Unlock()
		if gotCalls != 1 || gotTenant != msgTenantA || gotProp != s.property {
			t.Errorf("knowledge calls=%d tenant=%s property=%s", gotCalls, gotTenant, gotProp)
		}
		if gotRes == nil || *gotRes != s.reservation {
			t.Errorf("knowledge reservation = %v, want %s", gotRes, s.reservation)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM messages WHERE direction = 'outbound' AND author = 'ai'`); n != 0 {
			t.Errorf("ai outbound = %d, want 0 without autopilot", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobSendMessage); n != 0 {
			t.Errorf("send jobs = %d, want 0 without autopilot", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items`); n != 0 {
			t.Errorf("action items = %d, want 0", n)
		}
	})
}

func autopilotSetup(t *testing.T, e env, engine *fakeAI, adapter *fakeAdapter) (*workflow.PGMessagingService, msgSeeded, json.RawMessage) {
	t.Helper()
	s := seedGraph(t, e, msgTenantA, "a", seedOpts{autopilot: true, withIntegration: true, withConversation: true})
	svc := newSvc(e.pool, adapter, &fakeKnowledge{}, &fakeSync{}, engine)
	if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "What time is check-in?", "en"); err != nil {
		t.Fatal(err)
	}
	_, payload := fetchJob(t, e, msgTenantA, events.JobGenerateDraft)
	runGenerate(t, e, svc, msgTenantA, payload)
	return svc, s, payload
}

func TestAutopilotSafeDraftSendsOnce(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		adapter := &fakeAdapter{}
		engine := &fakeAI{result: safeTurn("Check-in is at 15:00.")}
		svc, s, _ := autopilotSetup(t, e, engine, adapter)

		d := fetchDraft(t, e, msgTenantA)
		if d.status != "approved" {
			t.Fatalf("draft status = %q, want approved", d.status)
		}
		if !d.sentMessageID.Valid {
			t.Fatal("draft sent_message_id is null")
		}
		out := fetchOutbound(t, e, msgTenantA)
		if out.id != uuid.UUID(d.sentMessageID.Bytes) || out.status != "queued" || out.author != "ai" {
			t.Fatalf("outbound = %+v, want queued ai message linked from draft", out)
		}
		wantKey := "draft:" + d.id.String()
		if !out.idempotencyKey.Valid || out.idempotencyKey.String != wantKey {
			t.Errorf("outbound idempotency = %v, want %s", out.idempotencyKey, wantKey)
		}
		jobID, sendPayload := fetchJob(t, e, msgTenantA, events.JobSendMessage)

		c := newConsumer(t, e)
		runSendUntil(t, e, c, svc.HandleSendMessageJob, msgTenantA, jobID, "done")

		calls := adapter.calls()
		if len(calls) != 1 {
			t.Fatalf("adapter send calls = %d, want 1", len(calls))
		}
		if calls[0].Body != "Check-in is at 15:00." || calls[0].ExternalThreadID != s.thread || calls[0].IdempotencyKey != wantKey {
			t.Errorf("send request = %+v", calls[0])
		}
		out = fetchOutbound(t, e, msgTenantA)
		if out.status != "sent" || !out.externalID.Valid || out.externalID.String == "" || !out.sentAt.Valid {
			t.Errorf("outbound after send = %+v, want sent with external id", out)
		}
		if d2 := fetchDraft(t, e, msgTenantA); d2.status != "sent" {
			t.Errorf("draft after send = %q, want sent", d2.status)
		}

		err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			return svc.HandleSendMessageJob(e.ctx, tx, queue.Job{TenantID: msgTenantA, Kind: events.JobSendMessage, Payload: sendPayload})
		})
		if err != nil {
			t.Fatalf("idempotent re-run: %v", err)
		}
		if n := len(adapter.calls()); n != 1 {
			t.Errorf("adapter send calls after re-run = %d, want 1", n)
		}
	})
}

func TestAutopilotBlockedEscalated(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		engine := &fakeAI{result: ai.TurnResult{
			DraftBody:          "I am sorry, escalating this.",
			Model:              "fake-model",
			Escalated:          true,
			EscalationCategory: events.EscalationComplaint,
			Guardrail:          ai.GuardrailResult{Allowed: false, Escalated: true, EscalationCategory: events.EscalationComplaint, Violations: []string{"hard escalation"}},
		}}
		svc, s, _ := autopilotSetup(t, e, engine, &fakeAdapter{})
		_ = svc

		d := fetchDraft(t, e, msgTenantA)
		if d.status != "draft" || !d.escalated || d.category != events.EscalationComplaint || !d.guardrail {
			t.Fatalf("draft = %+v, want unapproved escalated draft", d)
		}
		if got := conversationStatus(t, e, msgTenantA, s.conversation); got != "escalated" {
			t.Errorf("conversation status = %q, want escalated", got)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind = 'escalated' AND priority = 'urgent'`); n != 1 {
			t.Errorf("escalated urgent items = %d, want 1", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM messages WHERE direction = 'outbound'`); n != 0 {
			t.Errorf("outbound = %d, want 0", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobSendMessage); n != 0 {
			t.Errorf("send jobs = %d, want 0", n)
		}
	})
}

func TestAutopilotBlockedGuardrail(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		engine := &fakeAI{result: ai.TurnResult{
			DraftBody: "The price is 999.",
			Model:     "fake-model",
			Guardrail: ai.GuardrailResult{Allowed: false, Violations: []string{"ungrounded price"}},
		}}
		_, s, _ := autopilotSetup(t, e, engine, &fakeAdapter{})

		d := fetchDraft(t, e, msgTenantA)
		if d.status != "draft" || d.escalated || !d.guardrail {
			t.Fatalf("draft = %+v, want unapproved guardrail draft", d)
		}
		if got := conversationStatus(t, e, msgTenantA, s.conversation); got != "open" {
			t.Errorf("conversation status = %q, want open", got)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind = 'guardrail_review' AND priority = 'high'`); n != 1 {
			t.Errorf("guardrail items = %d, want 1", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM messages WHERE direction = 'outbound'`); n != 0 {
			t.Errorf("outbound = %d, want 0", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobSendMessage); n != 0 {
			t.Errorf("send jobs = %d, want 0", n)
		}
	})
}

func TestGenerateDraftEscalatedActionItemAlreadyCreated(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true, withConversation: true})
		engine := &fakeAI{result: ai.TurnResult{
			DraftBody: "Escalating.", Model: "fake-model", Escalated: true,
			EscalationCategory: events.EscalationSafety,
			Guardrail:          ai.GuardrailResult{Allowed: false, Escalated: true, EscalationCategory: events.EscalationSafety},
		}}
		engine.onRun = func(req ai.TurnRequest) {
			err := store.WithTenantTx(context.Background(), e.pool, req.TenantID, func(tx pgx.Tx) error {
				_, err := tx.Exec(context.Background(), `
					INSERT INTO action_items (tenant_id, conversation_id, reservation_id, property_id, kind, title, priority, status)
					VALUES ($1, $2, $3, $4, 'escalated', 'From AI tool', 'urgent', 'open')`,
					req.TenantID, req.ConversationID, s.reservation, s.property)
				return err
			})
			if err != nil {
				t.Errorf("ai hook insert: %v", err)
			}
		}
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, engine)
		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "Something unsafe happened", "en"); err != nil {
			t.Fatal(err)
		}
		_, payload := fetchJob(t, e, msgTenantA, events.JobGenerateDraft)
		runGenerate(t, e, svc, msgTenantA, payload)

		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind = 'escalated'`); n != 1 {
			t.Errorf("escalated items = %d, want exactly 1", n)
		}
	})
}

func TestSendJobRateLimitSnoozesThenSucceeds(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		adapter := &fakeAdapter{}
		svc, _, _ := autopilotSetup(t, e, &fakeAI{result: safeTurn("Check-in is at 15:00.")}, adapter)
		jobID, _ := fetchJob(t, e, msgTenantA, events.JobSendMessage)

		adapter.setSendErr(fmt.Errorf("pms send: 429 too many requests: %w", workflow.ErrRateLimited))
		c := newConsumer(t, e)
		n, err := c.RunOnce(e.ctx, events.JobSendMessage, svc.HandleSendMessageJob)
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("RunOnce claimed %d, want 1", n)
		}
		status, attempts := jobState(t, e, msgTenantA, jobID)
		if status != "queued" || attempts != 0 {
			t.Errorf("after snooze status=%q attempts=%d, want queued/0", status, attempts)
		}
		if out := fetchOutbound(t, e, msgTenantA); out.status != "queued" {
			t.Errorf("outbound = %q, want queued", out.status)
		}
		if got := len(adapter.calls()); got != 1 {
			t.Fatalf("adapter calls = %d, want 1", got)
		}

		adapter.setSendErr(nil)
		expediteJob(t, e, msgTenantA, jobID)
		runSendUntil(t, e, c, svc.HandleSendMessageJob, msgTenantA, jobID, "done")
		if got := len(adapter.calls()); got != 2 {
			t.Errorf("adapter calls after retry = %d, want 2", got)
		}
		if out := fetchOutbound(t, e, msgTenantA); out.status != "sent" {
			t.Errorf("outbound after retry = %q, want sent", out.status)
		}
	})
}

func TestSendJobPermanentDeadLetters(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		adapter := &fakeAdapter{}
		svc, _, _ := autopilotSetup(t, e, &fakeAI{result: safeTurn("Check-in is at 15:00.")}, adapter)
		jobID, _ := fetchJob(t, e, msgTenantA, events.JobSendMessage)

		adapter.setSendErr(fmt.Errorf("pms send: 400 bad request: %w", workflow.ErrPermanentSend))
		c := newConsumer(t, e)
		runSendUntil(t, e, c, svc.HandleSendMessageJob, msgTenantA, jobID, "dead")

		if got := len(adapter.calls()); got != 1 {
			t.Errorf("adapter calls = %d, want 1", got)
		}
		if out := fetchOutbound(t, e, msgTenantA); out.status != "failed" {
			t.Errorf("outbound = %q, want failed", out.status)
		}
		if d := fetchDraft(t, e, msgTenantA); d.status != "approved" {
			t.Errorf("draft = %q, want approved (schema has no failed draft state)", d.status)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind = 'send_failed' AND priority = 'urgent' AND status = 'open'`); n != 1 {
			t.Errorf("send_failed action items = %d, want 1", n)
		}
	})
}

func TestSendJobTransientRetries(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		adapter := &fakeAdapter{}
		svc, _, _ := autopilotSetup(t, e, &fakeAI{result: safeTurn("Check-in is at 15:00.")}, adapter)
		jobID, _ := fetchJob(t, e, msgTenantA, events.JobSendMessage)

		adapter.setSendErr(errors.New("pms: connection reset by peer"))
		c := newConsumer(t, e)
		n, err := c.RunOnce(e.ctx, events.JobSendMessage, svc.HandleSendMessageJob)
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("RunOnce claimed %d, want 1", n)
		}
		status, attempts := jobState(t, e, msgTenantA, jobID)
		if status != "queued" || attempts != 1 {
			t.Errorf("after transient status=%q attempts=%d, want queued/1", status, attempts)
		}
		if out := fetchOutbound(t, e, msgTenantA); out.status != "queued" {
			t.Errorf("outbound = %q, want queued before attempts are exhausted", out.status)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind = 'send_failed'`); n != 0 {
			t.Errorf("send_failed action items = %d, want 0 before exhaustion", n)
		}
		if queue.IsPermanent(errors.New("x")) {
			t.Fatal("sanity: unrelated error marked permanent")
		}

		adapter.setSendErr(nil)
		runSendUntil(t, e, c, svc.HandleSendMessageJob, msgTenantA, jobID, "done")
		if got := len(adapter.calls()); got != 2 {
			t.Errorf("adapter calls after retry = %d, want 2", got)
		}
		if out := fetchOutbound(t, e, msgTenantA); out.status != "sent" {
			t.Errorf("outbound after retry = %q, want sent", out.status)
		}
	})
}

func TestTenantIsolationMessaging(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		a := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true, withConversation: true})
		b := seedGraph(t, e, msgTenantB, "b", seedOpts{withIntegration: true, withConversation: true})
		engine := &fakeAI{result: safeTurn("hi")}
		adapter := &fakeAdapter{}
		svc := newSvc(e.pool, adapter, &fakeKnowledge{}, &fakeSync{}, engine)

		_, err := svc.SimulateGuestMessage(e.ctx, msgTenantB, a.conversation, "cross tenant", "en")
		if !errors.Is(err, workflow.ErrConversationNotFound) {
			t.Fatalf("cross-tenant simulate err = %v, want ErrConversationNotFound", err)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM messages`); n != 0 {
			t.Errorf("A messages = %d, want 0", n)
		}
		if n := countRows(t, e, msgTenantB, `SELECT count(*) FROM jobs`); n != 0 {
			t.Errorf("B jobs = %d, want 0", n)
		}

		msgA, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, a.conversation, "Hello A", "en")
		if err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(map[string]any{
			"conversation_id": a.conversation, "trigger_message_id": msgA,
		})
		err = store.WithTenantTx(e.ctx, e.pool, msgTenantB, func(tx pgx.Tx) error {
			return svc.HandleGenerateDraftJob(e.ctx, tx, queue.Job{TenantID: msgTenantB, Kind: events.JobGenerateDraft, Payload: payload})
		})
		if !queue.IsPermanent(err) {
			t.Fatalf("cross-tenant generate err = %v, want permanent", err)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM drafts`); n != 0 {
			t.Errorf("A drafts = %d, want 0", n)
		}
		if n := len(engine.recorded()); n != 0 {
			t.Errorf("ai calls = %d, want 0", n)
		}

		sendPayload, _ := json.Marshal(map[string]any{"message_id": msgA})
		err = store.WithTenantTx(e.ctx, e.pool, msgTenantB, func(tx pgx.Tx) error {
			return svc.HandleSendMessageJob(e.ctx, tx, queue.Job{TenantID: msgTenantB, Kind: events.JobSendMessage, Payload: json.RawMessage(sendPayload)})
		})
		if !queue.IsPermanent(err) {
			t.Fatalf("cross-tenant send err = %v, want permanent", err)
		}
		if n := len(adapter.calls()); n != 0 {
			t.Errorf("adapter calls = %d, want 0", n)
		}

		res, err := svc.HandleWebhook(e.ctx, "mock", "good", webhookPayload(b.account, "thread-b-web", "msg-b-web", "Hello B"))
		if err != nil {
			t.Fatal(err)
		}
		_ = res
		if n := countRows(t, e, msgTenantB, `SELECT count(*) FROM messages`); n != 1 {
			t.Errorf("B messages = %d, want 1", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM messages`); n != 1 {
			t.Errorf("A messages = %d, want 1 (only simulated)", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM conversations`); n != 1 {
			t.Errorf("A conversations = %d, want 1", n)
		}
	})
}

func TestHandleSyncIntegrationJob(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true})
		syncFake := &fakeSync{}
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, syncFake, &fakeAI{result: safeTurn("hi")})
		payload, _ := json.Marshal(map[string]any{"integration_id": s.integration})
		job := queue.Job{TenantID: msgTenantA, Kind: events.JobSyncIntegration, Payload: payload}

		err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			return svc.HandleSyncIntegrationJob(e.ctx, tx, job)
		})
		if err != nil {
			t.Fatal(err)
		}
		calls := syncFake.recorded()
		if len(calls) != 1 || calls[0].tenant != msgTenantA || calls[0].integration != s.integration {
			t.Fatalf("sync calls = %+v", calls)
		}

		syncFake.setErr(errors.New("sync boom"))
		err = store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			return svc.HandleSyncIntegrationJob(e.ctx, tx, job)
		})
		if err == nil || !strings.Contains(err.Error(), "sync boom") {
			t.Fatalf("sync error = %v, want boom", err)
		}
		if queue.IsPermanent(err) {
			t.Error("transient sync error marked permanent")
		}
	})
}

func TestSendJobTransientPort443Retries(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		adapter := &fakeAdapter{}
		svc, _, _ := autopilotSetup(t, e, &fakeAI{result: safeTurn("Check-in is at 15:00.")}, adapter)
		jobID, _ := fetchJob(t, e, msgTenantA, events.JobSendMessage)

		adapter.setSendErr(errors.New("pms send: dial tcp api.example.com:443: connection refused"))
		c := newConsumer(t, e)
		if _, err := c.RunOnce(e.ctx, events.JobSendMessage, svc.HandleSendMessageJob); err != nil {
			t.Fatal(err)
		}
		status, attempts := jobState(t, e, msgTenantA, jobID)
		if status != "queued" || attempts != 1 {
			t.Fatalf("after :443 transient error status=%q attempts=%d, want queued/1", status, attempts)
		}
		if out := fetchOutbound(t, e, msgTenantA); out.status != "queued" {
			t.Errorf("outbound = %q, want queued", out.status)
		}

		adapter.setSendErr(nil)
		runSendUntil(t, e, c, svc.HandleSendMessageJob, msgTenantA, jobID, "done")
		if out := fetchOutbound(t, e, msgTenantA); out.status != "sent" {
			t.Errorf("outbound after retry = %q, want sent", out.status)
		}
	})
}

func TestConcurrentWebhooksSameNewThread(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true})
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, &fakeAI{result: safeTurn("hi")})
		const n = 8
		errs := make(chan error, n)
		results := make(chan workflow.IngestResult, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				payload := webhookPayload(s.account, "thread-concurrent", fmt.Sprintf("msg-concurrent-%d", i), "Hello")
				res, err := svc.HandleWebhook(e.ctx, "mock", "good", payload)
				if err != nil {
					errs <- err
					return
				}
				results <- res
			}(i)
		}
		wg.Wait()
		close(errs)
		close(results)
		for err := range errs {
			t.Fatalf("concurrent webhook failed: %v", err)
		}
		convIDs := map[uuid.UUID]bool{}
		for res := range results {
			if res.Duplicate {
				t.Error("concurrent distinct messages marked duplicate")
			}
			convIDs[res.ConversationID] = true
		}
		if len(convIDs) != 1 {
			t.Fatalf("conversation ids = %d, want 1", len(convIDs))
		}
		if got := countRows(t, e, msgTenantA, `SELECT count(*) FROM conversations WHERE external_thread_id = 'thread-concurrent'`); got != 1 {
			t.Errorf("conversations = %d, want 1", got)
		}
		if got := countRows(t, e, msgTenantA, `SELECT count(*) FROM messages`); got != n {
			t.Errorf("messages = %d, want %d", got, n)
		}
		if got := countRows(t, e, msgTenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobGenerateDraft); got != n {
			t.Errorf("draft jobs = %d, want %d", got, n)
		}
	})
}

func TestWebhookRoutesOptionalIDsAndFallsBackToGuestLanguage(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true})
		prop2 := uuid.New()
		guestES := uuid.New()
		resES := uuid.New()
		err := pgx.BeginFunc(e.ctx, e.ownerPool, func(tx pgx.Tx) error {
			if err := store.ScopeTenant(e.ctx, tx, msgTenantA); err != nil {
				return err
			}
			if _, err := tx.Exec(e.ctx, `INSERT INTO properties (id, tenant_id, integration_id, external_id, name)
				VALUES ($1, $2, $3, 'prop-routed', 'Marina Penthouse')`, prop2, msgTenantA, s.integration); err != nil {
				return err
			}
			if _, err := tx.Exec(e.ctx, `INSERT INTO guests (id, tenant_id, external_id, name, language)
				VALUES ($1, $2, 'guest-es', 'Mateo Silva', 'es')`, guestES, msgTenantA); err != nil {
				return err
			}
			_, err := tx.Exec(e.ctx, `INSERT INTO reservations (id, tenant_id, property_id, guest_id, external_id, status, check_in, check_out)
				VALUES ($1, $2, $3, $4, 'res-routed', 'confirmed', now() + interval '2 days', now() + interval '4 days')`,
				resES, msgTenantA, prop2, guestES)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		engine := &fakeAI{result: safeTurn("Hola")}
		svc := workflow.NewMessagingService(e.pool, fakeRegistry{adapters: map[string]pms.PMSAdapter{"mock": &fakeAdapter{}}},
			knowledge.NewService(e.pool), &fakeSync{}, engine, "mock-secret")
		payload, _ := json.Marshal(map[string]any{
			"type": "message.created", "provider": "mock",
			"external_account_id": s.account, "external_thread_id": "thread-routed",
			"external_message_id": "msg-routed", "body": "Hola, a que hora es el check-in?",
			"author": "guest", "property_external_id": "prop-routed",
			"reservation_external_id": "res-routed", "guest_external_id": "guest-es",
		})
		res, err := svc.HandleWebhook(e.ctx, "mock", "good", payload)
		if err != nil {
			t.Fatal(err)
		}
		var propID, guestID, resID pgtype.UUID
		err = store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT property_id, guest_id, reservation_id FROM conversations WHERE id = $1`, res.ConversationID).
				Scan(&propID, &guestID, &resID)
		})
		if err != nil {
			t.Fatal(err)
		}
		if !propID.Valid || uuid.UUID(propID.Bytes) != prop2 ||
			!guestID.Valid || uuid.UUID(guestID.Bytes) != guestES ||
			!resID.Valid || uuid.UUID(resID.Bytes) != resES {
			t.Fatalf("routed conversation links = %v/%v/%v, want prop2/guestES/resES", propID, guestID, resID)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM messages WHERE id = $1 AND language = ''`, res.MessageID); n != 1 {
			t.Errorf("inbound message without language should keep empty language, got %d", n)
		}
		_, draftPayload := fetchJob(t, e, msgTenantA, events.JobGenerateDraft)
		runGenerate(t, e, svc, msgTenantA, draftPayload)
		d := fetchDraft(t, e, msgTenantA)
		if d.language != "es" {
			t.Fatalf("draft language = %q, want es from guest/reservation fallback", d.language)
		}
		calls := engine.recorded()
		if len(calls) != 1 || calls[0].GuestLanguage != "es" {
			t.Fatalf("ai turn language = %+v, want es", calls)
		}
	})
}

func TestIngestWebhookRoutesEventIDsToSecondProperty(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		first := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true})
		prop2, guest2, res2 := uuid.New(), uuid.New(), uuid.New()
		err := pgx.BeginFunc(e.ctx, e.ownerPool, func(tx pgx.Tx) error {
			if err := store.ScopeTenant(e.ctx, tx, msgTenantA); err != nil {
				return err
			}
			stmts := []struct {
				sql  string
				args []any
			}{
				{`INSERT INTO properties (id, tenant_id, integration_id, external_id, name)
				  VALUES ($1, $2, $3, 'prop-second', 'Marina Penthouse')`, []any{prop2, msgTenantA, first.integration}},
				{`INSERT INTO guests (id, tenant_id, external_id, name, language)
				  VALUES ($1, $2, 'guest-second', 'Mateo Silva', 'es')`, []any{guest2, msgTenantA}},
				{`INSERT INTO reservations (id, tenant_id, property_id, guest_id, external_id, status)
				  VALUES ($1, $2, $3, $4, 'res-second', 'confirmed')`, []any{res2, msgTenantA, prop2, guest2}},
			}
			for _, st := range stmts {
				if _, err := tx.Exec(e.ctx, st.sql, st.args...); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, &fakeAI{result: safeTurn("hi")})

		ev := pms.WebhookEvent{
			Provider: "mock", ExternalThreadID: "thread-ev-routed", ExternalMessageID: "msg-ev-routed",
			Body: "Hola", Author: "guest",
			PropertyExternalID: "prop-second", GuestExternalID: "guest-second", ReservationExternalID: "res-second",
		}
		if err := svc.IngestWebhook(e.ctx, msgTenantA, ev); err != nil {
			t.Fatal(err)
		}
		var propID, guestID, resID pgtype.UUID
		err = store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `
				SELECT property_id, guest_id, reservation_id FROM conversations
				WHERE external_thread_id = 'thread-ev-routed'`).Scan(&propID, &guestID, &resID)
		})
		if err != nil {
			t.Fatal(err)
		}
		if !propID.Valid || uuid.UUID(propID.Bytes) != prop2 ||
			!guestID.Valid || uuid.UUID(guestID.Bytes) != guest2 ||
			!resID.Valid || uuid.UUID(resID.Bytes) != res2 {
			t.Fatalf("event-routed conversation links = %v/%v/%v, want second property/guest/reservation", propID, guestID, resID)
		}

		// Absent routing ids with multiple properties stay unresolved.
		evFallback := pms.WebhookEvent{
			Provider: "mock", ExternalThreadID: "thread-ev-fallback", ExternalMessageID: "msg-ev-fallback",
			Body: "Hi", Author: "guest",
		}
		if err := svc.IngestWebhook(e.ctx, msgTenantA, evFallback); err != nil {
			t.Fatal(err)
		}
		err = store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `
				SELECT property_id FROM conversations WHERE external_thread_id = 'thread-ev-fallback'`).Scan(&propID)
		})
		if err != nil {
			t.Fatal(err)
		}
		if propID.Valid {
			t.Fatalf("ambiguous fallback conversation property = %v, want NULL", propID)
		}
	})
}

func TestGenerateDraftHostTonePrecedence(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		inherit := seedGraph(t, e, msgTenantA, "tone-a", seedOpts{withIntegration: true, withConversation: true})
		override := seedGraph(t, e, msgTenantA, "tone-b", seedOpts{withIntegration: true, withConversation: true})
		err := pgx.BeginFunc(e.ctx, e.ownerPool, func(tx pgx.Tx) error {
			if err := store.ScopeTenant(e.ctx, tx, msgTenantA); err != nil {
				return err
			}
			if _, err := tx.Exec(e.ctx, `UPDATE tenants SET settings = '{"host_tone":"concise_friendly"}' WHERE id = $1`, msgTenantA); err != nil {
				return err
			}
			_, err := tx.Exec(e.ctx, `UPDATE properties SET host_tone = 'luxury_concierge' WHERE id = $1`, override.property)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}

		engine := &fakeAI{result: safeTurn("hi")}
		svc := workflow.NewMessagingService(e.pool,
			fakeRegistry{adapters: map[string]pms.PMSAdapter{"mock": &fakeAdapter{}}},
			knowledge.NewService(e.pool), &fakeSync{}, engine, "mock-secret")
		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, inherit.conversation, "inherit", "en"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, override.conversation, "override", "en"); err != nil {
			t.Fatal(err)
		}
		for _, payload := range fetchJobs(t, e, msgTenantA, events.JobGenerateDraft) {
			runGenerate(t, e, svc, msgTenantA, payload)
		}
		got := map[string]string{}
		for _, call := range engine.recorded() {
			got[call.GuestMessage] = call.HostTone
		}
		if got["inherit"] != "concise_friendly" {
			t.Errorf("inherited tone = %q, want tenant concise_friendly", got["inherit"])
		}
		if got["override"] != "luxury_concierge" {
			t.Errorf("override tone = %q, want property luxury_concierge", got["override"])
		}
	})
}

func TestGenerateDraftHistoryExcludesTrigger(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true, withConversation: true})
		err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			if _, err := tx.Exec(e.ctx, `INSERT INTO messages (tenant_id, conversation_id, external_id, direction, author, body, language, status)
				VALUES ($1, $2, 'hist-1', 'inbound', 'guest', 'Earlier question', 'en', 'received')`, msgTenantA, s.conversation); err != nil {
				return err
			}
			_, err := tx.Exec(e.ctx, `INSERT INTO messages (tenant_id, conversation_id, external_id, direction, author, body, language, status)
				VALUES ($1, $2, 'hist-2', 'outbound', 'host', 'Earlier answer', 'en', 'sent')`, msgTenantA, s.conversation)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		engine := &fakeAI{result: safeTurn("New reply")}
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, engine)
		trigger := "Trigger message must appear once"
		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, trigger, "en"); err != nil {
			t.Fatal(err)
		}
		_, payload := fetchJob(t, e, msgTenantA, events.JobGenerateDraft)
		runGenerate(t, e, svc, msgTenantA, payload)
		calls := engine.recorded()
		if len(calls) != 1 {
			t.Fatalf("ai calls = %d, want 1", len(calls))
		}
		if len(calls[0].History) != 2 {
			t.Fatalf("history = %+v, want only the two earlier messages", calls[0].History)
		}
		for _, msg := range calls[0].History {
			if strings.Contains(msg.Content, trigger) {
				t.Fatalf("trigger message leaked into history: %+v", calls[0].History)
			}
		}
	})
}

func TestGenerateDraftRetryAfterRollbackDoesNotDuplicateSideEffects(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true, withConversation: true})
		engine := ai.NewEngine(e.pool, ai.NewFakeProvider(), "fake")
		svc := workflow.NewMessagingService(e.pool,
			fakeRegistry{adapters: map[string]pms.PMSAdapter{"mock": &fakeAdapter{}}},
			&fakeKnowledge{}, &fakeSync{}, engine, "mock-secret")
		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "I want a refund, money back please.", "en"); err != nil {
			t.Fatal(err)
		}
		_, payload := fetchJob(t, e, msgTenantA, events.JobGenerateDraft)
		job := queue.Job{TenantID: msgTenantA, Kind: events.JobGenerateDraft, Payload: payload}
		errRollback := errors.New("simulate outer rollback")
		err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			if err := svc.HandleGenerateDraftJob(e.ctx, tx, job); err != nil {
				return err
			}
			return errRollback
		})
		if !errors.Is(err, errRollback) {
			t.Fatalf("first run err = %v, want rollback sentinel", err)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM drafts`); n != 0 {
			t.Fatalf("drafts after rollback = %d, want 0", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM ai_turns`); n != 1 {
			t.Fatalf("ai_turns after rollback = %d, want 1", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind IN ('escalated', 'escalation', 'escalate')`); n != 1 {
			t.Fatalf("escalation action items after rollback = %d, want 1", n)
		}
		runGenerate(t, e, svc, msgTenantA, payload)
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM drafts`); n != 1 {
			t.Errorf("drafts after retry = %d, want 1", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM ai_turns`); n != 1 {
			t.Errorf("ai_turns after retry = %d, want 1", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind IN ('escalated', 'escalation', 'escalate')`); n != 1 {
			t.Errorf("escalation action items after retry = %d, want 1", n)
		}
		if got := conversationStatus(t, e, msgTenantA, s.conversation); got != "escalated" {
			t.Errorf("conversation status = %q, want escalated", got)
		}
	})
}

func TestIngestWebhookPropertyFallbackOnlyWhenUnambiguous(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true})
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, &fakeAI{result: safeTurn("hi")})

		ingest := func(thread string) pgtype.UUID {
			t.Helper()
			ev := pms.WebhookEvent{Provider: "mock", ExternalThreadID: thread,
				ExternalMessageID: "msg-" + thread, Body: "Hi", Author: "guest"}
			if err := svc.IngestWebhook(e.ctx, msgTenantA, ev); err != nil {
				t.Fatal(err)
			}
			var propID pgtype.UUID
			err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
				return tx.QueryRow(e.ctx, `SELECT property_id FROM conversations WHERE external_thread_id = $1`, thread).Scan(&propID)
			})
			if err != nil {
				t.Fatal(err)
			}
			return propID
		}

		if propID := ingest("thread-single"); !propID.Valid || uuid.UUID(propID.Bytes) != s.property {
			t.Fatalf("single-property fallback = %v, want %s", propID, s.property)
		}

		prop2 := uuid.New()
		err := pgx.BeginFunc(e.ctx, e.ownerPool, func(tx pgx.Tx) error {
			if err := store.ScopeTenant(e.ctx, tx, msgTenantA); err != nil {
				return err
			}
			_, err := tx.Exec(e.ctx, `INSERT INTO properties (id, tenant_id, integration_id, external_id, name)
				VALUES ($1, $2, $3, 'prop-extra', 'Extra Loft')`, prop2, msgTenantA, s.integration)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if propID := ingest("thread-multi"); propID.Valid {
			t.Fatalf("multi-property fallback = %v, want NULL", propID)
		}
	})
}

func TestGenerateDraftUnresolvedPropertySkipsDraft(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{autopilot: true, withIntegration: true, withConversation: true})
		err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			_, err := tx.Exec(e.ctx, `UPDATE conversations SET property_id = NULL WHERE id = $1`, s.conversation)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		engine := &fakeAI{result: safeTurn("hi")}
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, engine)
		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "What time is check-in?", "en"); err != nil {
			t.Fatal(err)
		}
		_, payload := fetchJob(t, e, msgTenantA, events.JobGenerateDraft)
		runGenerate(t, e, svc, msgTenantA, payload)

		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM drafts`); n != 0 {
			t.Errorf("drafts = %d, want 0 without a routed property", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM messages WHERE direction = 'outbound'`); n != 0 {
			t.Errorf("outbound = %d, want 0", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobSendMessage); n != 0 {
			t.Errorf("send jobs = %d, want 0", n)
		}
		if n := len(engine.recorded()); n != 0 {
			t.Errorf("ai calls = %d, want 0 without property facts", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind = 'routing_unresolved' AND priority = 'high' AND status = 'open'`); n != 1 {
			t.Errorf("routing action items = %d, want 1", n)
		}
	})
}

func TestAutopilotBlockedByExistingEscalation(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		for _, tc := range []struct {
			name  string
			tag   string
			setup func(t *testing.T, e env, s msgSeeded)
		}{
			{"conversation escalated", "esc-status", func(t *testing.T, e env, s msgSeeded) {
				t.Helper()
				err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
					_, err := tx.Exec(e.ctx, `UPDATE conversations SET status = 'escalated' WHERE id = $1`, s.conversation)
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}},
			{"open escalation action item", "esc-item", func(t *testing.T, e env, s msgSeeded) {
				t.Helper()
				err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
					_, err := tx.Exec(e.ctx, `INSERT INTO action_items (tenant_id, conversation_id, kind, title, priority, status)
						VALUES ($1, $2, 'escalation', 'Existing escalation', 'urgent', 'open')`, msgTenantA, s.conversation)
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := seedGraph(t, e, msgTenantA, tc.tag, seedOpts{autopilot: true, withIntegration: true, withConversation: true})
				tc.setup(t, e, s)
				svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, &fakeAI{result: safeTurn("Check-in is at 15:00.")})
				if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "What time is check-in?", "en"); err != nil {
					t.Fatal(err)
				}
				_, payload := fetchJob(t, e, msgTenantA, events.JobGenerateDraft)
				runGenerate(t, e, svc, msgTenantA, payload)

				if d := fetchDraft(t, e, msgTenantA); d.status != "draft" {
					t.Errorf("draft status = %q, want draft (autopilot must stay off)", d.status)
				}
				if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM messages WHERE direction = 'outbound'`); n != 0 {
					t.Errorf("outbound = %d, want 0", n)
				}
				if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobSendMessage); n != 0 {
					t.Errorf("send jobs = %d, want 0", n)
				}
			})
		}
	})
}

func TestSendJobExhaustedMarksFailedAndReapproveResends(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		adapter := &fakeAdapter{}
		svc, _, _ := autopilotSetup(t, e, &fakeAI{result: safeTurn("Check-in is at 15:00.")}, adapter)
		jobID, sendPayload := fetchJob(t, e, msgTenantA, events.JobSendMessage)

		c, err := queue.NewConsumer(e.pool, queue.Config{
			Worker: "workflow-test", Lease: 300 * time.Millisecond, Poll: 5 * time.Millisecond,
			Timeout: 5 * time.Second, MaxAttempts: 2,
			Backoff: func(int32) time.Duration { return time.Millisecond },
		})
		if err != nil {
			t.Fatal(err)
		}
		adapter.setSendErr(errors.New("pms: connection reset by peer"))
		runSendUntil(t, e, c, svc.HandleSendMessageJob, msgTenantA, jobID, "dead")
		if got := len(adapter.calls()); got != 2 {
			t.Errorf("adapter calls = %d, want 2 exhausted attempts", got)
		}
		if out := fetchOutbound(t, e, msgTenantA); out.status != "failed" {
			t.Errorf("outbound = %q, want failed after exhaustion", out.status)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind = 'send_failed' AND priority = 'urgent' AND status = 'open'`); n != 1 {
			t.Errorf("send_failed action items = %d, want 1", n)
		}

		// A repeated terminal failure keeps the single action item.
		err = store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			return svc.HandleSendMessageJob(e.ctx, tx, queue.Job{
				TenantID: msgTenantA, Kind: events.JobSendMessage, Payload: sendPayload,
				Attempts: 2, MaxAttempts: 2,
			})
		})
		if err == nil || !queue.IsPermanent(err) {
			t.Fatalf("repeat failure err = %v, want permanent", err)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind = 'send_failed'`); n != 1 {
			t.Errorf("send_failed action items after repeat = %d, want 1", n)
		}

		// Re-approving the approved draft revives the failed send.
		d := fetchDraft(t, e, msgTenantA)
		draftSvc := workflow.NewDraftService(e.pool)
		if err := draftSvc.ApproveAndEnqueueSend(e.ctx, msgTenantA, d.id, uuid.Nil); err != nil {
			t.Fatalf("re-approve: %v", err)
		}
		if out := fetchOutbound(t, e, msgTenantA); out.status != "queued" {
			t.Errorf("outbound after re-approve = %q, want queued", out.status)
		}
		if status, attempts := jobState(t, e, msgTenantA, jobID); status != "queued" || attempts != 0 {
			t.Errorf("send job after re-approve = %q/%d, want queued/0", status, attempts)
		}

		adapter.setSendErr(nil)
		runSendUntil(t, e, c, svc.HandleSendMessageJob, msgTenantA, jobID, "done")
		if out := fetchOutbound(t, e, msgTenantA); out.status != "sent" {
			t.Errorf("outbound after resend = %q, want sent", out.status)
		}
		if d := fetchDraft(t, e, msgTenantA); d.status != "sent" {
			t.Errorf("draft after resend = %q, want sent", d.status)
		}
	})
}
