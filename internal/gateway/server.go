package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Herutriana44/HeLLM/internal/agent"
	"github.com/Herutriana44/HeLLM/internal/auth"
	"github.com/Herutriana44/HeLLM/internal/billing"
	"github.com/Herutriana44/HeLLM/internal/db"
	"github.com/Herutriana44/HeLLM/internal/mcp"
	"github.com/Herutriana44/HeLLM/internal/metrics"
	"github.com/Herutriana44/HeLLM/internal/models"
	"github.com/Herutriana44/HeLLM/internal/provider"
	"github.com/Herutriana44/HeLLM/internal/rag"
	"github.com/Herutriana44/HeLLM/internal/utils"
)

// Server wires the gateway dependencies and exposes the HTTP handler.
type Server struct {
	cfg    *utils.Config
	logger *slog.Logger

	auth    *auth.Store
	router  *ModelRouter
	billing *billing.Engine
	rag     *rag.Pipeline
	mcp     *mcp.Registry
	agent   *agent.Runtime
	audit   *db.AuditStore
	service *Service
	ollama  *provider.OllamaAdmin
	limiter *rateLimiter
	metrics *metrics.Registry

	agentMu           sync.Mutex
	agentReservations map[string]agentReservation

	handler http.Handler
}

type agentReservation struct {
	workspaceID string
	reserved    int64
	model       string
	requestID   string
}

// New constructs a fully wired gateway.
func New(cfg *utils.Config, logger *slog.Logger) (*Server, error) {
	if logger == nil {
		logger = utils.NewLogger(cfg.Log.Level)
	}
	authStore, err := auth.NewStore(cfg.Auth)
	if err != nil {
		return nil, err
	}

	aliases := map[string]string{}
	if cfg.Routing.AliasesFile != "" {
		aliases, err = utils.LoadAliases(cfg.Routing.AliasesFile)
		if err != nil {
			return nil, err
		}
	}

	backends := make([]*Backend, 0, len(cfg.Providers))
	for name, pc := range cfg.Providers {
		pName := providerName(name)
		opts := provider.Options{
			Name: pName, BaseURL: pc.BaseURL, APIKey: pc.APIKey,
			Headers: pc.Headers, Timeout: pc.DefaultTimeout(), Models: pc.Models,
		}
		var p provider.ChatProvider
		switch strings.ToLower(pc.Type) {
		case "anthropic":
			p = provider.NewAnthropic(opts)
		default:
			p = provider.NewOpenAI(opts)
		}
		local := pc.Local || pName.IsLocal()
		backends = append(backends, &Backend{
			Name: name, Provider: p, Models: pc.Models, Local: local, Priority: pc.Priority,
		})
	}
	router := NewRouter(cfg, backends, aliases, logger)

	var ollamaAdmin *provider.OllamaAdmin
	if oc, ok := cfg.Providers["ollama"]; ok {
		ollamaAdmin = provider.NewOllamaAdmin(oc.BaseURL)
	}

	bill := billing.NewEngine(cfg, authStore, logger)
	if cfg.Billing.RemoteURL != "" {
		headers := map[string]string{}
		if cfg.Billing.RemoteKey != "" {
			headers["Authorization"] = "Bearer " + cfg.Billing.RemoteKey
		}
		bill.SetRemote(&mcp.BillingClient{Client: mcp.NewClient(cfg.Billing.RemoteURL, headers)})
	}

	embedder := rag.NewEmbedder(cfg.RAG.Embedder)
	docling := rag.NewDoclingClient(cfg.RAG.DoclingURL)
	ragPipeline := rag.NewPipeline(cfg.RAG, embedder, docling, logger)

	servers := make([]mcp.ExternalServer, 0, len(cfg.MCP.Servers))
	for _, srv := range cfg.MCP.Servers {
		servers = append(servers, mcp.ExternalServer{
			Name: srv.Name, URL: srv.URL, Headers: srv.Headers, Workspaces: srv.Workspaces,
		})
	}
	registry := mcp.NewRegistry(mcp.Dependencies{
		Quotas: bill, RAG: ragPipeline, Servers: servers,
		SearchURL: cfg.MCP.SearchURL, SearchKey: cfg.MCP.SearchKey, Logger: logger,
	})

	audit, err := db.OpenAudit(cfg.Database.AuditPath)
	if err != nil {
		return nil, fmt.Errorf("open audit log: %w", err)
	}

	svc := NewService(cfg, router, bill, ragPipeline, registry, audit, logger)

	s := &Server{
		cfg: cfg, logger: logger, auth: authStore, router: router, billing: bill,
		rag: ragPipeline, mcp: registry, audit: audit, service: svc, ollama: ollamaAdmin,
		metrics:           metrics.New(),
		agentReservations: map[string]agentReservation{},
	}
	if cfg.RateLimit.Enabled {
		s.limiter = newRateLimiter(cfg.RateLimit.RequestsPerSecond, cfg.RateLimit.Burst)
	}
	s.agent = agent.NewRuntime(svc, registry, agent.Config{
		MaxIterations:    cfg.Agent.MaxIterations,
		MaxTokensPerStep: cfg.Agent.MaxTokensPerStep,
		TimeoutSeconds:   cfg.Agent.TimeoutSeconds,
		DefaultModel:     cfg.Agent.DefaultModel,
		SystemPrompt:     cfg.Agent.AgentSystemPrompt,
	}, agent.Hooks{OnFinish: s.onAgentFinish}, logger)

	s.handler = s.routes()
	return s, nil
}

func providerName(name string) models.Provider {
	switch strings.ToLower(name) {
	case "ollama":
		return models.LocalOllama
	case "vllm":
		return models.LocalVLLM
	case "llamacpp", "llama.cpp":
		return models.LocalLlamaCPP
	case "lmstudio":
		return models.LocalLMStudio
	case "tabbyapi":
		return models.LocalTabbyAPI
	case "openai":
		return models.CloudOpenAI
	case "anthropic":
		return models.CloudAnthropic
	case "google", "gemini":
		return models.CloudGoogle
	case "9router", "nine_router", "ninerouter":
		return models.CloudNineRouter
	default:
		return models.Provider(strings.ToLower(name))
	}
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler { return s.handler }

// Billing exposes the billing engine (used by tests and admin tooling).
func (s *Server) Billing() *billing.Engine { return s.billing }

// Router exposes the model router.
func (s *Server) Router() *ModelRouter { return s.router }

// Close flushes the audit log.
func (s *Server) Close() error { return s.audit.Close() }

func (s *Server) routes() http.Handler {
	r := chi.NewRouter()
	r.Use(s.requestIDMiddleware, s.loggingMiddleware, s.bodyLimitMiddleware)

	r.Get("/health", s.handleHealth)
	r.Get("/metrics", s.handleMetrics)

	protected := func(fn func(chi.Router)) {
		r.Group(func(r chi.Router) {
			r.Use(s.auth.Middleware, s.rateLimitMiddleware)
			fn(r)
		})
	}

	protected(func(r chi.Router) {
		r.Post("/v1/chat/completions", s.handleOpenAIChat)
		r.Post("/v1/messages", s.handleAnthropicMessages)
		r.Get("/v1/models", s.handleListModels)
		r.Post("/gateway/chat", s.handleNativeChat)

		r.Get("/workspace/quota", s.handleQuota)
		r.Get("/workspace/usage", s.handleUsage)
		r.Get("/workspace/audit", s.handleAudit)

		r.Post("/mcp/tools/list", s.handleMCPToolsList)
		r.Post("/mcp/tools/call", s.handleMCPToolsCall)
		r.Get("/mcp/resources", s.handleMCPResources)
		r.Post("/mcp/prompts/get", s.handleMCPPromptsGet)
		r.Get("/mcp/stream", s.handleMCPStream)

		r.Post("/rag/documents/upload", s.handleRAGUpload)
		r.Get("/rag/documents", s.handleRAGList)
		r.Delete("/rag/documents/{doc_id}", s.handleRAGDelete)
		r.Post("/rag/query", s.handleRAGQuery)

		r.Post("/agent/run", s.handleAgentRun)
		r.Get("/agent/status/{task_id}", s.handleAgentStatus)
		r.Get("/agent/result/{task_id}", s.handleAgentResult)
		r.Delete("/agent/cancel/{task_id}", s.handleAgentCancel)
		r.Get("/agent/stream/{task_id}", s.handleAgentStream)

		r.Get("/local/models", s.handleLocalModels)
		r.Get("/local/models/{name}/health", s.handleLocalModelHealth)
		r.Get("/local/gpu/stats", s.handleGPUStats)
		r.Group(func(r chi.Router) {
			r.Use(s.auth.AdminMiddleware)
			r.Post("/local/models/{name}/load", s.handleLocalModelLoad)
			r.Post("/local/models/{name}/unload", s.handleLocalModelUnload)
		})
	})
	return r
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"service": "hellm-gateway",
		"version": "1.0.1",
		"time":    time.Now().UTC(),
	})
}

func (s *Server) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	s.metrics.Render(w)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "internal gateway error"
	var ge *models.Error
	switch {
	case errors.As(err, &ge):
		status = ge.Status
		code = ge.Code
		message = ge.Message
		if ge.Err != nil && ge.Message == "" {
			message = ge.Err.Error()
		}
	case errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
		code = "provider_timeout"
		message = "provider timed out"
	case errors.Is(err, context.Canceled):
		status = 499
		code = "client_closed_request"
		message = "client closed request"
	default:
		message = err.Error()
	}
	body := map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "gateway_error",
			"code":    code,
		},
	}
	if r != nil {
		if id := utils.RequestIDFrom(r.Context()); id != "" {
			body["request_id"] = id
		}
	}
	writeJSON(w, status, body)
}

func pathParam(r *http.Request, key string) string {
	raw := chi.URLParam(r, key)
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		return raw
	}
	return decoded
}

func (s *Server) config() *utils.Config { return s.cfg }

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
