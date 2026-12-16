package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/store/storetest"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

var (
	tenantA = uuid.MustParse("a1111111-1111-4111-8111-111111111111")
	tenantB = uuid.MustParse("b2222222-2222-4222-8222-222222222222")
	userA   = uuid.MustParse("a3333333-3333-4333-8333-333333333333")
	userB   = uuid.MustParse("b4444444-4444-4444-8444-444444444444")
)

var baseTime = time.Date(2027, 1, 10, 10, 0, 0, 0, time.UTC)

type testEnv struct {
	ctx     context.Context
	owner   *pgx.Conn
	pool    *pgxpool.Pool
	drafts  *workflow.PGDraftService
	actions *workflow.PGActionItemService
	auto    *workflow.PGAutopilotService
	audit   *workflow.PGAuditService
	inbox   *workflow.PGInboxService
}

func eachOwner(t *testing.T, fn func(t *testing.T, e testEnv)) {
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
			fn(t, testEnv{
				ctx: ctx, owner: owner, pool: pool,
				drafts:  workflow.NewDraftService(pool),
				actions: workflow.NewActionItemService(pool),
				auto:    workflow.NewAutopilotService(pool),
				audit:   workflow.NewAuditService(pool),
				inbox:   workflow.NewInboxService(pool),
			})
		})
	}
}

func ownerScoped(t *testing.T, e testEnv, tenant uuid.UUID, fn func(pgx.Tx) error) {
	t.Helper()
	err := pgx.BeginFunc(e.ctx, e.owner, func(tx pgx.Tx) error {
		if err := store.ScopeTenant(e.ctx, tx, tenant); err != nil {
			return err
		}
		return fn(tx)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func countScoped(t *testing.T, e testEnv, tenant uuid.UUID, sql string, args ...any) int {
	t.Helper()
	var n int
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(e.ctx, sql, args...).Scan(&n)
	})
	if err != nil {
		t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

func auditCount(t *testing.T, e testEnv, tenant uuid.UUID, action, target string) int {
	t.Helper()
	return countScoped(t, e, tenant, `SELECT count(*) FROM audit_log WHERE action = $1 AND target = $2`, action, target)
}

type seeded struct {
	tenantID       uuid.UUID
	userID         uuid.UUID
	propertyID     uuid.UUID
	reservationID  uuid.UUID
	conversationID uuid.UUID
	messageID      uuid.UUID
	propertyName   string
	guestName      string
	checkIn        time.Time
	checkOut       time.Time
}

func seedTenant(t *testing.T, e testEnv, tenantID, userID uuid.UUID, tag string) seeded {
	t.Helper()
	s := seeded{
		tenantID: tenantID, userID: userID,
		propertyID: uuid.New(), reservationID: uuid.New(),
		conversationID: uuid.New(), messageID: uuid.New(),
		propertyName: "Property " + tag, guestName: "Guest " + tag,
		checkIn: baseTime, checkOut: baseTime.Add(48 * time.Hour),
	}
	integrationID := uuid.New()
	guestID := uuid.New()
	ownerScoped(t, e, tenantID, func(tx pgx.Tx) error {
		stmts := []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $3)`, []any{tenantID, "Tenant " + tag, "tenant-" + tag}},
			{`INSERT INTO users (id, email, name, password_hash) VALUES ($1, $2, $3, 'x')`, []any{userID, "u" + tag + "@example.com", "User " + tag}},
			{`INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, 'owner')`, []any{tenantID, userID}},
			{`INSERT INTO integrations (id, tenant_id, provider, external_account_id) VALUES ($1, $2, 'mock', $3)`, []any{integrationID, tenantID, "acct-" + tag}},
			{`INSERT INTO properties (id, tenant_id, external_id, name) VALUES ($1, $2, $3, $4)`, []any{s.propertyID, tenantID, "prop-" + tag, s.propertyName}},
			{`INSERT INTO guests (id, tenant_id, external_id, name, language) VALUES ($1, $2, $3, $4, 'en')`, []any{guestID, tenantID, "guest-" + tag, s.guestName}},
			{`INSERT INTO reservations (id, tenant_id, property_id, guest_id, external_id, status, check_in, check_out)
			  VALUES ($1, $2, $3, $4, $5, 'confirmed', $6, $7)`, []any{s.reservationID, tenantID, s.propertyID, guestID, "res-" + tag, s.checkIn, s.checkOut}},
			{`INSERT INTO conversations (id, tenant_id, property_id, guest_id, reservation_id, external_thread_id, status, last_message_at, created_at)
			  VALUES ($1, $2, $3, $4, $5, $6, 'open', $7, $8)`, []any{s.conversationID, tenantID, s.propertyID, guestID, s.reservationID, "thread-" + tag, baseTime.Add(2 * time.Hour), baseTime}},
			{`INSERT INTO messages (id, tenant_id, conversation_id, external_id, direction, author, body, language, status, created_at)
			  VALUES ($1, $2, $3, $4, 'inbound', 'guest', $5, 'en', 'received', $6)`,
				[]any{s.messageID, tenantID, s.conversationID, "ext-" + tag, "Hello from guest " + tag, baseTime.Add(time.Hour)}},
		}
		for _, st := range stmts {
			if _, err := tx.Exec(e.ctx, st.sql, st.args...); err != nil {
				return err
			}
		}
		return nil
	})
	return s
}

func insertMessage(t *testing.T, e testEnv, tenantID, conversationID uuid.UUID, externalID, body string, createdAt time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	ownerScoped(t, e, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, `
			INSERT INTO messages (id, tenant_id, conversation_id, external_id, direction, author, body, language, status, created_at)
			VALUES ($1, $2, $3, $4, 'inbound', 'guest', $5, 'en', 'received', $6)`,
			id, tenantID, conversationID, externalID, body, createdAt)
		return err
	})
	return id
}

func insertDraft(t *testing.T, e testEnv, tenantID, conversationID uuid.UUID, trigger *uuid.UUID, body, lang, status string, createdAt time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	ownerScoped(t, e, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, `
			INSERT INTO drafts (id, tenant_id, conversation_id, trigger_message_id, body, model, language, status, created_by, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, 'fake-model', $6, $7, 'ai', $8, $8)`,
			id, tenantID, conversationID, trigger, body, lang, status, createdAt)
		return err
	})
	return id
}

func insertActionRow(t *testing.T, e testEnv, tenantID, propertyID uuid.UUID, conversationID, reservationID *uuid.UUID, kind, title, priority, status string, createdAt time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	ownerScoped(t, e, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, `
			INSERT INTO action_items (id, tenant_id, property_id, conversation_id, reservation_id, kind, title, priority, status, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10)`,
			id, tenantID, propertyID, conversationID, reservationID, kind, title, priority, status, createdAt)
		return err
	})
	return id
}

func TestDraftApproveLifecycle(t *testing.T) {
	eachOwner(t, func(t *testing.T, e testEnv) {
		s := seedTenant(t, e, tenantA, userA, "a")
		draftID := insertDraft(t, e, tenantA, s.conversationID, &s.messageID, "Original draft", "es", "draft", baseTime.Add(3*time.Hour))

		if err := e.drafts.UpdateDraftBody(e.ctx, tenantA, draftID, userA, "  "); !errors.Is(err, workflow.ErrValidation) {
			t.Fatalf("empty body edit err = %v, want ErrValidation", err)
		}
		if err := e.drafts.UpdateDraftBody(e.ctx, tenantA, draftID, userA, "Edited draft"); err != nil {
			t.Fatalf("edit draft: %v", err)
		}
		drafts, err := e.drafts.ListDrafts(e.ctx, tenantA, s.conversationID)
		if err != nil || len(drafts) != 1 || drafts[0].Body != "Edited draft" || drafts[0].Status != "draft" {
			t.Fatalf("list drafts = %+v err=%v, want one edited draft", drafts, err)
		}

		if err := e.drafts.ApproveAndEnqueueSend(e.ctx, tenantA, draftID, userA); err != nil {
			t.Fatalf("approve: %v", err)
		}
		if err := e.drafts.ApproveAndEnqueueSend(e.ctx, tenantA, draftID, userA); err != nil {
			t.Fatalf("second approve (idempotent): %v", err)
		}

		if n := countScoped(t, e, tenantA, `SELECT count(*) FROM messages WHERE conversation_id = $1 AND direction = 'outbound'`, s.conversationID); n != 1 {
			t.Fatalf("outbound messages = %d, want 1", n)
		}
		var msgID uuid.UUID
		var body, author, status, lang, idem string
		err = store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `
				SELECT id, body, author, status, language, idempotency_key FROM messages
				WHERE conversation_id = $1 AND direction = 'outbound'`, s.conversationID).
				Scan(&msgID, &body, &author, &status, &lang, &idem)
		})
		if err != nil {
			t.Fatalf("load outbound message: %v", err)
		}
		if body != "Edited draft" || author != "host" || status != "queued" || lang != "es" || idem != "draft:"+draftID.String() {
			t.Fatalf("outbound message = body %q author %q status %q lang %q idem %q", body, author, status, lang, idem)
		}

		var dStatus string
		var approvedBy, sentMsg *uuid.UUID
		err = store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT status, approved_by_user_id, sent_message_id FROM drafts WHERE id = $1`, draftID).
				Scan(&dStatus, &approvedBy, &sentMsg)
		})
		if err != nil {
			t.Fatalf("load draft: %v", err)
		}
		if dStatus != "approved" || approvedBy == nil || *approvedBy != userA || sentMsg == nil || *sentMsg != msgID {
			t.Fatalf("draft row = status %q approved_by %v sent %v, want approved/%s/%s", dStatus, approvedBy, sentMsg, userA, msgID)
		}

		if n := countScoped(t, e, tenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobSendMessage); n != 1 {
			t.Fatalf("send jobs = %d, want 1", n)
		}
		var payload, dedupe string
		err = store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT payload::text, dedupe_key FROM jobs WHERE kind = $1`, events.JobSendMessage).
				Scan(&payload, &dedupe)
		})
		if err != nil {
			t.Fatalf("load job: %v", err)
		}
		if dedupe != "send:"+draftID.String() || !strings.Contains(payload, msgID.String()) {
			t.Fatalf("job dedupe = %q payload = %s, want send:%s containing %s", dedupe, payload, draftID, msgID)
		}

		if n := auditCount(t, e, tenantA, "draft.edited", draftID.String()); n != 1 {
			t.Fatalf("draft.edited audit = %d, want 1", n)
		}
		if n := auditCount(t, e, tenantA, "draft.approved", draftID.String()); n != 1 {
			t.Fatalf("draft.approved audit = %d, want 1 after idempotent re-approve", n)
		}
		if err := e.drafts.UpdateDraftBody(e.ctx, tenantA, draftID, userA, "too late"); !errors.Is(err, workflow.ErrConflict) {
			t.Fatalf("edit approved draft err = %v, want ErrConflict", err)
		}
	})
}

func TestDraftRejectRefusesApprove(t *testing.T) {
	eachOwner(t, func(t *testing.T, e testEnv) {
		s := seedTenant(t, e, tenantA, userA, "a")
		draftID := insertDraft(t, e, tenantA, s.conversationID, &s.messageID, "Reject me", "en", "draft", baseTime.Add(3*time.Hour))

		if err := e.drafts.RejectDraft(e.ctx, tenantA, draftID, userA); err != nil {
			t.Fatalf("reject: %v", err)
		}
		drafts, err := e.drafts.ListDrafts(e.ctx, tenantA, s.conversationID)
		if err != nil || len(drafts) != 1 || drafts[0].Status != "rejected" {
			t.Fatalf("drafts after reject = %+v err=%v", drafts, err)
		}
		if err := e.drafts.ApproveAndEnqueueSend(e.ctx, tenantA, draftID, userA); !errors.Is(err, workflow.ErrConflict) {
			t.Fatalf("approve rejected err = %v, want ErrConflict", err)
		}
		if err := e.drafts.RejectDraft(e.ctx, tenantA, draftID, userA); !errors.Is(err, workflow.ErrConflict) {
			t.Fatalf("re-reject err = %v, want ErrConflict", err)
		}
		if n := countScoped(t, e, tenantA, `SELECT count(*) FROM messages WHERE conversation_id = $1 AND direction = 'outbound'`, s.conversationID); n != 0 {
			t.Fatalf("outbound messages = %d, want 0", n)
		}
		if n := countScoped(t, e, tenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobSendMessage); n != 0 {
			t.Fatalf("send jobs = %d, want 0", n)
		}
		if n := auditCount(t, e, tenantA, "draft.rejected", draftID.String()); n != 1 {
			t.Fatalf("draft.rejected audit = %d, want 1", n)
		}
		if n := auditCount(t, e, tenantA, "draft.approved", draftID.String()); n != 0 {
			t.Fatalf("draft.approved audit = %d, want 0", n)
		}
	})
}

func TestActionItemLifecycle(t *testing.T) {
	eachOwner(t, func(t *testing.T, e testEnv) {
		s := seedTenant(t, e, tenantA, userA, "a")
		convPtr, resPtr := &s.conversationID, &s.reservationID

		highID, err := e.actions.CreateActionItem(e.ctx, tenantA, s.propertyID, convPtr, resPtr, "cleaning", "Clean unit", "deep clean", "high")
		if err != nil {
			t.Fatalf("create high: %v", err)
		}
		urgentID, err := e.actions.CreateActionItem(e.ctx, tenantA, s.propertyID, convPtr, resPtr, "check", "Check unit", "", "urgent")
		if err != nil {
			t.Fatalf("create urgent: %v", err)
		}
		escID, err := e.actions.CreateActionItem(e.ctx, tenantA, s.propertyID, convPtr, resPtr, "complaint", "Guest complaint", "", "normal")
		if err != nil {
			t.Fatalf("create escalated-to-be: %v", err)
		}
		ownerScoped(t, e, tenantA, func(tx pgx.Tx) error {
			_, err := tx.Exec(e.ctx, `UPDATE action_items SET status = 'escalated' WHERE id = $1`, escID)
			return err
		})

		open, err := e.actions.ListActionItems(e.ctx, tenantA, true)
		if err != nil || len(open) != 3 {
			t.Fatalf("open list = %+v err=%v, want 3", open, err)
		}
		if open[0].ID != escID || open[1].ID != urgentID || open[2].ID != highID {
			t.Fatalf("open order = [%s %s %s], want [escalated %s urgent %s high %s]", open[0].ID, open[1].ID, open[2].ID, escID, urgentID, highID)
		}
		if open[2].PropertyName != s.propertyName {
			t.Fatalf("property name = %q, want %q", open[2].PropertyName, s.propertyName)
		}

		if err := e.actions.ResolveActionItem(e.ctx, tenantA, highID, userA); err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if n := auditCount(t, e, tenantA, "action_item.resolved", highID.String()); n != 1 {
			t.Fatalf("resolved audit = %d, want 1", n)
		}
		open, err = e.actions.ListActionItems(e.ctx, tenantA, true)
		if err != nil || len(open) != 2 {
			t.Fatalf("open after resolve = %d err=%v, want 2", len(open), err)
		}
		all, err := e.actions.ListActionItems(e.ctx, tenantA, false)
		if err != nil || len(all) != 3 {
			t.Fatalf("all list = %d err=%v, want 3", len(all), err)
		}
		foundDone := false
		for _, a := range all {
			if a.ID == highID && a.Status == "done" {
				foundDone = true
			}
		}
		if !foundDone {
			t.Fatalf("resolved item missing from full list with status done: %+v", all)
		}
		if err := e.actions.ResolveActionItem(e.ctx, tenantA, highID, userA); !errors.Is(err, workflow.ErrConflict) {
			t.Fatalf("re-resolve err = %v, want ErrConflict", err)
		}

		if err := e.actions.ReopenActionItem(e.ctx, tenantA, highID, userA); err != nil {
			t.Fatalf("reopen: %v", err)
		}
		if n := auditCount(t, e, tenantA, "action_item.reopened", highID.String()); n != 1 {
			t.Fatalf("reopened audit = %d, want 1", n)
		}
		open, err = e.actions.ListActionItems(e.ctx, tenantA, true)
		if err != nil || len(open) != 3 {
			t.Fatalf("open after reopen = %d err=%v, want 3", len(open), err)
		}
		if err := e.actions.ReopenActionItem(e.ctx, tenantA, highID, userA); !errors.Is(err, workflow.ErrConflict) {
			t.Fatalf("re-reopen err = %v, want ErrConflict", err)
		}
		if _, err := e.actions.CreateActionItem(e.ctx, tenantA, s.propertyID, convPtr, resPtr, "x", "y", "", "bogus"); !errors.Is(err, workflow.ErrValidation) {
			t.Fatalf("bad priority err = %v, want ErrValidation", err)
		}
		orphanID, err := e.actions.CreateActionItem(e.ctx, tenantA, uuid.Nil, nil, nil, "misc", "No property", "", "")
		if err != nil {
			t.Fatalf("create without property: %v", err)
		}
		all, err = e.actions.ListActionItems(e.ctx, tenantA, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range all {
			if a.ID == orphanID && (a.PropertyID != nil || a.PropertyName != "") {
				t.Fatalf("orphan item property = %v/%q, want nil/empty", a.PropertyID, a.PropertyName)
			}
		}
	})
}

func TestAutopilotAndAudit(t *testing.T) {
	eachOwner(t, func(t *testing.T, e testEnv) {
		s := seedTenant(t, e, tenantA, userA, "a")

		detail, err := e.inbox.GetConversation(e.ctx, tenantA, s.conversationID)
		if err != nil || detail.AutopilotEnabled {
			t.Fatalf("initial autopilot = %v err=%v, want false", detail.AutopilotEnabled, err)
		}
		if err := e.auto.SetAutopilot(e.ctx, tenantA, s.propertyID, userA, true); err != nil {
			t.Fatalf("enable autopilot: %v", err)
		}
		detail, err = e.inbox.GetConversation(e.ctx, tenantA, s.conversationID)
		if err != nil || !detail.AutopilotEnabled {
			t.Fatalf("autopilot after enable = %v err=%v, want true", detail.AutopilotEnabled, err)
		}
		if n := auditCount(t, e, tenantA, "property.autopilot_toggled", s.propertyID.String()); n != 1 {
			t.Fatalf("toggle audit = %d, want 1", n)
		}
		if err := e.auto.SetAutopilot(e.ctx, tenantA, s.propertyID, userA, false); err != nil {
			t.Fatalf("disable autopilot: %v", err)
		}
		if n := auditCount(t, e, tenantA, "property.autopilot_toggled", s.propertyID.String()); n != 2 {
			t.Fatalf("toggle audit = %d, want 2", n)
		}
		if err := e.auto.SetAutopilot(e.ctx, tenantA, uuid.New(), userA, true); !errors.Is(err, workflow.ErrNotFound) {
			t.Fatalf("toggle unknown property err = %v, want ErrNotFound", err)
		}

		if err := e.audit.Record(e.ctx, tenantA, &userA, "custom.action", "target-1", json.RawMessage(`{"k":"v"}`)); err != nil {
			t.Fatalf("record audit: %v", err)
		}
		if err := e.audit.Record(e.ctx, tenantA, &userA, "", "x", nil); !errors.Is(err, workflow.ErrValidation) {
			t.Fatalf("empty action err = %v, want ErrValidation", err)
		}
		entries, err := e.audit.ListAudit(e.ctx, tenantA, 0)
		if err != nil || len(entries) != 3 || entries[0].Action != "custom.action" || entries[0].Target != "target-1" {
			t.Fatalf("audit list = %+v err=%v, want newest custom.action first of 3", entries, err)
		}
		if entries[0].ActorUserID == nil || *entries[0].ActorUserID != userA {
			t.Fatalf("audit actor = %v, want %s", entries[0].ActorUserID, userA)
		}
		one, err := e.audit.ListAudit(e.ctx, tenantA, 1)
		if err != nil || len(one) != 1 || one[0].Action != "custom.action" {
			t.Fatalf("audit limit 1 = %+v err=%v", one, err)
		}
		capped, err := e.audit.ListAudit(e.ctx, tenantA, 9999)
		if err != nil || len(capped) != 3 {
			t.Fatalf("audit capped = %d err=%v, want 3", len(capped), err)
		}
	})
}

func TestInboxListAndDetail(t *testing.T) {
	eachOwner(t, func(t *testing.T, e testEnv) {
		s := seedTenant(t, e, tenantA, userA, "a")
		insertMessage(t, e, tenantA, s.conversationID, "ext-a2", "Second guest message", baseTime.Add(2*time.Hour))

		conv2 := uuid.New()
		ownerScoped(t, e, tenantA, func(tx pgx.Tx) error {
			_, err := tx.Exec(e.ctx, `
				INSERT INTO conversations (id, tenant_id, property_id, external_thread_id, status, last_message_at, created_at)
				VALUES ($1, $2, $3, 'thread-a2', 'open', $4, $5)`,
				conv2, tenantA, s.propertyID, baseTime.Add(5*time.Hour), baseTime.Add(time.Hour))
			return err
		})
		insertMessage(t, e, tenantA, conv2, "ext-b1", "Conv2 latest", baseTime.Add(5*time.Hour))

		insertDraft(t, e, tenantA, s.conversationID, &s.messageID, "pending one", "en", "draft", baseTime.Add(2*time.Hour).Add(10*time.Minute))
		insertDraft(t, e, tenantA, s.conversationID, &s.messageID, "rejected one", "en", "rejected", baseTime.Add(2*time.Hour).Add(20*time.Minute))
		insertDraft(t, e, tenantA, conv2, nil, "conv2 draft one", "en", "draft", baseTime.Add(5*time.Hour))
		insertDraft(t, e, tenantA, conv2, nil, "conv2 draft two", "en", "draft", baseTime.Add(5*time.Hour).Add(time.Minute))

		convPtr := &s.conversationID
		insertActionRow(t, e, tenantA, s.propertyID, convPtr, nil, "check", "Open item", "normal", "open", baseTime.Add(2*time.Hour))
		insertActionRow(t, e, tenantA, s.propertyID, convPtr, nil, "check", "Done item", "normal", "done", baseTime.Add(2*time.Hour).Add(time.Minute))
		conv2Ptr := &conv2
		insertActionRow(t, e, tenantA, s.propertyID, conv2Ptr, nil, "complaint", "Escalated item", "urgent", "escalated", baseTime.Add(5*time.Hour))

		list, err := e.inbox.ListConversations(e.ctx, tenantA)
		if err != nil || len(list) != 2 {
			t.Fatalf("list conversations = %+v err=%v, want 2", list, err)
		}
		if list[0].ID != conv2 || list[1].ID != s.conversationID {
			t.Fatalf("order = [%s %s], want [conv2 %s conv1 %s]", list[0].ID, list[1].ID, conv2, s.conversationID)
		}
		if list[0].LastMessage != "Conv2 latest" || list[0].PendingDrafts != 2 || list[0].OpenActionItems != 1 {
			t.Fatalf("conv2 summary = %+v", list[0])
		}
		if list[0].Channel != "mock" {
			t.Fatalf("conv2 channel = %q, want mock", list[0].Channel)
		}
		if list[1].LastMessage != "Second guest message" || list[1].PendingDrafts != 1 || list[1].OpenActionItems != 1 {
			t.Fatalf("conv1 summary = %+v", list[1])
		}
		if list[1].PropertyName != s.propertyName || list[1].GuestName != s.guestName || list[1].Status != "open" {
			t.Fatalf("conv1 names/status = %+v", list[1])
		}
		if list[1].LastMessageAt == nil || !list[1].LastMessageAt.Equal(baseTime.Add(2*time.Hour)) {
			t.Fatalf("conv1 last_message_at = %v", list[1].LastMessageAt)
		}

		detail, err := e.inbox.GetConversation(e.ctx, tenantA, s.conversationID)
		if err != nil {
			t.Fatalf("get conversation: %v", err)
		}
		if detail.PropertyID != s.propertyID || detail.ReservationID == nil || *detail.ReservationID != s.reservationID {
			t.Fatalf("detail ids property=%s reservation=%v", detail.PropertyID, detail.ReservationID)
		}
		if detail.ReservationStatus != "confirmed" || detail.CheckIn == nil || !detail.CheckIn.Equal(s.checkIn) || detail.CheckOut == nil || !detail.CheckOut.Equal(s.checkOut) {
			t.Fatalf("detail reservation = status %q in %v out %v", detail.ReservationStatus, detail.CheckIn, detail.CheckOut)
		}
		if detail.AutopilotEnabled {
			t.Fatal("detail autopilot = true, want false")
		}
		if len(detail.Messages) != 2 || detail.Messages[0].Body != "Hello from guest a" || detail.Messages[1].Body != "Second guest message" {
			t.Fatalf("detail messages = %+v", detail.Messages)
		}
		if len(detail.Drafts) != 2 || detail.Drafts[0].Status != "draft" || detail.Drafts[1].Status != "rejected" {
			t.Fatalf("detail drafts = %+v", detail.Drafts)
		}
		if len(detail.Actions) != 2 {
			t.Fatalf("detail actions = %+v, want open + done", detail.Actions)
		}
		if detail.Conversation.ID != s.conversationID || detail.Conversation.PendingDrafts != 1 || detail.Conversation.OpenActionItems != 1 {
			t.Fatalf("detail summary = %+v", detail.Conversation)
		}
		if detail.Conversation.Channel != "mock" {
			t.Fatalf("detail channel = %q, want mock", detail.Conversation.Channel)
		}

		d2, err := e.inbox.GetConversation(e.ctx, tenantA, conv2)
		if err != nil || d2.ReservationID != nil || d2.ReservationStatus != "" || len(d2.Messages) != 1 {
			t.Fatalf("conv2 detail = %+v err=%v", d2, err)
		}
		if _, err := e.inbox.GetConversation(e.ctx, tenantA, uuid.New()); !errors.Is(err, workflow.ErrNotFound) {
			t.Fatalf("unknown conversation err = %v, want ErrNotFound", err)
		}
	})
}

func TestTenantIsolation(t *testing.T) {
	eachOwner(t, func(t *testing.T, e testEnv) {
		a := seedTenant(t, e, tenantA, userA, "a")
		b := seedTenant(t, e, tenantB, userB, "b")

		draftB := insertDraft(t, e, tenantB, b.conversationID, &b.messageID, "B draft body", "en", "draft", baseTime.Add(3*time.Hour))
		convBPtr, resBPtr := &b.conversationID, &b.reservationID
		actionB, err := e.actions.CreateActionItem(e.ctx, tenantB, b.propertyID, convBPtr, resBPtr, "check", "B item", "", "normal")
		if err != nil {
			t.Fatalf("create B action: %v", err)
		}
		if err := e.audit.Record(e.ctx, tenantB, &userB, "b.marker", "b-target", nil); err != nil {
			t.Fatalf("record B audit: %v", err)
		}
		_ = a

		if drafts, err := e.drafts.ListDrafts(e.ctx, tenantA, b.conversationID); err != nil || len(drafts) != 0 {
			t.Fatalf("A lists B drafts = %+v err=%v, want empty", drafts, err)
		}
		if err := e.drafts.UpdateDraftBody(e.ctx, tenantA, draftB, userA, "hijack"); !errors.Is(err, workflow.ErrNotFound) {
			t.Fatalf("A edits B draft err = %v, want ErrNotFound", err)
		}
		if err := e.drafts.ApproveAndEnqueueSend(e.ctx, tenantA, draftB, userA); !errors.Is(err, workflow.ErrNotFound) {
			t.Fatalf("A approves B draft err = %v, want ErrNotFound", err)
		}
		if err := e.drafts.RejectDraft(e.ctx, tenantA, draftB, userA); !errors.Is(err, workflow.ErrNotFound) {
			t.Fatalf("A rejects B draft err = %v, want ErrNotFound", err)
		}
		convs, err := e.inbox.ListConversations(e.ctx, tenantA)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range convs {
			if c.ID == b.conversationID {
				t.Fatal("A conversation list contains B conversation")
			}
		}
		if _, err := e.inbox.GetConversation(e.ctx, tenantA, b.conversationID); !errors.Is(err, workflow.ErrNotFound) {
			t.Fatalf("A gets B conversation err = %v, want ErrNotFound", err)
		}
		items, err := e.actions.ListActionItems(e.ctx, tenantA, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.ID == actionB {
				t.Fatal("A action list contains B item")
			}
		}
		if err := e.actions.ResolveActionItem(e.ctx, tenantA, actionB, userA); !errors.Is(err, workflow.ErrNotFound) {
			t.Fatalf("A resolves B item err = %v, want ErrNotFound", err)
		}
		if err := e.actions.ReopenActionItem(e.ctx, tenantA, actionB, userA); !errors.Is(err, workflow.ErrNotFound) {
			t.Fatalf("A reopens B item err = %v, want ErrNotFound", err)
		}
		if err := e.auto.SetAutopilot(e.ctx, tenantA, b.propertyID, userA, true); !errors.Is(err, workflow.ErrNotFound) {
			t.Fatalf("A toggles B property err = %v, want ErrNotFound", err)
		}
		if _, err := e.actions.CreateActionItem(e.ctx, tenantA, b.propertyID, convBPtr, resBPtr, "x", "cross tenant", "", "normal"); err == nil {
			t.Fatal("A created action item on B property, want error")
		}
		auditA, err := e.audit.ListAudit(e.ctx, tenantA, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, en := range auditA {
			if en.Action == "b.marker" {
				t.Fatal("A audit list contains B marker")
			}
		}

		// B state untouched.
		draftsB, err := e.drafts.ListDrafts(e.ctx, tenantB, b.conversationID)
		if err != nil || len(draftsB) != 1 || draftsB[0].Body != "B draft body" || draftsB[0].Status != "draft" {
			t.Fatalf("B drafts after A attempts = %+v err=%v", draftsB, err)
		}
		if n := countScoped(t, e, tenantB, `SELECT count(*) FROM messages WHERE conversation_id = $1 AND direction = 'outbound'`, b.conversationID); n != 0 {
			t.Fatalf("B outbound messages = %d, want 0", n)
		}
		if n := countScoped(t, e, tenantB, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobSendMessage); n != 0 {
			t.Fatalf("B send jobs = %d, want 0", n)
		}
		var bAuto bool
		err = store.WithTenantTx(e.ctx, e.pool, tenantB, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT autopilot_enabled FROM properties WHERE id = $1`, b.propertyID).Scan(&bAuto)
		})
		if err != nil || bAuto {
			t.Fatalf("B autopilot = %v err=%v, want false", bAuto, err)
		}
		itemsB, err := e.actions.ListActionItems(e.ctx, tenantB, false)
		if err != nil || len(itemsB) != 1 || itemsB[0].Status != "open" {
			t.Fatalf("B items = %+v err=%v", itemsB, err)
		}
		auditB, err := e.audit.ListAudit(e.ctx, tenantB, 50)
		if err != nil || len(auditB) != 1 || auditB[0].Action != "b.marker" {
			t.Fatalf("B audit = %+v err=%v", auditB, err)
		}
	})
}
