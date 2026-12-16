package workflow_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/ai"
	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/queue"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

func insertReviewAction(t *testing.T, e env, tenant, conv, prop, res uuid.UUID, kind, title, details, status string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, `
			INSERT INTO action_items (id, tenant_id, conversation_id, property_id, reservation_id, kind, title, details, priority, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'urgent', $9)`,
			id, tenant, conv, prop, res, kind, title, details, status)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func setConversationStatus(t *testing.T, e env, tenant, conv uuid.UUID, status string) {
	t.Helper()
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, `UPDATE conversations SET status = $3 WHERE tenant_id = $1 AND id = $2`, tenant, conv, status)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func escalatedTurn(category string) ai.TurnResult {
	return ai.TurnResult{
		DraftBody:          "I am sorry, escalating this.",
		Model:              "fake-model",
		Escalated:          true,
		EscalationCategory: category,
		Guardrail:          ai.GuardrailResult{Allowed: false, Escalated: true, EscalationCategory: category},
	}
}

func setFakeResult(engine *fakeAI, result ai.TurnResult) {
	engine.mu.Lock()
	defer engine.mu.Unlock()
	engine.result = result
}

// Review 3: a draft job that exhausts its attempts leaves one urgent
// "Reply to this guest" action item per conversation.
func TestDraftJobExhaustionCreatesUrgentActionItem(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true, withConversation: true})
		engine := &fakeAI{err: errors.New("ai provider outage")}
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, engine)
		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "What time is check-in?", "en"); err != nil {
			t.Fatal(err)
		}
		_, payload := fetchJob(t, e, msgTenantA, events.JobGenerateDraft)

		run := func() error {
			return store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
				return svc.HandleGenerateDraftJob(e.ctx, tx, queue.Job{
					TenantID: msgTenantA, Kind: events.JobGenerateDraft, Payload: payload,
					Attempts: 2, MaxAttempts: 2,
				})
			})
		}
		if err := run(); err == nil {
			t.Fatal("final draft attempt succeeded, want provider error")
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind = 'draft_failed' AND priority = 'urgent' AND status = 'open' AND title = 'Reply to this guest'`); n != 1 {
			t.Fatalf("draft_failed urgent items = %d, want 1", n)
		}
		// A repeat final attempt must not duplicate the item.
		_ = run()
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind = 'draft_failed'`); n != 1 {
			t.Fatalf("draft_failed items after repeat = %d, want 1", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM drafts`); n != 0 {
			t.Fatalf("drafts = %d, want 0 for failed generation", n)
		}
	})
}

// Review 4 (messages path): reuse an open escalation item only when the
// category matches.
func TestGenerateDraftEscalationReuseSameCategoryOnly(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true, withConversation: true})
		insertReviewAction(t, e, msgTenantA, s.conversation, s.property, s.reservation,
			"escalation", "Escalated: refund", "refund", "escalated")

		engine := &fakeAI{result: escalatedTurn(events.EscalationSafety)}
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, engine)

		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "There is a fire!", "en"); err != nil {
			t.Fatal(err)
		}
		_, payload := fetchJob(t, e, msgTenantA, events.JobGenerateDraft)
		// fetchJob returns the first draft job; only one exists so far.
		runGenerate(t, e, svc, msgTenantA, payload)
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind IN ('escalation','escalated','escalate') AND status IN ('open','escalated')`); n != 2 {
			t.Fatalf("escalation items after safety = %d, want 2 (refund + safety)", n)
		}

		setFakeResult(engine, escalatedTurn(events.EscalationRefund))
		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "I want a refund", "en"); err != nil {
			t.Fatal(err)
		}
		payloads := fetchJobs(t, e, msgTenantA, events.JobGenerateDraft)
		runGenerate(t, e, svc, msgTenantA, payloads[len(payloads)-1])
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind IN ('escalation','escalated','escalate') AND status IN ('open','escalated')`); n != 2 {
			t.Fatalf("escalation items after repeated refund = %d, want still 2", n)
		}
	})
}

// Review 7: resolving the last open escalation item sets the conversation
// back to open; while any remain it stays escalated.
func TestResolveLastEscalationReopensConversation(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{withIntegration: true, withConversation: true})
		setConversationStatus(t, e, msgTenantA, s.conversation, "escalated")
		esc1 := insertReviewAction(t, e, msgTenantA, s.conversation, s.property, s.reservation, "escalation", "Escalated: refund", "refund", "escalated")
		esc2 := insertReviewAction(t, e, msgTenantA, s.conversation, s.property, s.reservation, "escalation", "Escalated: safety", "safety", "open")
		follow := insertReviewAction(t, e, msgTenantA, s.conversation, s.property, s.reservation, "follow_up", "Follow up", "", "open")

		actions := workflow.NewActionItemService(e.pool)
		resolve := func(id uuid.UUID) {
			t.Helper()
			if err := actions.ResolveActionItem(e.ctx, msgTenantA, id, uuid.Nil); err != nil {
				t.Fatalf("resolve %s: %v", id, err)
			}
		}

		resolve(follow)
		if got := conversationStatus(t, e, msgTenantA, s.conversation); got != "escalated" {
			t.Fatalf("after non-escalation resolve status = %q, want escalated", got)
		}
		resolve(esc1)
		if got := conversationStatus(t, e, msgTenantA, s.conversation); got != "escalated" {
			t.Fatalf("after first escalation resolve status = %q, want escalated", got)
		}
		resolve(esc2)
		if got := conversationStatus(t, e, msgTenantA, s.conversation); got != "open" {
			t.Fatalf("after last escalation resolve status = %q, want open", got)
		}
		if err := actions.ReopenActionItem(e.ctx, msgTenantA, esc2, uuid.Nil); err != nil {
			t.Fatalf("reopen escalation: %v", err)
		}
		if got := conversationStatus(t, e, msgTenantA, s.conversation); got != "escalated" {
			t.Fatalf("after escalation reopen status = %q, want escalated", got)
		}
	})
}

// Review 10 as corrected in PR36 review: a new draft supersedes only
// older drafts still in 'draft' status. An 'approved' draft means the
// host pressed Send (or autopilot queued it): it must always be delivered,
// even if the guest writes again before the send job runs.
func TestNewDraftSupersedesOnlyDraftStatus(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		listDrafts := func(conv uuid.UUID) []workflow.DraftView {
			t.Helper()
			drafts, err := workflow.NewDraftService(e.pool).ListDrafts(e.ctx, msgTenantA, conv)
			if err != nil {
				t.Fatal(err)
			}
			return drafts
		}

		// Part A: status 'draft' is superseded by the newer draft.
		{
			s := seedGraph(t, e, msgTenantA, "da", seedOpts{withIntegration: true, withConversation: true})
			engine := &fakeAI{result: safeTurn("First answer.")}
			svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, engine)
			if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "Question one", "en"); err != nil {
				t.Fatal(err)
			}
			payloads := fetchJobs(t, e, msgTenantA, events.JobGenerateDraft)
			runGenerate(t, e, svc, msgTenantA, payloads[len(payloads)-1])
			setFakeResult(engine, safeTurn("Second answer."))
			if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "Follow-up question", "en"); err != nil {
				t.Fatal(err)
			}
			payloads = fetchJobs(t, e, msgTenantA, events.JobGenerateDraft)
			runGenerate(t, e, svc, msgTenantA, payloads[len(payloads)-1])

			drafts := listDrafts(s.conversation)
			if len(drafts) != 2 {
				t.Fatalf("part A drafts = %+v, want 2", drafts)
			}
			if drafts[0].Status != "rejected" || drafts[1].Status != "draft" {
				t.Errorf("part A statuses = %q/%q, want rejected/draft", drafts[0].Status, drafts[1].Status)
			}
			if err := workflow.NewDraftService(e.pool).ApproveAndEnqueueSend(e.ctx, msgTenantA, drafts[0].ID, uuid.Nil); !errors.Is(err, workflow.ErrConflict) {
				t.Errorf("part A approve superseded draft err = %v, want conflict", err)
			}
		}

		// Part B: status 'approved' is NOT superseded and is delivered.
		{
			adapter := &fakeAdapter{}
			s := seedGraph(t, e, msgTenantA, "bb", seedOpts{autopilot: true, withIntegration: true, withConversation: true})
			engine := &fakeAI{result: safeTurn("First answer.")}
			svc := newSvc(e.pool, adapter, &fakeKnowledge{}, &fakeSync{}, engine)
			if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "Question one", "en"); err != nil {
				t.Fatal(err)
			}
			payloads := fetchJobs(t, e, msgTenantA, events.JobGenerateDraft)
			runGenerate(t, e, svc, msgTenantA, payloads[len(payloads)-1])
			if drafts := listDrafts(s.conversation); len(drafts) != 1 || drafts[0].Status != "approved" {
				t.Fatalf("part B first drafts = %+v, want one approved via autopilot", drafts)
			}
			setFakeResult(engine, safeTurn("Second answer."))
			if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "Follow-up question", "en"); err != nil {
				t.Fatal(err)
			}
			payloads = fetchJobs(t, e, msgTenantA, events.JobGenerateDraft)
			runGenerate(t, e, svc, msgTenantA, payloads[len(payloads)-1])

			drafts := listDrafts(s.conversation)
			if len(drafts) != 2 {
				t.Fatalf("part B drafts = %+v, want 2", drafts)
			}
			byBody := map[string]string{}
			for _, d := range drafts {
				byBody[d.Body] = d.Status
			}
			if byBody["First answer."] != "approved" {
				t.Errorf("part B approved draft status = %q, want approved (must not be superseded)", byBody["First answer."])
			}
			if byBody["Second answer."] != "approved" {
				t.Errorf("part B second draft status = %q, want approved", byBody["Second answer."])
			}

			// The approved first reply's queued send job delivers it.
			jobID, _ := fetchJob(t, e, msgTenantA, events.JobSendMessage) // first send job = first draft
			c := newConsumer(t, e)
			runSendUntil(t, e, c, svc.HandleSendMessageJob, msgTenantA, jobID, "done")
			calls := adapter.calls()
			if len(calls) != 1 || calls[0].Body != "First answer." {
				t.Fatalf("adapter send calls = %+v, want exactly the approved first reply delivered", calls)
			}
		}
	})
}

// Review 11 (autopilot gate): autopilot stays off for languages without an
// escalation phrase list, and works for covered languages.
func TestAutopilotLanguageCoverageGate(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		run := func(tag, lang string) string {
			s := seedGraph(t, e, msgTenantA, tag, seedOpts{autopilot: true, withIntegration: true, withConversation: true})
			engine := &fakeAI{result: safeTurn("Thanks, noted.")}
			svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, engine)
			if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "Hallo, wie geht es?", lang); err != nil {
				t.Fatal(err)
			}
			payloads := fetchJobs(t, e, msgTenantA, events.JobGenerateDraft)
			runGenerate(t, e, svc, msgTenantA, payloads[len(payloads)-1])
			drafts, err := workflow.NewDraftService(e.pool).ListDrafts(e.ctx, msgTenantA, s.conversation)
			if err != nil || len(drafts) != 1 {
				t.Fatalf("drafts for %s conversation = %+v err=%v, want 1", lang, drafts, err)
			}
			return drafts[0].Status
		}
		if status := run("it", "it"); status != "draft" {
			t.Errorf("italian (unsupported) draft status = %q, want draft (no autopilot)", status)
		}
		if status := run("de", "de"); status != "approved" {
			t.Errorf("german (covered) draft status = %q, want approved via autopilot", status)
		}
	})
}
