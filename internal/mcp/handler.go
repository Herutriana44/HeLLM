// Package mcp implements the HeLLM Model Context Protocol handler.
//
// The registry acts as MCP server (built-in tools), MCP client (HeLLM billing
// tools) and MCP proxy (workspace-registered external servers).
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Herutriana44/HeLLM/internal/billing"
	"github.com/Herutriana44/HeLLM/internal/rag"
)

// MCPHandler is kept for compatibility with the original scaffold.
type MCPHandler interface {
	HandleToolCall(tool string, args map[string]interface{}) (interface{}, error)
}

// Tool is an MCP tool definition.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
}

// QuotaService exposes billing data to built-in tools.
type QuotaService interface {
	QuotaOf(workspaceID string) (*billing.WorkspaceQuota, error)
	UsageSummary(workspaceID string) (*billing.UsageReport, error)
}

// RAGService exposes the retrieval pipeline to built-in tools.
type RAGService interface {
	Query(ctx context.Context, workspaceID, query string, topK int, threshold float64) ([]rag.Chunk, error)
	Retrieve(ctx context.Context, workspaceID, query string, topK int, threshold float64) (string, []rag.Chunk, error)
	IngestText(ctx context.Context, workspaceID, title, filename, contentType, text string, tags []string) (*rag.Document, error)
	List(workspaceID string) []rag.Document
}

// ExternalServer is a workspace-registered MCP server.
type ExternalServer struct {
	Name       string
	URL        string
	Headers    map[string]string
	Workspaces []string
}

// Dependencies wires the built-in tool backends.
type Dependencies struct {
	Quotas    QuotaService
	RAG       RAGService
	Servers   []ExternalServer
	SearchURL string
	SearchKey string
	Logger    *slog.Logger
}

type note struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
}

// Registry is the tool registry backing MCP and the agent runtime.
type Registry struct {
	mu      sync.RWMutex
	quotas  QuotaService
	rag     RAGService
	notes   map[string][]note
	servers []ExternalServer
	search  string
	secret  string
	http    *http.Client
	log     *slog.Logger

	toolCacheMu sync.Mutex
	toolCache   map[string]cachedTools
}

type cachedTools struct {
	tools []Tool
	at    time.Time
}

// NewRegistry builds a registry.
func NewRegistry(deps Dependencies) *Registry {
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Registry{
		quotas:    deps.Quotas,
		rag:       deps.RAG,
		notes:     map[string][]note{},
		servers:   deps.Servers,
		search:    deps.SearchURL,
		secret:    deps.SearchKey,
		http:      &http.Client{Timeout: 30 * time.Second},
		log:       log,
		toolCache: map[string]cachedTools{},
	}
}

var builtins = []Tool{
	{
		Name:        "hellm.billing.check_quota",
		Description: "Check remaining token quota for a workspace.",
		InputSchema: schema(map[string]any{"workspace_id": strProp("Workspace id (optional, defaults to caller)")}, nil),
	},
	{
		Name:        "hellm.billing.usage_summary",
		Description: "Summarise token usage for the current billing cycle.",
		InputSchema: schema(map[string]any{"workspace_id": strProp("Workspace id (optional)")}, nil),
	},
	{
		Name:        "hellm.rag.query",
		Description: "Semantic search over workspace documents.",
		InputSchema: schema(map[string]any{
			"workspace_id":    strProp("Workspace id (optional)"),
			"query":           strProp("Search query"),
			"top_k":           numProp("Number of chunks (default 5)"),
			"score_threshold": numProp("Minimum similarity score"),
		}, []string{"query"}),
	},
	{
		Name:        "hellm.rag.save",
		Description: "Store text as a searchable document in the workspace.",
		InputSchema: schema(map[string]any{
			"workspace_id": strProp("Workspace id (optional)"),
			"title":        strProp("Document title"),
			"content":      strProp("Document text"),
			"tags":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		}, []string{"content"}),
	},
	{
		Name:        "hellm.workspace.get_context",
		Description: "Return workspace context: plan, quota and documents.",
		InputSchema: schema(map[string]any{"workspace_id": strProp("Workspace id (optional)")}, nil),
	},
	{
		Name:        "hellm.workspace.note",
		Description: "Save a note in the workspace.",
		InputSchema: schema(map[string]any{
			"workspace_id": strProp("Workspace id (optional)"),
			"title":        strProp("Note title"),
			"content":      strProp("Note body"),
		}, []string{"content"}),
	},
	{
		Name:        "hellm.tools.list",
		Description: "List all tools available to this workspace.",
		InputSchema: schema(map[string]any{}, nil),
	},
	{
		Name:        "web_search",
		Description: "Search the web when a search endpoint is configured.",
		InputSchema: schema(map[string]any{
			"query":       strProp("Search query"),
			"max_results": numProp("Maximum results (default 5)"),
		}, []string{"query"}),
	},
}

func schema(props map[string]any, required []string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func numProp(desc string) map[string]any {
	return map[string]any{"type": "number", "description": desc}
}

func canonical(name string) string {
	name = strings.TrimSpace(name)
	name = strings.TrimPrefix(name, "zakir.")
	if strings.HasPrefix(name, "hellm.") || name == "web_search" {
		return name
	}
	if name == "" {
		return name
	}
	// Accept unprefixed core tool names (billing.check_quota, rag.query, ...).
	switch name {
	case "billing.check_quota", "billing.usage_summary", "rag.query", "rag.save",
		"workspace.get_context", "workspace.note", "tools.list":
		return "hellm." + name
	}
	return name
}

// List returns built-in tools plus external server tools for a workspace.
func (r *Registry) List(workspaceID string) []Tool {
	out := make([]Tool, 0, len(builtins))
	for _, t := range builtins {
		if t.Name == "web_search" && r.search == "" {
			continue
		}
		out = append(out, t)
	}
	for _, server := range r.serversFor(workspaceID) {
		tools, err := r.serverTools(context.Background(), server)
		if err != nil {
			if r.log != nil {
				r.log.Warn("mcp: list tools failed", "server", server.Name, "error", err)
			}
			continue
		}
		for _, t := range tools {
			t.Name = server.Name + "." + t.Name
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (r *Registry) serverTools(ctx context.Context, server ExternalServer) ([]Tool, error) {
	r.toolCacheMu.Lock()
	cached, ok := r.toolCache[server.Name]
	r.toolCacheMu.Unlock()
	if ok && time.Since(cached.at) < 30*time.Second {
		return cached.tools, nil
	}
	c := NewClient(server.URL, server.Headers)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tools, err := c.ListTools(ctx)
	if err != nil {
		return nil, err
	}
	r.toolCacheMu.Lock()
	r.toolCache[server.Name] = cachedTools{tools: tools, at: time.Now()}
	r.toolCacheMu.Unlock()
	return tools, nil
}

func (r *Registry) serversFor(workspaceID string) []ExternalServer {
	var out []ExternalServer
	for _, s := range r.servers {
		if len(s.Workspaces) == 0 {
			out = append(out, s)
			continue
		}
		for _, ws := range s.Workspaces {
			if ws == workspaceID {
				out = append(out, s)
				break
			}
		}
	}
	return out
}

// Call executes a tool for a workspace.
func (r *Registry) Call(ctx context.Context, workspaceID, tool string, args map[string]any) (any, error) {
	if args == nil {
		args = map[string]any{}
	}
	if ws, ok := args["workspace_id"].(string); ok && ws != "" {
		workspaceID = ws
	}
	if workspaceID == "" {
		return nil, fmt.Errorf("workspace_id is required")
	}
	name := canonical(tool)
	switch name {
	case "hellm.billing.check_quota":
		q, err := r.quotas.QuotaOf(workspaceID)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"workspace_id": q.WorkspaceID,
			"plan_type":    q.PlanType,
			"token_limit":  q.TokenLimit,
			"token_used":   q.TokenUsed,
			"remaining":    q.Remaining(),
			"percent_used": q.PercentUsed(),
			"cycle_start":  q.CycleStart,
			"cycle_end":    q.CycleEnd,
		}, nil
	case "hellm.billing.usage_summary":
		report, err := r.quotas.UsageSummary(workspaceID)
		if err != nil {
			return nil, err
		}
		return report, nil
	case "hellm.rag.query":
		query, _ := args["query"].(string)
		if query == "" {
			return nil, fmt.Errorf("query is required")
		}
		topK := intArg(args, "top_k", 5)
		threshold := floatArg(args, "score_threshold", 0)
		chunks, err := r.rag.Query(ctx, workspaceID, query, topK, threshold)
		if err != nil {
			return nil, err
		}
		contextText, _, err := r.rag.Retrieve(ctx, workspaceID, query, topK, threshold)
		if err != nil {
			return nil, err
		}
		return map[string]any{"chunks": chunks, "context": contextText}, nil
	case "hellm.rag.save":
		content, _ := args["content"].(string)
		if content == "" {
			return nil, fmt.Errorf("content is required")
		}
		title, _ := args["title"].(string)
		var tags []string
		if raw, ok := args["tags"].([]any); ok {
			for _, t := range raw {
				if s, ok := t.(string); ok {
					tags = append(tags, s)
				}
			}
		}
		doc, err := r.rag.IngestText(ctx, workspaceID, title, "", "text/plain", content, tags)
		if err != nil {
			return nil, err
		}
		return doc, nil
	case "hellm.workspace.get_context":
		q, err := r.quotas.QuotaOf(workspaceID)
		if err != nil {
			return nil, err
		}
		docs := r.rag.List(workspaceID)
		titles := make([]string, 0, len(docs))
		for _, d := range docs {
			titles = append(titles, d.Title)
		}
		r.mu.RLock()
		notes := append([]note(nil), r.notes[workspaceID]...)
		r.mu.RUnlock()
		return map[string]any{
			"workspace_id": workspaceID,
			"plan_type":    q.PlanType,
			"token_limit":  q.TokenLimit,
			"token_used":   q.TokenUsed,
			"documents":    titles,
			"notes":        notes,
		}, nil
	case "hellm.workspace.note":
		content, _ := args["content"].(string)
		if content == "" {
			return nil, fmt.Errorf("content is required")
		}
		title, _ := args["title"].(string)
		if title == "" {
			title = "Note"
		}
		n := note{ID: fmt.Sprintf("note_%d", time.Now().UnixNano()), Title: title, Content: content, CreatedAt: time.Now().UTC()}
		r.mu.Lock()
		r.notes[workspaceID] = append(r.notes[workspaceID], n)
		r.mu.Unlock()
		return n, nil
	case "hellm.tools.list":
		return r.List(workspaceID), nil
	case "web_search":
		return r.webSearch(ctx, args)
	}

	for _, server := range r.serversFor(workspaceID) {
		prefix := server.Name + "."
		if !strings.HasPrefix(tool, prefix) {
			continue
		}
		c := NewClient(server.URL, server.Headers)
		return c.CallTool(ctx, strings.TrimPrefix(tool, prefix), args)
	}
	return nil, fmt.Errorf("unknown tool %q", tool)
}

func (r *Registry) webSearch(ctx context.Context, args map[string]any) (any, error) {
	if r.search == "" {
		return nil, fmt.Errorf("web_search is not configured")
	}
	query, _ := args["query"].(string)
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}
	body, _ := json.Marshal(map[string]any{"query": query, "max_results": intArg(args, "max_results", 5)})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.search, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if r.secret != "" {
		req.Header.Set("Authorization", "Bearer "+r.secret)
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("web_search: status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return string(raw), nil
	}
	return decoded, nil
}

// HandleToolCall implements the original MCPHandler interface.
func (r *Registry) HandleToolCall(tool string, args map[string]interface{}) (interface{}, error) {
	workspaceID, _ := args["workspace_id"].(string)
	return r.Call(context.Background(), workspaceID, tool, args)
}

func intArg(args map[string]any, key string, def int) int {
	v, ok := args[key]
	if !ok {
		return def
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		i, err := n.Int64()
		if err == nil {
			return int(i)
		}
	}
	return def
}

func floatArg(args map[string]any, key string, def float64) float64 {
	v, ok := args[key]
	if !ok {
		return def
	}
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case json.Number:
		f, err := n.Float64()
		if err == nil {
			return f
		}
	}
	return def
}

var _ MCPHandler = (*Registry)(nil)
