package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Herutriana44/HeLLM/internal/auth"
	"github.com/Herutriana44/HeLLM/internal/models"
	"github.com/Herutriana44/HeLLM/internal/tokenizer"
	"github.com/Herutriana44/HeLLM/internal/utils"
)

func (s *Server) handleOpenAIChat(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	if ws == nil {
		writeError(w, r, models.ErrUnauthorized(nil))
		return
	}
	var req models.LLMRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, r, models.ErrInvalidRequest(err))
		return
	}
	if req.WorkspaceID != "" && req.WorkspaceID != ws.ID {
		writeError(w, r, models.ErrForbidden(nil))
		return
	}
	if req.Model == "" {
		req.Model = "fast"
	}
	start := time.Now()
	p, reserved, err := s.prepareAndReserve(r.Context(), ws, req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if req.Stream {
		s.streamOpenAI(r.Context(), w, ws, p, reserved, start)
		return
	}

	resp, err := s.service.Execute(r.Context(), p, ws.ID, 5)
	if err != nil {
		s.billing.Release(ws.ID, reserved)
		s.auditFailure(ws.ID, p, start, false, err)
		writeError(w, r, err)
		return
	}
	usage := normalizedUsage(resp, p)
	s.settleAndAudit(ws.ID, p, reserved, usage, start, false, http.StatusOK, "")
	writeJSON(w, http.StatusOK, toOpenAIResponse(resp))
}

func (s *Server) streamOpenAI(ctx context.Context, w http.ResponseWriter, ws *auth.Workspace, p *Prepared, reserved int64, start time.Time) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	created := time.Now().Unix()
	id := fmt.Sprintf("chatcmpl_%d", time.Now().UnixNano())
	model := p.UpstreamModel

	// Streaming with tool calling is executed first, then replayed as deltas.
	if len(p.Request.Tools) > 0 || p.Request.Options.EnableTools {
		resp, err := s.service.Execute(ctx, p, ws.ID, 5)
		if err != nil {
			s.billing.Release(ws.ID, reserved)
			s.auditFailure(ws.ID, p, start, true, err)
			writeError(w, nil, err)
			return
		}
		sse, err := newSSE(w)
		if err != nil {
			s.billing.Release(ws.ID, reserved)
			writeError(w, nil, err)
			return
		}
		content := ""
		if len(resp.Choices) > 0 {
			content = resp.Choices[0].Message.Content
		}
		_ = sse.send(openAIChunk(id, model, created, map[string]any{"role": "assistant", "content": content}, nil))
		usage := normalizedUsage(resp, p)
		_ = sse.send(openAIUsageChunk(id, model, created, usage))
		_ = sse.send(openAIChunk(id, model, created, map[string]any{}, "stop"))
		sse.done()
		s.settleAndAudit(ws.ID, p, reserved, usage, start, true, http.StatusOK, "")
		return
	}

	stream, err := p.Backend.Provider.ChatStream(ctx, p.Request)
	if err != nil {
		s.billing.Release(ws.ID, reserved)
		s.auditFailure(ws.ID, p, start, true, err)
		writeError(w, nil, providerError(err))
		return
	}
	sse, err := newSSE(w)
	if err != nil {
		s.billing.Release(ws.ID, reserved)
		writeError(w, nil, err)
		return
	}
	var completion strings.Builder
	var usage models.Usage
	finish := "stop"
	for ev := range stream {
		switch ev.Type {
		case "content_delta":
			completion.WriteString(ev.Delta)
			_ = sse.send(openAIChunk(id, model, created, map[string]any{"content": ev.Delta}, nil))
		case "tool_call":
			if ev.ToolCall != nil {
				_ = sse.send(openAIChunk(id, model, created, map[string]any{
					"tool_calls": []any{map[string]any{
						"index": 0, "id": ev.ToolCall.ID, "type": "function",
						"function": map[string]any{"name": ev.ToolCall.Function.Name, "arguments": ev.ToolCall.Function.Arguments},
					}},
				}, nil))
			}
		case "usage":
			if ev.Usage != nil {
				usage = *ev.Usage
			}
		case "message_stop":
			if ev.FinishReason != "" {
				finish = ev.FinishReason
			}
		case "error":
			_ = sse.send(map[string]any{"error": map[string]any{"message": ev.Err.Error(), "code": "provider_stream_error"}})
		}
	}
	if usage.TotalTokens == 0 {
		usage = models.Usage{
			PromptTokens:     int(p.PromptEstimate),
			CompletionTokens: maxInt(tokenizer.Estimate(completion.String()), 1),
		}
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	_ = sse.send(openAIUsageChunk(id, model, created, usage))
	_ = sse.send(openAIChunk(id, model, created, map[string]any{}, finish))
	sse.done()
	s.settleAndAudit(ws.ID, p, reserved, usage, start, true, http.StatusOK, "")
}

// ---------------------------------------------------------------- Anthropic

type anthropicIn struct {
	Model    string `json:"model"`
	System   string `json:"system"`
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
	MaxTokens   int      `json:"max_tokens"`
	Temperature *float64 `json:"temperature"`
	Stream      bool     `json:"stream"`
	WorkspaceID string   `json:"workspace_id,omitempty"`
	Tools       []struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		InputSchema map[string]any `json:"input_schema"`
	} `json:"tools"`
}

func (a anthropicIn) toRequest() models.LLMRequest {
	req := models.LLMRequest{
		Model: a.Model, Stream: a.Stream, WorkspaceID: a.WorkspaceID,
		MaxTokens: a.MaxTokens, Temperature: a.Temperature,
	}
	if a.System != "" {
		req.Messages = append(req.Messages, models.Message{Role: "system", Content: a.System})
	}
	for _, m := range a.Messages {
		req.Messages = append(req.Messages, models.Message{Role: m.Role, Content: m.Content})
	}
	for _, t := range a.Tools {
		req.Tools = append(req.Tools, models.Tool{
			Type:     "function",
			Function: models.ToolFunction{Name: t.Name, Description: t.Description, Parameters: t.InputSchema},
		})
	}
	return req
}

func (s *Server) handleAnthropicMessages(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	var in anthropicIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, r, models.ErrInvalidRequest(err))
		return
	}
	req := in.toRequest()
	if req.Model == "" {
		req.Model = "fast"
	}
	start := time.Now()
	p, reserved, err := s.prepareAndReserve(r.Context(), ws, req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if in.Stream {
		s.streamAnthropic(r.Context(), w, ws, p, reserved, start)
		return
	}
	resp, err := s.service.Execute(r.Context(), p, ws.ID, 5)
	if err != nil {
		s.billing.Release(ws.ID, reserved)
		s.auditFailure(ws.ID, p, start, false, err)
		writeError(w, r, err)
		return
	}
	usage := normalizedUsage(resp, p)
	s.settleAndAudit(ws.ID, p, reserved, usage, start, false, http.StatusOK, "")
	writeJSON(w, http.StatusOK, toAnthropicResponse(resp))
}

func (s *Server) streamAnthropic(ctx context.Context, w http.ResponseWriter, ws *auth.Workspace, p *Prepared, reserved int64, start time.Time) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sse, err := newSSE(w)
	if err != nil {
		s.billing.Release(ws.ID, reserved)
		writeError(w, nil, err)
		return
	}
	msgID := fmt.Sprintf("msg_%d", time.Now().UnixNano())
	usage := models.Usage{PromptTokens: int(p.PromptEstimate)}
	finish := "stop"

	emitFull := func(resp *models.LLMResponse) {
		msg := models.Message{}
		if len(resp.Choices) > 0 {
			msg = resp.Choices[0].Message
		}
		_ = sse.event("message_start", map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id": msgID, "type": "message", "role": "assistant", "model": p.UpstreamModel,
				"content": []any{}, "stop_reason": nil,
				"usage": map[string]any{"input_tokens": p.PromptEstimate, "output_tokens": 0},
			},
		})
		if msg.Content != "" {
			_ = sse.event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
			_ = sse.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": msg.Content}})
			_ = sse.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		}
		_ = sse.event("message_delta", map[string]any{
			"type":  "message_delta",
			"delta": map[string]any{"stop_reason": anthropicStop(respFinish(resp)), "stop_sequence": nil},
			"usage": map[string]any{"output_tokens": resp.Usage.CompletionTokens},
		})
		_ = sse.event("message_stop", map[string]any{"type": "message_stop"})
		u := normalizedUsage(resp, p)
		s.settleAndAudit(ws.ID, p, reserved, u, start, true, http.StatusOK, "")
	}

	if len(p.Request.Tools) > 0 || p.Request.Options.EnableTools {
		resp, err := s.service.Execute(ctx, p, ws.ID, 5)
		if err != nil {
			s.billing.Release(ws.ID, reserved)
			_ = sse.event("error", map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": err.Error()}})
			return
		}
		emitFull(resp)
		return
	}

	stream, err := p.Backend.Provider.ChatStream(ctx, p.Request)
	if err != nil {
		s.billing.Release(ws.ID, reserved)
		_ = sse.event("error", map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": err.Error()}})
		return
	}
	_ = sse.event("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": msgID, "type": "message", "role": "assistant", "model": p.UpstreamModel,
			"content": []any{}, "stop_reason": nil,
			"usage": map[string]any{"input_tokens": p.PromptEstimate, "output_tokens": 0},
		},
	})
	_ = sse.event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	completion := 0
	for ev := range stream {
		switch ev.Type {
		case "content_delta":
			completion += tokenizer.Estimate(ev.Delta)
			_ = sse.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": ev.Delta}})
		case "usage":
			if ev.Usage != nil {
				usage = *ev.Usage
			}
		case "message_stop":
			if ev.FinishReason != "" {
				finish = ev.FinishReason
			}
		}
	}
	_ = sse.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	if usage.TotalTokens == 0 {
		usage.CompletionTokens = maxInt(completion, 1)
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	_ = sse.event("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": anthropicStop(finish), "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": usage.CompletionTokens},
	})
	_ = sse.event("message_stop", map[string]any{"type": "message_stop"})
	s.settleAndAudit(ws.ID, p, reserved, usage, start, true, http.StatusOK, "")
}

func (s *Server) handleNativeChat(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	var req models.LLMRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, r, models.ErrInvalidRequest(err))
		return
	}
	if req.Model == "" {
		req.Model = "fast"
	}
	start := time.Now()
	p, reserved, err := s.prepareAndReserve(r.Context(), ws, req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	resp, err := s.service.Execute(r.Context(), p, ws.ID, 5)
	if err != nil {
		s.billing.Release(ws.ID, reserved)
		s.auditFailure(ws.ID, p, start, false, err)
		writeError(w, r, err)
		return
	}
	s.settleAndAudit(ws.ID, p, reserved, normalizedUsage(resp, p), start, false, http.StatusOK, "")
	writeJSON(w, http.StatusOK, resp)
}

// ------------------------------------------------------------------ helpers

func (s *Server) prepareAndReserve(ctx context.Context, ws *auth.Workspace, req models.LLMRequest) (*Prepared, int64, error) {
	p, err := s.service.Prepare(ctx, req, ws.ID)
	if err != nil {
		return nil, 0, err
	}
	reserved := p.PromptEstimate + int64(p.Request.MaxOutputTokens())
	if _, err := s.billing.Reserve(ws.ID, reserved); err != nil {
		return nil, 0, err
	}
	return p, reserved, nil
}

func (s *Server) settleAndAudit(wsID string, p *Prepared, reserved int64, usage models.Usage, start time.Time, stream bool, status int, errMsg string) {
	if err := s.billing.Settle(wsID, reserved, int64(usage.TotalTokens), p.UpstreamModel); err != nil {
		s.logger.Error("billing settle failed", "workspace", wsID, "error", err)
	}
	if p.Log != nil {
		p.Log.Model = p.UpstreamModel
		p.Log.Provider = string(p.ProviderName)
		p.Log.PromptTokens = usage.PromptTokens
		p.Log.CompletionTokens = usage.CompletionTokens
	}
	s.metrics.Inc("gateway_request_total", map[string]string{
		"model": p.UpstreamModel, "provider": string(p.ProviderName),
		"status": strconv.Itoa(status), "workspace": wsID,
	})
	s.metrics.Observe("gateway_latency_seconds", map[string]string{
		"model": p.UpstreamModel, "provider": string(p.ProviderName),
	}, time.Since(start).Seconds())
	s.metrics.Add("gateway_tokens_total", map[string]string{"type": "prompt", "model": p.UpstreamModel}, float64(usage.PromptTokens))
	s.metrics.Add("gateway_tokens_total", map[string]string{"type": "completion", "model": p.UpstreamModel}, float64(usage.CompletionTokens))
	if q, err := s.billing.Quota(wsID); err == nil {
		s.metrics.Gauge("gateway_quota_remaining", map[string]string{"workspace": wsID}, float64(q.Remaining()))
	}
	s.recordAudit(wsID, p, usage, start, stream, status, errMsg)
}

func (s *Server) auditFailure(wsID string, p *Prepared, start time.Time, stream bool, err error) {
	status := http.StatusBadGateway
	if ge, ok := err.(*models.Error); ok {
		status = ge.Status
	}
	s.metrics.Inc("gateway_request_total", map[string]string{
		"model": p.UpstreamModel, "provider": string(p.ProviderName),
		"status": strconv.Itoa(status), "workspace": wsID,
	})
	s.recordAudit(wsID, p, models.Usage{}, start, stream, status, err.Error())
}

func (s *Server) recordAudit(wsID string, p *Prepared, usage models.Usage, start time.Time, stream bool, status int, errMsg string) {
	rec := models.AuditRecord{
		WorkspaceID:      wsID,
		Model:            p.UpstreamModel,
		Provider:         string(p.ProviderName),
		Status:           status,
		PromptTokens:     usage.PromptTokens,
		CompletionTokens: usage.CompletionTokens,
		TotalTokens:      usage.TotalTokens,
		LatencyMS:        time.Since(start).Milliseconds(),
		Stream:           stream,
		RAG:              p.RAGEnabled,
		Error:            errMsg,
		Timestamp:        time.Now().UTC(),
	}
	if p.Log != nil {
		rec.RequestID = p.Log.RequestID
	}
	_ = s.audit.Append(rec)
}

func normalizedUsage(resp *models.LLMResponse, p *Prepared) models.Usage {
	usage := resp.Usage
	if usage.TotalTokens == 0 {
		usage.PromptTokens = int(p.PromptEstimate)
		for _, c := range resp.Choices {
			usage.CompletionTokens += tokenizer.Estimate(c.Message.Content)
		}
		usage.CompletionTokens = maxInt(usage.CompletionTokens, 1)
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	return usage
}

func toOpenAIResponse(resp *models.LLMResponse) map[string]any {
	return map[string]any{
		"id":        resp.ID,
		"object":    "chat.completion",
		"created":   resp.Created,
		"model":     resp.Model,
		"provider":  string(resp.Provider),
		"choices":   resp.Choices,
		"usage":     resp.Usage,
		"citations": resp.Citations,
	}
}

func toAnthropicResponse(resp *models.LLMResponse) map[string]any {
	content := []any{}
	msg := models.Message{}
	if len(resp.Choices) > 0 {
		msg = resp.Choices[0].Message
	}
	if msg.Content != "" {
		content = append(content, map[string]any{"type": "text", "text": msg.Content})
	}
	for _, tc := range msg.ToolCalls {
		var input any
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &input); err != nil {
			input = map[string]any{}
		}
		content = append(content, map[string]any{
			"type": "tool_use", "id": tc.ID, "name": tc.Function.Name, "input": input,
		})
	}
	return map[string]any{
		"id":            resp.ID,
		"type":          "message",
		"role":          "assistant",
		"model":         resp.Model,
		"content":       content,
		"stop_reason":   anthropicStop(respFinish(resp)),
		"stop_sequence": nil,
		"usage": map[string]any{
			"input_tokens": resp.Usage.PromptTokens, "output_tokens": resp.Usage.CompletionTokens,
		},
	}
}

func respFinish(resp *models.LLMResponse) string {
	if len(resp.Choices) > 0 {
		return resp.Choices[0].FinishReason
	}
	return "stop"
}

func anthropicStop(finish string) string {
	switch finish {
	case "length":
		return "max_tokens"
	case "tool_calls":
		return "tool_use"
	case "stop", "":
		return "end_turn"
	default:
		return finish
	}
}

func openAIChunk(id, model string, created int64, delta map[string]any, finish any) map[string]any {
	return map[string]any{
		"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
	}
}

func openAIUsageChunk(id, model string, created int64, usage models.Usage) map[string]any {
	return map[string]any{
		"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
		"choices": []any{}, "usage": usage,
	}
}

type sseWriter struct {
	w http.ResponseWriter
	f http.Flusher
}

func newSSE(w http.ResponseWriter) (*sseWriter, error) {
	f, ok := w.(http.Flusher)
	if !ok {
		return nil, fmt.Errorf("streaming unsupported by response writer")
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	f.Flush()
	return &sseWriter{w: w, f: f}, nil
}

func (s *sseWriter) send(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.w, "data: %s\n\n", raw); err != nil {
		return err
	}
	s.f.Flush()
	return nil
}

func (s *sseWriter) event(name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", name, raw); err != nil {
		return err
	}
	s.f.Flush()
	return nil
}

func (s *sseWriter) done() {
	_, _ = fmt.Fprint(s.w, "data: [DONE]\n\n")
	s.f.Flush()
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

var _ = utils.RequestIDFrom
