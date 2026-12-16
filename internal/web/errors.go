package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"

	"github.com/wari-sul/oryn-desk/internal/workflow"
)

func (s *Server) loggerOrDefault() *slog.Logger {
	if s != nil && s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

// logInternalError records only static operation context plus method and
// path. Request bodies, query strings, and form values are never logged.
// Guest link tokens live in the URL path, so the /t/ prefix is logged with
// the secret redacted.
func (s *Server) logInternalError(r *http.Request, op string, err error) {
	attrs := []any{"method", r.Method, "path", sanitizedPath(r.URL.Path)}
	if err != nil {
		attrs = append(attrs, "err", err)
	}
	s.loggerOrDefault().ErrorContext(r.Context(), op, attrs...)
}

func (s *Server) writeInternalError(w http.ResponseWriter, r *http.Request, op string, err error) {
	s.logInternalError(r, op, err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func (s *Server) logPanic(r *http.Request, value any) {
	s.loggerOrDefault().ErrorContext(r.Context(), "web: handler panic",
		"panic", fmt.Sprint(value),
		"stack", string(debug.Stack()),
		"method", r.Method,
		"path", sanitizedPath(r.URL.Path),
	)
}

// sanitizedPath redacts the guest link token: the token is a path segment
// secret, so it must never reach logs or metric labels.
func sanitizedPath(path string) string {
	if path == "/t" || path == "/t/" {
		return "/t/[redacted]"
	}
	if strings.HasPrefix(path, "/t/") {
		rest := strings.TrimPrefix(path, "/t/")
		if i := strings.Index(rest, "/"); i >= 0 {
			return "/t/[redacted]" + rest[i:]
		}
		return "/t/[redacted]"
	}
	return path
}

// writeActionError maps expected workflow sentinels to client statuses and
// logs everything else as an internal error without echoing its text.
func (s *Server) writeActionError(w http.ResponseWriter, r *http.Request, op string, err error) {
	switch {
	case errors.Is(err, workflow.ErrValidation):
		http.Error(w, "bad request", http.StatusBadRequest)
	case errors.Is(err, workflow.ErrNotFound), errors.Is(err, workflow.ErrConversationNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, workflow.ErrConflict):
		http.Error(w, "conflict", http.StatusConflict)
	default:
		s.writeInternalError(w, r, op, err)
	}
}
