// Package provider implements upstream LLM adapters.
package provider

import (
	"context"
	"time"

	"github.com/Herutriana44/HeLLM/internal/models"
)

// ChatProvider is the abstraction every upstream runtime implements.
type ChatProvider interface {
	Name() models.Provider
	Chat(ctx context.Context, req models.LLMRequest) (*models.LLMResponse, error)
	ChatStream(ctx context.Context, req models.LLMRequest) (<-chan models.StreamEvent, error)
	ListModels(ctx context.Context) ([]string, error)
	Health(ctx context.Context) error
}

// Options configures an HTTP-backed provider.
type Options struct {
	Name    models.Provider
	BaseURL string
	APIKey  string
	Headers map[string]string
	Timeout time.Duration
	Models  []string
}
