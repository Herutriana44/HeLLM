package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Herutriana44/HeLLM/internal/auth"
	"github.com/Herutriana44/HeLLM/internal/models"
)

func (s *Server) handleMCPToolsList(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"workspace_id": ws.ID,
		"tools":        s.mcp.List(ws.ID),
	})
}

type mcpCallRequest struct {
	Tool      string         `json:"tool"`
	Name      string         `json:"name"`
	Params    map[string]any `json:"params"`
	Arguments map[string]any `json:"arguments"`
}

func (s *Server) handleMCPToolsCall(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	var in mcpCallRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, r, models.ErrInvalidRequest(err))
		return
	}
	tool := in.Tool
	if tool == "" {
		tool = in.Name
	}
	if tool == "" {
		writeError(w, r, models.ErrInvalidRequest(fmt.Errorf("tool is required")))
		return
	}
	args := in.Params
	if args == nil {
		args = in.Arguments
	}
	if args == nil {
		args = map[string]any{}
	}
	args["workspace_id"] = ws.ID // tenant isolation
	result, err := s.mcp.Call(r.Context(), ws.ID, tool, args)
	if err != nil {
		s.metrics.Inc("mcp_tool_calls_total", map[string]string{"tool": tool, "status": "error"})
		writeError(w, r, models.NewError(http.StatusBadRequest, "tool_error", err.Error(), nil))
		return
	}
	s.metrics.Inc("mcp_tool_calls_total", map[string]string{"tool": tool, "status": "ok"})
	writeJSON(w, http.StatusOK, map[string]any{"tool": tool, "result": result})
}

func (s *Server) handleMCPResources(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	docs := s.rag.List(ws.ID)
	resources := make([]map[string]any, 0, len(docs))
	for _, d := range docs {
		resources = append(resources, map[string]any{
			"uri":       "rag://" + ws.ID + "/" + d.ID,
			"name":      d.Title,
			"mime_type": "text/plain",
			"metadata":  map[string]any{"chunks": d.Chunks, "tokens": d.Tokens, "tags": d.Tags},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"resources": resources})
}

func (s *Server) handleMCPPromptsGet(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	prompts := map[string]map[string]any{
		"rag_answer": {
			"name":        "rag_answer",
			"description": "Answer a question using workspace documents.",
			"messages": []any{map[string]any{
				"role":    "user",
				"content": map[string]any{"type": "text", "text": "Jawab pertanyaan berikut berdasarkan dokumen workspace. Sertakan sumber.\n\nPertanyaan: {{query}}"},
			}},
		},
		"summarize": {
			"name":        "summarize",
			"description": "Summarise a document into key points.",
			"messages": []any{map[string]any{
				"role":    "user",
				"content": map[string]any{"type": "text", "text": "Ringkas dokumen berikut menjadi maksimal 5 poin.\n\n{{document}}"},
			}},
		},
	}
	if in.Name == "" {
		list := make([]any, 0, len(prompts))
		for _, p := range prompts {
			list = append(list, p)
		}
		writeJSON(w, http.StatusOK, map[string]any{"prompts": list})
		return
	}
	p, ok := prompts[in.Name]
	if !ok {
		writeError(w, r, models.NewError(http.StatusNotFound, "not_found", "prompt not found", nil))
		return
	}
	writeJSON(w, http.StatusOK, p)
}

var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     func(*http.Request) bool { return true },
}

type wsIncoming struct {
	JSONRPC   string         `json:"jsonrpc"`
	ID        any            `json:"id"`
	Method    string         `json:"method"`
	Tool      string         `json:"tool"`
	Name      string         `json:"name"`
	Params    map[string]any `json:"params"`
	Arguments map[string]any `json:"arguments"`
}

// handleMCPStream keeps a persistent MCP session over WebSocket.
func (s *Server) handleMCPStream(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	var writeMu sync.Mutex
	write := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteJSON(v)
	}

	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if err := write(map[string]any{"type": "heartbeat", "timestamp": time.Now().UTC()}); err != nil {
					return
				}
			}
		}
	}()

	conn.SetReadLimit(1 << 20)
	_ = conn.SetReadDeadline(time.Now().Add(75 * time.Second))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(75 * time.Second))
	})
	conn.SetPingHandler(func(data string) error {
		_ = conn.SetReadDeadline(time.Now().Add(75 * time.Second))
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(5*time.Second))
	})

	for {
		var in wsIncoming
		if err := conn.ReadJSON(&in); err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(75 * time.Second))

		tool := in.Tool
		args := in.Params
		if tool == "" && (in.Method == "tools/call" || in.Method == "") {
			if in.Name != "" {
				tool = in.Name
			} else if name, ok := in.Params["name"].(string); ok {
				tool = name
				if a, ok := in.Params["arguments"].(map[string]any); ok {
					args = a
				}
			}
		}
		if in.Method == "tools/list" {
			_ = write(jsonRPCResult(in.ID, map[string]any{"tools": s.mcp.List(ws.ID)}))
			continue
		}
		if in.Method == "ping" {
			_ = write(jsonRPCResult(in.ID, map[string]any{}))
			continue
		}
		if args == nil {
			args = in.Arguments
		}
		if args == nil {
			args = map[string]any{}
		}
		args["workspace_id"] = ws.ID
		if tool == "" {
			_ = write(jsonRPCError(in.ID, -32602, "tool is required"))
			continue
		}
		result, err := s.mcp.Call(r.Context(), ws.ID, tool, args)
		if err != nil {
			_ = write(jsonRPCError(in.ID, -32000, err.Error()))
			continue
		}
		_ = write(jsonRPCResult(in.ID, result))
	}
}

func jsonRPCResult(id any, result any) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "result": result}
}

func jsonRPCError(id any, code int, message string) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}}
}
