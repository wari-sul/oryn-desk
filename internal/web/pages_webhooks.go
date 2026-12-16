package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/wari-sul/oryn-desk/internal/pms"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

type webhookResponse struct {
	MessageID      string `json:"message_id"`
	ConversationID string `json:"conversation_id"`
	Duplicate      bool   `json:"duplicate"`
}

// handleMockWebhook is the L7 webhook route handler. The stub in stub.go keeps the name mockWebhook for the scaffold mux.
func (s *Server) handleMockWebhook(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.MockPMSEnabled {
		writeText(w, http.StatusNotFound, "not found\n")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 10<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	sig := r.Header.Get("X-ORYN-Signature")
	if sig == "" {
		sig = r.Header.Get("X-Oryn-Signature")
	}
	result, err := s.messaging.HandleWebhook(r.Context(), "mock", sig, body)
	if err != nil {
		s.writeWebhookError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(webhookResponse{
		MessageID:      result.MessageID.String(),
		ConversationID: result.ConversationID.String(),
		Duplicate:      result.Duplicate,
	})
}

// writeWebhookError maps sentinel errors to client statuses without
// echoing payloads. Unknown and inactive integrations share one 404
// response so the endpoint does not reveal which accounts exist.
func (s *Server) writeWebhookError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, pms.ErrInvalidWebhookPayload):
		http.Error(w, "invalid payload", http.StatusBadRequest)
	case errors.Is(err, workflow.ErrInvalidSignature),
		errors.Is(err, pms.ErrInvalidWebhookSignature),
		errors.Is(err, pms.ErrEmptyWebhookSignature):
		http.Error(w, "invalid signature", http.StatusUnauthorized)
	case errors.Is(err, workflow.ErrIntegrationNotFound),
		errors.Is(err, workflow.ErrIntegrationInactive),
		errors.Is(err, pms.ErrUnknownProvider):
		writeText(w, http.StatusNotFound, "not found\n")
	default:
		s.writeInternalError(w, r, "web: mock pms webhook", err)
	}
}
