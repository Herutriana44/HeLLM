package mcp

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

// Client is a minimal MCP JSON-RPC 2.0 client over HTTP.
type Client struct {
	URL     string
	Headers map[string]string
	HTTP    *http.Client
}

// NewClient builds an MCP HTTP client.
func NewClient(url string, headers map[string]string) *Client {
	return &Client{
		URL:     url,
		Headers: headers,
		HTTP:    &http.Client{Timeout: 30 * time.Second},
	}
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if c.URL == "" {
		return nil, fmt.Errorf("mcp: empty server url")
	}
	body, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: 1, Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("mcp %s: status %d: %s", method, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	// Some MCP servers respond with SSE framing.
	payload := extractJSON(raw)
	var rpc rpcResponse
	if err := json.Unmarshal(payload, &rpc); err != nil {
		return nil, fmt.Errorf("mcp %s: decode: %w", method, err)
	}
	if rpc.Error != nil {
		return nil, fmt.Errorf("mcp %s: %s", method, rpc.Error.Message)
	}
	return rpc.Result, nil
}

func extractJSON(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return trimmed
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if strings.HasPrefix(data, "{") {
				return []byte(data)
			}
		}
	}
	return trimmed
}

// ListTools fetches the tool catalog of an MCP server (tools/list).
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	raw, err := c.call(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var doc struct {
		Tools []Tool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc.Tools, nil
}

// CallTool invokes a tool on an MCP server (tools/call).
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (any, error) {
	raw, err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return nil, err
	}
	var doc struct {
		Content any  `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if doc.IsError {
		return doc.Content, fmt.Errorf("mcp tool %s reported an error", name)
	}
	return doc.Content, nil
}

// BillingClient adapts the HeLLM MCP Server billing tools to billing.RemoteBiller.
type BillingClient struct {
	Client *Client
}

// CheckQuotaRemote calls the check_quota MCP tool.
func (b *BillingClient) CheckQuotaRemote(ctx context.Context, workspaceID string) (int64, bool, error) {
	res, err := b.Client.CallTool(ctx, "check_quota", map[string]any{"workspace_id": workspaceID})
	if err != nil {
		return 0, false, err
	}
	data := normalizeResult(res)
	getInt := func(keys ...string) (int64, bool) {
		for _, k := range keys {
			if v, ok := data[k]; ok {
				switch n := v.(type) {
				case float64:
					return int64(n), true
				case int64:
					return n, true
				case json.Number:
					i, err := n.Int64()
					return i, err == nil
				}
			}
		}
		return 0, false
	}
	remaining, ok := getInt("remaining", "remaining_tokens")
	if !ok {
		return 0, false, fmt.Errorf("billing: check_quota response missing remaining tokens")
	}
	limit, hasLimit := getInt("token_limit", "limit")
	return remaining, hasLimit && limit <= 0, nil
}

// DeductRemote calls the deduct_tokens MCP tool.
func (b *BillingClient) DeductRemote(ctx context.Context, workspaceID string, amount int64, requestID, model string) error {
	params := map[string]any{"workspace_id": workspaceID, "amount": amount, "model": model}
	if requestID != "" {
		params["request_id"] = requestID
	}
	_, err := b.Client.CallTool(ctx, "deduct_tokens", params)
	return err
}

// normalizeResult converts MCP text content into a map when possible.
func normalizeResult(res any) map[string]any {
	switch v := res.(type) {
	case map[string]any:
		return v
	case []any:
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if text, ok := m["text"].(string); ok {
					var decoded map[string]any
					if json.Unmarshal([]byte(text), &decoded) == nil {
						return decoded
					}
				}
			}
		}
	case string:
		var decoded map[string]any
		if json.Unmarshal([]byte(v), &decoded) == nil {
			return decoded
		}
	}
	return map[string]any{"raw": res}
}
