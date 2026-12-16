package web_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wari-sul/oryn-desk/internal/config"
	"github.com/wari-sul/oryn-desk/internal/web"
)

func TestHealthzAndLogin(t *testing.T) {
	srv, err := web.NewServer(web.Deps{Config: config.Config{MockPMSEnabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ok") {
		t.Fatalf("healthz = %d %q", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/login", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d", rec.Code)
	}
	for _, want := range []string{"Sign in", "hx-headers:inherited", "htmx:after:request", "tabler.min.css"} {
		if !strings.Contains(body, want) {
			t.Fatalf("login page missing %q", want)
		}
	}
	for _, want := range []string{
		`name="htmx-config"`,
		`"noSwap":[204,304,"4xx","5xx"]`,
		"htmx:before:request",
		"htmx:response:error",
		"htmx:error",
		"detail.ctx",
		"htmx:after:swap",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("layout missing HTMX 4 marker %q", want)
		}
	}
	for _, old := range []string{"htmx:beforeRequest", "htmx:responseError", "htmx:sendError", "detail.xhr", "detail.successful"} {
		if strings.Contains(body, old) {
			t.Fatalf("layout still contains HTMX 3 marker %q", old)
		}
	}

	// Metrics server renders Prometheus text.
	rec = httptest.NewRecorder()
	srv.MetricsServer("127.0.0.1:0").Handler.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "# TYPE") {
		t.Fatalf("metrics = %d %q", rec.Code, rec.Body.String()[:min(200, len(rec.Body.String()))])
	}

	// Unauthenticated home redirects to login.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("home unauth = %d, want 303", rec.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	srv, err := web.NewServer(web.Deps{Config: config.Config{MockPMSEnabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	want := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "strict-origin-when-cross-origin",
		"Permissions-Policy":     "camera=(), microphone=(), geolocation=(), payment=()",
	}
	check := func(name string, rec *httptest.ResponseRecorder) {
		t.Helper()
		for k, v := range want {
			if got := rec.Header().Get(k); got != v {
				t.Fatalf("%s: %s = %q, want %q (status %d)", name, k, got, v, rec.Code)
			}
		}
		csp := rec.Header().Get("Content-Security-Policy")
		for _, frag := range []string{"default-src 'self'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'none'", "form-action 'self'"} {
			if !strings.Contains(csp, frag) {
				t.Fatalf("%s: CSP %q missing %q", name, csp, frag)
			}
		}
		if strings.Contains(csp, "https:") || strings.Contains(csp, "http:") {
			t.Fatalf("%s: CSP %q allows external origins", name, csp)
		}
	}

	for _, tc := range []struct {
		name string
		path string
		code int
	}{
		{"healthz", "/healthz", http.StatusOK},
		{"login page", "/login", http.StatusOK},
		{"home redirect", "/", http.StatusSeeOther},
		{"not found", "/no-such-page", http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", tc.path, nil))
		if rec.Code != tc.code {
			t.Fatalf("%s = %d, want %d", tc.name, rec.Code, tc.code)
		}
		check(tc.name, rec)
	}

	// Metrics server is unaffected: still serves, without the web headers.
	rec := httptest.NewRecorder()
	srv.MetricsServer("127.0.0.1:0").Handler.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "# TYPE") {
		t.Fatalf("metrics = %d %q", rec.Code, rec.Body.String()[:min(200, len(rec.Body.String()))])
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "" {
		t.Fatalf("metrics unexpectedly carries web security headers: %q", got)
	}

	// Dynamic responses are no-store; static assets are not.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/login", nil))
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("login Cache-Control = %q, want no-store", got)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("home Cache-Control = %q, want no-store", got)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/static/tabler.min.css", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("static = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got == "no-store" {
		t.Fatalf("static Cache-Control = %q, want cacheable default", got)
	}

	// Metrics server carries production timeouts.
	ms := srv.MetricsServer("127.0.0.1:0")
	if ms.ReadHeaderTimeout == 0 || ms.ReadTimeout == 0 || ms.WriteTimeout == 0 || ms.IdleTimeout == 0 {
		t.Fatalf("metrics timeouts not configured: %+v", ms)
	}
}

func loginRequest(email, password string) *http.Request {
	form := url.Values{"email": {email}, "password": {password}}
	req := httptest.NewRequest("POST", "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

func TestLoginRateLimitAndBodyLimit(t *testing.T) {
	srv, err := web.NewServer(web.Deps{
		Config: config.Config{MockPMSEnabled: true},
		Auth:   &mockAuth{fail: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Ten failures for one email are rendered as invalid-credential
	// pages; the eleventh is rate limited before any auth attempt.
	for i := 0; i < 10; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, loginRequest("victim@example.com", "wrong"))
		if rec.Code != http.StatusOK {
			t.Fatalf("attempt %d = %d, want 200 invalid page", i+1, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, loginRequest("victim@example.com", "wrong"))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt 11 = %d, want 429 body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatalf("429 missing Retry-After")
	}

	// A different email from the same IP is not blocked by that bucket.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, loginRequest("other@example.com", "wrong"))
	if rec.Code != http.StatusOK {
		t.Fatalf("other email = %d, want 200", rec.Code)
	}

	// Oversized login bodies are rejected before auth.
	big := url.Values{"email": {"a@example.com"}, "password": {strings.Repeat("x", 70<<10)}}
	req := httptest.NewRequest("POST", "/login", strings.NewReader(big.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized login = %d, want 413", rec.Code)
	}
}

func TestLoginConcurrencyBound(t *testing.T) {
	block := make(chan struct{})
	entered := make(chan struct{}, 16)
	srv, err := web.NewServer(web.Deps{
		Config: config.Config{MockPMSEnabled: true},
		Auth:   &mockAuth{block: block, entered: entered},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	var wg sync.WaitGroup
	codes := make(chan int, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, loginRequest("hammer@example.com", "pw"))
			codes <- rec.Code
		}()
	}
	for i := 0; i < 4; i++ {
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatalf("only %d logins entered, want 4 in flight", i)
		}
	}

	// With all slots busy, the next attempt fails fast instead of
	// queueing more Argon2id work.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, loginRequest("hammer@example.com", "pw"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("saturated login = %d, want 503 body=%s", rec.Code, rec.Body.String())
	}

	close(block)
	wg.Wait()
	close(codes)
	for code := range codes {
		if code != http.StatusSeeOther {
			t.Fatalf("in-flight login = %d, want 303 after release", code)
		}
	}

	// Normal login still works on a fresh server.
	srv2, err := web.NewServer(web.Deps{
		Config: config.Config{MockPMSEnabled: true},
		Auth:   &mockAuth{},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	srv2.Handler().ServeHTTP(rec, loginRequest("owner@example.com", "pw"))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("normal login = %d loc=%q, want 303 /", rec.Code, rec.Header().Get("Location"))
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "oryn_desk_session" {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value == "" {
		t.Fatalf("normal login set no session cookie")
	}
}

func TestVendoredHTMX4Events(t *testing.T) {
	srv, err := web.NewServer(web.Deps{Config: config.Config{MockPMSEnabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/static/htmx.min.js", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("htmx static = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"htmx:before:request", "htmx:response:error", "htmx:error", "htmx:after:request", "htmx:after:swap", "noSwap"} {
		if !strings.Contains(body, want) {
			t.Fatalf("vendored htmx missing %q", want)
		}
	}
}
