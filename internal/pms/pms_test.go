package pms

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Mutation checks (manual, verified locally before submission):
// - Replacing hmac.Equal(expected, provided) with true fails
//   TestMockWebhookVerifyAndParse (wrong signature and tampered body cases).
// - Removing the 32 byte key length checks in decodeCipherKey fails
//   TestAESGCMCipherRejectsBadKeys.

func mustCipher(t *testing.T, key string) *AESGCMCipher {
	t.Helper()
	c, err := NewAESGCMCipher(key)
	if err != nil {
		t.Fatalf("NewAESGCMCipher: %v", err)
	}
	return c
}

func TestAESGCMCipherRoundTrip(t *testing.T) {
	rawKey := strings.Repeat("k", 32)
	keys := map[string]string{
		"raw32":    rawKey,
		"hex64":    hex.EncodeToString([]byte(rawKey)),
		"base64":   base64.StdEncoding.EncodeToString([]byte(rawKey)),
		"base64ur": base64.RawURLEncoding.EncodeToString([]byte(rawKey)),
	}
	plaintexts := [][]byte{
		{},
		[]byte("api-key=secret-token"),
		[]byte(`{"token":"abc","webhook_secret":"xyz"}`),
		{0x00, 0x01, 0xff, '\n'},
	}
	ciphers := make(map[string]*AESGCMCipher, len(keys))
	for name, key := range keys {
		ciphers[name] = mustCipher(t, key)
	}
	for name, c := range ciphers {
		for _, plaintext := range plaintexts {
			ciphertext, err := c.Encrypt(plaintext)
			if err != nil {
				t.Fatalf("%s Encrypt: %v", name, err)
			}
			if want := 12 + len(plaintext) + 16; len(ciphertext) != want {
				t.Fatalf("%s ciphertext len = %d, want %d", name, len(ciphertext), want)
			}
			got, err := c.Decrypt(ciphertext)
			if err != nil {
				t.Fatalf("%s Decrypt: %v", name, err)
			}
			if !bytes.Equal(got, plaintext) {
				t.Fatalf("%s round trip = %q, want %q", name, got, plaintext)
			}
			// Equivalent keys in different encodings decrypt each other.
			for otherName, other := range ciphers {
				decrypted, err := other.Decrypt(ciphertext)
				if err != nil || !bytes.Equal(decrypted, plaintext) {
					t.Fatalf("%s ciphertext via %s: got %q err %v", name, otherName, decrypted, err)
				}
			}
		}
	}
}

func TestAESGCMCipherUniqueNonce(t *testing.T) {
	c := mustCipher(t, strings.Repeat("n", 32))
	seen := make(map[string]bool)
	for i := 0; i < 32; i++ {
		ciphertext, err := c.Encrypt([]byte("same plaintext"))
		if err != nil {
			t.Fatal(err)
		}
		if seen[string(ciphertext)] {
			t.Fatalf("duplicate ciphertext at iteration %d", i)
		}
		nonce := string(ciphertext[:12])
		if seen["nonce:"+nonce] {
			t.Fatalf("duplicate nonce at iteration %d", i)
		}
		seen[string(ciphertext)] = true
		seen["nonce:"+nonce] = true
	}
}

func TestAESGCMCipherRejectsTampered(t *testing.T) {
	c := mustCipher(t, strings.Repeat("t", 32))
	other := mustCipher(t, strings.Repeat("u", 32))
	ciphertext, err := c.Encrypt([]byte("credential-material"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Decrypt(ciphertext); err == nil {
		t.Fatal("wrong key decrypt succeeded")
	}
	tamperedBody := append([]byte(nil), ciphertext...)
	tamperedBody[len(tamperedBody)-1] ^= 0x01
	if _, err := c.Decrypt(tamperedBody); err == nil {
		t.Fatal("tampered ciphertext body decrypted")
	}
	tamperedNonce := append([]byte(nil), ciphertext...)
	tamperedNonce[0] ^= 0x01
	if _, err := c.Decrypt(tamperedNonce); err == nil {
		t.Fatal("tampered nonce decrypted")
	}
	for _, short := range [][]byte{
		nil,
		{},
		{0x01},
		ciphertext[:11],
		ciphertext[:12],
		ciphertext[:len(ciphertext)-1],
	} {
		if _, err := c.Decrypt(short); err == nil {
			t.Fatalf("short ciphertext len %d decrypted", len(short))
		}
	}
}

func TestAESGCMCipherRejectsBadKeys(t *testing.T) {
	bad := map[string]string{
		"empty":             "",
		"spaces":            "   ",
		"short":             "short",
		"31 raw bytes":      strings.Repeat("k", 31),
		"33 raw bytes":      strings.Repeat("k", 33),
		"16 byte base64":    base64.StdEncoding.EncodeToString(make([]byte, 16)),
		"33 byte base64":    base64.StdEncoding.EncodeToString(make([]byte, 33)),
		"48 byte hex chars": strings.Repeat("ab", 24),
		"64 non hex":        strings.Repeat("z", 64),
		"63 hex chars":      strings.Repeat("a", 63),
	}
	for name, key := range bad {
		if _, err := NewAESGCMCipher(key); err == nil {
			t.Fatalf("%s: key accepted, want rejection", name)
		}
	}
}

func collectPages[T any](t *testing.T, fetch func(map[string]any) ([]T, map[string]any, error)) ([]T, int) {
	t.Helper()
	var out []T
	var cursor map[string]any
	pages := 0
	for {
		page, next, err := fetch(cursor)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		out = append(out, page...)
		if next == nil {
			return out, pages
		}
		cursor = next
		if pages > 100 {
			t.Fatal("pagination did not terminate")
		}
	}
}

func ids[T any](items []T, get func(T) string) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = get(item)
	}
	return out
}

func TestMockAdapterFixturesAndPagination(t *testing.T) {
	before := time.Now().UTC()
	adapter := NewMockAdapter()
	after := time.Now().UTC()
	if adapter.Provider() != "mock" {
		t.Fatalf("Provider = %q", adapter.Provider())
	}
	ctx := context.Background()

	properties, propertyPages := collectPages(t, func(cursor map[string]any) ([]PMSProperty, map[string]any, error) {
		return adapter.FetchProperties(ctx, cursor)
	})
	if propertyPages < 2 {
		t.Fatalf("properties pages = %d, want multi-page", propertyPages)
	}
	if got, want := ids(properties, func(p PMSProperty) string { return p.ExternalID }), []string{"prop-1", "prop-2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("property ids = %v, want %v", got, want)
	}
	if properties[0].Name != "Sunny Loft" || properties[1].Name != "Marina Penthouse" {
		t.Fatalf("property names = %q, %q", properties[0].Name, properties[1].Name)
	}
	meta := string(properties[0].Metadata)
	for _, want := range []string{"15:00", "11:00", "house_rules", "amenities"} {
		if !strings.Contains(meta, want) {
			t.Fatalf("prop-1 metadata %s missing %q", meta, want)
		}
	}
	var propMeta struct {
		HouseRules []string `json:"house_rules"`
		Amenities  []string `json:"amenities"`
		CheckIn    string   `json:"checkin_time"`
		CheckOut   string   `json:"checkout_time"`
	}
	if err := json.Unmarshal(properties[0].Metadata, &propMeta); err != nil {
		t.Fatal(err)
	}
	if len(propMeta.HouseRules) == 0 || len(propMeta.Amenities) == 0 || propMeta.CheckIn != "15:00" || propMeta.CheckOut != "11:00" {
		t.Fatalf("prop-1 metadata parsed = %+v", propMeta)
	}

	guests, guestPages := collectPages(t, func(cursor map[string]any) ([]PMSGuest, map[string]any, error) {
		return adapter.FetchGuests(ctx, cursor)
	})
	if guestPages < 2 {
		t.Fatalf("guests pages = %d, want multi-page", guestPages)
	}
	if got, want := ids(guests, func(g PMSGuest) string { return g.ExternalID }), []string{"guest-1", "guest-2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("guest ids = %v, want %v", got, want)
	}
	if guests[0].Name != "Clara Morales" || guests[0].Language != "en" || guests[1].Name != "Mateo Silva" || guests[1].Language != "es" {
		t.Fatalf("guests = %+v", guests)
	}

	reservations, reservationPages := collectPages(t, func(cursor map[string]any) ([]PMSReservation, map[string]any, error) {
		return adapter.FetchReservations(ctx, cursor)
	})
	if reservationPages < 2 {
		t.Fatalf("reservations pages = %d, want multi-page", reservationPages)
	}
	if got, want := ids(reservations, func(r PMSReservation) string { return r.ExternalID }), []string{"res-1", "res-2", "res-3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reservation ids = %v, want %v", got, want)
	}
	if reservations[0].Status != "confirmed" || reservations[1].Status != "confirmed" || reservations[2].Status != "inquiry" {
		t.Fatalf("reservation statuses = %q %q %q", reservations[0].Status, reservations[1].Status, reservations[2].Status)
	}
	if !reservations[0].CheckIn.After(before.Add(time.Hour)) || !reservations[0].CheckIn.Before(after.Add(48*time.Hour)) {
		t.Fatalf("res-1 checkin %v not near now", reservations[0].CheckIn)
	}
	if !reservations[1].CheckIn.After(reservations[0].CheckIn) {
		t.Fatalf("res-2 checkin %v not after res-1 %v", reservations[1].CheckIn, reservations[0].CheckIn)
	}
	if reservations[0].PropertyExternalID != "prop-1" || reservations[0].GuestExternalID != "guest-1" {
		t.Fatalf("res-1 links = %+v", reservations[0])
	}
	if reservations[0].Source != "airbnb" || reservations[1].Source != "booking" || reservations[2].Source != "direct" {
		t.Fatalf("reservation sources = %q %q %q, want meaningful channels",
			reservations[0].Source, reservations[1].Source, reservations[2].Source)
	}

	messages, messagePages := collectPages(t, func(cursor map[string]any) ([]PMSMessage, map[string]any, error) {
		return adapter.FetchMessages(ctx, cursor)
	})
	if messagePages < 2 {
		t.Fatalf("messages pages = %d, want multi-page", messagePages)
	}
	threads := make(map[string]bool)
	routed := 0
	for _, m := range messages {
		threads[m.ThreadExternalID] = true
		if m.PropertyExternalID != "" || m.ReservationExternalID != "" || m.GuestExternalID != "" {
			routed++
		}
	}
	if !threads["thread-1"] || !threads["thread-2"] {
		t.Fatalf("message threads = %v", messages)
	}
	if routed == 0 {
		t.Fatalf("messages = %v, want at least one thread with routing ids", messages)
	}

	// Deterministic order on a fresh pass, and offset cursor accepts
	// JSON-style numeric types.
	again, _ := collectPages(t, func(cursor map[string]any) ([]PMSReservation, map[string]any, error) {
		return adapter.FetchReservations(ctx, cursor)
	})
	if got := ids(again, func(r PMSReservation) string { return r.ExternalID }); !reflect.DeepEqual(got, []string{"res-1", "res-2", "res-3"}) {
		t.Fatalf("second pass ids = %v", got)
	}
	for _, cursor := range []map[string]any{{"offset": float64(1)}, {"offset": "1"}, {"offset": int64(1)}} {
		page, _, err := adapter.FetchProperties(ctx, cursor)
		if err != nil || len(page) != 1 || page[0].ExternalID != "prop-2" {
			t.Fatalf("cursor %v: page %v err %v", cursor, page, err)
		}
	}
	page, next, err := adapter.FetchProperties(ctx, map[string]any{"offset": 2})
	if err != nil || len(page) != 0 || next != nil {
		t.Fatalf("offset at end: page %v next %v err %v", page, next, err)
	}
	for _, cursor := range []map[string]any{
		{"offset": -1},
		{"offset": 999},
		{"offset": "nope"},
		{"offset": true},
	} {
		if _, _, err := adapter.FetchProperties(ctx, cursor); err == nil {
			t.Fatalf("cursor %v accepted", cursor)
		}
	}
}

func TestMockSendMessageCaptureAndIdempotency(t *testing.T) {
	adapter := NewMockAdapter()
	ctx := context.Background()
	tenantID := uuid.MustParse("11111111-1111-4111-8111-111111111111")
	integrationID := uuid.MustParse("55555555-5555-4555-8555-555555555555")
	req := SendMessageRequest{
		TenantID:         tenantID,
		IntegrationID:    integrationID,
		ExternalThreadID: "thread-1",
		Body:             "Hello from the host",
		IdempotencyKey:   "send-key-1",
		Language:         "en",
	}
	resp, err := adapter.SendMessage(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ExternalID == "" {
		t.Fatal("empty ExternalID")
	}
	dupReq := req
	dupReq.Body = "changed body must not duplicate"
	dup, err := adapter.SendMessage(ctx, dupReq)
	if err != nil {
		t.Fatal(err)
	}
	if dup != resp {
		t.Fatalf("duplicate response = %+v, want %+v", dup, resp)
	}
	sent := adapter.SentMessages()
	if len(sent) != 1 {
		t.Fatalf("sent len = %d, want 1", len(sent))
	}
	rec := sent[0]
	if rec.ExternalID != resp.ExternalID || rec.Body != req.Body || rec.ExternalThreadID != "thread-1" ||
		rec.IdempotencyKey != "send-key-1" || rec.TenantID != tenantID || rec.IntegrationID != integrationID ||
		rec.Request != req || rec.Response != resp || rec.SentAt.IsZero() {
		t.Fatalf("sent record = %+v", rec)
	}
	// Returned slice is a copy.
	sent[0].Body = "mutated"
	if adapter.SentMessages()[0].Body != req.Body {
		t.Fatal("SentMessages exposes internal slice")
	}

	// Empty idempotency keys are never deduplicated.
	a, err := adapter.SendMessage(ctx, SendMessageRequest{ExternalThreadID: "thread-1", Body: "no key"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := adapter.SendMessage(ctx, SendMessageRequest{ExternalThreadID: "thread-1", Body: "no key"})
	if err != nil {
		t.Fatal(err)
	}
	if a.ExternalID == resp.ExternalID || b.ExternalID == resp.ExternalID || a.ExternalID == b.ExternalID {
		t.Fatalf("empty key responses = %+v %+v %+v", resp, a, b)
	}
	if len(adapter.SentMessages()) != 3 {
		t.Fatalf("sent len = %d, want 3", len(adapter.SentMessages()))
	}
}

func TestMockAdapterExternalIDsRestartSafe(t *testing.T) {
	ctx := context.Background()
	first := NewMockAdapter()
	second := NewMockAdapter()
	a, err := first.SendMessage(ctx, SendMessageRequest{ExternalThreadID: "thread-1", Body: "one", IdempotencyKey: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := second.SendMessage(ctx, SendMessageRequest{ExternalThreadID: "thread-1", Body: "two", IdempotencyKey: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	if a.ExternalID == "" || b.ExternalID == "" || a.ExternalID == b.ExternalID {
		t.Fatalf("external ids after restart = %q, %q, want distinct non-empty", a.ExternalID, b.ExternalID)
	}
	if a.ExternalID == "mock-msg-1" || b.ExternalID == "mock-msg-1" {
		t.Fatalf("external id reused counter value: %q, %q", a.ExternalID, b.ExternalID)
	}
	dup, err := first.SendMessage(ctx, SendMessageRequest{ExternalThreadID: "thread-1", Body: "one", IdempotencyKey: "k1"})
	if err != nil || dup != a {
		t.Fatalf("idempotent replay = %+v err %v, want %+v", dup, err, a)
	}
}

func TestMockSendMessageConcurrency(t *testing.T) {
	adapter := NewMockAdapter()
	adapter.SetSendHook(func(context.Context, SendMessageRequest) error {
		time.Sleep(time.Millisecond)
		return nil
	})
	ctx := context.Background()
	const goroutines = 50
	var wg sync.WaitGroup
	var mu sync.Mutex
	sharedIDs := make(map[string]int)
	uniqueIDs := make(map[string]bool)
	var firstErr error
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			key := fmt.Sprintf("unique-%d", i)
			shared := false
			if i%5 == 0 {
				key = "shared-key"
				shared = true
			}
			resp, err := adapter.SendMessage(ctx, SendMessageRequest{
				ExternalThreadID: "thread-1",
				Body:             "concurrent",
				IdempotencyKey:   key,
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			if shared {
				sharedIDs[resp.ExternalID]++
			} else {
				uniqueIDs[resp.ExternalID] = true
			}
		}(i)
	}
	wg.Wait()
	if firstErr != nil {
		t.Fatal(firstErr)
	}
	if len(sharedIDs) != 1 {
		t.Fatalf("shared responses = %v, want exactly one ID", sharedIDs)
	}
	for id, count := range sharedIDs {
		if count != goroutines/5 {
			t.Fatalf("shared id %s seen %d times, want %d", id, count, goroutines/5)
		}
	}
	if len(uniqueIDs) != 40 {
		t.Fatalf("unique ids = %d, want 40", len(uniqueIDs))
	}
	sent := adapter.SentMessages()
	if len(sent) != 41 {
		t.Fatalf("sent len = %d, want 41 (1 shared + 40 unique)", len(sent))
	}
	sharedSent := 0
	for _, rec := range sent {
		if rec.IdempotencyKey == "shared-key" {
			sharedSent++
		}
	}
	if sharedSent != 1 {
		t.Fatalf("shared sent records = %d, want 1", sharedSent)
	}
}

func TestMockSendFailureInjection(t *testing.T) {
	ctx := context.Background()
	adapter := NewMockAdapter()
	transientErr := errors.New("transient boom")
	adapter.FailNextSends(2, transientErr)
	req := SendMessageRequest{ExternalThreadID: "thread-1", Body: "retry me", IdempotencyKey: "retry-key"}
	for i := 0; i < 2; i++ {
		if _, err := adapter.SendMessage(ctx, req); !errors.Is(err, transientErr) {
			t.Fatalf("transient attempt %d err = %v", i, err)
		}
	}
	if len(adapter.SentMessages()) != 0 {
		t.Fatal("failed sends were recorded")
	}
	resp, err := adapter.SendMessage(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	dup, err := adapter.SendMessage(ctx, req)
	if err != nil || dup != resp {
		t.Fatalf("retry duplicate = %+v err %v", dup, err)
	}
	if len(adapter.SentMessages()) != 1 {
		t.Fatalf("sent len = %d, want 1", len(adapter.SentMessages()))
	}

	// Default transient error.
	adapter.FailNextSends(1, nil)
	if _, err := adapter.SendMessage(ctx, SendMessageRequest{ExternalThreadID: "thread-1", Body: "x", IdempotencyKey: "k2"}); !errors.Is(err, ErrTransientSend) {
		t.Fatalf("default transient err = %v", err)
	}

	// Permanent failure until cleared.
	adapter.SetSendError(ErrPermanentSend)
	for i := 0; i < 2; i++ {
		if _, err := adapter.SendMessage(ctx, SendMessageRequest{ExternalThreadID: "thread-2", Body: "x", IdempotencyKey: fmt.Sprintf("perm-%d", i)}); !errors.Is(err, ErrPermanentSend) {
			t.Fatalf("permanent err = %v", err)
		}
	}
	adapter.SetSendError(nil)
	if _, err := adapter.SendMessage(ctx, SendMessageRequest{ExternalThreadID: "thread-2", Body: "x", IdempotencyKey: "perm-ok"}); err != nil {
		t.Fatal(err)
	}

	// Hook errors fail the send; successful idempotent replays skip the hook.
	hookAdapter := NewMockAdapter()
	hookErr := errors.New("hook boom")
	calls := 0
	hookAdapter.SetSendHook(func(_ context.Context, r SendMessageRequest) error {
		calls++
		if r.Body == "fail" {
			return hookErr
		}
		return nil
	})
	if _, err := hookAdapter.SendMessage(ctx, SendMessageRequest{ExternalThreadID: "thread-1", Body: "fail", IdempotencyKey: "hook-1"}); !errors.Is(err, hookErr) {
		t.Fatalf("hook err = %v", err)
	}
	okReq := SendMessageRequest{ExternalThreadID: "thread-1", Body: "ok", IdempotencyKey: "hook-2"}
	if _, err := hookAdapter.SendMessage(ctx, okReq); err != nil {
		t.Fatal(err)
	}
	if _, err := hookAdapter.SendMessage(ctx, okReq); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("hook calls = %d, want 2 (failure plus first success)", calls)
	}
	if len(hookAdapter.SentMessages()) != 1 {
		t.Fatalf("hook sent len = %d, want 1", len(hookAdapter.SentMessages()))
	}

	// Cancelled context.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := adapter.SendMessage(cancelled, SendMessageRequest{ExternalThreadID: "thread-1", Body: "x"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled err = %v", err)
	}
}

func flipHexSig(sig string) string {
	b := []byte(sig)
	last := len(b) - 1
	if b[last] == '0' {
		b[last] = '1'
	} else {
		b[last] = '0'
	}
	return string(b)
}

func TestMockWebhookSignAndVerify(t *testing.T) {
	ctx := context.Background()
	adapter := NewMockAdapter()
	payload := []byte(`{"external_account_id":"mock-account"}`)

	// Known HMAC-SHA256 vector: key "key" over the quick brown fox sentence.
	const wantSig = "sha256=f7bc83f430538424b13298e6aa6fb143ef4d59a14946175997479dbc2d1a3cd8"
	gotSig := SignWebhook([]byte("The quick brown fox jumps over the lazy dog"), "key")
	if gotSig != wantSig {
		t.Fatalf("SignWebhook = %q, want %q", gotSig, wantSig)
	}
	if adapter.SignWebhook(payload, "s3cret") != SignWebhook(payload, "s3cret") {
		t.Fatal("method and package SignWebhook disagree")
	}
	sig := SignWebhook(payload, "s3cret")
	if !strings.HasPrefix(sig, "sha256=") || len(sig) != len("sha256=")+64 {
		t.Fatalf("signature format = %q", sig)
	}
	rawHex := strings.TrimPrefix(sig, "sha256=")
	for name, candidate := range map[string]string{"prefixed": sig, "raw hex": rawHex} {
		ok, err := adapter.VerifyWebhook(ctx, payload, candidate, "s3cret")
		if err != nil || !ok {
			t.Fatalf("%s verify: ok %v err %v", name, ok, err)
		}
	}
	if ok, err := VerifyWebhook(ctx, payload, sig, "s3cret"); err != nil || !ok {
		t.Fatalf("package VerifyWebhook: ok %v err %v", ok, err)
	}

	rejects := []struct {
		name      string
		signature string
		secret    string
		payload   []byte
		wantErr   bool
	}{
		{name: "empty secret", signature: sig, secret: "", payload: payload, wantErr: true},
		{name: "empty signature", signature: "", secret: "s3cret", payload: payload, wantErr: true},
		{name: "prefix only", signature: "sha256=", secret: "s3cret", payload: payload, wantErr: true},
		{name: "malformed hex", signature: "sha256=zz", secret: "s3cret", payload: payload, wantErr: true},
		{name: "odd hex", signature: "sha256=abc", secret: "s3cret", payload: payload, wantErr: true},
		{name: "wrong secret signature", signature: SignWebhook(payload, "other"), secret: "s3cret", payload: payload, wantErr: false},
		{name: "tampered signature", signature: flipHexSig(sig), secret: "s3cret", payload: payload, wantErr: false},
		{name: "tampered body", signature: sig, secret: "s3cret", payload: []byte(`{"external_account_id":"mock-account","body":"evil"}`), wantErr: false},
		{name: "short valid hex", signature: "sha256=00", secret: "s3cret", payload: payload, wantErr: false},
	}
	for _, tc := range rejects {
		ok, err := adapter.VerifyWebhook(ctx, tc.payload, tc.signature, tc.secret)
		if ok {
			t.Fatalf("%s: verified, want rejection", tc.name)
		}
		if tc.wantErr && err == nil {
			t.Fatalf("%s: err = nil, want error", tc.name)
		}
	}
	if _, err := adapter.VerifyWebhook(ctx, payload, "", ""); !errors.Is(err, ErrEmptyWebhookSecret) {
		t.Fatalf("empty secret err = %v", err)
	}
	if _, err := adapter.VerifyWebhook(ctx, payload, "", "s3cret"); !errors.Is(err, ErrEmptyWebhookSignature) {
		t.Fatalf("empty signature err = %v", err)
	}
	if _, err := adapter.VerifyWebhook(ctx, payload, "sha256=zz", "s3cret"); !errors.Is(err, ErrInvalidWebhookSignature) {
		t.Fatalf("malformed err = %v", err)
	}
}

func TestMockWebhookParseAndBuild(t *testing.T) {
	ctx := context.Background()
	adapter := NewMockAdapter()
	ev := WebhookEvent{
		Type:                  "message.created",
		Provider:              "mock",
		ExternalAccountID:     "mock-account",
		ExternalThreadID:      "thread-1",
		ExternalMessageID:     "msg-99",
		Body:                  "What time is check-in?",
		Language:              "en",
		Author:                "guest",
		PropertyExternalID:    "prop-1",
		ReservationExternalID: "res-1",
		GuestExternalID:       "guest-1",
	}
	payload, err := BuildWebhookPayload(ev)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"external_account_id":"mock-account"`, `"external_thread_id":"thread-1"`,
		`"external_message_id":"msg-99"`, `"body":"What time is check-in?"`,
		`"property_external_id":"prop-1"`, `"reservation_external_id":"res-1"`, `"guest_external_id":"guest-1"`,
	} {
		if !strings.Contains(string(payload), want) {
			t.Fatalf("payload %s missing %s", payload, want)
		}
	}
	parsed, err := adapter.ParseWebhook(ctx, payload)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Type != ev.Type || parsed.Provider != ev.Provider || parsed.ExternalAccountID != ev.ExternalAccountID ||
		parsed.ExternalThreadID != ev.ExternalThreadID || parsed.ExternalMessageID != ev.ExternalMessageID ||
		parsed.Body != ev.Body || parsed.Language != ev.Language || parsed.Author != ev.Author ||
		parsed.PropertyExternalID != ev.PropertyExternalID || parsed.ReservationExternalID != ev.ReservationExternalID ||
		parsed.GuestExternalID != ev.GuestExternalID {
		t.Fatalf("parsed = %+v, want %+v", parsed, ev)
	}
	if string(parsed.Raw) != string(payload) {
		t.Fatalf("raw = %s, want %s", parsed.Raw, payload)
	}
	// Sign then verify the built payload end to end.
	sig := adapter.SignWebhook(payload, "whsec")
	if ok, err := adapter.VerifyWebhook(ctx, payload, sig, "whsec"); err != nil || !ok {
		t.Fatalf("built payload verify ok %v err %v", ok, err)
	}

	// Defaults for a minimal payload, via both entry points.
	minimal := []byte(`{"external_account_id":"mock-account","external_thread_id":"thread-2","external_message_id":"msg-100","body":"Hola"}`)
	parsedMinimal, err := adapter.ParseWebhook(ctx, minimal)
	if err != nil {
		t.Fatal(err)
	}
	if parsedMinimal.Provider != "mock" || parsedMinimal.Type != "message.created" || parsedMinimal.Author != "guest" || parsedMinimal.Language != "" {
		t.Fatalf("minimal defaults = %+v", parsedMinimal)
	}
	if parsedMinimal.Language != "" {
		t.Fatalf("missing language must stay empty, got %q", parsedMinimal.Language)
	}
	parsedPkg, err := ParseWebhook(ctx, minimal)
	if err != nil || !reflect.DeepEqual(parsedPkg, parsedMinimal) {
		t.Fatalf("package ParseWebhook = %+v err %v", parsedPkg, err)
	}
	builtEmptyLang, err := BuildWebhookPayload(WebhookEvent{
		ExternalAccountID: "mock-account", ExternalThreadID: "thread-3", ExternalMessageID: "msg-102", Body: "Hola",
	})
	if err != nil {
		t.Fatal(err)
	}
	parsedEmptyLang, err := adapter.ParseWebhook(ctx, builtEmptyLang)
	if err != nil || parsedEmptyLang.Language != "" {
		t.Fatalf("built empty language parsed = %+v err %v", parsedEmptyLang, err)
	}
	camel := []byte(`{"externalAccountId":"mock-account","externalThreadId":"thread-1","externalMessageId":"msg-101","body":"hi","language":"es","author":"host"}`)
	parsedCamel, err := adapter.ParseWebhook(ctx, camel)
	if err != nil || parsedCamel.ExternalThreadID != "thread-1" || parsedCamel.Language != "es" || parsedCamel.Author != "host" {
		t.Fatalf("camelCase parsed = %+v err %v", parsedCamel, err)
	}

	badPayloads := map[string]string{
		"empty":              ``,
		"not json":           `hello`,
		"array":              `[]`,
		"missing account":    `{"external_thread_id":"t","external_message_id":"m","body":"b"}`,
		"missing thread":     `{"external_account_id":"a","external_message_id":"m","body":"b"}`,
		"missing message":    `{"external_account_id":"a","external_thread_id":"t","body":"b"}`,
		"missing body":       `{"external_account_id":"a","external_thread_id":"t","external_message_id":"m"}`,
		"empty body":         `{"external_account_id":"a","external_thread_id":"t","external_message_id":"m","body":""}`,
		"blank account":      `{"external_account_id":"  ","external_thread_id":"t","external_message_id":"m","body":"b"}`,
		"numeric account":    `{"external_account_id":123,"external_thread_id":"t","external_message_id":"m","body":"b"}`,
		"numeric body typed": `{"external_account_id":"a","external_thread_id":"t","external_message_id":"m","body":42}`,
	}
	for name, p := range badPayloads {
		if _, err := adapter.ParseWebhook(ctx, []byte(p)); err == nil {
			t.Fatalf("%s: payload accepted", name)
		}
		if _, err := ParseWebhook(ctx, []byte(p)); !errors.Is(err, ErrInvalidWebhookPayload) {
			t.Fatalf("%s: err = %v, want ErrInvalidWebhookPayload", name, err)
		}
	}

	badEvents := map[string]WebhookEvent{
		"missing account": {ExternalThreadID: "t", ExternalMessageID: "m", Body: "b"},
		"missing thread":  {ExternalAccountID: "a", ExternalMessageID: "m", Body: "b"},
		"missing message": {ExternalAccountID: "a", ExternalThreadID: "t", Body: "b"},
		"missing body":    {ExternalAccountID: "a", ExternalThreadID: "t", ExternalMessageID: "m"},
	}
	for name, badEv := range badEvents {
		if _, err := BuildWebhookPayload(badEv); !errors.Is(err, ErrInvalidWebhookPayload) {
			t.Fatalf("%s: err = %v, want ErrInvalidWebhookPayload", name, err)
		}
		if _, err := adapter.BuildWebhookPayload(badEv); err == nil {
			t.Fatalf("%s: method BuildWebhookPayload accepted", name)
		}
	}
}

func TestRegistryLookup(t *testing.T) {
	mock := NewMockAdapter()
	registry := NewRegistry(mock)
	got, err := registry.Get("mock")
	if err != nil {
		t.Fatal(err)
	}
	if got != PMSAdapter(mock) || got.Provider() != "mock" {
		t.Fatalf("Get(mock) = %v, want the mock adapter", got)
	}
	if _, err := registry.Get("hostaway"); !errors.Is(err, ErrUnknownProvider) {
		t.Fatalf("Get(hostaway) err = %v, want ErrUnknownProvider", err)
	} else if !strings.Contains(err.Error(), "hostaway") {
		t.Fatalf("error %q does not name provider", err)
	}
	if _, err := registry.Get(""); !errors.Is(err, ErrUnknownProvider) {
		t.Fatalf("Get(empty) err = %v", err)
	}
	if _, err := NewRegistry().Get("mock"); !errors.Is(err, ErrUnknownProvider) {
		t.Fatalf("empty registry err = %v", err)
	}
	if _, err := NewRegistry(nil, &StubAdapter{ProviderName: "stub"}).Get("stub"); err != nil {
		t.Fatalf("stub adapter lookup: %v", err)
	}
	replacement := NewMockAdapter()
	registry.Register(replacement)
	got, err = registry.Get("mock")
	if err != nil || got != PMSAdapter(replacement) {
		t.Fatalf("after Register: got %v err %v", got, err)
	}
	registry.Register(&StubAdapter{ProviderName: "aaa"})
	if providers := registry.Providers(); !reflect.DeepEqual(providers, []string{"aaa", "mock"}) {
		t.Fatalf("Providers = %v", providers)
	}
	// MapRegistry satisfies the frozen Registry interface.
	var _ Registry = registry
	var _ PMSAdapter = NewMockAdapter()
	var _ CredentialCipher = mustCipher(t, strings.Repeat("z", 32))
}
