package workflow_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/properties"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

func setPropertyHoldTopics(t *testing.T, e env, tenant, propID uuid.UUID, topics []string) {
	t.Helper()
	propSvc := properties.NewService(e.pool)
	if _, err := propSvc.UpdateReplySettings(e.ctx, tenant, propID, uuid.Nil, properties.ReplySettingsInput{
		HoldTopics: &topics,
	}); err != nil {
		t.Fatalf("UpdateReplySettings hold_topics: %v", err)
	}
}

func TestAutopilotHeldTopicStaysDraftWithActionItem(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "hold", seedOpts{autopilot: true, withIntegration: true, withConversation: true})
		setPropertyHoldTopics(t, e, msgTenantA, s.property, []string{events.HoldTopicEarlyLate, events.HoldTopicPets})

		engine := &fakeAI{result: safeTurn("I can check with the host about early check-in.")}
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, engine)

		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "Can we get an early check-in around 12:00?", "en"); err != nil {
			t.Fatal(err)
		}
		_, payload := fetchJob(t, e, msgTenantA, events.JobGenerateDraft)
		runGenerate(t, e, svc, msgTenantA, payload)

		d := fetchDraft(t, e, msgTenantA)
		if d.status != events.DraftDraft || d.escalated || d.guardrail {
			t.Fatalf("draft = %+v, want unapproved non-escalated draft", d)
		}
		if got := conversationStatus(t, e, msgTenantA, s.conversation); got != "open" {
			t.Errorf("conversation status = %q, want open", got)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM messages WHERE direction = 'outbound'`); n != 0 {
			t.Errorf("outbound = %d, want 0", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobSendMessage); n != 0 {
			t.Errorf("send jobs = %d, want 0", n)
		}

		var title, details, priority, status string
		err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `
				SELECT title, details, priority, status
				FROM action_items WHERE conversation_id = $1 AND kind = 'hold_review'`, s.conversation).
				Scan(&title, &details, &priority, &status)
		})
		if err != nil {
			t.Fatalf("query hold_review item: %v", err)
		}
		if !strings.Contains(details, events.HoldTopicEarlyLate) || !strings.Contains(title, "Early check-in") {
			t.Errorf("hold_review item title=%q details=%q", title, details)
		}
		if priority != "high" || status != "open" {
			t.Errorf("hold_review priority/status = %q/%q, want high/open", priority, status)
		}

		// Host can still approve and queue the held draft manually.
		if err := workflow.NewDraftService(e.pool).ApproveAndEnqueueSend(e.ctx, msgTenantA, d.id, uuid.Nil); err != nil {
			t.Fatalf("ApproveAndEnqueueSend: %v", err)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobSendMessage); n != 1 {
			t.Errorf("send jobs after host approve = %d, want 1", n)
		}

		// Subsequent non-held message on the same conversation still auto-sends.
		setFakeResult(engine, safeTurn("The Wi-Fi is SunriseWifi."))
		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "Also, what is the Wi-Fi name?", "en"); err != nil {
			t.Fatal(err)
		}
		payloads := fetchJobs(t, e, msgTenantA, events.JobGenerateDraft)
		runGenerate(t, e, svc, msgTenantA, payloads[len(payloads)-1])
		d2 := fetchDraft(t, e, msgTenantA)
		if d2.status != events.DraftApproved {
			t.Errorf("non-held follow-up draft status = %q, want approved", d2.status)
		}
	})
}

func TestAutopilotNonHeldTopicAndDefaultUnchanged(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		// Default (no hold topics): early check-in auto-sends as before.
		s1 := seedGraph(t, e, msgTenantA, "def", seedOpts{autopilot: true, withIntegration: true, withConversation: true})
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, &fakeAI{result: safeTurn("Standard reply.")})
		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s1.conversation, "Can we check in early?", "en"); err != nil {
			t.Fatal(err)
		}
		_, payload := fetchJob(t, e, msgTenantA, events.JobGenerateDraft)
		runGenerate(t, e, svc, msgTenantA, payload)
		if d := fetchDraft(t, e, msgTenantA); d.status != events.DraftApproved {
			t.Errorf("default hold_topics draft status = %q, want approved", d.status)
		}

		// Property holds only pets: standard check-in question still auto-sends.
		s2 := seedGraph(t, e, msgTenantA, "pets", seedOpts{autopilot: true, withIntegration: true, withConversation: true})
		setPropertyHoldTopics(t, e, msgTenantA, s2.property, []string{events.HoldTopicPets})
		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s2.conversation, "What time is check-in?", "en"); err != nil {
			t.Fatal(err)
		}
		jobs := fetchJobs(t, e, msgTenantA, events.JobGenerateDraft)
		runGenerate(t, e, svc, msgTenantA, jobs[len(jobs)-1])
		if d := fetchDraft(t, e, msgTenantA); d.status != events.DraftApproved {
			t.Errorf("non-held topic draft status = %q, want approved", d.status)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind = 'hold_review'`); n != 0 {
			t.Errorf("hold_review items = %d, want 0", n)
		}
	})
}

func TestHardEscalationTakesPrecedenceOverHoldRule(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		s := seedGraph(t, e, msgTenantA, "esc", seedOpts{autopilot: true, withIntegration: true, withConversation: true})
		setPropertyHoldTopics(t, e, msgTenantA, s.property, []string{events.HoldTopicCancellation})

		engine := &fakeAI{result: escalatedTurn(events.EscalationRefund)}
		svc := newSvc(e.pool, &fakeAdapter{}, &fakeKnowledge{}, &fakeSync{}, engine)
		if _, err := svc.SimulateGuestMessage(e.ctx, msgTenantA, s.conversation, "I need to cancel and want a refund.", "en"); err != nil {
			t.Fatal(err)
		}
		_, payload := fetchJob(t, e, msgTenantA, events.JobGenerateDraft)
		runGenerate(t, e, svc, msgTenantA, payload)

		d := fetchDraft(t, e, msgTenantA)
		if d.status != events.DraftDraft || !d.escalated || d.category != events.EscalationRefund {
			t.Fatalf("draft = %+v, want escalated refund draft", d)
		}
		if got := conversationStatus(t, e, msgTenantA, s.conversation); got != "escalated" {
			t.Errorf("conversation status = %q, want escalated", got)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind = 'escalated' AND priority = 'urgent'`); n != 1 {
			t.Errorf("escalated urgent items = %d, want 1", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE kind = 'hold_review'`); n != 0 {
			t.Errorf("hold_review items = %d, want 0 when already escalated", n)
		}
	})
}
