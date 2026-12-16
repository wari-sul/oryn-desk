package workflow

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/channels"
	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/queue"
	"github.com/wari-sul/oryn-desk/internal/store"
)

// ErrTestLinkNotFound covers unknown, expired, and revoked test-chat tokens;
// callers cannot distinguish them.
var ErrTestLinkNotFound = errors.New("workflow: test chat link not found")

const (
	// MaxTestGuestMessageRunes caps one guest test message.
	MaxTestGuestMessageRunes = 4000
	// MaxTestGuestMessagesPerHour caps one link's guest messages per hour.
	MaxTestGuestMessagesPerHour = 30
	defaultTestLinkExpiry       = 7 * 24 * time.Hour
	maxTestLinkExpiry           = 90 * 24 * time.Hour
	testAccessCodeLength        = 12
	crockfordAlphabet           = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
)

type CreateTestBookingInput struct {
	PropertyID uuid.UUID
	GuestName  string
	GuestPhone string
	GuestEmail string
	Language   string // empty defaults to en
	Channel    string // airbnb | booking | vrbo | marriott | expedia | direct
	CheckIn    time.Time
	CheckOut   time.Time
	Status     string    // inquiry | confirmed
	ExpiresAt  time.Time // zero defaults to 7 days from now
}

// CreatedTestBooking is returned once; Token is the plaintext guest access
// code formatted XXXX-XXXX-XXXX and only its SHA-256 hash is stored.
type CreatedTestBooking struct {
	LinkID         uuid.UUID
	ConversationID uuid.UUID
	ReservationID  uuid.UUID
	GuestID        uuid.UUID
	PropertyID     uuid.UUID
	Token          string
	ExpiresAt      time.Time
	Status         string
}

type TestThreadMessage struct {
	ID        uuid.UUID
	Direction string
	Author    string
	Body      string
	Language  string
	Status    string
	CreatedAt time.Time
}

type TestThread struct {
	ConversationID    uuid.UUID
	PropertyName      string
	ReservationStatus string
	CheckIn           *time.Time
	CheckOut          *time.Time
	Timezone          string
	Channel           string
	Messages          []TestThreadMessage
}

type TestLinkView struct {
	ID             uuid.UUID
	ConversationID uuid.UUID
	ReservationID  uuid.UUID
	ExpiresAt      time.Time
	RevokedAt      *time.Time
	CreatedAt      time.Time
}

// Active reports whether the link can still be used.
func (l TestLinkView) Active() bool {
	return l.RevokedAt == nil && time.Now().UTC().Before(l.ExpiresAt)
}

// PGTestChatService is the Postgres-backed TestChatService.
type PGTestChatService struct {
	pool *pgxpool.Pool
}

var _ TestChatService = (*PGTestChatService)(nil)

// NewTestChatService returns a test-chat service backed by pool.
func NewTestChatService(pool *pgxpool.Pool) *PGTestChatService {
	return &PGTestChatService{pool: pool}
}

// StubTestChat is a no-database TestChatService.
type StubTestChat struct{}

func (StubTestChat) CreateTestBooking(context.Context, uuid.UUID, uuid.UUID, CreateTestBookingInput) (CreatedTestBooking, error) {
	return CreatedTestBooking{}, ErrNotImplemented
}
func (StubTestChat) PostGuestMessage(context.Context, string, string, string) (uuid.UUID, error) {
	return uuid.Nil, ErrNotImplemented
}
func (StubTestChat) ListTestThread(context.Context, string) (TestThread, error) {
	return TestThread{}, ErrNotImplemented
}
func (StubTestChat) RevokeTestLink(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) error {
	return ErrNotImplemented
}
func (StubTestChat) ListTestLinks(context.Context, uuid.UUID, uuid.UUID) ([]TestLinkView, error) {
	return nil, ErrNotImplemented
}

func hashTestToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newTestAccessCode() (string, error) {
	raw := make([]byte, testAccessCodeLength)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("workflow: generate test access code: %w", err)
	}
	var b strings.Builder
	b.Grow(testAccessCodeLength + 2)
	for i, v := range raw {
		if i == 4 || i == 8 {
			b.WriteByte('-')
		}
		// 256 is a multiple of 32, so the low five bits are uniform.
		b.WriteByte(crockfordAlphabet[int(v)&0x1f])
	}
	return b.String(), nil
}

func normalizeTestAccessCode(code string) (string, bool) {
	var b strings.Builder
	b.Grow(testAccessCodeLength)
	for _, r := range strings.ToUpper(strings.TrimSpace(code)) {
		if r == '-' || unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(r)
	}
	normalized := b.String()
	if len(normalized) != testAccessCodeLength {
		return "", false
	}
	for i := 0; i < len(normalized); i++ {
		if strings.IndexByte(crockfordAlphabet, normalized[i]) < 0 {
			return "", false
		}
	}
	return normalized[:4] + "-" + normalized[4:8] + "-" + normalized[8:], true
}

type testLinkRef struct {
	linkID         uuid.UUID
	tenantID       uuid.UUID
	propertyID     uuid.UUID
	guestID        uuid.UUID
	reservationID  uuid.UUID
	conversationID uuid.UUID
	expiresAt      time.Time
}

// testLinkPropertyArchivedTx reports whether the link's property is archived
// (or missing). Token operations fail closed as not found in both cases.
func testLinkPropertyArchivedTx(ctx context.Context, tx pgx.Tx, tenantID, propertyID uuid.UUID) (bool, error) {
	var archivedAt *time.Time
	err := tx.QueryRow(ctx, `SELECT archived_at FROM properties WHERE tenant_id = $1 AND id = $2`,
		tenantID, propertyID).Scan(&archivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("workflow: load test link property: %w", err)
	}
	return archivedAt != nil, nil
}

// lookupTestLink resolves a plaintext guest access code through the security
// definer. Unknown, expired, and revoked codes all return ErrTestLinkNotFound.
func (s *PGTestChatService) lookupTestLink(ctx context.Context, code string) (testLinkRef, error) {
	normalized, ok := normalizeTestAccessCode(code)
	if !ok || s == nil || s.pool == nil {
		return testLinkRef{}, ErrTestLinkNotFound
	}
	var ref testLinkRef
	err := s.pool.QueryRow(ctx, `SELECT link_id, tenant_id, property_id, guest_id, reservation_id, conversation_id, expires_at
		FROM desk_testchat_lookup($1)`, hashTestToken(normalized)).
		Scan(&ref.linkID, &ref.tenantID, &ref.propertyID, &ref.guestID, &ref.reservationID, &ref.conversationID, &ref.expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return testLinkRef{}, ErrTestLinkNotFound
	}
	if err != nil {
		return testLinkRef{}, fmt.Errorf("workflow: lookup test chat link: %w", err)
	}
	return ref, nil
}

func (s *PGTestChatService) CreateTestBooking(ctx context.Context, tenantID, actorUserID uuid.UUID, in CreateTestBookingInput) (CreatedTestBooking, error) {
	name := strings.TrimSpace(in.GuestName)
	if name == "" {
		return CreatedTestBooking{}, fmt.Errorf("%w: guest name must not be empty", ErrValidation)
	}
	if len([]rune(name)) > 200 {
		return CreatedTestBooking{}, fmt.Errorf("%w: guest name exceeds 200 characters", ErrValidation)
	}
	status := strings.ToLower(strings.TrimSpace(in.Status))
	if status != events.ReservationInquiry && status != events.ReservationConfirmed {
		return CreatedTestBooking{}, fmt.Errorf("%w: status must be inquiry or confirmed", ErrValidation)
	}
	channelName, ok := channels.Canonical(in.Channel)
	if !ok {
		return CreatedTestBooking{}, fmt.Errorf("%w: channel must be one of airbnb, booking, vrbo, marriott, expedia, direct", ErrValidation)
	}
	if in.CheckIn.IsZero() || in.CheckOut.IsZero() || !in.CheckOut.After(in.CheckIn) {
		return CreatedTestBooking{}, fmt.Errorf("%w: check-out must be after check-in", ErrValidation)
	}
	now := time.Now().UTC()
	expiresAt := in.ExpiresAt
	if expiresAt.IsZero() {
		expiresAt = now.Add(defaultTestLinkExpiry)
	}
	if !expiresAt.After(now) {
		return CreatedTestBooking{}, fmt.Errorf("%w: expires_at must be in the future", ErrValidation)
	}
	if expiresAt.After(now.Add(maxTestLinkExpiry)) {
		return CreatedTestBooking{}, fmt.Errorf("%w: expires_at is more than 90 days out", ErrValidation)
	}
	language := strings.ToLower(strings.TrimSpace(in.Language))
	if language == "" {
		language = "en"
	}
	token, err := newTestAccessCode()
	if err != nil {
		return CreatedTestBooking{}, err
	}
	linkID := uuid.New()
	created := CreatedTestBooking{
		LinkID: linkID, PropertyID: in.PropertyID, Token: token,
		ExpiresAt: expiresAt, Status: status,
	}
	err = store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var archivedAt *time.Time
		err := tx.QueryRow(ctx, `SELECT archived_at FROM properties WHERE tenant_id = $1 AND id = $2`,
			tenantID, in.PropertyID).Scan(&archivedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: property %s", ErrNotFound, in.PropertyID)
		}
		if err != nil {
			return fmt.Errorf("workflow: load property: %w", err)
		}
		if archivedAt != nil {
			return fmt.Errorf("%w: property %s is archived", ErrValidation, in.PropertyID)
		}
		guestID := uuid.New()
		if _, err := tx.Exec(ctx, `
			INSERT INTO guests (id, tenant_id, name, email, phone, language)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			guestID, tenantID, name, strings.TrimSpace(in.GuestEmail), strings.TrimSpace(in.GuestPhone), language); err != nil {
			return fmt.Errorf("workflow: create test guest: %w", err)
		}
		reservationID := uuid.New()
		if _, err := tx.Exec(ctx, `
			INSERT INTO reservations (id, tenant_id, property_id, guest_id, status, check_in, check_out, source)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			reservationID, tenantID, in.PropertyID, guestID, status, in.CheckIn, in.CheckOut, channelName); err != nil {
			return fmt.Errorf("workflow: create test reservation: %w", err)
		}
		conversationID := uuid.New()
		if _, err := tx.Exec(ctx, `
			INSERT INTO conversations (id, tenant_id, property_id, guest_id, reservation_id, external_thread_id, channel, in_app_only, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, true, 'open')`,
			conversationID, tenantID, in.PropertyID, guestID, reservationID, "testchat:"+linkID.String(), channelName); err != nil {
			return fmt.Errorf("workflow: create test conversation: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO test_chat_links (id, tenant_id, property_id, guest_id, reservation_id, conversation_id, token_hash, expires_at, created_by_user_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			linkID, tenantID, in.PropertyID, guestID, reservationID, conversationID,
			hashTestToken(token), expiresAt, actorPtr(actorUserID)); err != nil {
			return fmt.Errorf("workflow: create test link: %w", err)
		}
		created.GuestID = guestID
		created.ReservationID = reservationID
		created.ConversationID = conversationID
		meta, _ := json.Marshal(map[string]string{
			"conversation_id": conversationID.String(),
			"property_id":     in.PropertyID.String(),
		})
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "testchat.link_created", linkID.String(), meta)
	})
	if err != nil {
		return CreatedTestBooking{}, err
	}
	return created, nil
}

// PostGuestMessage records one guest message through the same inbound path as
// a webhook message: a received inbound row plus an enqueued draft job.
func (s *PGTestChatService) PostGuestMessage(ctx context.Context, token, body, language string) (uuid.UUID, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return uuid.Nil, fmt.Errorf("%w: message body must not be empty", ErrValidation)
	}
	if len([]rune(body)) > MaxTestGuestMessageRunes {
		return uuid.Nil, fmt.Errorf("%w: message exceeds %d characters", ErrValidation, MaxTestGuestMessageRunes)
	}
	ref, err := s.lookupTestLink(ctx, token)
	if err != nil {
		return uuid.Nil, err
	}
	language = strings.TrimSpace(language)
	var msgID uuid.UUID
	err = store.WithTenantTx(ctx, s.pool, ref.tenantID, func(tx pgx.Tx) error {
		// Re-check the link inside the tenant transaction (the definer
		// lookup ran outside one) and lock it to serialize the rate limit.
		var revokedAt *time.Time
		var expiresAt time.Time
		err := tx.QueryRow(ctx, `
			SELECT revoked_at, expires_at FROM test_chat_links
			WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, ref.tenantID, ref.linkID).Scan(&revokedAt, &expiresAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTestLinkNotFound
		}
		if err != nil {
			return fmt.Errorf("workflow: load test link: %w", err)
		}
		if revokedAt != nil || !expiresAt.After(time.Now().UTC()) {
			return ErrTestLinkNotFound
		}
		archived, err := testLinkPropertyArchivedTx(ctx, tx, ref.tenantID, ref.propertyID)
		if err != nil {
			return err
		}
		if archived {
			return ErrTestLinkNotFound
		}
		if language == "" {
			// Fall back to the test booking guest's language, never a
			// hardcoded English that would misroute the draft.
			var guestLanguage string
			err := tx.QueryRow(ctx, `SELECT language FROM guests WHERE tenant_id = $1 AND id = $2`,
				ref.tenantID, ref.guestID).Scan(&guestLanguage)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrTestLinkNotFound
			}
			if err != nil {
				return fmt.Errorf("workflow: load test guest language: %w", err)
			}
			language = strings.TrimSpace(guestLanguage)
			if language == "" {
				language = "en"
			}
		}
		var recent int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FROM messages
			WHERE tenant_id = $1 AND conversation_id = $2 AND direction = 'inbound'
			  AND created_at > now() - interval '1 hour'`, ref.tenantID, ref.conversationID).Scan(&recent); err != nil {
			return fmt.Errorf("workflow: count test messages: %w", err)
		}
		if recent >= MaxTestGuestMessagesPerHour {
			return fmt.Errorf("%w: test chat link message limit reached", ErrRateLimited)
		}
		err = tx.QueryRow(ctx, `
			INSERT INTO messages (tenant_id, conversation_id, external_id, direction, author, body, language, status)
			VALUES ($1, $2, $3, 'inbound', 'guest', $4, $5, 'received')
			RETURNING id`, ref.tenantID, ref.conversationID, "testchat:"+uuid.NewString(), body, language).Scan(&msgID)
		if err != nil {
			return fmt.Errorf("workflow: insert test guest message: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE conversations SET last_message_at = now() WHERE tenant_id = $1 AND id = $2`,
			ref.tenantID, ref.conversationID); err != nil {
			return fmt.Errorf("workflow: update test conversation: %w", err)
		}
		payload, err := json.Marshal(generateDraftPayload{
			ConversationID:   ref.conversationID,
			TriggerMessageID: msgID,
			MessageID:        msgID,
		})
		if err != nil {
			return fmt.Errorf("workflow: marshal draft job: %w", err)
		}
		_, _, err = queue.Enqueue(ctx, tx, ref.tenantID, events.JobGenerateDraft, payload, "draft:"+msgID.String(), time.Time{})
		return err
	})
	if err != nil {
		return uuid.Nil, err
	}
	return msgID, nil
}

// ListTestThread returns only inbound messages and sent outbound messages:
// never drafts, queued sends, or internal data.
func (s *PGTestChatService) ListTestThread(ctx context.Context, token string) (TestThread, error) {
	ref, err := s.lookupTestLink(ctx, token)
	if err != nil {
		return TestThread{}, err
	}
	var thread TestThread
	err = store.WithTenantTx(ctx, s.pool, ref.tenantID, func(tx pgx.Tx) error {
		archived, err := testLinkPropertyArchivedTx(ctx, tx, ref.tenantID, ref.propertyID)
		if err != nil {
			return err
		}
		if archived {
			return ErrTestLinkNotFound
		}
		err = tx.QueryRow(ctx, `
			SELECT c.id, COALESCE(p.name, ''), COALESCE(r.status, ''), r.check_in, r.check_out,
			       COALESCE(p.timezone, 'UTC'), c.channel
			FROM conversations c
			LEFT JOIN properties p ON p.tenant_id = c.tenant_id AND p.id = c.property_id
			LEFT JOIN reservations r ON r.tenant_id = c.tenant_id AND r.id = c.reservation_id
			WHERE c.tenant_id = $1 AND c.id = $2`, ref.tenantID, ref.conversationID).
			Scan(&thread.ConversationID, &thread.PropertyName, &thread.ReservationStatus, &thread.CheckIn, &thread.CheckOut,
				&thread.Timezone, &thread.Channel)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTestLinkNotFound
		}
		if err != nil {
			return fmt.Errorf("workflow: load test thread: %w", err)
		}
		rows, err := tx.Query(ctx, `
			SELECT id, direction, author, body, language, status, created_at
			FROM messages
			WHERE tenant_id = $1 AND conversation_id = $2
			  AND (direction = 'inbound' OR (direction = 'outbound' AND status = 'sent'))
			ORDER BY created_at ASC, id ASC`, ref.tenantID, ref.conversationID)
		if err != nil {
			return fmt.Errorf("workflow: list test thread messages: %w", err)
		}
		defer rows.Close()
		thread.Messages = []TestThreadMessage{}
		for rows.Next() {
			var m TestThreadMessage
			if err := rows.Scan(&m.ID, &m.Direction, &m.Author, &m.Body, &m.Language, &m.Status, &m.CreatedAt); err != nil {
				return fmt.Errorf("workflow: scan test thread message: %w", err)
			}
			thread.Messages = append(thread.Messages, m)
		}
		return rows.Err()
	})
	if err != nil {
		return TestThread{}, err
	}
	return thread, nil
}

func (s *PGTestChatService) RevokeTestLink(ctx context.Context, tenantID, linkID, actorUserID uuid.UUID) error {
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE test_chat_links SET revoked_at = now()
			WHERE tenant_id = $1 AND id = $2 AND revoked_at IS NULL`, tenantID, linkID)
		if err != nil {
			return fmt.Errorf("workflow: revoke test link: %w", err)
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM test_chat_links WHERE tenant_id = $1 AND id = $2)`,
				tenantID, linkID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return fmt.Errorf("%w: test link %s", ErrNotFound, linkID)
			}
			return nil
		}
		return insertAudit(ctx, tx, tenantID, actorPtr(actorUserID), "testchat.link_revoked", linkID.String(), nil)
	})
}

func (s *PGTestChatService) ListTestLinks(ctx context.Context, tenantID, conversationID uuid.UUID) ([]TestLinkView, error) {
	var out []TestLinkView
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, conversation_id, reservation_id, expires_at, revoked_at, created_at
			FROM test_chat_links
			WHERE tenant_id = $1 AND conversation_id = $2
			ORDER BY created_at DESC, id DESC`, tenantID, conversationID)
		if err != nil {
			return fmt.Errorf("workflow: list test links: %w", err)
		}
		defer rows.Close()
		out = []TestLinkView{}
		for rows.Next() {
			var l TestLinkView
			if err := rows.Scan(&l.ID, &l.ConversationID, &l.ReservationID, &l.ExpiresAt, &l.RevokedAt, &l.CreatedAt); err != nil {
				return fmt.Errorf("workflow: scan test link: %w", err)
			}
			out = append(out, l)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
