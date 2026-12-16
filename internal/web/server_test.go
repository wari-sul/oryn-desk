package web_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
}
