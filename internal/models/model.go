// Package models contains the transport-agnostic domain types shared by the
// gateway, provider adapters, billing engine, MCP registry and agent runtime.
package models

import "time"

// Provider identifies an upstream inference backend.
type Provider string

const (
	LocalOllama   Provider = "ollama"
	LocalVLLM     Provider = "vllm"
	LocalLlamaCPP Provider = "llamacpp"
	LocalLMStudio Provider = "lmstudio"
	LocalTabbyAPI Provider = "tabbyapi"

	CloudOpenAI     Provider = "openai"
	CloudAnthropic  Provider = "anthropic"
	CloudGoogle     Provider = "google"
	CloudNineRouter Provider = "nine_router"
)

// IsLocal reports whether the provider is a self-hosted runtime. Local
// providers are preferred by the router (local-first policy).
func (p Provider) IsLocal() bool {
	switch p {
	case LocalOllama, LocalVLLM, LocalLlamaCPP, LocalLMStudio, LocalTabbyAPI:
		return true
	default:
		return false
	}
}

// ToolCall is an LLM request to execute a tool.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type,omitempty"`
	Function FunctionCall `json:"function"`
}

// FunctionCall carries the tool name and JSON-encoded arguments.
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Message is one entry of a chat conversation.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	Name       string     `json:"name,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// Tool describes a callable function exposed to the LLM.
type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// ToolFunction is the JSON-schema definition of a tool.
type ToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

// Options are HeLLM-native request options.
type Options struct {
	MaxTokens         int      `json:"max_tokens,omitempty"`
	Temperature       *float64 `json:"temperature,omitempty"`
	EnableRAG         bool     `json:"enable_rag,omitempty"`
	EnableTools       bool     `json:"enable_tools,omitempty"`
	RAGTopK           int      `json:"rag_top_k,omitempty"`
	RAGScoreThreshold float64  `json:"rag_score_threshold,omitempty"`
}

// LLMRequest is the unified request accepted by every gateway endpoint.
type LLMRequest struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	Stream      bool      `json:"stream,omitempty"`
	WorkspaceID string    `json:"workspace_id,omitempty"`
	Options     Options   `json:"options,omitempty"`
	Tools       []Tool    `json:"tools,omitempty"`
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Temperature *float64  `json:"temperature,omitempty"`
	// RAG may be set at the top level by OpenAI-compatible clients.
	RAG *RAGOptions `json:"rag,omitempty"`
}

// RAGOptions controls retrieval augmentation for a chat request.
type RAGOptions struct {
	Enabled        bool    `json:"enabled"`
	TopK           int     `json:"top_k,omitempty"`
	ScoreThreshold float64 `json:"score_threshold,omitempty"`
}

// MaxOutputTokens returns the effective completion token cap.
func (r LLMRequest) MaxOutputTokens() int {
	if r.MaxTokens > 0 {
		return r.MaxTokens
	}
	if r.Options.MaxTokens > 0 {
		return r.Options.MaxTokens
	}
	return 1024
}

// EffectiveTemperature returns the configured sampling temperature.
func (r LLMRequest) EffectiveTemperature() float64 {
	if r.Temperature != nil {
		return *r.Temperature
	}
	if r.Options.Temperature != nil {
		return *r.Options.Temperature
	}
	return 0.7
}

// RAGEnabled reports whether retrieval should be injected for this request.
func (r LLMRequest) RAGEnabled() bool {
	if r.RAG != nil && r.RAG.Enabled {
		return true
	}
	return r.Options.EnableRAG
}

// Usage captures token accounting for one completion.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Add accumulates another usage record.
func (u *Usage) Add(other Usage) {
	u.PromptTokens += other.PromptTokens
	u.CompletionTokens += other.CompletionTokens
	u.TotalTokens += other.TotalTokens
}

// Choice is a single completion candidate.
type Choice struct {
	Index        int     `json:"index"`
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason,omitempty"`
}

// Citation references a RAG chunk used to ground a completion.
type Citation struct {
	DocumentID string  `json:"document_id"`
	Title      string  `json:"title"`
	Index      int     `json:"index"`
	Score      float64 `json:"score"`
}

// LLMResponse is the unified completion returned by providers.
type LLMResponse struct {
	ID        string     `json:"id"`
	Object    string     `json:"object,omitempty"`
	Created   int64      `json:"created"`
	Model     string     `json:"model"`
	Provider  Provider   `json:"provider,omitempty"`
	Choices   []Choice   `json:"choices"`
	Usage     Usage      `json:"usage"`
	Citations []Citation `json:"citations,omitempty"`
}

// StreamEvent is a single incremental event emitted while streaming.
type StreamEvent struct {
	Type         string    `json:"type"` // content_delta | tool_call_delta | usage | message_stop | error
	Delta        string    `json:"delta,omitempty"`
	ToolCall     *ToolCall `json:"tool_call,omitempty"`
	FinishReason string    `json:"finish_reason,omitempty"`
	Usage        *Usage    `json:"usage,omitempty"`
	Err          error     `json:"-"`
}

// ModelInfo describes a model available through the gateway.
type ModelInfo struct {
	ID       string   `json:"id"`
	Object   string   `json:"object"`
	OwnedBy  string   `json:"owned_by"`
	Provider Provider `json:"provider"`
	Local    bool     `json:"local"`
	Alias    string   `json:"alias,omitempty"`
}

// Error is a gateway error carrying both the HTTP status and the stable error
// code defined in the PRD API reference.
type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Err     error  `json:"-"`
}

func (e *Error) Error() string {
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}

func (e *Error) Unwrap() error { return e.Err }

// NewError builds a gateway error.
func NewError(status int, code, message string, err error) *Error {
	return &Error{Status: status, Code: code, Message: message, Err: err}
}

// Common error codes from PRD section 8.4.
var (
	ErrInvalidRequest      = func(err error) *Error { return NewError(400, "invalid_request", "request malformed", err) }
	ErrUnauthorized        = func(err error) *Error { return NewError(401, "unauthorized", "API key invalid", err) }
	ErrForbidden           = func(err error) *Error { return NewError(403, "forbidden", "access to resource denied", err) }
	ErrQuotaExceeded       = func(err error) *Error { return NewError(429, "quota_exceeded", "token quota exhausted", err) }
	ErrRateLimited         = func(err error) *Error { return NewError(429, "rate_limited", "rate limit exceeded", err) }
	ErrProviderUnavailable = func(err error) *Error {
		return NewError(503, "provider_unavailable", "all providers unavailable", err)
	}
	ErrProviderTimeout = func(err error) *Error { return NewError(504, "provider_timeout", "provider timed out", err) }
)

// AuditRecord is appended to the immutable audit log per request.
type AuditRecord struct {
	RequestID        string    `json:"request_id"`
	WorkspaceID      string    `json:"workspace_id"`
	Model            string    `json:"model"`
	Provider         string    `json:"provider"`
	Status           int       `json:"status"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	TotalTokens      int       `json:"total_tokens"`
	LatencyMS        int64     `json:"latency_ms"`
	Stream           bool      `json:"stream"`
	RAG              bool      `json:"rag"`
	Error            string    `json:"error,omitempty"`
	Timestamp        time.Time `json:"timestamp"`
}
