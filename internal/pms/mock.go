package pms

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	MockProvider   = "mock"
	MockAccountID  = "mock-account"
	mockPageSize   = 1
	mockAccountRef = MockAccountID
)

var (
	ErrTransientSend           = errors.New("pms: transient send failure")
	ErrPermanentSend           = errors.New("pms: permanent send failure")
	ErrEmptyWebhookSecret      = errors.New("pms: webhook secret is empty")
	ErrEmptyWebhookSignature   = errors.New("pms: webhook signature is empty")
	ErrInvalidWebhookSignature = errors.New("pms: invalid webhook signature")
	ErrInvalidWebhookPayload   = errors.New("pms: invalid webhook payload")
)

type SendHook func(ctx context.Context, req SendMessageRequest) error

type SentRecord struct {
	TenantID         uuid.UUID
	IntegrationID    uuid.UUID
	ExternalThreadID string
	ExternalID       string
	Body             string
	IdempotencyKey   string
	Language         string
	Request          SendMessageRequest
	Response         SendMessageResponse
	SentAt           time.Time
}

type MockAdapter struct {
	mu                 sync.Mutex
	properties         []PMSProperty
	guests             []PMSGuest
	reservations       []PMSReservation
	messages           []PMSMessage
	pageSize           int
	sent               []SentRecord
	byIdempotencyKey   map[string]SendMessageResponse
	transientRemaining int
	transientErr       error
	permanentErr       error
	hook               SendHook
}

var _ PMSAdapter = (*MockAdapter)(nil)

func NewMockAdapter() *MockAdapter {
	now := time.Now().UTC().Truncate(time.Second)
	return &MockAdapter{
		pageSize:         mockPageSize,
		byIdempotencyKey: make(map[string]SendMessageResponse),
		properties:       mockProperties(),
		guests:           mockGuests(),
		reservations:     mockReservations(now),
		messages:         mockMessages(now),
	}
}

func (m *MockAdapter) Provider() string { return MockProvider }

func mockProperties() []PMSProperty {
	return []PMSProperty{
		{
			ExternalID: "prop-1",
			Name:       "Sunny Loft",
			Address:    "1 Demo Street",
			Timezone:   "UTC",
			Metadata: mustRawJSON(map[string]any{
				"amenities":      []string{"wifi", "full kitchen", "washer", "workspace"},
				"bathrooms":      1,
				"bedrooms":       1,
				"check_in_time":  "15:00",
				"check_out_time": "11:00",
				"checkin_time":   "15:00",
				"checkout_time":  "11:00",
				"house_rules":    []string{"No smoking indoors", "Quiet hours 22:00-08:00"},
				"max_guests":     4,
				"property_type":  "loft",
				"wifi_name":      "DemoWifi",
			}),
		},
		{
			ExternalID: "prop-2",
			Name:       "Marina Penthouse",
			Address:    "2 Marina Walk",
			Timezone:   "UTC",
			Metadata: mustRawJSON(map[string]any{
				"amenities":      []string{"wifi", "pool", "terrace", "full kitchen"},
				"bathrooms":      2,
				"bedrooms":       3,
				"check_in_time":  "16:00",
				"check_out_time": "10:00",
				"checkin_time":   "16:00",
				"checkout_time":  "10:00",
				"house_rules":    []string{"No parties", "Quiet hours 22:00-08:00"},
				"max_guests":     6,
				"property_type":  "penthouse",
				"wifi_name":      "MarinaWifi",
			}),
		},
	}
}

func mockGuests() []PMSGuest {
	return []PMSGuest{
		{ExternalID: "guest-1", Name: "Clara Morales", Email: "clara.morales@example.com", Phone: "+1-555-0101", Language: "en"},
		{ExternalID: "guest-2", Name: "Mateo Silva", Email: "mateo.silva@example.com", Phone: "+1-555-0102", Language: "es"},
	}
}

func mockReservations(now time.Time) []PMSReservation {
	res := func(id, prop, guest, status, total, source string, inDays, outDays, guests int) PMSReservation {
		checkIn := now.Add(time.Duration(inDays) * 24 * time.Hour)
		checkOut := now.Add(time.Duration(outDays) * 24 * time.Hour)
		return PMSReservation{
			ExternalID:         id,
			PropertyExternalID: prop,
			GuestExternalID:    guest,
			Status:             status,
			CheckIn:            checkIn,
			CheckOut:           checkOut,
			Source:             source,
			TotalAmount:        total,
			Currency:           "USD",
			GuestCount:         guests,
			Raw: mustRawJSON(map[string]any{
				"external_id":  id,
				"property_id":  prop,
				"guest_id":     guest,
				"status":       status,
				"check_in":     checkIn.Format(time.RFC3339),
				"check_out":    checkOut.Format(time.RFC3339),
				"source":       source,
				"total_amount": total,
				"currency":     "USD",
				"guest_count":  guests,
				"account_id":   mockAccountRef,
			}),
		}
	}
	return []PMSReservation{
		res("res-1", "prop-1", "guest-1", "confirmed", "450.00", "airbnb", 1, 3, 2),
		res("res-2", "prop-2", "guest-2", "confirmed", "1200.00", "booking", 7, 10, 2),
		res("res-3", "prop-1", "guest-2", "inquiry", "675.00", "direct", 14, 17, 2),
	}
}

func mockMessages(now time.Time) []PMSMessage {
	return []PMSMessage{
		{ExternalID: "msg-1", ThreadExternalID: "thread-1", Direction: "inbound", Author: "guest", Body: "Hi, what time is check-in?", Language: "en", SentAt: now.Add(-3 * time.Hour), PropertyExternalID: "prop-1", ReservationExternalID: "res-1", GuestExternalID: "guest-1"},
		{ExternalID: "msg-2", ThreadExternalID: "thread-1", Direction: "outbound", Author: "host", Body: "Hi Clara, check-in is from 15:00. Let me know if you need anything else.", Language: "en", SentAt: now.Add(-2 * time.Hour), PropertyExternalID: "prop-1", ReservationExternalID: "res-1", GuestExternalID: "guest-1"},
		{ExternalID: "msg-3", ThreadExternalID: "thread-2", Direction: "inbound", Author: "guest", Body: "Hola, a que hora es el check-in?", Language: "es", SentAt: now.Add(-90 * time.Minute), PropertyExternalID: "prop-2", ReservationExternalID: "res-2", GuestExternalID: "guest-2"},
		{ExternalID: "msg-4", ThreadExternalID: "thread-2", Direction: "outbound", Author: "host", Body: "Hola Mateo, el check-in es a partir de las 16:00.", Language: "es", SentAt: now.Add(-30 * time.Minute), PropertyExternalID: "prop-2", ReservationExternalID: "res-2", GuestExternalID: "guest-2"},
	}
}

func mustRawJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

func (m *MockAdapter) effectivePageSize() int {
	if m.pageSize > 0 {
		return m.pageSize
	}
	return mockPageSize
}

func offsetFromCursor(cursor map[string]any) (int, error) {
	if len(cursor) == 0 {
		return 0, nil
	}
	raw, ok := cursor["offset"]
	if !ok {
		raw, ok = cursor["next_offset"]
	}
	if !ok {
		raw, ok = cursor["cursor"]
	}
	if !ok {
		return 0, nil
	}
	var offset int64
	switch v := raw.(type) {
	case nil:
		return 0, nil
	case int:
		offset = int64(v)
	case int32:
		offset = int64(v)
	case int64:
		offset = v
	case uint:
		offset = int64(v)
	case uint64:
		offset = int64(v)
	case float32:
		offset = int64(v)
	case float64:
		offset = int64(v)
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("pms: invalid cursor offset %q", v.String())
		}
		offset = n
	case string:
		if strings.TrimSpace(v) == "" {
			return 0, nil
		}
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("pms: invalid cursor offset %q", v)
		}
		offset = n
	default:
		return 0, fmt.Errorf("pms: unsupported cursor offset type %T", raw)
	}
	if offset < 0 {
		return 0, fmt.Errorf("pms: cursor offset %d is negative", offset)
	}
	return int(offset), nil
}

func paginate[T any](items []T, cursor map[string]any, pageSize int) ([]T, map[string]any, error) {
	offset, err := offsetFromCursor(cursor)
	if err != nil {
		return nil, nil, err
	}
	if offset > len(items) {
		return nil, nil, fmt.Errorf("pms: cursor offset %d out of range", offset)
	}
	if offset == len(items) {
		return []T{}, nil, nil
	}
	end := min(offset+pageSize, len(items))
	page := slices.Clone(items[offset:end])
	if end >= len(items) {
		return page, nil, nil
	}
	return page, map[string]any{"offset": end}, nil
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	if raw == nil {
		return nil
	}
	return slices.Clone(raw)
}

func (m *MockAdapter) FetchProperties(ctx context.Context, cursor map[string]any) ([]PMSProperty, map[string]any, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, nil, err
	}
	page, next, err := paginate(m.properties, cursor, m.effectivePageSize())
	if err != nil {
		return nil, nil, err
	}
	for i := range page {
		page[i].Metadata = cloneRaw(page[i].Metadata)
	}
	return page, next, nil
}

func (m *MockAdapter) FetchGuests(ctx context.Context, cursor map[string]any) ([]PMSGuest, map[string]any, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, nil, err
	}
	page, next, err := paginate(m.guests, cursor, m.effectivePageSize())
	if err != nil {
		return nil, nil, err
	}
	return page, next, nil
}

func (m *MockAdapter) FetchReservations(ctx context.Context, cursor map[string]any) ([]PMSReservation, map[string]any, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, nil, err
	}
	page, next, err := paginate(m.reservations, cursor, m.effectivePageSize())
	if err != nil {
		return nil, nil, err
	}
	for i := range page {
		page[i].Raw = cloneRaw(page[i].Raw)
	}
	return page, next, nil
}

func (m *MockAdapter) FetchMessages(ctx context.Context, cursor map[string]any) ([]PMSMessage, map[string]any, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, nil, err
	}
	page, next, err := paginate(m.messages, cursor, m.effectivePageSize())
	if err != nil {
		return nil, nil, err
	}
	return page, next, nil
}

// SetSendHook installs a hook run before a new send is recorded.
// A hook error fails the send and is not recorded.
func (m *MockAdapter) SetSendHook(hook SendHook) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hook = hook
}

// FailNextSends makes the next count new sends fail with err.
func (m *MockAdapter) FailNextSends(count int, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if count <= 0 {
		m.transientRemaining = 0
		m.transientErr = nil
		return
	}
	if err == nil {
		err = ErrTransientSend
	}
	m.transientRemaining = count
	m.transientErr = err
}

// SetSendError makes every new send fail with err until cleared with nil.
func (m *MockAdapter) SetSendError(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.permanentErr = err
}

func (m *MockAdapter) SendMessage(ctx context.Context, req SendMessageRequest) (SendMessageResponse, error) {
	if err := ctxErr(ctx); err != nil {
		return SendMessageResponse{}, err
	}
	m.mu.Lock()
	if m.byIdempotencyKey == nil {
		m.byIdempotencyKey = make(map[string]SendMessageResponse)
	}
	if req.IdempotencyKey != "" {
		if resp, ok := m.byIdempotencyKey[req.IdempotencyKey]; ok {
			m.mu.Unlock()
			return resp, nil
		}
	}
	hook := m.hook
	permanentErr := m.permanentErr
	if hook == nil && permanentErr == nil && m.transientRemaining > 0 {
		m.transientRemaining--
		transientErr := m.transientErr
		m.mu.Unlock()
		if transientErr == nil {
			transientErr = ErrTransientSend
		}
		return SendMessageResponse{}, transientErr
	}
	m.mu.Unlock()

	if hook != nil {
		if err := hook(ctx, req); err != nil {
			return SendMessageResponse{}, err
		}
	} else if permanentErr != nil {
		return SendMessageResponse{}, permanentErr
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.byIdempotencyKey == nil {
		m.byIdempotencyKey = make(map[string]SendMessageResponse)
	}
	if req.IdempotencyKey != "" {
		if resp, ok := m.byIdempotencyKey[req.IdempotencyKey]; ok {
			return resp, nil
		}
	}
	resp := SendMessageResponse{ExternalID: "mock-msg-" + uuid.NewString()}
	sentAt := time.Now().UTC()
	m.sent = append(m.sent, SentRecord{
		TenantID:         req.TenantID,
		IntegrationID:    req.IntegrationID,
		ExternalThreadID: req.ExternalThreadID,
		ExternalID:       resp.ExternalID,
		Body:             req.Body,
		IdempotencyKey:   req.IdempotencyKey,
		Language:         req.Language,
		Request:          req,
		Response:         resp,
		SentAt:           sentAt,
	})
	if req.IdempotencyKey != "" {
		m.byIdempotencyKey[req.IdempotencyKey] = resp
	}
	return resp, nil
}

func (m *MockAdapter) SentMessages() []SentRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.sent)
}

// SignWebhook returns "sha256=<hex>" HMAC-SHA256 of payload.
func SignWebhook(payload []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func (m *MockAdapter) SignWebhook(payload []byte, secret string) string {
	return SignWebhook(payload, secret)
}

func verifyWebhookSignature(payload []byte, signature, secret string) (bool, error) {
	if secret == "" {
		return false, ErrEmptyWebhookSecret
	}
	sig := strings.TrimSpace(signature)
	if sig == "" {
		return false, ErrEmptyWebhookSignature
	}
	if len(sig) >= len("sha256=") && strings.EqualFold(sig[:len("sha256=")], "sha256=") {
		sig = sig[len("sha256="):]
	}
	if sig == "" {
		return false, ErrEmptyWebhookSignature
	}
	provided, err := hex.DecodeString(sig)
	if err != nil {
		return false, fmt.Errorf("%w: malformed hex signature", ErrInvalidWebhookSignature)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	expected := mac.Sum(nil)
	return hmac.Equal(expected, provided), nil
}

func VerifyWebhook(ctx context.Context, payload []byte, signature, secret string) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	return verifyWebhookSignature(payload, signature, secret)
}

func (m *MockAdapter) VerifyWebhook(ctx context.Context, payload []byte, signature, secret string) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	return verifyWebhookSignature(payload, signature, secret)
}

func webhookStringField(fields map[string]json.RawMessage, keys ...string) (string, error) {
	for _, key := range keys {
		raw, ok := fields[key]
		if !ok {
			continue
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", fmt.Errorf("%w: field %q must be a string", ErrInvalidWebhookPayload, key)
		}
		if s != "" {
			return s, nil
		}
	}
	return "", nil
}

func requiredWebhookField(fields map[string]json.RawMessage, name string, keys ...string) (string, error) {
	v, err := webhookStringField(fields, keys...)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(v) == "" {
		return "", fmt.Errorf("%w: missing required field %q", ErrInvalidWebhookPayload, name)
	}
	return v, nil
}

func optionalWebhookField(fields map[string]json.RawMessage, fallback string, keys ...string) (string, error) {
	v, err := webhookStringField(fields, keys...)
	if err != nil {
		return "", err
	}
	if v == "" {
		return fallback, nil
	}
	return v, nil
}

func parseWebhookPayload(payload []byte) (WebhookEvent, error) {
	if len(strings.TrimSpace(string(payload))) == 0 {
		return WebhookEvent{}, fmt.Errorf("%w: empty payload", ErrInvalidWebhookPayload)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return WebhookEvent{}, fmt.Errorf("%w: invalid JSON", ErrInvalidWebhookPayload)
	}
	if fields == nil {
		return WebhookEvent{}, fmt.Errorf("%w: payload must be a JSON object", ErrInvalidWebhookPayload)
	}
	ev := WebhookEvent{Raw: slices.Clone(payload)}
	var err error
	if ev.ExternalAccountID, err = requiredWebhookField(fields, "external_account_id", "external_account_id", "externalAccountId", "ExternalAccountID", "account_id", "external_account"); err != nil {
		return WebhookEvent{}, err
	}
	if ev.ExternalThreadID, err = requiredWebhookField(fields, "external_thread_id", "external_thread_id", "externalThreadId", "ExternalThreadID", "thread_id", "external_thread"); err != nil {
		return WebhookEvent{}, err
	}
	if ev.ExternalMessageID, err = requiredWebhookField(fields, "external_message_id", "external_message_id", "externalMessageId", "ExternalMessageID", "message_id", "external_message"); err != nil {
		return WebhookEvent{}, err
	}
	if ev.Body, err = requiredWebhookField(fields, "body", "body", "Body", "message_body", "text", "message", "content"); err != nil {
		return WebhookEvent{}, err
	}
	if ev.Type, err = optionalWebhookField(fields, "message.created", "type", "Type", "event_type", "event"); err != nil {
		return WebhookEvent{}, err
	}
	if ev.Provider, err = optionalWebhookField(fields, MockProvider, "provider", "Provider"); err != nil {
		return WebhookEvent{}, err
	}
	if ev.Language, err = optionalWebhookField(fields, "", "language", "Language"); err != nil {
		return WebhookEvent{}, err
	}
	if ev.Author, err = optionalWebhookField(fields, "guest", "author", "Author"); err != nil {
		return WebhookEvent{}, err
	}
	if ev.PropertyExternalID, err = optionalWebhookField(fields, "", "property_external_id", "external_property_id", "property_id", "propertyId", "PropertyExternalID"); err != nil {
		return WebhookEvent{}, err
	}
	if ev.ReservationExternalID, err = optionalWebhookField(fields, "", "reservation_external_id", "external_reservation_id", "reservation_id", "reservationId", "ReservationExternalID"); err != nil {
		return WebhookEvent{}, err
	}
	if ev.GuestExternalID, err = optionalWebhookField(fields, "", "guest_external_id", "external_guest_id", "guest_id", "guestId", "GuestExternalID"); err != nil {
		return WebhookEvent{}, err
	}
	return ev, nil
}

func ParseWebhook(ctx context.Context, payload []byte) (WebhookEvent, error) {
	if err := ctxErr(ctx); err != nil {
		return WebhookEvent{}, err
	}
	return parseWebhookPayload(payload)
}

func (m *MockAdapter) ParseWebhook(ctx context.Context, payload []byte) (WebhookEvent, error) {
	if err := ctxErr(ctx); err != nil {
		return WebhookEvent{}, err
	}
	return parseWebhookPayload(payload)
}

type webhookWire struct {
	Type                  string `json:"type"`
	Provider              string `json:"provider"`
	ExternalAccountID     string `json:"external_account_id"`
	ExternalThreadID      string `json:"external_thread_id"`
	ExternalMessageID     string `json:"external_message_id"`
	Body                  string `json:"body"`
	Language              string `json:"language"`
	Author                string `json:"author"`
	PropertyExternalID    string `json:"property_external_id,omitempty"`
	ReservationExternalID string `json:"reservation_external_id,omitempty"`
	GuestExternalID       string `json:"guest_external_id,omitempty"`
}

func BuildWebhookPayload(ev WebhookEvent) ([]byte, error) {
	if strings.TrimSpace(ev.ExternalAccountID) == "" {
		return nil, fmt.Errorf("%w: missing required field %q", ErrInvalidWebhookPayload, "external_account_id")
	}
	if strings.TrimSpace(ev.ExternalThreadID) == "" {
		return nil, fmt.Errorf("%w: missing required field %q", ErrInvalidWebhookPayload, "external_thread_id")
	}
	if strings.TrimSpace(ev.ExternalMessageID) == "" {
		return nil, fmt.Errorf("%w: missing required field %q", ErrInvalidWebhookPayload, "external_message_id")
	}
	if strings.TrimSpace(ev.Body) == "" {
		return nil, fmt.Errorf("%w: missing required field %q", ErrInvalidWebhookPayload, "body")
	}
	wire := webhookWire{
		Type:                  ev.Type,
		Provider:              ev.Provider,
		ExternalAccountID:     ev.ExternalAccountID,
		ExternalThreadID:      ev.ExternalThreadID,
		ExternalMessageID:     ev.ExternalMessageID,
		Body:                  ev.Body,
		Language:              ev.Language,
		Author:                ev.Author,
		PropertyExternalID:    ev.PropertyExternalID,
		ReservationExternalID: ev.ReservationExternalID,
		GuestExternalID:       ev.GuestExternalID,
	}
	if wire.Type == "" {
		wire.Type = "message.created"
	}
	if wire.Provider == "" {
		wire.Provider = MockProvider
	}
	if wire.Author == "" {
		wire.Author = "guest"
	}
	return json.Marshal(wire)
}

func (m *MockAdapter) BuildWebhookPayload(ev WebhookEvent) ([]byte, error) {
	return BuildWebhookPayload(ev)
}
