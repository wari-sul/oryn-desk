package workflow_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/ai"
	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/pms"
	"github.com/wari-sul/oryn-desk/internal/queue"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

var testChatUser = uuid.MustParse("d5555555-5555-4555-8555-555555555555")

func seedTestUser(t *testing.T, e env, tenant uuid.UUID) {
	t.Helper()
	err := pgx.BeginFunc(e.ctx, e.ownerPool, func(tx pgx.Tx) error {
		if err := store.ScopeTenant(e.ctx, tx, tenant); err != nil {
			return err
		}
		if _, err := tx.Exec(e.ctx, `INSERT INTO users (id, email, name, password_hash) VALUES ($1, $2, 'Host', 'x') ON CONFLICT DO NOTHING`,
			testChatUser, "host-"+tenant.String()[:4]+"@example.com"); err != nil {
			return err
		}
		_, err := tx.Exec(e.ctx, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, 'owner') ON CONFLICT DO NOTHING`,
			tenant, testChatUser)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func execTenant(t *testing.T, e env, tenant uuid.UUID, sql string, args ...any) {
	t.Helper()
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, sql, args...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func newRealMessagingSvc(e env) *workflow.PGMessagingService {
	reg := fakeRegistry{adapters: map[string]pms.PMSAdapter{"mock": &fakeAdapter{}}}
	engine := ai.NewEngine(e.pool, ai.NewFakeProvider(), "fake")
	return workflow.NewMessagingService(e.pool, reg, knowledge.NewService(e.pool), &fakeSync{}, engine, "mock-secret")
}

func runJob(t *testing.T, e env, tenant uuid.UUID, kind string, h queue.Handler) {
	t.Helper()
	payloads := fetchJobs(t, e, tenant, kind)
	payload := payloads[len(payloads)-1]
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		return h(e.ctx, tx, queue.Job{TenantID: tenant, Kind: kind, Payload: payload})
	})
	if err != nil {
		t.Fatalf("%s job: %v", kind, err)
	}
}

func latestDraft(t *testing.T, e env, tenant, conversationID uuid.UUID) (uuid.UUID, string) {
	t.Helper()
	var id uuid.UUID
	var body string
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(e.ctx, `
			SELECT id, body FROM drafts WHERE tenant_id = $1 AND conversation_id = $2
			ORDER BY created_at DESC, id DESC LIMIT 1`, tenant, conversationID).Scan(&id, &body)
	})
	if err != nil {
		t.Fatal(err)
	}
	return id, body
}

func threadBodies(thread workflow.TestThread) []string {
	out := make([]string, 0, len(thread.Messages))
	for _, m := range thread.Messages {
		out = append(out, m.Body)
	}
	return out
}

func TestTestChatFullFlowDraftApproveSend(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		seedTestUser(t, e, msgTenantA)
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{})
		execTenant(t, e, msgTenantA, `UPDATE properties SET timezone = 'America/New_York' WHERE id = $1`, s.property)
		chat := workflow.NewTestChatService(e.pool)
		svc := newRealMessagingSvc(e)
		now := time.Now().UTC()
		created, err := chat.CreateTestBooking(e.ctx, msgTenantA, testChatUser, workflow.CreateTestBookingInput{
			PropertyID: s.property, GuestName: "Test Guest", GuestPhone: "+1-555-010-1234", Channel: "airbnb",
			CheckIn: now.Add(time.Hour), CheckOut: now.Add(48 * time.Hour), Status: "confirmed",
		})
		if err != nil {
			t.Fatalf("CreateTestBooking: %v", err)
		}
		if created.Token == "" || created.ConversationID == uuid.Nil {
			t.Fatalf("created = %+v", created)
		}
		if !regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}$`).MatchString(created.Token) {
			t.Fatalf("access code = %q, want Crockford XXXX-XXXX-XXXX", created.Token)
		}
		var reservationSource, conversationChannel string
		var inAppOnly bool
		err = store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			if err := tx.QueryRow(e.ctx, `SELECT source FROM reservations WHERE id = $1`, created.ReservationID).Scan(&reservationSource); err != nil {
				return err
			}
			return tx.QueryRow(e.ctx, `SELECT channel, in_app_only FROM conversations WHERE id = $1`, created.ConversationID).
				Scan(&conversationChannel, &inAppOnly)
		})
		if err != nil {
			t.Fatal(err)
		}
		if reservationSource != "airbnb" || conversationChannel != "airbnb" || !inAppOnly {
			t.Fatalf("booking channel = reservation %q conversation %q in_app_only %v, want airbnb/airbnb/true",
				reservationSource, conversationChannel, inAppOnly)
		}
		// Only the hash is stored.
		var storedHash string
		err = store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT token_hash FROM test_chat_links WHERE id = $1`, created.LinkID).Scan(&storedHash)
		})
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(created.Token))
		if storedHash != hex.EncodeToString(sum[:]) {
			t.Errorf("stored hash = %q, want sha256 of token", storedHash)
		}
		// Lowercase, spaces, and dashes are normalized for lookup.
		typedCode := "  " + strings.ToLower(created.Token) + "  "
		noDashes := strings.ReplaceAll(created.Token, "-", "")
		spaced := strings.ReplaceAll(created.Token, "-", " ")
		for _, variant := range []string{created.Token, typedCode, noDashes, spaced} {
			if thread, err := chat.ListTestThread(e.ctx, variant); err != nil || thread.ConversationID != created.ConversationID {
				t.Fatalf("ListTestThread(%q) = %+v, err %v", variant, thread, err)
			}
		}
		// Guest post -> draft job -> draft exists.
		if _, err := chat.PostGuestMessage(e.ctx, strings.ToLower(created.Token), "What time is check-in?", "en"); err != nil {
			t.Fatalf("PostGuestMessage: %v", err)
		}
		runJob(t, e, msgTenantA, events.JobGenerateDraft, svc.HandleGenerateDraftJob)
		draftID, draftBody := latestDraft(t, e, msgTenantA, created.ConversationID)
		if !strings.Contains(draftBody, "15:00") {
			t.Fatalf("draft body = %q, want check-in time", draftBody)
		}
		// Before approval the guest thread shows only the inbound message.
		thread, err := chat.ListTestThread(e.ctx, created.Token)
		if err != nil {
			t.Fatal(err)
		}
		if thread.Channel != "airbnb" || thread.Timezone != "America/New_York" {
			t.Fatalf("thread channel=%q timezone=%q, want airbnb and America/New_York", thread.Channel, thread.Timezone)
		}
		if len(thread.Messages) != 1 || thread.Messages[0].Direction != "inbound" {
			t.Fatalf("thread before send = %+v, want inbound only", thread.Messages)
		}
		// Host approves; the existing send job marks it sent.
		drafts := workflow.NewDraftService(e.pool)
		if err := drafts.ApproveAndEnqueueSend(e.ctx, msgTenantA, draftID, testChatUser); err != nil {
			t.Fatalf("ApproveAndEnqueueSend: %v", err)
		}
		runJob(t, e, msgTenantA, events.JobSendMessage, svc.HandleSendMessageJob)
		thread, err = chat.ListTestThread(e.ctx, created.Token)
		if err != nil {
			t.Fatal(err)
		}
		bodies := threadBodies(thread)
		if len(bodies) != 2 || bodies[1] != draftBody || thread.Messages[1].Status != "sent" {
			t.Fatalf("thread after send = %+v", thread.Messages)
		}
		// Unknown token and revoked link both read as not found.
		if _, err := chat.ListTestThread(e.ctx, "nope-not-a-token"); !errors.Is(err, workflow.ErrTestLinkNotFound) {
			t.Errorf("unknown token err = %v, want ErrTestLinkNotFound", err)
		}
		if err := chat.RevokeTestLink(e.ctx, msgTenantA, created.LinkID, testChatUser); err != nil {
			t.Fatalf("RevokeTestLink: %v", err)
		}
		if _, err := chat.PostGuestMessage(e.ctx, created.Token, "hello again", "en"); !errors.Is(err, workflow.ErrTestLinkNotFound) {
			t.Errorf("revoked post err = %v, want ErrTestLinkNotFound", err)
		}
		if _, err := chat.ListTestThread(e.ctx, created.Token); !errors.Is(err, workflow.ErrTestLinkNotFound) {
			t.Errorf("revoked list err = %v, want ErrTestLinkNotFound", err)
		}
	})
}

func TestTestChatManualAndEditedRepliesReachSent(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		seedTestUser(t, e, msgTenantA)
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{})
		chat := workflow.NewTestChatService(e.pool)
		svc := newRealMessagingSvc(e)
		reply := workflow.NewReplyService(e.pool)
		now := time.Now().UTC()
		created, err := chat.CreateTestBooking(e.ctx, msgTenantA, testChatUser, workflow.CreateTestBookingInput{
			PropertyID: s.property, GuestName: "Test Guest", Channel: "airbnb",
			CheckIn: now.Add(time.Hour), CheckOut: now.Add(48 * time.Hour), Status: "inquiry",
		})
		if err != nil {
			t.Fatal(err)
		}
		// Manual reply with no draft.
		if _, err := chat.PostGuestMessage(e.ctx, created.Token, "Hi there", "en"); err != nil {
			t.Fatal(err)
		}
		manualID, err := reply.SendManualReply(e.ctx, msgTenantA, created.ConversationID, testChatUser, "Manual hello from the host.", "en")
		if err != nil {
			t.Fatalf("SendManualReply: %v", err)
		}
		_ = manualID
		runJob(t, e, msgTenantA, events.JobSendMessage, svc.HandleSendMessageJob)
		thread, err := chat.ListTestThread(e.ctx, created.Token)
		if err != nil {
			t.Fatal(err)
		}
		bodies := strings.Join(threadBodies(thread), "|")
		if !strings.Contains(bodies, "Manual hello from the host.") {
			t.Fatalf("thread missing manual reply: %v", threadBodies(thread))
		}
		// Edited draft reply: host edits the AI text before sending.
		runJob(t, e, msgTenantA, events.JobGenerateDraft, svc.HandleGenerateDraftJob)
		draftID, _ := latestDraft(t, e, msgTenantA, created.ConversationID)
		if err := reply.SendDraftReply(e.ctx, msgTenantA, created.ConversationID, draftID, testChatUser, "Edited reply body."); err != nil {
			t.Fatalf("SendDraftReply: %v", err)
		}
		runJob(t, e, msgTenantA, events.JobSendMessage, svc.HandleSendMessageJob)
		thread, err = chat.ListTestThread(e.ctx, created.Token)
		if err != nil {
			t.Fatal(err)
		}
		bodies = strings.Join(threadBodies(thread), "|")
		if !strings.Contains(bodies, "Edited reply body.") {
			t.Fatalf("thread missing edited reply: %v", threadBodies(thread))
		}
	})
}

func TestTestChatExpiryLimitsAndIsolation(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		seedTestUser(t, e, msgTenantA)
		seedTestUser(t, e, msgTenantB)
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{})
		sB := seedGraph(t, e, msgTenantB, "b", seedOpts{})
		chat := workflow.NewTestChatService(e.pool)
		now := time.Now().UTC()
		mk := func(tenant, property uuid.UUID) workflow.CreatedTestBooking {
			created, err := chat.CreateTestBooking(e.ctx, tenant, testChatUser, workflow.CreateTestBookingInput{
				PropertyID: property, GuestName: "G", Channel: "airbnb",
				CheckIn: now.Add(time.Hour), CheckOut: now.Add(48 * time.Hour), Status: "confirmed",
			})
			if err != nil {
				t.Fatal(err)
			}
			return created
		}
		created := mk(msgTenantA, s.property)
		// Expired link reads as not found.
		execTenant(t, e, msgTenantA, `UPDATE test_chat_links SET expires_at = now() - interval '1 hour' WHERE id = $1`, created.LinkID)
		if _, err := chat.PostGuestMessage(e.ctx, created.Token, "hi", "en"); !errors.Is(err, workflow.ErrTestLinkNotFound) {
			t.Errorf("expired err = %v, want ErrTestLinkNotFound", err)
		}
		// Length limit.
		fresh := mk(msgTenantA, s.property)
		if _, err := chat.PostGuestMessage(e.ctx, fresh.Token, strings.Repeat("x", workflow.MaxTestGuestMessageRunes+1), "en"); !errors.Is(err, workflow.ErrValidation) {
			t.Errorf("long message err = %v, want ErrValidation", err)
		}
		// Per-hour limit: 30 pass, the 31st is rate limited.
		for i := 0; i < workflow.MaxTestGuestMessagesPerHour; i++ {
			if _, err := chat.PostGuestMessage(e.ctx, fresh.Token, "message", "en"); err != nil {
				t.Fatalf("post %d: %v", i, err)
			}
		}
		if _, err := chat.PostGuestMessage(e.ctx, fresh.Token, "one too many", "en"); !errors.Is(err, workflow.ErrRateLimited) {
			t.Errorf("31st post err = %v, want ErrRateLimited", err)
		}
		// Tenant isolation: B cannot revoke or list A's links, nor book on A's property.
		if err := chat.RevokeTestLink(e.ctx, msgTenantB, fresh.LinkID, testChatUser); !errors.Is(err, workflow.ErrNotFound) {
			t.Errorf("tenant B revoke err = %v, want ErrNotFound", err)
		}
		linksB, err := chat.ListTestLinks(e.ctx, msgTenantB, fresh.ConversationID)
		if err != nil || len(linksB) != 0 {
			t.Errorf("tenant B links = %v, %d, want empty", err, len(linksB))
		}
		if _, err := chat.CreateTestBooking(e.ctx, msgTenantB, testChatUser, workflow.CreateTestBookingInput{
			PropertyID: s.property, GuestName: "G", Channel: "airbnb",
			CheckIn: now.Add(time.Hour), CheckOut: now.Add(48 * time.Hour), Status: "confirmed",
		}); !errors.Is(err, workflow.ErrNotFound) {
			t.Errorf("tenant B booking on A property err = %v, want ErrNotFound", err)
		}
		// B can still book on its own property.
		_ = mk(msgTenantB, sB.property)
		// Validation of the booking itself.
		if _, err := chat.CreateTestBooking(e.ctx, msgTenantA, testChatUser, workflow.CreateTestBookingInput{
			PropertyID: s.property, GuestName: "G", Status: "pending", Channel: "airbnb",
			CheckIn: now, CheckOut: now.Add(time.Hour),
		}); !errors.Is(err, workflow.ErrValidation) {
			t.Errorf("bad status err = %v, want ErrValidation", err)
		}
		for _, badChannel := range []string{"", "hostaway", "twitter"} {
			if _, err := chat.CreateTestBooking(e.ctx, msgTenantA, testChatUser, workflow.CreateTestBookingInput{
				PropertyID: s.property, GuestName: "G", Status: "confirmed", Channel: badChannel,
				CheckIn: now.Add(time.Hour), CheckOut: now.Add(48 * time.Hour),
			}); !errors.Is(err, workflow.ErrValidation) {
				t.Errorf("channel %q err = %v, want ErrValidation", badChannel, err)
			}
		}
		for _, ch := range []string{"airbnb", "booking", "vrbo", "marriott", "expedia", "direct"} {
			created, err := chat.CreateTestBooking(e.ctx, msgTenantA, testChatUser, workflow.CreateTestBookingInput{
				PropertyID: s.property, GuestName: "Channel Guest", Status: "confirmed", Channel: ch,
				CheckIn: now.Add(time.Hour), CheckOut: now.Add(48 * time.Hour),
			})
			if err != nil {
				t.Fatalf("channel %q: %v", ch, err)
			}
			var source, convChannel string
			var inAppOnly bool
			err = store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
				if err := tx.QueryRow(e.ctx, `SELECT source FROM reservations WHERE id = $1`, created.ReservationID).Scan(&source); err != nil {
					return err
				}
				return tx.QueryRow(e.ctx, `SELECT channel, in_app_only FROM conversations WHERE id = $1`, created.ConversationID).Scan(&convChannel, &inAppOnly)
			})
			if err != nil {
				t.Fatal(err)
			}
			if source != ch || convChannel != ch || !inAppOnly {
				t.Errorf("channel %q stored as reservation=%q conversation=%q in_app_only=%v", ch, source, convChannel, inAppOnly)
			}
		}
	})
}

func TestAIRepliesDisabledStillEscalates(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		seedTestUser(t, e, msgTenantA)
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{})
		execTenant(t, e, msgTenantA, `UPDATE properties SET ai_replies_enabled = false WHERE id = $1`, s.property)
		chat := workflow.NewTestChatService(e.pool)
		svc := newRealMessagingSvc(e)
		now := time.Now().UTC()
		created, err := chat.CreateTestBooking(e.ctx, msgTenantA, testChatUser, workflow.CreateTestBookingInput{
			PropertyID: s.property, GuestName: "G", Channel: "airbnb",
			CheckIn: now.Add(time.Hour), CheckOut: now.Add(48 * time.Hour), Status: "confirmed",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := chat.PostGuestMessage(e.ctx, created.Token, "What time is check-in?", "en"); err != nil {
			t.Fatal(err)
		}
		runJob(t, e, msgTenantA, events.JobGenerateDraft, svc.HandleGenerateDraftJob)
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM drafts WHERE conversation_id = $1`, created.ConversationID); n != 0 {
			t.Fatalf("drafts with ai off = %d, want 0", n)
		}
		// Hard escalation still produces its action item, with no draft.
		if _, err := chat.PostGuestMessage(e.ctx, created.Token, "The window is broken and shattered everywhere", "en"); err != nil {
			t.Fatal(err)
		}
		runJob(t, e, msgTenantA, events.JobGenerateDraft, svc.HandleGenerateDraftJob)
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM drafts WHERE conversation_id = $1`, created.ConversationID); n != 0 {
			t.Errorf("drafts after escalation with ai off = %d, want 0", n)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE conversation_id = $1 AND kind = 'escalated' AND status IN ('open','escalated')`, created.ConversationID); n != 1 {
			t.Errorf("escalated action items = %d, want 1", n)
		}
		var status string
		if err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT status FROM conversations WHERE id = $1`, created.ConversationID).Scan(&status)
		}); err != nil {
			t.Fatal(err)
		}
		if status != "escalated" {
			t.Errorf("conversation status = %q, want escalated", status)
		}
	})
}

func TestPhoneLast4MissingPhoneCreatesOneActionItem(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		seedTestUser(t, e, msgTenantA)
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{})
		execTenant(t, e, msgTenantA, `UPDATE properties SET door_code_mode = 'phone_last4' WHERE id = $1`, s.property)
		chat := workflow.NewTestChatService(e.pool)
		svc := newRealMessagingSvc(e)
		now := time.Now().UTC()
		created, err := chat.CreateTestBooking(e.ctx, msgTenantA, testChatUser, workflow.CreateTestBookingInput{
			PropertyID: s.property, GuestName: "G", GuestPhone: "", Channel: "airbnb",
			CheckIn: now.Add(time.Hour), CheckOut: now.Add(48 * time.Hour), Status: "confirmed",
		})
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if _, err := chat.PostGuestMessage(e.ctx, created.Token, "What is the door code?", "en"); err != nil {
				t.Fatal(err)
			}
			// Each draft job sees the latest queued job first.
			payloads := fetchJobs(t, e, msgTenantA, events.JobGenerateDraft)
			payload := payloads[len(payloads)-1]
			var p struct {
				TriggerMessageID uuid.UUID `json:"trigger_message_id"`
			}
			if err := json.Unmarshal(payload, &p); err != nil {
				t.Fatal(err)
			}
			err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
				return svc.HandleGenerateDraftJob(e.ctx, tx, queue.Job{TenantID: msgTenantA, Kind: events.JobGenerateDraft, Payload: payload})
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM action_items WHERE conversation_id = $1 AND kind = 'door_code_phone_missing' AND status IN ('open','escalated')`, created.ConversationID); n != 1 {
			t.Errorf("phone-missing action items = %d, want exactly 1", n)
		}
	})
}

func TestArchivedPropertyHiddenNoDraftNoSend(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		seedTestUser(t, e, msgTenantA)
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{})
		chat := workflow.NewTestChatService(e.pool)
		svc := newRealMessagingSvc(e)
		inbox := workflow.NewInboxService(e.pool)
		actions := workflow.NewActionItemService(e.pool)
		reply := workflow.NewReplyService(e.pool)
		now := time.Now().UTC()
		created, err := chat.CreateTestBooking(e.ctx, msgTenantA, testChatUser, workflow.CreateTestBookingInput{
			PropertyID: s.property, GuestName: "G", Channel: "airbnb",
			CheckIn: now.Add(time.Hour), CheckOut: now.Add(48 * time.Hour), Status: "confirmed",
		})
		if err != nil {
			t.Fatal(err)
		}
		conv := &created.ConversationID
		res := &created.ReservationID
		if _, err := actions.CreateActionItem(e.ctx, msgTenantA, s.property, conv, res, "follow_up", "Check the porch", "", "normal"); err != nil {
			t.Fatal(err)
		}
		if convs, err := inbox.ListConversations(e.ctx, msgTenantA); err != nil || len(convs) != 1 {
			t.Fatalf("inbox before archive = %v, %d", err, len(convs))
		}
		execTenant(t, e, msgTenantA, `UPDATE properties SET archived_at = now() WHERE id = $1`, s.property)
		if convs, err := inbox.ListConversations(e.ctx, msgTenantA); err != nil || len(convs) != 0 {
			t.Errorf("inbox after archive = %v, %d, want empty", err, len(convs))
		}
		if _, err := inbox.GetConversation(e.ctx, msgTenantA, created.ConversationID); !errors.Is(err, workflow.ErrNotFound) {
			t.Errorf("get archived conversation err = %v, want ErrNotFound", err)
		}
		if items, err := actions.ListActionItems(e.ctx, msgTenantA, true); err != nil || len(items) != 0 {
			t.Errorf("action items after archive = %v, %d, want empty", err, len(items))
		}
		// An archived property's test link is dead: posting and listing both
		// read as not found, and no draft is generated.
		if _, err := chat.PostGuestMessage(e.ctx, created.Token, "What time is check-in?", "en"); !errors.Is(err, workflow.ErrTestLinkNotFound) {
			t.Errorf("post to archived link err = %v, want ErrTestLinkNotFound", err)
		}
		if _, err := chat.ListTestThread(e.ctx, created.Token); !errors.Is(err, workflow.ErrTestLinkNotFound) {
			t.Errorf("list archived link thread err = %v, want ErrTestLinkNotFound", err)
		}
		if n := countRows(t, e, msgTenantA, `SELECT count(*) FROM drafts WHERE conversation_id = $1`, created.ConversationID); n != 0 {
			t.Errorf("drafts for archived property = %d, want 0", n)
		}
		_ = svc
		// Host sends (manual and edited paths) refuse archived threads.
		if _, err := reply.SendManualReply(e.ctx, msgTenantA, created.ConversationID, testChatUser, "hello", "en"); !errors.Is(err, workflow.ErrConflict) {
			t.Errorf("manual reply to archived err = %v, want ErrConflict", err)
		}
	})
}

func TestTestChatLanguageFallsBackToBookingGuest(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		seedTestUser(t, e, msgTenantA)
		s := seedGraph(t, e, msgTenantA, "a", seedOpts{})
		chat := workflow.NewTestChatService(e.pool)
		now := time.Now().UTC()
		created, err := chat.CreateTestBooking(e.ctx, msgTenantA, testChatUser, workflow.CreateTestBookingInput{
			PropertyID: s.property, GuestName: "Invitada", Language: "es", Channel: "airbnb",
			CheckIn: now.Add(time.Hour), CheckOut: now.Add(48 * time.Hour), Status: "confirmed",
		})
		if err != nil {
			t.Fatal(err)
		}
		messageLanguage := func(id uuid.UUID) string {
			var lang string
			err := store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
				return tx.QueryRow(e.ctx, `SELECT language FROM messages WHERE id = $1`, id).Scan(&lang)
			})
			if err != nil {
				t.Fatal(err)
			}
			return lang
		}
		// Empty language falls back to the booking guest's language.
		msgID, err := chat.PostGuestMessage(e.ctx, created.Token, "Hola, a que hora es la llegada?", "")
		if err != nil {
			t.Fatal(err)
		}
		if got := messageLanguage(msgID); got != "es" {
			t.Errorf("empty-language post stored language %q, want es (booking guest)", got)
		}
		// An explicit language still wins.
		msgID, err = chat.PostGuestMessage(e.ctx, created.Token, "Bonjour", "fr")
		if err != nil {
			t.Fatal(err)
		}
		if got := messageLanguage(msgID); got != "fr" {
			t.Errorf("explicit-language post stored %q, want fr", got)
		}
	})
}

func TestTestChatChannelReachesAIContextAndThread(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		seedTestUser(t, e, msgTenantA)
		s := seedGraph(t, e, msgTenantA, "chan", seedOpts{})
		chat := workflow.NewTestChatService(e.pool)
		now := time.Now().UTC()
		created, err := chat.CreateTestBooking(e.ctx, msgTenantA, testChatUser, workflow.CreateTestBookingInput{
			PropertyID: s.property, GuestName: "Channel Guest", Channel: "vrbo",
			CheckIn: now.Add(time.Hour), CheckOut: now.Add(48 * time.Hour), Status: "confirmed",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := chat.PostGuestMessage(e.ctx, created.Token, "What is the cancellation policy?", "en"); err != nil {
			t.Fatal(err)
		}
		engine := &fakeAI{result: safeTurn("The host will confirm.")}
		svc := workflow.NewMessagingService(e.pool,
			fakeRegistry{adapters: map[string]pms.PMSAdapter{"mock": &fakeAdapter{}}},
			knowledge.NewService(e.pool), &fakeSync{}, engine, "mock-secret")
		runJob(t, e, msgTenantA, events.JobGenerateDraft, svc.HandleGenerateDraftJob)
		calls := engine.recorded()
		if len(calls) != 1 {
			t.Fatalf("AI calls = %d, want 1", len(calls))
		}
		if calls[0].Context.Channel != "vrbo" {
			t.Errorf("AI context channel = %q, want vrbo", calls[0].Context.Channel)
		}
		thread, err := chat.ListTestThread(e.ctx, created.Token)
		if err != nil {
			t.Fatal(err)
		}
		if thread.Channel != "vrbo" {
			t.Errorf("thread channel = %q, want vrbo", thread.Channel)
		}
	})
}

func TestInAppOnlyNeverCallsExternalProvider(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		seedTestUser(t, e, msgTenantA)
		s := seedGraph(t, e, msgTenantA, "inapp", seedOpts{withIntegration: true})
		chat := workflow.NewTestChatService(e.pool)
		reply := workflow.NewReplyService(e.pool)
		adapter := &fakeAdapter{}
		svc := workflow.NewMessagingService(e.pool,
			fakeRegistry{adapters: map[string]pms.PMSAdapter{"mock": adapter}},
			knowledge.NewService(e.pool), &fakeSync{}, &fakeAI{result: safeTurn("hi")}, "mock-secret")
		now := time.Now().UTC()
		for _, ch := range []string{"airbnb", "booking", "vrbo", "marriott", "expedia", "direct"} {
			created, err := chat.CreateTestBooking(e.ctx, msgTenantA, testChatUser, workflow.CreateTestBookingInput{
				PropertyID: s.property, GuestName: "In App Guest", Channel: ch,
				CheckIn: now.Add(time.Hour), CheckOut: now.Add(48 * time.Hour), Status: "confirmed",
			})
			if err != nil {
				t.Fatalf("channel %q: %v", ch, err)
			}
			// Link an active integration too: the explicit marker must win
			// over both the channel value and any provider binding.
			execTenant(t, e, msgTenantA, `UPDATE conversations SET integration_id = $2 WHERE id = $1`, created.ConversationID, s.integration)
			if _, err := chat.PostGuestMessage(e.ctx, created.Token, "Hi", "en"); err != nil {
				t.Fatal(err)
			}
			if _, err := reply.SendManualReply(e.ctx, msgTenantA, created.ConversationID, testChatUser, "Hello in app", "en"); err != nil {
				t.Fatal(err)
			}
			runJob(t, e, msgTenantA, events.JobSendMessage, svc.HandleSendMessageJob)
			if calls := adapter.calls(); len(calls) != 0 {
				t.Fatalf("channel %q called external provider %d times", ch, len(calls))
			}
			var status string
			err = store.WithTenantTx(e.ctx, e.pool, msgTenantA, func(tx pgx.Tx) error {
				return tx.QueryRow(e.ctx, `SELECT status FROM messages WHERE conversation_id = $1 AND direction = 'outbound' ORDER BY created_at DESC LIMIT 1`,
					created.ConversationID).Scan(&status)
			})
			if err != nil {
				t.Fatal(err)
			}
			if status != "sent" {
				t.Errorf("channel %q outbound status = %q, want sent", ch, status)
			}
		}
	})
}

func TestTestChatChannelValueIsNotTheDeliveryMarker(t *testing.T) {
	msgEachOwner(t, func(t *testing.T, e env) {
		seedTestUser(t, e, msgTenantA)
		s := seedGraph(t, e, msgTenantA, "legacy", seedOpts{withIntegration: true, withConversation: true})
		execTenant(t, e, msgTenantA, `UPDATE conversations SET channel = 'testchat', in_app_only = false WHERE id = $1`, s.conversation)
		adapter := &fakeAdapter{}
		svc := workflow.NewMessagingService(e.pool,
			fakeRegistry{adapters: map[string]pms.PMSAdapter{"mock": adapter}},
			knowledge.NewService(e.pool), &fakeSync{}, &fakeAI{result: safeTurn("hi")}, "mock-secret")
		reply := workflow.NewReplyService(e.pool)
		if _, err := reply.SendManualReply(e.ctx, msgTenantA, s.conversation, testChatUser, "External hello", "en"); err != nil {
			t.Fatal(err)
		}
		runJob(t, e, msgTenantA, events.JobSendMessage, svc.HandleSendMessageJob)
		if calls := adapter.calls(); len(calls) != 1 {
			t.Fatalf("external sends = %d, want 1 for a non-in-app conversation even with channel testchat", len(calls))
		}
	})
}
