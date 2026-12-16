package workflow_test

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/ai"
	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/queue"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

func listConvDrafts(t *testing.T, e env, conv uuid.UUID) []workflow.DraftView {
	t.Helper()
	drafts, err := workflow.NewDraftService(e.pool).ListDrafts(e.ctx, msgTenantA, conv)
	if err != nil {
		t.Fatal(err)
	}
	return drafts
}

func draftByBody(t *testing.T, drafts []workflow.DraftView, body string) workflow.DraftView {
	t.Helper()
	for _, d := range drafts {
		if d.Body == body {
			return d
		}
	}
	t.Fatalf("no draft with body %q in %+v", body, drafts)
	return workflow.DraftView{}
}

// PR36 review 2 (sequential form): when the job for an older guest message
// runs after a newer message already produced a draft, the older draft must
// not replace the newer one and must not auto-send, but its escalation
// item must still be created.
func TestStaleDraftDoesNotReplaceNewerOrAutosend(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		// Scenario 1: safe stale answer must not replace or auto-send.
		{
			s := seedGraph(t, e, msgTenantA, "sa", seedOpts{autopilot: true, withIntegration: true, withConversation: true})
			adapter := &fakeAdapter{}
			engine := &fakeAI{result: safeTurn("Fresh answer.")}
			svc := newSvc(e.pool, adapter, &fakeKnowledge{}, &fakeSync{}, engine)
			if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "old question", "en"); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "new question", "en"); err != nil {
				t.Fatal(err)
			}
			payloads := fetchJobs(t, e, msgTenantA, events.JobGenerateDraft)
			if len(payloads) != 2 {
				t.Fatalf("draft jobs = %d, want 2", len(payloads))
			}
			runGenerate(t, e, svc, msgTenantA, payloads[1]) // newer first
			setFakeResult(engine, safeTurn("Stale answer."))
			runGenerate(t, e, svc, msgTenantA, payloads[0]) // older, stale

			drafts := listConvDrafts(t, e, s.conversation)
			if got := draftByBody(t, drafts, "Fresh answer.").Status; got != "approved" {
				t.Errorf("newer draft status = %q, want approved (untouched by stale job)", got)
			}
			if got := draftByBody(t, drafts, "Stale answer.").Status; got == "approved" || got == "sent" {
				t.Errorf("stale draft status = %q, must not be approved/sent", got)
			}
			if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobSendMessage); n != 1 {
				t.Fatalf("send jobs = %d, want 1 (only the fresh answer queued)", n)
			}
			jobID, _ := fetchJob(t, e, msgTenantA, events.JobSendMessage)
			runSendUntil(t, e, newConsumer(t, e), svc.HandleSendMessageJob, msgTenantA, jobID, "done")
			calls := adapter.calls()
			if len(calls) != 1 || calls[0].Body != "Fresh answer." {
				t.Fatalf("adapter calls = %+v, want only the fresh answer delivered", calls)
			}
		}
		// Scenario 2: stale escalated job still creates its escalation item.
		{
			s := seedGraph(t, e, msgTenantA, "sb", seedOpts{withIntegration: true, withConversation: true})
			engine := &fakeAI{result: safeTurn("Fresh answer.")}
			svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, engine)
			if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "old question", "en"); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "new question", "en"); err != nil {
				t.Fatal(err)
			}
			payloads := fetchJobs(t, e, msgTenantA, events.JobGenerateDraft)
			runGenerate(t, e, svc, msgTenantA, payloads[len(payloads)-1]) // newer
			setFakeResult(engine, escalatedTurn(events.EscalationSafety))
			runGenerate(t, e, svc, msgTenantA, payloads[len(payloads)-2]) // older, stale but escalated

			if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE conversation_id = $1 AND kind IN ('escalated','escalation','escalate') AND title = 'Escalated: safety'`, s.conversation); n != 1 {
				t.Fatalf("safety escalation items for stale job = %d, want 1", n)
			}
			if got := conversationStatus(t, e, msgTenantA, s.conversation); got != "escalated" {
				t.Errorf("conversation status = %q, want escalated", got)
			}
			drafts := listConvDrafts(t, e, s.conversation)
			if got := draftByBody(t, drafts, "Fresh answer.").Status; got != "draft" {
				t.Errorf("newer draft status = %q, want draft (not replaced)", got)
			}
		}
	})
}

// PR36 review 2 (concurrent form): four draft workers can finish out of
// order; the older job finishing last must not win.
func TestConcurrentDraftJobsStaleOlderFinishesLast(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "cc", seedOpts{autopilot: true, withIntegration: true, withConversation: true})
		adapter := &fakeAdapter{}
		releaseOld := make(chan struct{})
		newEntered := make(chan struct{}, 1)
		oldEngine := &fakeAI{result: safeTurn("Stale answer.")}
		oldEngine.onRun = func(_ ai.TurnRequest) {
			select {
			case <-releaseOld:
			case <-time.After(10 * time.Second):
			}
		}
		newEngine := &fakeAI{result: safeTurn("Fresh answer.")}
		newEngine.onRun = func(_ ai.TurnRequest) {
			select {
			case newEntered <- struct{}{}:
			default:
			}
		}
		svcOld := newSvc(e.pool, adapter, &fakeKnowledge{}, &fakeSync{}, oldEngine)
		svcNew := newSvc(e.pool, adapter, &fakeKnowledge{}, &fakeSync{}, newEngine)

		if _, err := svcNew.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "old question", "en"); err != nil {
			t.Fatal(err)
		}
		if _, err := svcNew.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "new question", "en"); err != nil {
			t.Fatal(err)
		}
		payloads := fetchJobs(t, e, msgTenantA, events.JobGenerateDraft)
		if len(payloads) != 2 {
			t.Fatalf("draft jobs = %d, want 2", len(payloads))
		}
		runJob := func(svc *workflow.PGMessagingService, payload []byte) error {
			return store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
				return svc.HandleGenerateDraftJob(e.ctx, tx, queue.Job{
					TenantID: msgTenantA, Kind: events.JobGenerateDraft, Payload: payload,
				})
			})
		}
		doneOld := make(chan error, 1)
		doneNew := make(chan error, 1)
		go func() { doneOld <- runJob(svcOld, payloads[0]) }()
		go func() { doneNew <- runJob(svcNew, payloads[1]) }()
		select {
		case <-newEntered:
		case <-time.After(10 * time.Second):
			t.Fatal("newer draft job never entered the AI turn")
		}
		time.Sleep(200 * time.Millisecond) // let the newer job finish its write
		close(releaseOld)
		if err := <-doneNew; err != nil {
			t.Fatalf("newer job: %v", err)
		}
		if err := <-doneOld; err != nil {
			t.Fatalf("older job: %v", err)
		}

		drafts := listConvDrafts(t, e, s.conversation)
		if got := draftByBody(t, drafts, "Fresh answer.").Status; got != "approved" {
			t.Errorf("fresh draft status = %q, want approved", got)
		}
		if got := draftByBody(t, drafts, "Stale answer.").Status; got == "approved" || got == "sent" {
			t.Errorf("stale draft status = %q, must not be approved/sent", got)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobSendMessage); n != 1 {
			t.Fatalf("send jobs = %d, want 1", n)
		}
		jobID, _ := fetchJob(t, e, msgTenantA, events.JobSendMessage)
		runSendUntil(t, e, newConsumer(t, e), svcNew.HandleSendMessageJob, msgTenantA, jobID, "done")
		calls := adapter.calls()
		if len(calls) != 1 || calls[0].Body != "Fresh answer." {
			t.Fatalf("adapter calls = %+v, want only the fresh answer", calls)
		}
	})
}

// lockConversationTx opens a tenant tx that locks the conversation row and
// runs insert; the caller commits it later to control interleaving.
func lockConversationTx(t *testing.T, e env, tenant, conv uuid.UUID, insert func(tx pgx.Tx) error) (commit func(), abort func()) {
	t.Helper()
	conn, err := e.pool.Acquire(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(e.ctx)
	if err != nil {
		conn.Release()
		t.Fatal(err)
	}
	done := false
	cleanup := func() {
		if !done {
			_ = tx.Rollback(e.ctx)
			done = true
		}
		conn.Release()
	}
	if err := store.WithTenant(e.ctx, tx, tenant); err != nil {
		cleanup()
		t.Fatal(err)
	}
	var locked uuid.UUID
	if err := tx.QueryRow(e.ctx, `SELECT id FROM conversations WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenant, conv).Scan(&locked); err != nil {
		cleanup()
		t.Fatalf("lock conversation: %v", err)
	}
	if insert != nil {
		if err := insert(tx); err != nil {
			cleanup()
			t.Fatal(err)
		}
	}
	commit = func() {
		if done {
			return
		}
		if err := tx.Commit(e.ctx); err != nil {
			t.Fatalf("commit lock tx: %v", err)
		}
		done = true
		conn.Release()
	}
	return commit, cleanup
}

// PR36 review 2: two concurrent final writes for the same category must
// not duplicate the escalation item. Both AI turns are released at the
// same instant (barrier in the fake engine hook) so the final writes race;
// several attempts make a pre-fix duplicate overwhelmingly likely, while
// the serialized final write always yields exactly one item.
func TestConcurrentEscalationFinalWriteNoDuplicate(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		for attempt := 0; attempt < 6; attempt++ {
			s := seedGraph(t, e, msgTenantA, fmt.Sprintf("ce%d", attempt), seedOpts{withIntegration: true, withConversation: true})
			var entered atomic.Int32
			release := make(chan struct{})
			engine := &fakeAI{result: escalatedTurn(events.EscalationSafety)}
			engine.onRun = func(_ ai.TurnRequest) {
				if entered.Add(1) == 2 {
					close(release)
				}
				select {
				case <-release:
				case <-time.After(10 * time.Second):
				}
			}
			svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, engine)
			if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "There is a fire!", "en"); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "Still burning!", "en"); err != nil {
				t.Fatal(err)
			}
			payloads := fetchJobs(t, e, msgTenantA, events.JobGenerateDraft)
			p1, p2 := payloads[len(payloads)-2], payloads[len(payloads)-1]
			done := make(chan error, 2)
			run := func(payload []byte) {
				done <- store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
					return svc.HandleGenerateDraftJob(e.ctx, tx, queue.Job{
						TenantID: msgTenantA, Kind: events.JobGenerateDraft, Payload: payload,
					})
				})
			}
			go run(p1)
			go run(p2)
			for i := 0; i < 2; i++ {
				select {
				case err := <-done:
					if err != nil {
						t.Fatalf("attempt %d draft job: %v", attempt, err)
					}
				case <-time.After(20 * time.Second):
					t.Fatalf("attempt %d: draft jobs did not finish", attempt)
				}
			}
			if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE conversation_id = $1 AND kind IN ('escalated','escalation','escalate') AND status IN ('open','escalated')`, s.conversation); n != 1 {
				t.Fatalf("attempt %d: escalation items = %d, want 1 (no duplicate under concurrency)", attempt, n)
			}
		}
	})
}

// PR36 review 2: two concurrent jobs for an unrouted conversation must not
// duplicate the routing action item.
func TestConcurrentRoutingNoDuplicate(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "cr", seedOpts{withIntegration: true})
		var conv uuid.UUID
		err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `
				INSERT INTO conversations (tenant_id, integration_id, external_thread_id, channel, status)
				VALUES ($1, $2, 'thread-unrouted', 'mock', 'open') RETURNING id`,
				msgTenantA, s.integration).Scan(&conv)
		})
		if err != nil {
			t.Fatal(err)
		}
		engine := &fakeAI{result: safeTurn("hi")}
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, engine)
		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, conv, "Hello?", "en"); err != nil {
			t.Fatal(err)
		}
		_, payload := fetchJob(t, e, msgTenantA, events.JobGenerateDraft)

		commit, abort := lockConversationTx(t, e, msgTenantA, conv, func(tx pgx.Tx) error {
			_, err := tx.Exec(e.ctx, `
				INSERT INTO action_items (tenant_id, conversation_id, kind, title, details, priority, status)
				VALUES ($1, $2, 'routing_unresolved', 'Conversation needs property routing', 'x', 'high', 'open')`,
				msgTenantA, conv)
			return err
		})
		defer abort()

		done := make(chan error, 1)
		go func() {
			done <- store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
				return svc.HandleGenerateDraftJob(e.ctx, tx, queue.Job{
					TenantID: msgTenantA, Kind: events.JobGenerateDraft, Payload: payload,
				})
			})
		}()
		time.Sleep(300 * time.Millisecond)
		commit()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("draft job: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("draft job did not finish after lock release")
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE conversation_id = $1 AND kind = 'routing_unresolved'`, conv); n != 1 {
			t.Fatalf("routing items = %d, want 1 (no duplicate under concurrency)", n)
		}
	})
}
