package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Herutriana44/HeLLM/internal/billing"
	"github.com/Herutriana44/HeLLM/internal/db"
	"github.com/Herutriana44/HeLLM/internal/mcp"
	"github.com/Herutriana44/HeLLM/internal/models"
	"github.com/Herutriana44/HeLLM/internal/rag"
	"github.com/Herutriana44/HeLLM/internal/tokenizer"
	"github.com/Herutriana44/HeLLM/internal/utils"
)

// Prepared is a resolved request ready for provider execution.
type Prepared struct {
	Request        models.LLMRequest
	Backend        *Backend
	UpstreamModel  string
	ProviderName   models.Provider
	PromptEstimate int64
	RAGEnabled     bool
	Citations      []models.Citation
	Log            *utils.RequestContext
}

// Service contains the gateway's provider, RAG, tool and billing logic shared
// by the HTTP handlers and the agent runtime.
type Service struct {
	cfg     *utils.Config
	router  *ModelRouter
	billing *billing.Engine
	rag     *rag.Pipeline
	mcp     *mcp.Registry
	audit   *db.AuditStore
	log     *slog.Logger
}

// NewService builds the gateway service.
func NewService(cfg *utils.Config, router *ModelRouter, bill *billing.Engine, ragPipeline *rag.Pipeline, registry *mcp.Registry, audit *db.AuditStore, log *slog.Logger) *Service {
	return &Service{cfg: cfg, router: router, billing: bill, rag: ragPipeline, mcp: registry, audit: audit, log: log}
}

// Router exposes the model router.
func (s *Service) Router() *ModelRouter { return s.router }

// Billing exposes the billing engine.
func (s *Service) Billing() *billing.Engine { return s.billing }

// RAG exposes the retrieval pipeline.
func (s *Service) RAG() *rag.Pipeline { return s.rag }

// MCP exposes the tool registry.
func (s *Service) MCP() *mcp.Registry { return s.mcp }

// Audit exposes the audit store.
func (s *Service) Audit() *db.AuditStore { return s.audit }

// Prepare resolves the model, injects RAG context and estimates prompt tokens.
func (s *Service) Prepare(ctx context.Context, req models.LLMRequest, workspaceID string) (*Prepared, error) {
	if workspaceID == "" {
		return nil, models.ErrInvalidRequest(fmt.Errorf("workspace_id is required"))
	}
	if req.WorkspaceID != "" && req.WorkspaceID != workspaceID {
		return nil, models.ErrForbidden(fmt.Errorf("workspace_id does not match credential"))
	}
	if len(req.Messages) == 0 {
		return nil, models.ErrInvalidRequest(fmt.Errorf("messages must not be empty"))
	}
	backend, upstream, err := s.router.Resolve(ctx, req.Model)
	if err != nil {
		return nil, err
	}
	req.Model = upstream
	p := &Prepared{
		Request:       req,
		Backend:       backend,
		UpstreamModel: upstream,
		ProviderName:  backend.Provider.Name(),
		RAGEnabled:    req.RAGEnabled(),
		Log:           utils.RequestContextFrom(ctx),
	}
	if p.Log != nil {
		p.Log.Model = upstream
		p.Log.Provider = string(p.ProviderName)
	}

	if p.RAGEnabled {
		topK := req.Options.RAGTopK
		if req.RAG != nil && req.RAG.TopK > 0 {
			topK = req.RAG.TopK
		}
		threshold := req.Options.RAGScoreThreshold
		if req.RAG != nil && req.RAG.ScoreThreshold > 0 {
			threshold = req.RAG.ScoreThreshold
		}
		contextText, chunks, err := s.rag.Retrieve(ctx, workspaceID, lastUserMessage(req.Messages), topK, threshold)
		if err != nil {
			s.log.Warn("rag retrieval failed", "workspace", workspaceID, "error", err)
		} else if contextText != "" {
			req.Messages = append([]models.Message{{
				Role:    "system",
				Content: "Gunakan hanya konteks dokumen berikut untuk menjawab jika relevan. Sertakan sumber bila memakai konteks.\n\n" + contextText,
			}}, req.Messages...)
			p.Request = req
			for _, c := range chunks {
				p.Citations = append(p.Citations, models.Citation{
					DocumentID: c.DocumentID, Title: c.Title, Index: c.Index, Score: c.Score,
				})
			}
		}
	}
	p.PromptEstimate = int64(EstimatePrompt(req))
	return p, nil
}

// Execute runs the completion, including the tool-calling loop.
func (s *Service) Execute(ctx context.Context, p *Prepared, workspaceID string, maxRounds int) (*models.LLMResponse, error) {
	req := p.Request
	toolsEnabled := len(req.Tools) > 0 || req.Options.EnableTools
	if req.Options.EnableTools && len(req.Tools) == 0 {
		req.Tools = toolCatalogToModel(s.mcp.List(workspaceID))
	}
	if !toolsEnabled {
		maxRounds = 1
	}
	if maxRounds <= 0 {
		maxRounds = 5
	}

	var total models.Usage
	var last *models.LLMResponse
	for round := 0; round < maxRounds; round++ {
		started := time.Now()
		resp, err := p.Backend.Provider.Chat(ctx, req)
		s.router.RecordLatency(p.UpstreamModel, time.Since(started))
		if err != nil {
			return nil, providerError(err)
		}
		total.Add(resp.Usage)
		last = resp
		if len(resp.Choices) == 0 {
			return resp, nil
		}
		msg := resp.Choices[0].Message
		if len(msg.ToolCalls) == 0 {
			resp.Usage = total
			resp.Citations = p.Citations
			return resp, nil
		}
		req.Messages = append(req.Messages, models.Message{
			Role: "assistant", Content: msg.Content, ToolCalls: msg.ToolCalls,
		})
		for _, tc := range msg.ToolCalls {
			outcome := s.executeTool(ctx, workspaceID, tc)
			req.Messages = append(req.Messages, models.Message{
				Role: "tool", ToolCallID: tc.ID, Name: tc.Function.Name, Content: outcome,
			})
		}
	}
	last.Usage = total
	last.Citations = p.Citations
	return last, nil
}

func (s *Service) executeTool(ctx context.Context, workspaceID string, tc models.ToolCall) string {
	args := map[string]any{}
	if tc.Function.Arguments != "" {
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
			return "ERROR: invalid tool arguments: " + err.Error()
		}
	}
	result, err := s.mcp.Call(ctx, workspaceID, tc.Function.Name, args)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return fmt.Sprint(result)
	}
	return string(raw)
}

// Complete performs one raw provider call without RAG or tool orchestration.
// It implements agent.Chatter.
func (s *Service) Complete(ctx context.Context, req models.LLMRequest) (*models.LLMResponse, error) {
	backend, upstream, err := s.router.Resolve(ctx, req.Model)
	if err != nil {
		return nil, err
	}
	req.Model = upstream
	started := time.Now()
	resp, err := backend.Provider.Chat(ctx, req)
	s.router.RecordLatency(upstream, time.Since(started))
	if err != nil {
		return nil, providerError(err)
	}
	return resp, nil
}

// EstimatePrompt estimates prompt tokens for quota reservation.
func EstimatePrompt(req models.LLMRequest) int {
	total := tokenizer.EstimateMessages(req.Messages)
	if len(req.Tools) > 0 {
		if raw, err := json.Marshal(req.Tools); err == nil {
			total += tokenizer.EstimateJSON(raw)
		}
	}
	if total < 1 {
		total = 1
	}
	return total
}

func lastUserMessage(messages []models.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			return messages[i].Content
		}
	}
	if len(messages) > 0 {
		return messages[len(messages)-1].Content
	}
	return ""
}

func toolCatalogToModel(tools []mcp.Tool) []models.Tool {
	out := make([]models.Tool, 0, len(tools))
	for _, t := range tools {
		out = append(out, models.Tool{
			Type: "function",
			Function: models.ToolFunction{
				Name: t.Name, Description: t.Description, Parameters: t.InputSchema,
			},
		})
	}
	return out
}

func providerError(err error) error {
	var ge *models.Error
	if errors.As(err, &ge) {
		return ge
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return models.ErrProviderTimeout(err)
	}
	return models.ErrProviderUnavailable(err)
}
