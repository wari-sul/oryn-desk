package ai

import (
	"context"
	"errors"
)

var ErrNotImplemented = errors.New("ai: not implemented (L5)")

// StubEngine is the deterministic placeholder replaced by L5.
type StubEngine struct{}

func (StubEngine) RunTurn(context.Context, TurnRequest) (TurnResult, error) {
	return TurnResult{}, ErrNotImplemented
}
func (StubEngine) RunEval(context.Context, []EvalCase) ([]EvalResult, error) {
	return nil, ErrNotImplemented
}

// StubProvider is a deterministic fake for tests/CI (replaced/extended by L5).
type StubProvider struct{}

func (StubProvider) Complete(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
	content := ""
	if len(req.Messages) > 0 {
		content = "Thanks for your message. I will check and confirm shortly."
	}
	return CompletionResponse{Content: content, Model: req.Model}, nil
}
