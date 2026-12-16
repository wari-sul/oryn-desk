package sync_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/pms"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/store/storetest"
	deskync "github.com/wari-sul/oryn-desk/internal/sync"
)

var (
	tenantA = uuid.MustParse("a1111111-1111-4111-8111-111111111111")
	tenantB = uuid.MustParse("b2222222-2222-4222-8222-222222222222")
)

// mockAdapter pages with an integer offset cursor. Page size 2 forces
// multi-page fetches for the 3-item fixtures below. Offsets arrive as int
// in-process and as float64 after a JSON round trip through sync_cursor.
type mockAdapter struct {
	provider     string
	pageSize     int
	properties   []pms.PMSProperty
	guests       []pms.PMSGuest
	reservations []pms.PMSReservation
	messages     []pms.PMSMessage
}

func (m *mockAdapter) Provider() string { return m.provider }

func cursorOffset(cursor map[string]any) int {
	if cursor == nil {
		return 0
	}
	switch v := cursor["offset"].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(v)
		return n
	}
	return 0
}

func page[T any](items []T, cursor map[string]any, size int) ([]T, map[string]any) {
	start := cursorOffset(cursor)
	if start > len(items) {
		start = len(items)
	}
	end := start + size
	if end > len(items) {
		end = len(items)
	}
	if end >= len(items) {
		return items[start:end], nil
	}
	return items[start:end], map[string]any{"offset": end}
}

func (m *mockAdapter) FetchProperties(_ context.Context, cursor map[string]any) ([]pms.PMSProperty, map[string]any, error) {
	items, next := page(m.properties, cursor, m.pageSize)
	return items, next, nil
}
func (m *mockAdapter) FetchGuests(_ context.Context, cursor map[string]any) ([]pms.PMSGuest, map[string]any, error) {
	items, next := page(m.guests, cursor, m.pageSize)
	return items, next, nil
}
func (m *mockAdapter) FetchReservations(_ context.Context, cursor map[string]any) ([]pms.PMSReservation, map[string]any, error) {
	items, next := page(m.reservations, cursor, m.pageSize)
	return items, next, nil
}
func (m *mockAdapter) FetchMessages(_ context.Context, cursor map[string]any) ([]pms.PMSMessage, map[string]any, error) {
	items, next := page(m.messages, cursor, m.pageSize)
	return items, next, nil
}
func (m *mockAdapter) SendMessage(context.Context, pms.SendMessageRequest) (pms.SendMessageResponse, error) {
	return pms.SendMessageResponse{}, errors.New("mock: not used in sync tests")
}
func (m *mockAdapter) VerifyWebhook(context.Context, []byte, string, string) (bool, error) {
	return true, nil
}
func (m *mockAdapter) ParseWebhook(context.Context, []byte) (pms.WebhookEvent, error) {
	return pms.WebhookEvent{}, errors.New("mock: not used in sync tests")
}

type mockRegistry struct {
	adapters map[string]pms.PMSAdapter
}

func (r mockRegistry) Get(provider string) (pms.PMSAdapter, error) {
	a, ok := r.adapters[provider]
	if !ok {
		return nil, fmt.Errorf("mock registry: unknown provider %q", provider)
	}
	return a, nil
}

func fixtureAdapter() *mockAdapter {
	checkIn := time.Date(2030, 1, 10, 15, 0, 0, 0, time.UTC)
	checkOut := time.Date(2030, 1, 12, 11, 0, 0, 0, time.UTC)
	sent := time.Date(2030, 1, 9, 10, 0, 0, 0, time.UTC)
	return &mockAdapter{
		provider: "mock",
		pageSize: 2,
		properties: []pms.PMSProperty{
			{ExternalID: "prop-1", Name: "Sunny Loft", Address: "1 Demo Street", Timezone: "UTC", Metadata: json.RawMessage(`{"description":"Sunny loft"}`)},
			{ExternalID: "prop-2", Name: "Garden Flat", Address: "2 Garden Road", Timezone: "UTC", Metadata: json.RawMessage(`{"description":"Garden flat"}`)},
			{ExternalID: "prop-3", Name: "Harbor Studio", Address: "3 Harbor Ave", Timezone: "UTC"},
		},
		guests: []pms.PMSGuest{
			{ExternalID: "guest-1", Name: "Ada Guest", Email: "ada@example.com", Language: "de"},
			{ExternalID: "guest-2", Name: "Ben Guest", Email: "ben@example.com", Language: "en"},
			{ExternalID: "guest-3", Name: "Cid Guest", Email: "cid@example.com", Language: "fr"},
		},
		reservations: []pms.PMSReservation{
			{ExternalID: "res-1", PropertyExternalID: "prop-1", GuestExternalID: "guest-1", Status: "confirmed", CheckIn: checkIn, CheckOut: checkOut, Source: "mock", TotalAmount: "450.00", Currency: "EUR", GuestCount: 2, Raw: json.RawMessage(`{"id":"res-1"}`)},
			{ExternalID: "res-2", PropertyExternalID: "prop-2", GuestExternalID: "guest-2", Status: "confirmed", CheckIn: checkIn, CheckOut: checkOut, Source: "mock", TotalAmount: "300.00", Currency: "USD", GuestCount: 1},
			{ExternalID: "res-3", PropertyExternalID: "prop-3", GuestExternalID: "guest-3", Status: "inquiry", CheckIn: checkIn, CheckOut: checkOut, Source: "mock", TotalAmount: "100.00", Currency: "USD", GuestCount: 1},
		},
		messages: []pms.PMSMessage{
			{ExternalID: "msg-1", ThreadExternalID: "thread-1", Direction: "inbound", Author: "guest", Body: "Hi, what time is check-in?", Language: "en", SentAt: sent, PropertyExternalID: "prop-1", ReservationExternalID: "res-1", GuestExternalID: "guest-1"},
			{ExternalID: "msg-2", ThreadExternalID: "thread-1", Direction: "outbound", Author: "host", Body: "Check-in is 15:00.", Language: "en", SentAt: sent.Add(time.Minute)},
			{ExternalID: "msg-3", ThreadExternalID: "thread-2", Direction: "inbound", Author: "guest", Body: "Thanks!", Language: "de", SentAt: sent.Add(2 * time.Minute)},
		},
	}
}

type env struct {
	ctx   context.Context
	db    storetest.DB
	owner *pgx.Conn
	pool  *pgxpool.Pool
	svc   *deskync.PGService
	know  *knowledge.PGService
}

func eachOwner(t *testing.T, adapter *mockAdapter, fn func(t *testing.T, e env)) {
	t.Helper()
	eachOwnerWithAdapter(t, adapter, fn)
}

func eachOwnerWithAdapter(t *testing.T, adapter pms.PMSAdapter, fn func(t *testing.T, e env)) {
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
			pool, err := store.NewPool(ctx, d.OwnerURL)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			know := knowledge.NewService(pool)
			reg := mockRegistry{adapters: map[string]pms.PMSAdapter{"mock": adapter}}
			fn(t, env{ctx: ctx, db: d, owner: owner, pool: pool, svc: deskync.NewService(pool, reg, know), know: know})
		})
	}
}

func ownerScoped(t *testing.T, ctx context.Context, owner *pgx.Conn, tenant uuid.UUID, fn func(pgx.Tx) error) {
	t.Helper()
	err := pgx.BeginFunc(ctx, owner, func(tx pgx.Tx) error {
		if err := store.ScopeTenant(ctx, tx, tenant); err != nil {
			return err
		}
		return fn(tx)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func seedIntegration(t *testing.T, e env, tenant uuid.UUID, tag, status string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	ownerScoped(t, e.ctx, e.owner, tenant, func(tx pgx.Tx) error {
		if _, err := tx.Exec(e.ctx, `INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			tenant, "Tenant "+tag, "tenant-"+tag); err != nil {
			return err
		}
		_, err := tx.Exec(e.ctx, `
			INSERT INTO integrations (id, tenant_id, provider, external_account_id, status)
			VALUES ($1, $2, 'mock', $3, $4)`, id, tenant, "acct-"+tag, status)
		return err
	})
	return id
}

func tenantCount(t *testing.T, e env, tenant uuid.UUID, table string) int {
	t.Helper()
	n := -1
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(e.ctx, "SELECT count(*) FROM "+table).Scan(&n)
	})
	if err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// conversationRouting returns the linked external ids for a thread.
func conversationRouting(t *testing.T, e env, tenant uuid.UUID, thread string) (property, guest, reservation string) {
	t.Helper()
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(e.ctx, `
			SELECT coalesce(p.external_id, ''), coalesce(g.external_id, ''), coalesce(r.external_id, '')
			FROM conversations c
			LEFT JOIN properties p ON p.tenant_id = c.tenant_id AND p.id = c.property_id
			LEFT JOIN guests g ON g.tenant_id = c.tenant_id AND g.id = c.guest_id
			LEFT JOIN reservations r ON r.tenant_id = c.tenant_id AND r.id = c.reservation_id
			WHERE c.tenant_id = $1 AND c.external_thread_id = $2`, tenant, thread).Scan(&property, &guest, &reservation)
	})
	if err != nil {
		t.Fatalf("conversation routing %s: %v", thread, err)
	}
	return property, guest, reservation
}

func draftDedupeKeys(t *testing.T, e env, tenant uuid.UUID) []string {
	t.Helper()
	var keys []string
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(e.ctx, `SELECT dedupe_key FROM jobs WHERE kind = $1 ORDER BY id`, events.JobGenerateDraft)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				return err
			}
			keys = append(keys, key)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatalf("draft jobs: %v", err)
	}
	return keys
}

func TestSyncMultiPageAndIdempotent(t *testing.T) {
	eachOwner(t, fixtureAdapter(), func(t *testing.T, e env) {
		integrationID := seedIntegration(t, e, tenantA, "a", "active")

		// Wrong tenant cannot sync this integration.
		if _, err := e.svc.SyncIntegration(e.ctx, tenantB, integrationID); err == nil {
			t.Fatal("SyncIntegration under wrong tenant succeeded, want error")
		}

		report, err := e.svc.SyncIntegration(e.ctx, tenantA, integrationID)
		if err != nil {
			t.Fatalf("SyncIntegration: %v", err)
		}
		if report.IntegrationID != integrationID || report.Properties != 3 || report.Guests != 3 || report.Reservations != 3 || report.Messages != 3 || report.Skipped != 0 {
			t.Fatalf("report = %+v, want 3/3/3/3 inserted with 0 skipped", report)
		}
		for table, want := range map[string]int{
			"properties": 3, "guests": 3, "reservations": 3, "conversations": 2, "messages": 3,
		} {
			if n := tenantCount(t, e, tenantA, table); n != want {
				t.Errorf("tenant A %s = %d, want %d", table, n, want)
			}
		}
		// Only properties with non-empty metadata get a pms_import row.
		if n := tenantCount(t, e, tenantA, "property_knowledge"); n != 2 {
			t.Errorf("property_knowledge = %d, want 2 pms_import rows", n)
		}
		if prop, guest, res := conversationRouting(t, e, tenantA, "thread-1"); prop != "prop-1" || guest != "guest-1" || res != "res-1" {
			t.Errorf("thread-1 routing = %s/%s/%s, want prop-1/guest-1/res-1", prop, guest, res)
		}
		if prop, guest, res := conversationRouting(t, e, tenantA, "thread-2"); prop != "" || guest != "" || res != "" {
			t.Errorf("thread-2 routing = %s/%s/%s, want unlinked", prop, guest, res)
		}
		var routedMsgID uuid.UUID
		err = store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT id FROM messages WHERE tenant_id = $1 AND external_id = 'msg-1'`, tenantA).Scan(&routedMsgID)
		})
		if err != nil {
			t.Fatal(err)
		}
		wantDraftKeys := []string{"draft:" + routedMsgID.String()}
		if keys := draftDedupeKeys(t, e, tenantA); !slices.Equal(keys, wantDraftKeys) {
			t.Errorf("draft jobs = %v, want %v", keys, wantDraftKeys)
		}

		var cursorText string
		var lastSynced *time.Time
		err = store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT sync_cursor::text, last_synced_at FROM integrations WHERE tenant_id = $1 AND id = $2`, tenantA, integrationID).
				Scan(&cursorText, &lastSynced)
		})
		if err != nil {
			t.Fatalf("read sync_cursor: %v", err)
		}
		if cursorText == "{}" || cursorText == "" || lastSynced == nil {
			t.Fatalf("sync_cursor=%q last_synced_at=%v, want saved cursor and timestamp", cursorText, lastSynced)
		}

		// Re-sync: upserts and message dedupe mean zero duplicates.
		report2, err := e.svc.SyncIntegration(e.ctx, tenantA, integrationID)
		if err != nil {
			t.Fatalf("re-SyncIntegration: %v", err)
		}
		if report2.Messages != 0 || report2.Skipped != 3 {
			t.Fatalf("re-sync report = %+v, want 0 inserted messages and 3 skipped", report2)
		}
		for table, want := range map[string]int{
			"properties": 3, "guests": 3, "reservations": 3, "conversations": 2, "messages": 3, "property_knowledge": 2,
		} {
			if n := tenantCount(t, e, tenantA, table); n != want {
				t.Errorf("after re-sync tenant A %s = %d, want %d (no duplicates)", table, n, want)
			}
		}
		if keys := draftDedupeKeys(t, e, tenantA); !slices.Equal(keys, wantDraftKeys) {
			t.Errorf("draft jobs after re-sync = %v, want %v (no duplicates)", keys, wantDraftKeys)
		}

		// Tenant isolation: tenant B sees none of tenant A's synced rows.
		for _, table := range []string{"properties", "guests", "reservations", "messages", "property_knowledge"} {
			if n := tenantCount(t, e, tenantB, table); n != 0 {
				t.Errorf("tenant B %s = %d, want 0", table, n)
			}
		}
	})
}

func TestReconcileAllAcrossTenants(t *testing.T) {
	eachOwner(t, fixtureAdapter(), func(t *testing.T, e env) {
		intA := seedIntegration(t, e, tenantA, "a", "active")
		intB := seedIntegration(t, e, tenantB, "b", "active")
		_ = seedIntegration(t, e, tenantA, "paused", "paused")

		reports, err := e.svc.ReconcileAll(e.ctx)
		if err != nil {
			t.Fatalf("ReconcileAll: %v", err)
		}
		if len(reports) != 2 {
			t.Fatalf("reports = %d, want 2 (paused integration excluded): %+v", len(reports), reports)
		}
		seen := map[uuid.UUID]bool{}
		for _, r := range reports {
			seen[r.IntegrationID] = true
			if r.Properties != 3 || r.Messages != 3 {
				t.Errorf("report for %s = %+v, want 3 properties and 3 messages", r.IntegrationID, r)
			}
		}
		if !seen[intA] || !seen[intB] {
			t.Fatalf("reports do not cover both integrations: %v", seen)
		}
		for _, tenant := range []uuid.UUID{tenantA, tenantB} {
			for table, want := range map[string]int{"properties": 3, "guests": 3, "reservations": 3, "messages": 3} {
				if n := tenantCount(t, e, tenant, table); n != want {
					t.Errorf("tenant %s %s = %d, want %d after ReconcileAll", tenant, table, n, want)
				}
			}
		}
	})
}

func TestSyncUnroutableMessageKeepsSafeDefaults(t *testing.T) {
	adapter := fixtureAdapter()
	adapter.messages = append([]pms.PMSMessage{{
		ExternalID: "msg-unrouted", ThreadExternalID: "thread-unrouted",
		Direction: "inbound", Author: "guest", Body: "Where am I?", Language: "en",
		SentAt:             time.Date(2030, 1, 9, 11, 0, 0, 0, time.UTC),
		PropertyExternalID: "prop-missing", GuestExternalID: "guest-missing", ReservationExternalID: "res-missing",
	}}, adapter.messages...)
	eachOwner(t, adapter, func(t *testing.T, e env) {
		integrationID := seedIntegration(t, e, tenantA, "a", "active")
		if _, err := e.svc.SyncIntegration(e.ctx, tenantA, integrationID); err != nil {
			t.Fatalf("SyncIntegration: %v", err)
		}
		if prop, guest, res := conversationRouting(t, e, tenantA, "thread-unrouted"); prop != "" || guest != "" || res != "" {
			t.Errorf("unroutable thread links = %s/%s/%s, want all empty", prop, guest, res)
		}
		var unroutedDrafts int
		err := store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `
				SELECT count(*) FROM jobs
				WHERE kind = $1 AND payload->>'conversation_id' =
					(SELECT id::text FROM conversations WHERE external_thread_id = 'thread-unrouted')`,
				events.JobGenerateDraft).Scan(&unroutedDrafts)
		})
		if err != nil {
			t.Fatal(err)
		}
		if unroutedDrafts != 0 {
			t.Errorf("draft jobs for unroutable thread = %d, want 0", unroutedDrafts)
		}
	})
}

func TestSyncMockAdapterRoutesThreadsAndEnqueuesDrafts(t *testing.T) {
	eachOwnerWithAdapter(t, pms.NewMockAdapter(), func(t *testing.T, e env) {
		integrationID := seedIntegration(t, e, tenantA, "a", "active")
		report, err := e.svc.SyncIntegration(e.ctx, tenantA, integrationID)
		if err != nil {
			t.Fatalf("SyncIntegration: %v", err)
		}
		if report.Messages != 4 {
			t.Fatalf("messages = %d, want 4", report.Messages)
		}
		if prop, guest, res := conversationRouting(t, e, tenantA, "thread-1"); prop != "prop-1" || guest != "guest-1" || res != "res-1" {
			t.Errorf("thread-1 routing = %s/%s/%s, want prop-1/guest-1/res-1", prop, guest, res)
		}
		if prop, guest, res := conversationRouting(t, e, tenantA, "thread-2"); prop != "prop-2" || guest != "guest-2" || res != "res-2" {
			t.Errorf("thread-2 routing = %s/%s/%s, want prop-2/guest-2/res-2", prop, guest, res)
		}
		for thread, want := range map[string]string{"thread-1": "airbnb", "thread-2": "booking"} {
			var channel string
			err := store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
				return tx.QueryRow(e.ctx, `SELECT channel FROM conversations WHERE tenant_id = $1 AND external_thread_id = $2`, tenantA, thread).Scan(&channel)
			})
			if err != nil {
				t.Fatal(err)
			}
			if channel != want {
				t.Errorf("mock adapter conversation %s channel = %q, want %q", thread, channel, want)
			}
		}
		keys := draftDedupeKeys(t, e, tenantA)
		if len(keys) != 2 {
			t.Fatalf("draft jobs = %v, want 2 for the inbound guest messages", keys)
		}
		for _, key := range keys {
			if !strings.HasPrefix(key, "draft:") {
				t.Errorf("draft dedupe key = %q, want draft:<message id>", key)
			}
		}
	})
}

func TestSyncCarriesMeaningfulChannelFromReservationSource(t *testing.T) {
	adapter := fixtureAdapter()
	adapter.reservations[0].Source = " Airbnb "
	adapter.reservations[1].Source = "Booking.com"
	adapter.reservations[2].Source = "Direct"
	adapter.messages[2].PropertyExternalID = "prop-2"
	adapter.messages[2].ReservationExternalID = "res-2"
	adapter.messages[2].GuestExternalID = "guest-2"
	eachOwner(t, adapter, func(t *testing.T, e env) {
		integrationID := seedIntegration(t, e, tenantA, "a", "active")
		if _, err := e.svc.SyncIntegration(e.ctx, tenantA, integrationID); err != nil {
			t.Fatalf("SyncIntegration: %v", err)
		}
		wantSources := map[string]string{"res-1": "airbnb", "res-2": "booking", "res-3": "direct"}
		for ext, want := range wantSources {
			var source string
			err := store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
				return tx.QueryRow(e.ctx, `SELECT source FROM reservations WHERE tenant_id = $1 AND external_id = $2`, tenantA, ext).Scan(&source)
			})
			if err != nil {
				t.Fatal(err)
			}
			if source != want {
				t.Errorf("reservation %s source = %q, want %q", ext, source, want)
			}
		}
		wantChannels := map[string]string{"thread-1": "airbnb", "thread-2": "booking"}
		for thread, want := range wantChannels {
			var channel string
			err := store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
				return tx.QueryRow(e.ctx, `SELECT channel FROM conversations WHERE tenant_id = $1 AND external_thread_id = $2`, tenantA, thread).Scan(&channel)
			})
			if err != nil {
				t.Fatal(err)
			}
			if channel != want {
				t.Errorf("conversation %s channel = %q, want %q", thread, channel, want)
			}
		}
	})
}

func TestPausedIntegrationIsRejected(t *testing.T) {
	eachOwner(t, fixtureAdapter(), func(t *testing.T, e env) {
		integrationID := seedIntegration(t, e, tenantA, "a", "paused")
		_, err := e.svc.SyncIntegration(e.ctx, tenantA, integrationID)
		if err == nil || !strings.Contains(err.Error(), "paused") {
			t.Fatalf("paused sync err = %v, want paused error", err)
		}
		if n := tenantCount(t, e, tenantA, "properties"); n != 0 {
			t.Fatalf("paused sync wrote %d properties, want 0", n)
		}
	})
}
