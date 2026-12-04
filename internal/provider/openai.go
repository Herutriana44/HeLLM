package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Herutriana44/HeLLM/internal/models"
	"github.com/Herutriana44/HeLLM/internal/tokenizer"
)

// OpenAIProvider talks the OpenAI Chat Completions protocol. Ollama, vLLM,
// llama.cpp server, LM Studio, TabbyAPI and Google's OpenAI-compatible Gemini
// endpoint all speak this dialect.
type OpenAIProvider struct {
	name    models.Provider
	baseURL string
	apiKey  string
	headers map[string]string
	client  *http.Client
	models  []string
}

// NewOpenAI builds an OpenAI-compatible provider.
func NewOpenAI(opts Options) *OpenAIProvider {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	return &OpenAIProvider{
		name:    opts.Name,
		baseURL: strings.TrimRight(opts.BaseURL, "/"),
		apiKey:  opts.APIKey,
		headers: opts.Headers,
		client:  &http.Client{Timeout: timeout},
		models:  opts.Models,
	}
}

func (p *OpenAIProvider) Name() models.Provider { return p.name }

func (p *OpenAIProvider) newRequest(ctx context.Context, path string, body any) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	for k, v := range p.headers {
		req.Header.Set(k, v)
	}
	return p.client.Do(req)
}

type oaChatRequest struct {
	Model       string           `json:"model"`
	Messages    []models.Message `json:"messages"`
	Stream      bool             `json:"stream"`
	Temperature float64          `json:"temperature,omitempty"`
	MaxTokens   int              `json:"max_tokens,omitempty"`
	Tools       []models.Tool    `json:"tools,omitempty"`
}

type oaChatResponse struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	Model   string `json:"model"`
	Choices []struct {
		Index        int            `json:"index"`
		Message      models.Message `json:"message"`
		FinishReason string         `json:"finish_reason"`
	} `json:"choices"`
	Usage models.Usage `json:"usage"`
}

func (p *OpenAIProvider) Chat(ctx context.Context, req models.LLMRequest) (*models.LLMResponse, error) {
	body := oaChatRequest{
		Model:       req.Model,
		Messages:    req.Messages,
		Temperature: req.EffectiveTemperature(),
		MaxTokens:   req.MaxOutputTokens(),
		Tools:       req.Tools,
	}
	resp, err := p.newRequest(ctx, "/chat/completions", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("%s: upstream status %d: %s", p.name, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out oaChatResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%s: decode response: %w", p.name, err)
	}
	res := &models.LLMResponse{
		ID:       out.ID,
		Object:   "chat.completion",
		Created:  out.Created,
		Model:    firstNonEmpty(out.Model, req.Model),
		Provider: p.name,
		Usage:    out.Usage,
	}
	for _, c := range out.Choices {
		res.Choices = append(res.Choices, models.Choice{
			Index:        c.Index,
			Message:      c.Message,
			FinishReason: c.FinishReason,
		})
	}
	if res.Usage.TotalTokens == 0 {
		res.Usage = estimateUsage(req, res)
	}
	return res, nil
}

// estimateUsage is the fallback when an upstream runtime (e.g. some Ollama
// builds) does not return an OpenAI usage object.
func estimateUsage(req models.LLMRequest, res *models.LLMResponse) models.Usage {
	prompt := tokenizer.EstimateMessages(req.Messages)
	completion := 0
	for _, c := range res.Choices {
		completion += tokenizer.Estimate(c.Message.Content)
		for _, tc := range c.Message.ToolCalls {
			completion += tokenizer.Estimate(tc.Function.Arguments) + 4
		}
	}
	if completion == 0 {
		completion = 1
	}
	return models.Usage{PromptTokens: prompt, CompletionTokens: completion, TotalTokens: prompt + completion}
}

func (p *OpenAIProvider) ChatStream(ctx context.Context, req models.LLMRequest) (<-chan models.StreamEvent, error) {
	body := oaChatRequest{
		Model:       req.Model,
		Messages:    req.Messages,
		Stream:      true,
		Temperature: req.EffectiveTemperature(),
		MaxTokens:   req.MaxOutputTokens(),
		Tools:       req.Tools,
	}
	resp, err := p.newRequest(ctx, "/chat/completions", body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, fmt.Errorf("%s: upstream status %d: %s", p.name, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	out := make(chan models.StreamEvent, 32)
	go func() {
		defer close(out)
		defer resp.Body.Close()
		p.pipeStream(ctx, resp.Body, out)
	}()
	return out, nil
}

type oaStreamChunk struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *models.Usage `json:"usage"`
}

type partialToolCall struct {
	id, name, args string
}

func (p *OpenAIProvider) pipeStream(ctx context.Context, body io.Reader, out chan<- models.StreamEvent) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)
	acc := map[int]*partialToolCall{}
	var usage *models.Usage
	finish := ""
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			out <- models.StreamEvent{Type: "error", Err: ctx.Err()}
			return
		default:
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") || strings.HasPrefix(line, "event:") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var chunk oaStreamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Usage != nil {
			usage = chunk.Usage
		}
		for _, c := range chunk.Choices {
			if c.Delta.Content != "" {
				out <- models.StreamEvent{Type: "content_delta", Delta: c.Delta.Content}
			}
			for _, tc := range c.Delta.ToolCalls {
				cur := acc[tc.Index]
				if cur == nil {
					cur = &partialToolCall{}
					acc[tc.Index] = cur
				}
				if tc.ID != "" {
					cur.id = tc.ID
				}
				if tc.Type != "" && cur.id == "" {
					cur.id = fmt.Sprintf("call_%d", tc.Index)
				}
				cur.name += tc.Function.Name
				cur.args += tc.Function.Arguments
			}
			if c.FinishReason != nil && *c.FinishReason != "" {
				finish = *c.FinishReason
			}
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) {
		out <- models.StreamEvent{Type: "error", Err: err}
	}
	for _, idx := range sortedKeys(acc) {
		tc := acc[idx]
		if tc.name == "" {
			continue
		}
		id := tc.id
		if id == "" {
			id = "call_" + strconv.Itoa(idx)
		}
		out <- models.StreamEvent{Type: "tool_call", ToolCall: &models.ToolCall{
			ID: id, Type: "function",
			Function: models.FunctionCall{Name: tc.name, Arguments: tc.args},
		}}
	}
	if usage != nil {
		out <- models.StreamEvent{Type: "usage", Usage: usage}
	}
	if finish == "" {
		finish = "stop"
	}
	out <- models.StreamEvent{Type: "message_stop", FinishReason: finish}
}

func sortedKeys(m map[int]*partialToolCall) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

func (p *OpenAIProvider) ListModels(ctx context.Context) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL+"/models", nil)
	if err != nil {
		return nil, err
	}
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	for k, v := range p.headers {
		req.Header.Set(k, v)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return p.models, fmt.Errorf("models status %d", resp.StatusCode)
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

func (p *OpenAIProvider) Health(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL+"/models", nil)
	if err != nil {
		return err
	}
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	for k, v := range p.headers {
		req.Header.Set(k, v)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return fmt.Errorf("health status %d", resp.StatusCode)
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// compile-time assertions.
var (
	_ ChatProvider = (*OpenAIProvider)(nil)
	_ ChatProvider = (*AnthropicProvider)(nil)
)
