package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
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
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "signature") || strings.Contains(msg, "unauthorized") {
			writeText(w, http.StatusUnauthorized, "invalid signature\n")
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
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
