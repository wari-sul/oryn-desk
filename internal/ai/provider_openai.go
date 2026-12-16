package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// OpenAIProvider calls any OpenAI-compatible chat completions endpoint.
type OpenAIProvider struct {
	baseURL         string
	apiKey          string
	model           string
	thinking        string
	reasoningEffort string
	client          *http.Client
}

// OpenAIProviderOptions configures the OpenAI-compatible provider.
type OpenAIProviderOptions struct {
	BaseURL         string
	APIKey          string
	Model           string
	Thinking        string
	ReasoningEffort string
	Client          *http.Client
}

func NewOpenAIProvider(baseURL, apiKey, model string, client *http.Client) *OpenAIProvider {
	return NewOpenAIProviderWithOptions(OpenAIProviderOptions{
		BaseURL: baseURL, APIKey: apiKey, Model: model, Client: client,
	})
}

func NewOpenAIProviderWithOptions(opts OpenAIProviderOptions) *OpenAIProvider {
	baseURL := strings.TrimSpace(opts.BaseURL)
	if baseURL == "" {
		baseURL = "https://api.deepseek.com"
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		model = "deepseek-flash"
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	return &OpenAIProvider{
		baseURL:         strings.TrimRight(baseURL, "/"),
		apiKey:          opts.APIKey,
		model:           model,
		thinking:        strings.ToLower(strings.TrimSpace(opts.Thinking)),
		reasoningEffort: strings.ToLower(strings.TrimSpace(opts.ReasoningEffort)),
		client:          client,
	}
}

type wireToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type wireMessage struct {
	Role             string         `json:"role"`
	Content          string         `json:"content,omitempty"`
	ReasoningContent string         `json:"reasoning_content,omitempty"`
	ToolCallID       string         `json:"tool_call_id,omitempty"`
	ToolCalls        []wireToolCall `json:"tool_calls,omitempty"`
}

type wireToolDef struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

type wireThinking struct {
	Type string `json:"type"`
}

type wireRequest struct {
	Model           string        `json:"model"`
	Messages        []wireMessage `json:"messages"`
	Tools           []wireToolDef `json:"tools,omitempty"`
	Stream          bool          `json:"stream"`
	Thinking        *wireThinking `json:"thinking,omitempty"`
	ReasoningEffort string        `json:"reasoning_effort,omitempty"`
}

type wireResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content          string         `json:"content"`
			ReasoningContent string         `json:"reasoning_content"`
			ToolCalls        []wireToolCall `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

func (p *OpenAIProvider) Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
	model := req.Model
	if model == "" {
		model = p.model
	}
	wire := wireRequest{Model: model, Stream: false}
	if p.thinking != "" {
		wire.Thinking = &wireThinking{Type: p.thinking}
	}
	if p.reasoningEffort != "" {
		wire.ReasoningEffort = p.reasoningEffort
	}
	for _, msg := range req.Messages {
		wm := wireMessage{
			Role:             msg.Role,
			Content:          msg.Content,
			ReasoningContent: msg.ReasoningContent,
			ToolCallID:       msg.ToolCallID,
		}
		for _, tc := range msg.ToolCalls {
			wm.ToolCalls = append(wm.ToolCalls, toWireToolCall(tc))
		}
		wire.Messages = append(wire.Messages, wm)
	}
	for _, tool := range req.Tools {
		var wt wireToolDef
		wt.Type = "function"
		wt.Function.Name = tool.Name
		wt.Function.Description = tool.Description
		wt.Function.Parameters = tool.Parameters
		wire.Tools = append(wire.Tools, wt)
	}
	body, err := json.Marshal(wire)
	if err != nil {
		return CompletionResponse{}, fmt.Errorf("ai: marshal completion request: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return CompletionResponse{}, fmt.Errorf("ai: build completion request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	resp, err := p.client.Do(httpReq)
	if err != nil {
		return CompletionResponse{}, fmt.Errorf("ai: completion request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return CompletionResponse{}, fmt.Errorf("ai: read completion response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return CompletionResponse{}, fmt.Errorf("ai: completion endpoint returned status %d", resp.StatusCode)
	}
	var parsed wireResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return CompletionResponse{}, fmt.Errorf("ai: decode completion response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return CompletionResponse{}, fmt.Errorf("ai: completion response contained no choices")
	}
	msg := parsed.Choices[0].Message
	out := CompletionResponse{
		Content:          msg.Content,
		ReasoningContent: msg.ReasoningContent,
		PromptTokens:     parsed.Usage.PromptTokens,
		CompletionTokens: parsed.Usage.CompletionTokens,
		Model:            parsed.Model,
	}
	if out.Model == "" {
		out.Model = model
	}
	for _, tc := range msg.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, ToolCall{
			ID:        tc.ID,
			Name:      tc.Function.Name,
			Arguments: json.RawMessage(tc.Function.Arguments),
		})
	}
	return out, nil
}

func toWireToolCall(tc ToolCall) wireToolCall {
	var wt wireToolCall
	wt.ID = tc.ID
	wt.Type = "function"
	wt.Function.Name = tc.Name
	wt.Function.Arguments = string(tc.Arguments)
	if wt.Function.Arguments == "" {
		wt.Function.Arguments = "{}"
	}
	return wt
}
