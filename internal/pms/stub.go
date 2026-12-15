package pms

import (
	"context"
	"errors"
)

var ErrNotImplemented = errors.New("pms: not implemented (L2)")

type StubAdapter struct{ ProviderName string }

func (s *StubAdapter) Provider() string { return s.ProviderName }
func (s *StubAdapter) FetchProperties(context.Context, map[string]any) ([]PMSProperty, map[string]any, error) {
	return nil, nil, ErrNotImplemented
}
func (s *StubAdapter) FetchReservations(context.Context, map[string]any) ([]PMSReservation, map[string]any, error) {
	return nil, nil, ErrNotImplemented
}
func (s *StubAdapter) FetchGuests(context.Context, map[string]any) ([]PMSGuest, map[string]any, error) {
	return nil, nil, ErrNotImplemented
}
func (s *StubAdapter) FetchMessages(context.Context, map[string]any) ([]PMSMessage, map[string]any, error) {
	return nil, nil, ErrNotImplemented
}
func (s *StubAdapter) SendMessage(context.Context, SendMessageRequest) (SendMessageResponse, error) {
	return SendMessageResponse{}, ErrNotImplemented
}
func (s *StubAdapter) VerifyWebhook(context.Context, []byte, string, string) (bool, error) {
	return false, ErrNotImplemented
}
func (s *StubAdapter) ParseWebhook(context.Context, []byte) (WebhookEvent, error) {
	return WebhookEvent{}, ErrNotImplemented
}

type StubRegistry struct{}

func (StubRegistry) Get(string) (PMSAdapter, error) { return nil, ErrNotImplemented }

type StubCipher struct{}

func (StubCipher) Encrypt([]byte) ([]byte, error) { return nil, ErrNotImplemented }
func (StubCipher) Decrypt([]byte) ([]byte, error) { return nil, ErrNotImplemented }
