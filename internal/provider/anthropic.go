package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Herutriana44/HeLLM/internal/models"
)

// AnthropicProvider adapts the Anthropic Messages API.
type AnthropicProvider struct {
	baseURL string
	apiKey  string
	client  *http.Client
	models  []string
	headers map[string]string
}

// NewAnthropic builds an Anthropic provider.
func NewAnthropic(opts Options) *AnthropicProvider {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	base := strings.TrimRight(opts.BaseURL, "/")
	base = strings.TrimSuffix(base, "/v1")
	return &AnthropicProvider{
		baseURL: base,
		apiKey:  opts.APIKey,
		client:  &http.Client{Timeout: timeout},
		models:  opts.Models,
		headers: opts.Headers,
	}
}

func (p *AnthropicProvider) Name() models.Provider { return models.CloudAnthropic }

type anthropicRequest struct {
	Model       string             `json:"model"`
	System      string             `json:"system,omitempty"`
	Messages    []anthropicMessage `json:"messages"`
	MaxTokens   int                `json:"max_tokens"`
	Temperature float64            `json:"temperature,omitempty"`
	Stream      bool               `json:"stream,omitempty"`
	Tools       []anthropicTool    `json:"tools,omitempty"`
}

type anthropicMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type anthropicTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
}

type anthropicResponse struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Role    string `json:"role"`
	Model   string `json:"model"`
	Content []struct {
		Type  string          `json:"type"`
		Text  string          `json:"text"`
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	} `json:"content"`
	StopReason string `json:"stop_reason"`
	Usage      struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

func buildAnthropicRequest(req models.LLMRequest, stream bool) anthropicRequest {
	var system []string
	var msgs []anthropicMessage
	for _, m := range req.Messages {
		switch m.Role {
		case "system":
			system = append(system, m.Content)
		case "tool":
			msgs = append(msgs, anthropicMessage{Role: "user", Content: "Tool result (" + m.ToolCallID + "): " + m.Content})
		default:
			msgs = append(msgs, anthropicMessage{Role: m.Role, Content: m.Content})
		}
	}
	tools := make([]anthropicTool, 0, len(req.Tools))
	for _, t := range req.Tools {
		tools = append(tools, anthropicTool{Name: t.Function.Name, Description: t.Function.Description, InputSchema: t.Function.Parameters})
	}
	return anthropicRequest{
		Model:       req.Model,
		System:      strings.Join(system, "\n\n"),
		Messages:    msgs,
		MaxTokens:   req.MaxOutputTokens(),
		Temperature: req.EffectiveTemperature(),
		Stream:      stream,
		Tools:       tools,
	}
}

func (p *AnthropicProvider) do(ctx context.Context, body anthropicRequest) (*http.Response, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/v1/messages", bytes.NewReader(buf))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("anthropic-version", "2023-06-01")
	if p.apiKey != "" {
		httpReq.Header.Set("x-api-key", p.apiKey)
	}
	for k, v := range p.headers {
		httpReq.Header.Set(k, v)
	}
	return p.client.Do(httpReq)
}

func (p *AnthropicProvider) Chat(ctx context.Context, req models.LLMRequest) (*models.LLMResponse, error) {
	resp, err := p.do(ctx, buildAnthropicRequest(req, false))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("anthropic: upstream status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out anthropicResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("anthropic: decode response: %w", err)
	}
	msg := models.Message{Role: "assistant"}
	var texts []string
	for _, block := range out.Content {
		switch block.Type {
		case "text":
			texts = append(texts, block.Text)
		case "tool_use":
			args := "{}"
			if len(block.Input) > 0 {
				args = string(block.Input)
			}
			msg.ToolCalls = append(msg.ToolCalls, models.ToolCall{
				ID: block.ID, Type: "function",
				Function: models.FunctionCall{Name: block.Name, Arguments: args},
			})
		}
	}
	msg.Content = strings.Join(texts, "")
	finish := mapStopReason(out.StopReason)
	res := &models.LLMResponse{
		ID: out.ID, Object: "chat.completion", Created: time.Now().Unix(),
		Model: firstNonEmpty(out.Model, req.Model), Provider: models.CloudAnthropic,
		Choices: []models.Choice{{Index: 0, Message: msg, FinishReason: finish}},
		Usage: models.Usage{
			PromptTokens:     out.Usage.InputTokens,
			CompletionTokens: out.Usage.OutputTokens,
			TotalTokens:      out.Usage.InputTokens + out.Usage.OutputTokens,
		},
	}
	if res.Usage.TotalTokens == 0 {
		res.Usage = estimateUsage(req, res)
	}
	return res, nil
}

func mapStopReason(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence", "":
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	default:
		return reason
	}
}

func (p *AnthropicProvider) ChatStream(ctx context.Context, req models.LLMRequest) (<-chan models.StreamEvent, error) {
	resp, err := p.do(ctx, buildAnthropicRequest(req, true))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, fmt.Errorf("anthropic: upstream status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	out := make(chan models.StreamEvent, 32)
	go func() {
		defer close(out)
		defer resp.Body.Close()
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)
		var usage models.Usage
		var finish string
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			var ev struct {
				Type  string `json:"type"`
				Delta struct {
					Type       string `json:"type"`
					Text       string `json:"text"`
					StopReason string `json:"stop_reason"`
				} `json:"delta"`
				Usage struct {
					InputTokens  int `json:"input_tokens"`
					OutputTokens int `json:"output_tokens"`
				} `json:"usage"`
			}
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				continue
			}
			switch ev.Type {
			case "message_start":
				usage.PromptTokens = ev.Usage.InputTokens
			case "content_block_delta":
				if ev.Delta.Text != "" {
					out <- models.StreamEvent{Type: "content_delta", Delta: ev.Delta.Text}
				}
			case "message_delta":
				if ev.Usage.OutputTokens > 0 {
					usage.CompletionTokens = ev.Usage.OutputTokens
				}
				if ev.Delta.StopReason != "" {
					finish = mapStopReason(ev.Delta.StopReason)
				}
			case "error":
				out <- models.StreamEvent{Type: "error", Err: fmt.Errorf("anthropic: %s", data)}
			}
		}
		if err := scanner.Err(); err != nil {
			out <- models.StreamEvent{Type: "error", Err: err}
		}
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		if usage.TotalTokens > 0 {
			out <- models.StreamEvent{Type: "usage", Usage: &usage}
		}
		if finish == "" {
			finish = "stop"
		}
		out <- models.StreamEvent{Type: "message_stop", FinishReason: finish}
	}()
	return out, nil
}

func (p *AnthropicProvider) ListModels(ctx context.Context) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL+"/v1/models", nil)
	if err != nil {
		return p.models, err
	}
	req.Header.Set("anthropic-version", "2023-06-01")
	if p.apiKey != "" {
		req.Header.Set("x-api-key", p.apiKey)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return p.models, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return p.models, fmt.Errorf("anthropic models status %d", resp.StatusCode)
	}
	var doc struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return p.models, err
	}
	ids := make([]string, 0, len(doc.Data))
	for _, d := range doc.Data {
		ids = append(ids, d.ID)
	}
	if len(ids) == 0 {
		return p.models, nil
	}
	return ids, nil
}

func (p *AnthropicProvider) Health(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL+"/v1/models", nil)
	if err != nil {
		return err
	}
	req.Header.Set("anthropic-version", "2023-06-01")
	if p.apiKey != "" {
		req.Header.Set("x-api-key", p.apiKey)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return fmt.Errorf("anthropic health status %d", resp.StatusCode)
	}
	return nil
}
