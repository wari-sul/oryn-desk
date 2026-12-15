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
