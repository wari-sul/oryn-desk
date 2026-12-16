package web

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRecoverMiddlewareLogsPanicSafely(t *testing.T) {
	var buf bytes.Buffer
	srv := &Server{logger: slog.New(slog.NewJSONHandler(&buf, nil))}
	h := srv.recoverMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("panic-marker")
	}))

	req := httptest.NewRequest("POST", "/inbox/abc?secret=query-marker", strings.NewReader("password=body-marker"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError || strings.TrimSpace(rec.Body.String()) != "internal error" {
		t.Fatalf("panic response = %d %q, want 500 internal error", rec.Code, rec.Body.String())
	}
	logged := buf.String()
	for _, want := range []string{`"panic":"panic-marker"`, `"method":"POST"`, `"path":"/inbox/abc"`, `"stack":"`} {
		if !strings.Contains(logged, want) {
			t.Fatalf("panic log missing %s: %s", want, logged)
		}
	}
	for _, leak := range []string{"query-marker", "body-marker", "password"} {
		if strings.Contains(logged, leak) {
			t.Fatalf("panic log leaked %q: %s", leak, logged)
		}
	}
}

func TestWriteInternalErrorLogsSafely(t *testing.T) {
	var buf bytes.Buffer
	srv := &Server{logger: slog.New(slog.NewJSONHandler(&buf, nil))}

	req := httptest.NewRequest("POST", "/login?token=query-marker", strings.NewReader("password=body-marker"))
	rec := httptest.NewRecorder()
	srv.writeInternalError(rec, req, "web: test failure", errors.New("db-marker"))

	if rec.Code != http.StatusInternalServerError || strings.TrimSpace(rec.Body.String()) != "internal error" {
		t.Fatalf("internal error response = %d %q", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "db-marker") {
		t.Fatalf("response echoed internal error: %q", rec.Body.String())
	}
	logged := buf.String()
	for _, want := range []string{`"msg":"web: test failure"`, `"method":"POST"`, `"path":"/login"`, `"err":"db-marker"`} {
		if !strings.Contains(logged, want) {
			t.Fatalf("internal error log missing %s: %s", want, logged)
		}
	}
	for _, leak := range []string{"query-marker", "body-marker", "password"} {
		if strings.Contains(logged, leak) {
			t.Fatalf("internal error log leaked %q: %s", leak, logged)
		}
	}
}
