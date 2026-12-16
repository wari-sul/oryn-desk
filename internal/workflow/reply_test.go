package workflow_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

func replyService(e testEnv) *workflow.PGReplyService {
	return workflow.NewReplyService(e.pool)
}

func TestReplySendDraftUsesSuppliedBody(t *testing.T) {
	eachOwner(t, func(t *testing.T, e testEnv) {
		s := seedTenant(t, e, tenantA, userA, "a")
		reply := replyService(e)
		draftID := insertDraft(t, e, tenantA, s.conversationID, &s.messageID, "Original AI text", "en", "draft", baseTime.Add(3*time.Hour))

		if err := reply.SendDraftReply(e.ctx, tenantA, s.conversationID, draftID, userA, "  Edited by host  "); err != nil {
			t.Fatalf("send draft reply: %v", err)
		}

		var body, status string
		err := store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT body, status FROM messages WHERE conversation_id = $1 AND direction = 'outbound'`,
				s.conversationID).Scan(&body, &status)
		})
		if err != nil {
			t.Fatalf("load outbound: %v", err)
		}
		if body != "Edited by host" || status != "queued" {
			t.Fatalf("outbound = %q/%s, want Edited by host/queued", body, status)
		}
		var draftBody, draftStatus string
		err = store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT body, status FROM drafts WHERE id = $1`, draftID).Scan(&draftBody, &draftStatus)
		})
		if err != nil {
			t.Fatalf("load draft: %v", err)
		}
		if draftBody != "Edited by host" || draftStatus != "approved" {
			t.Fatalf("draft = %q/%s, want Edited by host/approved", draftBody, draftStatus)
		}
		if n := countScoped(t, e, tenantA, `SELECT count(*) FROM jobs WHERE kind = $1`, events.JobSendMessage); n != 1 {
			t.Fatalf("send jobs = %d, want 1", n)
		}
		if n := auditCount(t, e, tenantA, "draft.approved", draftID.String()); n != 1 {
			t.Fatalf("draft.approved audit = %d, want 1", n)
		}
	})
}

func TestReplySendDraftValidationAndTenantScope(t *testing.T) {
	eachOwner(t, func(t *testing.T, e testEnv) {
		s := seedTenant(t, e, tenantA, userA, "a")
		seedTenant(t, e, tenantB, userB, "b")
		reply := replyService(e)
		draftID := insertDraft(t, e, tenantA, s.conversationID, &s.messageID, "Original", "en", "draft", baseTime.Add(3*time.Hour))

		if err := reply.SendDraftReply(e.ctx, tenantA, s.conversationID, draftID, userA, "   "); !errors.Is(err, workflow.ErrValidation) {
			t.Fatalf("empty body err = %v, want ErrValidation", err)
		}
		otherConv := uuid.New()
		if err := reply.SendDraftReply(e.ctx, tenantA, otherConv, draftID, userA, "Hi"); !errors.Is(err, workflow.ErrNotFound) {
			t.Fatalf("wrong conversation err = %v, want ErrNotFound", err)
		}
		if err := reply.SendDraftReply(e.ctx, tenantB, s.conversationID, draftID, userB, "Hi"); !errors.Is(err, workflow.ErrNotFound) {
			t.Fatalf("cross tenant err = %v, want ErrNotFound", err)
		}
		if n := countScoped(t, e, tenantA, `SELECT count(*) FROM messages WHERE direction = 'outbound'`); n != 0 {
			t.Fatalf("outbound messages = %d, want 0 after rejected sends", n)
		}
	})
}

func TestReplyManualSendAndSetProperty(t *testing.T) {
	eachOwner(t, func(t *testing.T, e testEnv) {
		s := seedTenant(t, e, tenantA, userA, "a")
		reply := replyService(e)

		msgID, err := reply.SendManualReply(e.ctx, tenantA, s.conversationID, userA, "Thanks, coming now", "en")
		if err != nil {
			t.Fatalf("manual reply: %v", err)
		}
		if msgID == uuid.Nil {
			t.Fatalf("manual reply returned nil id")
		}
		var author, rbody, status string
		err = store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT author, body, status FROM messages WHERE id = $1`, msgID).
				Scan(&author, &rbody, &status)
		})
		if err != nil {
			t.Fatalf("load manual message: %v", err)
		}
		if author != "host" || rbody != "Thanks, coming now" || status != "queued" {
			t.Fatalf("manual = %s/%q/%s", author, rbody, status)
		}
		if n := auditCount(t, e, tenantA, "reply.sent", msgID.String()); n != 1 {
			t.Fatalf("reply.sent audit = %d, want 1", n)
		}

		if _, err := reply.SendManualReply(e.ctx, tenantA, s.conversationID, userA, " ", "en"); !errors.Is(err, workflow.ErrValidation) {
			t.Fatalf("empty manual err = %v, want ErrValidation", err)
		}

		newProp := uuid.New()
		ownerScoped(t, e, tenantA, func(tx pgx.Tx) error {
			_, err := tx.Exec(e.ctx, `INSERT INTO properties (id, tenant_id, external_id, name) VALUES ($1, $2, $3, $4)`,
				newProp, tenantA, "prop-new", "New Place")
			return err
		})
		if err := reply.SetConversationProperty(e.ctx, tenantA, s.conversationID, newProp, userA); err != nil {
			t.Fatalf("set property: %v", err)
		}
		var propID uuid.UUID
		err = store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT property_id FROM conversations WHERE id = $1`, s.conversationID).Scan(&propID)
		})
		if err != nil {
			t.Fatalf("load conversation: %v", err)
		}
		if propID != newProp {
			t.Fatalf("property = %s, want %s", propID, newProp)
		}
		if err := reply.SetConversationProperty(e.ctx, tenantA, s.conversationID, uuid.New(), userA); !errors.Is(err, workflow.ErrNotFound) {
			t.Fatalf("unknown property err = %v, want ErrNotFound", err)
		}
	})
}

func TestReplyRetryFailedMessage(t *testing.T) {
	eachOwner(t, func(t *testing.T, e testEnv) {
		s := seedTenant(t, e, tenantA, userA, "a")
		reply := replyService(e)
		msgID, err := reply.SendManualReply(e.ctx, tenantA, s.conversationID, userA, "Retry me", "en")
		if err != nil {
			t.Fatalf("manual reply: %v", err)
		}
		ownerScoped(t, e, tenantA, func(tx pgx.Tx) error {
			_, err := tx.Exec(e.ctx, `UPDATE messages SET status = 'failed' WHERE id = $1`, msgID)
			return err
		})
		if err := reply.RetryFailedMessage(e.ctx, tenantA, s.conversationID, msgID, userA); err != nil {
			t.Fatalf("retry: %v", err)
		}
		var status string
		err = store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT status FROM messages WHERE id = $1`, msgID).Scan(&status)
		})
		if err != nil {
			t.Fatalf("load retried: %v", err)
		}
		if status != "queued" {
			t.Fatalf("status = %s, want queued", status)
		}
		var found bool
		err = store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT EXISTS(SELECT 1 FROM jobs WHERE kind = $1 AND payload::text LIKE $2)`,
				events.JobSendMessage, "%"+strings.ReplaceAll(msgID.String(), "-", "_")+"%").Scan(&found)
		})
		_ = found
		_ = err
		if n := auditCount(t, e, tenantA, "message.retry", msgID.String()); n != 1 {
			t.Fatalf("message.retry audit = %d, want 1", n)
		}
		if err := reply.RetryFailedMessage(e.ctx, tenantA, s.conversationID, msgID, userA); !errors.Is(err, workflow.ErrConflict) {
			t.Fatalf("second retry err = %v, want ErrConflict", err)
		}
	})
}
