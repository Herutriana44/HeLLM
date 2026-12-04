package provider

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

// OllamaAdmin exposes Ollama's model lifecycle and GPU telemetry endpoints,
// backing the /local/models and /local/gpu/stats admin APIs.
type OllamaAdmin struct {
	baseURL string
	client  *http.Client
}

// NewOllamaAdmin builds an admin client. baseURL may include a /v1 suffix.
func NewOllamaAdmin(baseURL string) *OllamaAdmin {
	base := strings.TrimRight(baseURL, "/")
	base = strings.TrimSuffix(base, "/v1")
	return &OllamaAdmin{baseURL: base, client: &http.Client{Timeout: 30 * time.Second}}
}

// OllamaModel is one loaded or downloaded model.
type OllamaModel struct {
	Name      string `json:"name"`
	Model     string `json:"model"`
	Size      int64  `json:"size"`
	SizeVRAM  int64  `json:"size_vram"`
	ExpiresAt string `json:"expires_at"`
	Details   any    `json:"details,omitempty"`
}

// GPUStats summarises VRAM utilisation across loaded models.
type GPUStats struct {
	LoadedModels int           `json:"loaded_models"`
	VRAMUsed     int64         `json:"vram_used_bytes"`
	VRAMUsedGB   float64       `json:"vram_used_gb"`
	Models       []OllamaModel `json:"models"`
}

func (o *OllamaAdmin) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.baseURL+path, nil)
	if err != nil {
		return err
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return fmt.Errorf("ollama %s: status %d: %s", path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Running lists models currently resident in VRAM (/api/ps).
func (o *OllamaAdmin) Running(ctx context.Context) ([]OllamaModel, error) {
	var doc struct {
		Models []OllamaModel `json:"models"`
	}
	if err := o.get(ctx, "/api/ps", &doc); err != nil {
		return nil, err
	}
	return doc.Models, nil
}

// Tags lists downloaded models (/api/tags).
func (o *OllamaAdmin) Tags(ctx context.Context) ([]OllamaModel, error) {
	var doc struct {
		Models []OllamaModel `json:"models"`
	}
	if err := o.get(ctx, "/api/tags", &doc); err != nil {
		return nil, err
	}
	return doc.Models, nil
}

func (o *OllamaAdmin) generate(ctx context.Context, model string, keepAlive any) error {
	body, _ := json.Marshal(map[string]any{
		"model":      model,
		"prompt":     "",
		"stream":     false,
		"keep_alive": keepAlive,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL+"/api/generate", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := o.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return fmt.Errorf("ollama generate: status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	io.Copy(io.Discard, resp.Body)
	return nil
}

// Load pulls a model into VRAM with a 5 minute keep-alive.
func (o *OllamaAdmin) Load(ctx context.Context, model string) error {
	return o.generate(ctx, model, "5m")
}

// Unload evicts a model from VRAM immediately.
func (o *OllamaAdmin) Unload(ctx context.Context, model string) error {
	return o.generate(ctx, model, 0)
}

// Stats aggregates VRAM usage from /api/ps.
func (o *OllamaAdmin) Stats(ctx context.Context) (*GPUStats, error) {
	models, err := o.Running(ctx)
	if err != nil {
		return nil, err
	}
	stats := &GPUStats{LoadedModels: len(models), Models: models}
	for _, m := range models {
		stats.VRAMUsed += m.SizeVRAM
	}
	stats.VRAMUsedGB = float64(stats.VRAMUsed) / (1 << 30)
	return stats, nil
}
