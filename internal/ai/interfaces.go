package ai

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/wari-sul/oryn-desk/internal/knowledge"
)

// Frozen AI contract (L0). L5 replaces stub.go. The LLM never mutates state:
// tools are allowlisted functions executed by the engine under tenant scope.

type ChatMessage struct {
	Role             string     `json:"role"` // system|user|assistant|tool
	Content          string     `json:"content"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
}

type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type CompletionRequest struct {
	Model    string        `json:"model"`
	Messages []ChatMessage `json:"messages"`
	Tools    []ToolDef     `json:"tools,omitempty"`
}

type CompletionResponse struct {
	Content          string     `json:"content"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
	PromptTokens     int        `json:"prompt_tokens"`
	CompletionTokens int        `json:"completion_tokens"`
	Model            string     `json:"model"`
}

// Provider is an OpenAI-compatible chat completion client.
type Provider interface {
	Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error)
}

// GuardrailResult reports whether a draft may be sent as-is.
type GuardrailResult struct {
	Allowed            bool     `json:"allowed"`
	Violations         []string `json:"violations,omitempty"`
	Escalated          bool     `json:"escalated"`
	EscalationCategory string   `json:"escalation_category,omitempty"`
	Reason             string   `json:"reason,omitempty"`
}

type TurnRequest struct {
	TenantID         uuid.UUID
	ConversationID   uuid.UUID
	TriggerMessageID uuid.UUID
	GuestMessage     string
	GuestLanguage    string
	HostTone         string
	History          []ChatMessage
	Sandbox          bool
	Context          knowledge.PropertyContext
}

type TurnResult struct {
	DraftBody          string
	ToolCalls          []ToolCall
	Model              string
	Guardrail          GuardrailResult
	Escalated          bool
	EscalationCategory string
	DetectedTopics     []string
	HeldTopics         []string
	HoldTopic          string
	LatencyMs          int
	PromptTokens       int
	CompletionTokens   int
	Request            json.RawMessage
	Response           json.RawMessage
}

type EvalCase struct {
	Name            string
	GuestMessage    string
	Language        string
	WantEscalation  string
	WantContains    string
	WantNotContains string
}

type EvalResult struct {
	Case   EvalCase
	Passed bool
	Detail string
	Turn   TurnResult
}

// Engine runs one grounded AI turn and the offline eval suite.
type Engine interface {
	RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error)
	RunEval(ctx context.Context, cases []EvalCase) ([]EvalResult, error)
}
