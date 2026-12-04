package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Herutriana44/HeLLM/internal/models"
	"github.com/Herutriana44/HeLLM/internal/provider"
	"github.com/Herutriana44/HeLLM/internal/utils"
)

// Backend is one configured provider instance.
type Backend struct {
	Name     string
	Provider provider.ChatProvider
	Models   []string
	Local    bool
	Priority int
}

// Router is the interface kept from the original scaffold.
type Router interface {
	Route(req models.LLMRequest) (models.Provider, error)
}

// ModelRouter implements local-first routing, aliasing, health-based fallback
// and automatic model tiering.
type ModelRouter struct {
	mu               sync.RWMutex
	backends         []*Backend
	aliases          map[string]string
	localFirst       map[string]string
	cloudFallback    map[string]string
	tierDown         map[string]string
	latencyThreshold time.Duration
	healthTTL        time.Duration
	health           map[string]healthState
	latency          map[string]float64
	log              *slog.Logger
}

type healthState struct {
	ok bool
	at time.Time
}

// NewRouter builds the model router.
func NewRouter(cfg *utils.Config, backends []*Backend, aliases map[string]string, log *slog.Logger) *ModelRouter {
	r := &ModelRouter{
		backends:         backends,
		aliases:          aliases,
		localFirst:       cfg.Routing.LocalFirst,
		cloudFallback:    cfg.Routing.CloudFallback,
		tierDown:         cfg.Routing.TierDown,
		latencyThreshold: time.Duration(cfg.Routing.LatencyThresholdMS) * time.Millisecond,
		healthTTL:        time.Duration(cfg.Routing.HealthTTLSec) * time.Second,
		health:           map[string]healthState{},
		latency:          map[string]float64{},
		log:              log,
	}
	sort.SliceStable(r.backends, func(i, j int) bool {
		if r.backends[i].Local != r.backends[j].Local {
			return r.backends[i].Local
		}
		return r.backends[i].Priority > r.backends[j].Priority
	})
	return r
}

// AddBackend registers a provider at runtime (used by tests and plugins).
func (r *ModelRouter) AddBackend(b *Backend) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.backends = append(r.backends, b)
	sort.SliceStable(r.backends, func(i, j int) bool {
		if r.backends[i].Local != r.backends[j].Local {
			return r.backends[i].Local
		}
		return r.backends[i].Priority > r.backends[j].Priority
	})
}

// Route satisfies the original interface.
func (r *ModelRouter) Route(req models.LLMRequest) (models.Provider, error) {
	b, _, err := r.Resolve(context.Background(), req.Model)
	if err != nil {
		return "", err
	}
	return b.Provider.Name(), nil
}

// Resolve returns the backend and upstream model for a user-facing model name.
func (r *ModelRouter) Resolve(ctx context.Context, requested string) (*Backend, string, error) {
	model := strings.TrimSpace(requested)
	if model == "" {
		model = "fast"
	}
	// Follow aliases (bounded to avoid cycles).
	for i := 0; i < 4; i++ {
		next, ok := r.aliases[model]
		if !ok || next == model || next == "" {
			break
		}
		model = next
	}

	policy := ""
	switch {
	case strings.HasPrefix(model, "local:"):
		policy = "local"
		model = strings.TrimPrefix(model, "local:")
	case strings.HasPrefix(model, "cloud:"):
		policy = "cloud"
		model = strings.TrimPrefix(model, "cloud:")
	}

	if policy == "local" {
		if b, m := r.findLocal(model); b != nil {
			if r.healthy(ctx, b) {
				return r.applyTier(ctx, b, m)
			}
		}
		return nil, "", models.ErrProviderUnavailable(fmt.Errorf("local model %q unavailable", model))
	}
	if policy == "cloud" {
		if b, m := r.findCloud(model); b != nil {
			return b, m, nil
		}
		return nil, "", models.ErrProviderUnavailable(fmt.Errorf("cloud model %q unavailable", model))
	}

	// Explicit local model: prefer it, fall back to cloud.
	if b, m := r.findLocalExact(model); b != nil {
		if r.healthy(ctx, b) {
			return r.applyTier(ctx, b, m)
		}
		if fb, fm := r.fallback(model); fb != nil {
			return fb, fm, nil
		}
	}

	// Local-first mapping (e.g. "gpt-4o" -> "qwen2.5:32b").
	if mapped, ok := r.localFirst[model]; ok {
		if b, m := r.findLocal(mapped); b != nil && r.healthy(ctx, b) {
			return r.applyTier(ctx, b, m)
		}
	}

	// Explicit cloud model.
	if b, m := r.findCloud(model); b != nil {
		return b, m, nil
	}

	// provider/model syntax.
	if i := strings.Index(model, "/"); i > 0 {
		prefix, rest := model[:i], model[i+1:]
		for _, b := range r.backends {
			if b.Name == prefix && contains(b.Models, rest) {
				return b, rest, nil
			}
		}
	}

	// Any backend that advertises the model.
	if b, m := r.findLocal(model); b != nil && r.healthy(ctx, b) {
		return r.applyTier(ctx, b, m)
	}
	if b, m := r.findCloud(model); b != nil {
		return b, m, nil
	}
	for _, b := range r.backends {
		if contains(b.Models, model) && r.healthy(ctx, b) {
			return b, model, nil
		}
	}

	// Unknown model falls back to cloud mapping or the default local model.
	if mapped, ok := r.cloudFallback[model]; ok {
		if b, m := r.findCloud(mapped); b != nil {
			return b, m, nil
		}
	}
	for _, b := range r.backends {
		if b.Local && len(b.Models) > 0 && r.healthy(ctx, b) {
			return b, b.Models[0], nil
		}
	}
	return nil, "", models.ErrProviderUnavailable(fmt.Errorf("no provider available for model %q", requested))
}

func (r *ModelRouter) findLocal(model string) (*Backend, string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, b := range r.backends {
		if !b.Local {
			continue
		}
		if m, ok := matchModel(b.Models, model); ok {
			return b, m
		}
	}
	return nil, ""
}

func (r *ModelRouter) findLocalExact(model string) (*Backend, string) {
	return r.findLocal(model)
}

func (r *ModelRouter) findCloud(model string) (*Backend, string) {
	if i := strings.Index(model, "/"); i > 0 {
		name, rest := model[:i], model[i+1:]
		r.mu.RLock()
		for _, b := range r.backends {
			if !b.Local && b.Name == name {
				r.mu.RUnlock()
				return b, rest
			}
		}
		r.mu.RUnlock()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, b := range r.backends {
		if b.Local {
			continue
		}
		if m, ok := matchModel(b.Models, model); ok {
			return b, m
		}
	}
	return nil, ""
}

func matchModel(modelsList []string, want string) (string, bool) {
	for _, m := range modelsList {
		if m == want {
			return m, true
		}
	}
	// Allow a prefix match for versioned local models (qwen2.5 → qwen2.5:7b).
	for _, m := range modelsList {
		if strings.HasPrefix(m, want+":") || strings.HasPrefix(m, want+"-") {
			return m, true
		}
	}
	return "", false
}

func contains(list []string, want string) bool {
	_, ok := matchModel(list, want)
	return ok
}

func (r *ModelRouter) fallback(model string) (*Backend, string) {
	if mapped, ok := r.cloudFallback[model]; ok {
		return r.findCloud(mapped)
	}
	return r.findCloud(model)
}

// healthy performs a cached provider health check (TTL 15s by default).
func (r *ModelRouter) healthy(ctx context.Context, b *Backend) bool {
	r.mu.RLock()
	state, ok := r.health[b.Name]
	r.mu.RUnlock()
	if ok && time.Since(state.at) < r.healthTTL {
		return state.ok
	}
	checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := b.Provider.Health(checkCtx)
	r.mu.Lock()
	r.health[b.Name] = healthState{ok: err == nil, at: time.Now()}
	r.mu.Unlock()
	if err != nil && r.log != nil {
		r.log.Warn("provider health check failed", "provider", b.Name, "error", err)
	}
	return err == nil
}

// applyTier downgrades to a smaller local model when latency exceeds the
// configured threshold (PRD: automatic model tiering).
func (r *ModelRouter) applyTier(ctx context.Context, b *Backend, model string) (*Backend, string, error) {
	if !b.Local {
		return b, model, nil
	}
	r.mu.RLock()
	lat := r.latency[model]
	r.mu.RUnlock()
	if lat <= 0 || r.latencyThreshold <= 0 || lat <= r.latencyThreshold.Seconds() {
		return b, model, nil
	}
	smaller, ok := r.tierDown[model]
	if !ok {
		return b, model, nil
	}
	if nb, nm := r.findLocal(smaller); nb != nil && r.healthy(ctx, nb) {
		if r.log != nil {
			r.log.Info("latency tiering: downgrading model", "from", model, "to", nm, "ewma_seconds", lat)
		}
		return nb, nm, nil
	}
	return b, model, nil
}

// RecordLatency updates the EWMA latency used for model tiering.
func (r *ModelRouter) RecordLatency(model string, dur time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	prev, ok := r.latency[model]
	if !ok {
		r.latency[model] = dur.Seconds()
		return
	}
	r.latency[model] = 0.8*prev + 0.2*dur.Seconds()
}

// Models lists configured models plus aliases.
func (r *ModelRouter) Models() []models.ModelInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	seen := map[string]bool{}
	out := make([]models.ModelInfo, 0, 32)
	for _, b := range r.backends {
		for _, m := range b.Models {
			key := b.Name + "/" + m
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, models.ModelInfo{
				ID: m, Object: "model", OwnedBy: string(b.Provider.Name()),
				Provider: b.Provider.Name(), Local: b.Local,
			})
		}
	}
	for alias, target := range r.aliases {
		out = append(out, models.ModelInfo{
			ID: alias, Object: "model", OwnedBy: "hellm-alias", Alias: target,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// LocalBackends returns self-hosted backends (Ollama, vLLM, ...).
func (r *ModelRouter) LocalBackends() []*Backend {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Backend, 0)
	for _, b := range r.backends {
		if b.Local {
			out = append(out, b)
		}
	}
	return out
}

var _ Router = (*ModelRouter)(nil)
