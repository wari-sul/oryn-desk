package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"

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
func (s *Server) logInternalError(r *http.Request, op string, err error) {
	attrs := []any{"method", r.Method, "path", r.URL.Path}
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
		"path", r.URL.Path,
	)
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
