package utils

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
)

type ctxKey string

const (
	ctxRequestID   ctxKey = "request_id"
	ctxWorkspaceID ctxKey = "workspace_id"
	ctxModel       ctxKey = "model"
	ctxRequestInfo ctxKey = "request_info"
)

// RequestContext carries mutable per-request log fields. Middleware mutates
// the same instance so the outer logging middleware can report the workspace,
// model and token usage resolved by inner handlers.
type RequestContext struct {
	RequestID        string
	WorkspaceID      string
	Model            string
	Provider         string
	PromptTokens     int
	CompletionTokens int
}

// WithRequestContext attaches a mutable request context.
func WithRequestContext(ctx context.Context, rc *RequestContext) context.Context {
	return context.WithValue(ctx, ctxRequestInfo, rc)
}

// RequestContextFrom retrieves the mutable request context.
func RequestContextFrom(ctx context.Context) *RequestContext {
	rc, _ := ctx.Value(ctxRequestInfo).(*RequestContext)
	return rc
}

// NewLogger builds a structured JSON logger writing to stderr.
func NewLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	handler := slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: lvl})
	return slog.New(handler)
}

// NewDiscardLogger is used by tests.
func NewDiscardLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

// WithRequestID stores the request id in the context.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxRequestID, id)
}

// RequestIDFrom extracts the request id from a context.
func RequestIDFrom(ctx context.Context) string {
	v, _ := ctx.Value(ctxRequestID).(string)
	return v
}

// WithWorkspaceID stores the workspace id in the context.
func WithWorkspaceID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxWorkspaceID, id)
}

// WorkspaceIDFrom extracts the workspace id from a context.
func WorkspaceIDFrom(ctx context.Context) string {
	v, _ := ctx.Value(ctxWorkspaceID).(string)
	return v
}

// WithModel stores the resolved model in the context.
func WithModel(ctx context.Context, model string) context.Context {
	return context.WithValue(ctx, ctxModel, model)
}

// ModelFrom extracts the resolved model from a context.
func ModelFrom(ctx context.Context) string {
	v, _ := ctx.Value(ctxModel).(string)
	return v
}
