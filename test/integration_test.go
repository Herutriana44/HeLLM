package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Herutriana44/HeLLM/internal/gateway"
	"github.com/Herutriana44/HeLLM/internal/utils"
)

type fakeUpstream struct {
	mu       sync.Mutex
	requests int
}

func (f *fakeUpstream) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"object": "list", "data": []any{map[string]any{"id": "local-test"}, map[string]any{"id": "agent-test"}}})
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Messages []struct {
				Role string `json:"role"`
			} `json:"messages"`
			Tools []any `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.requests++
		f.mu.Unlock()

		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			chunks := []string{
				`{"id":"x","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"Halo"},"finish_reason":null}]}`,
				`{"id":"x","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":" dunia"},"finish_reason":null}]}`,
				`{"id":"x","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":7,"completion_tokens":2,"total_tokens":9}}`,
			}
			for _, c := range chunks {
				fmt.Fprintf(w, "data: %s\n\n", c)
				if flusher != nil {
					flusher.Flush()
				}
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}

		lastRole := ""
		if len(req.Messages) > 0 {
			lastRole = req.Messages[len(req.Messages)-1].Role
		}
		// Agent flow: provide a tool call, then a final answer after observing.
		if len(req.Tools) > 0 && lastRole != "tool" {
			writeJSON(w, map[string]any{
				"id": "chatcmpl-tool", "object": "chat.completion", "created": 1, "model": req.Model,
				"choices": []any{map[string]any{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant", "content": "",
						"tool_calls": []any{map[string]any{
							"id": "call_1", "type": "function",
							"function": map[string]any{"name": "hellm.billing.check_quota", "arguments": "{}"},
						}},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
			})
			return
		}
		if lastRole == "tool" {
			writeJSON(w, map[string]any{
				"id": "chatcmpl-agent", "object": "chat.completion", "created": 1, "model": req.Model,
				"choices": []any{map[string]any{
					"index": 0, "finish_reason": "stop",
					"message": map[string]any{"role": "assistant", "content": "agent done"},
				}},
				"usage": map[string]any{"prompt_tokens": 20, "completion_tokens": 3, "total_tokens": 23},
			})
			return
		}
		writeJSON(w, map[string]any{
			"id": "chatcmpl-test", "object": "chat.completion", "created": 1, "model": req.Model,
			"choices": []any{map[string]any{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": "Halo dunia"},
			}},
			"usage": map[string]any{"prompt_tokens": 12, "completion_tokens": 5, "total_tokens": 17},
		})
	})
	return mux
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func testConfig(t *testing.T, upstreamURL string, tokenLimit int64) *utils.Config {
	t.Helper()
	return &utils.Config{
		Server:   utils.ServerConfig{Addr: ":0", MaxBodyBytes: 8 << 20},
		Database: utils.DatabaseConfig{AuditPath: t.TempDir() + "/audit.jsonl"},
		Auth: utils.AuthConfig{
			AdminKey: "admin",
			Workspaces: []utils.WorkspaceConfig{{
				ID: "ws_test", Name: "Test", OwnerID: "user_test",
				Type: "personal", Plan: "personal", APIKey: "sk-test",
			}},
		},
		Plans: map[string]utils.PlanConfig{
			"personal":   {TokenLimit: tokenLimit, CycleDays: 7},
			"enterprise": {TokenLimit: 0, CycleDays: 7},
		},
		Providers: map[string]utils.ProviderConfig{
			"ollama": {Type: "openai", BaseURL: upstreamURL + "/v1", Local: true, Priority: 100,
				Models: []string{"local-test", "agent-test"}},
		},
		Routing: utils.RoutingConfig{HealthTTLSec: 60, LatencyThresholdMS: 60000},
		RAG: utils.RAGConfig{
			Embedder:         utils.EmbedderConfig{Type: "hash", Dims: 128},
			ChunkSize:        40,
			ChunkOverlap:     5,
			TopK:             3,
			ScoreThreshold:   0.05,
			MaxDocumentBytes: 1 << 20,
		},
		Agent: utils.AgentConfig{
			MaxIterations: 4, MaxTokensPerStep: 200, TimeoutSeconds: 10, DefaultModel: "agent-test",
		},
		RateLimit: utils.RateLimitConfig{Enabled: false},
		Log:       utils.LogConfig{Level: "error"},
	}
}

func newTestGateway(t *testing.T, tokenLimit int64) (*gateway.Server, *httptest.Server, *fakeUpstream) {
	t.Helper()
	upstream := &fakeUpstream{}
	up := httptest.NewServer(upstream.handler())
	t.Cleanup(up.Close)
	cfg := testConfig(t, up.URL, tokenLimit)
	gw, err := gateway.New(cfg, utils.NewDiscardLogger())
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	t.Cleanup(func() { _ = gw.Close() })
	server := httptest.NewServer(gw.Handler())
	t.Cleanup(server.Close)
	return gw, server, upstream
}

func request(t *testing.T, server *httptest.Server, method, path string, body any) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		switch b := body.(type) {
		case []byte:
			reader = bytes.NewReader(b)
		default:
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			reader = bytes.NewReader(raw)
		}
	}
	req, err := http.NewRequest(method, server.URL+path, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer sk-test")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp, raw
}

func decodeMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode response %s: %v", raw, err)
	}
	return out
}

func TestHealthAndModels(t *testing.T) {
	_, server, _ := newTestGateway(t, 1_000_000)

	resp, err := http.Get(server.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	resp, raw := request(t, server, http.MethodGet, "/v1/models", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("models status = %d: %s", resp.StatusCode, raw)
	}
	body := decodeMap(t, raw)
	data, _ := body["data"].([]any)
	if len(data) == 0 {
		t.Fatalf("expected models, got %s", raw)
	}
}

func TestChatDeductsQuota(t *testing.T) {
	gw, server, _ := newTestGateway(t, 1_000_000)

	resp, raw := request(t, server, http.MethodPost, "/v1/chat/completions", map[string]any{
		"model":    "local-test",
		"messages": []any{map[string]any{"role": "user", "content": "hai"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat status = %d: %s", resp.StatusCode, raw)
	}
	body := decodeMap(t, raw)
	choices, _ := body["choices"].([]any)
	if len(choices) == 0 {
		t.Fatalf("missing choices: %s", raw)
	}
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "Halo dunia" {
		t.Fatalf("content = %v", msg["content"])
	}

	q, err := gw.Billing().Quota("ws_test")
	if err != nil {
		t.Fatal(err)
	}
	if q.TokenUsed != 17 {
		t.Fatalf("token used = %d, want 17", q.TokenUsed)
	}
}

func TestChatStreaming(t *testing.T) {
	_, server, _ := newTestGateway(t, 1_000_000)

	req, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(
		`{"model":"local-test","stream":true,"messages":[{"role":"user","content":"hai"}]}`))
	req.Header.Set("Authorization", "Bearer sk-test")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	text := string(raw)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d: %s", resp.StatusCode, text)
	}
	for _, want := range []string{"Halo", "dunia", "[DONE]", `"usage"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("stream missing %q: %s", want, text)
		}
	}
}

func TestQuotaExceeded(t *testing.T) {
	_, server, _ := newTestGateway(t, 100) // estimate prompt + 1024 exceeds 100

	resp, raw := request(t, server, http.MethodPost, "/v1/chat/completions", map[string]any{
		"model":    "local-test",
		"messages": []any{map[string]any{"role": "user", "content": "hai"}},
	})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429: %s", resp.StatusCode, raw)
	}
	body := decodeMap(t, raw)
	errObj, _ := body["error"].(map[string]any)
	if errObj["code"] != "quota_exceeded" {
		t.Fatalf("error code = %v", errObj["code"])
	}
}

func TestRAGUploadAndQuery(t *testing.T) {
	_, server, _ := newTestGateway(t, 1_000_000)

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile("file", "catatan.txt")
	if err != nil {
		t.Fatal(err)
	}
	content := strings.Repeat("alpha beta gamma delta adalah istilah penting dalam dokumen ini. ", 20)
	if _, err := part.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	_ = writer.WriteField("title", "Catatan Alpha")
	_ = writer.WriteField("tags", "alpha,bisyu")
	_ = writer.Close()

	req, _ := http.NewRequest(http.MethodPost, server.URL+"/rag/documents/upload", &buf)
	req.Header.Set("Authorization", "Bearer sk-test")
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", resp.StatusCode, raw)
	}
	doc := decodeMap(t, raw)
	if doc["chunks"].(float64) < 1 {
		t.Fatalf("expected chunks: %s", raw)
	}

	resp, raw = request(t, server, http.MethodPost, "/rag/query", map[string]any{
		"query": "alpha beta", "top_k": 3,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("query status = %d: %s", resp.StatusCode, raw)
	}
	body := decodeMap(t, raw)
	chunks, _ := body["chunks"].([]any)
	if len(chunks) == 0 {
		t.Fatalf("expected matching chunks: %s", raw)
	}
}

func TestMCPTools(t *testing.T) {
	_, server, _ := newTestGateway(t, 1_000_000)

	resp, raw := request(t, server, http.MethodPost, "/mcp/tools/list", map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tools/list status = %d: %s", resp.StatusCode, raw)
	}
	list := decodeMap(t, raw)
	tools, _ := list["tools"].([]any)
	if len(tools) == 0 {
		t.Fatalf("expected tools: %s", raw)
	}

	resp, raw = request(t, server, http.MethodPost, "/mcp/tools/call", map[string]any{
		"tool":   "hellm.billing.check_quota",
		"params": map[string]any{},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tools/call status = %d: %s", resp.StatusCode, raw)
	}
	body := decodeMap(t, raw)
	result, _ := body["result"].(map[string]any)
	if result["workspace_id"] != "ws_test" {
		t.Fatalf("unexpected tool result: %s", raw)
	}
}

func TestAgentRunCompletes(t *testing.T) {
	gw, server, upstream := newTestGateway(t, 1_000_000)

	resp, raw := request(t, server, http.MethodPost, "/agent/run", map[string]any{
		"goal": "cek quota workspace",
		"config": map[string]any{
			"max_iterations": 3, "max_tokens_per_step": 100, "model": "agent-test",
		},
	})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("agent run status = %d: %s", resp.StatusCode, raw)
	}
	task := decodeMap(t, raw)
	taskID, _ := task["task_id"].(string)
	if taskID == "" {
		t.Fatalf("missing task id: %s", raw)
	}

	deadline := time.Now().Add(5 * time.Second)
	var status map[string]any
	for time.Now().Before(deadline) {
		resp, raw = request(t, server, http.MethodGet, "/agent/status/"+taskID, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status endpoint = %d: %s", resp.StatusCode, raw)
		}
		status = decodeMap(t, raw)
		if status["status"] == "completed" || status["status"] == "failed" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if status["status"] != "completed" {
		t.Fatalf("task did not complete: %v", status)
	}
	if status["result"] != "agent done" {
		t.Fatalf("result = %v", status["result"])
	}
	if status["total_steps"].(float64) < 1 {
		t.Fatalf("expected steps: %v", status)
	}
	upstream.mu.Lock()
	calls := upstream.requests
	upstream.mu.Unlock()
	if calls < 2 {
		t.Fatalf("expected at least 2 upstream calls, got %d", calls)
	}

	// The agent reservation must be settled after completion.
	q, err := gw.Billing().Quota("ws_test")
	if err != nil {
		t.Fatal(err)
	}
	if q.TokenUsed <= 0 {
		t.Fatalf("agent tokens were not billed: %+v", q)
	}
	if q.TokenUsed != 38 { // 15 (tool round) + 23 (final)
		t.Fatalf("token used = %d, want 38", q.TokenUsed)
	}
}
