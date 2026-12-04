// Package billing implements token accounting and hard quota enforcement.
package billing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Herutriana44/HeLLM/internal/auth"
	"github.com/Herutriana44/HeLLM/internal/models"
	"github.com/Herutriana44/HeLLM/internal/utils"
)

// BillingEngine is the interface kept from the original scaffold.
type BillingEngine interface {
	Charge(workspaceID string, tokens int) error
	CheckQuota(workspaceID string) (bool, error)
}

// RemoteBiller mirrors billing operations to the HeLLM MCP Server. The local
// store always remains authoritative so the gateway keeps working when the MCP
// server is unreachable (PRD risk mitigation: local quota cache).
type RemoteBiller interface {
	CheckQuotaRemote(ctx context.Context, workspaceID string) (remaining int64, unlimited bool, err error)
	DeductRemote(ctx context.Context, workspaceID string, amount int64, requestID, model string) error
}

// Engine enforces quotas and records usage.
type Engine struct {
	store      Store
	plans      map[string]Plan
	workspaces *auth.Store
	log        *slog.Logger

	remoteMu   sync.Mutex
	remote     RemoteBiller
	remoteTTL  time.Duration
	remoteSeen map[string]remoteSnapshot
}

type remoteSnapshot struct {
	remaining int64
	unlimited bool
	at        time.Time
}

// UsageReport summarises a workspace billing cycle.
type UsageReport struct {
	WorkspaceID string           `json:"workspace_id"`
	PlanType    string           `json:"plan_type"`
	TokenLimit  int64            `json:"token_limit"`
	TokenUsed   int64            `json:"token_used"`
	Remaining   int64            `json:"remaining"`
	PercentUsed float64          `json:"percent_used"`
	CycleStart  time.Time        `json:"cycle_start"`
	CycleEnd    time.Time        `json:"cycle_end"`
	Requests    int64            `json:"requests"`
	ByModel     map[string]int64 `json:"by_model"`
}

// NewEngine builds a billing engine from configuration.
func NewEngine(cfg *utils.Config, workspaces *auth.Store, log *slog.Logger) *Engine {
	plans := make(map[string]Plan, len(cfg.Plans))
	for name, pc := range cfg.Plans {
		plans[name] = Plan{Name: name, TokenLimit: pc.TokenLimit, PerMember: pc.PerMember, CycleDays: pc.CycleDays}
	}
	return &Engine{
		store:      NewMemoryStore(),
		plans:      plans,
		workspaces: workspaces,
		log:        log,
		remoteTTL:  time.Duration(maxInt(cfg.Billing.RemoteTTLSec, 60)) * time.Second,
		remoteSeen: map[string]remoteSnapshot{},
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// UseStore replaces the quota store (e.g. Redis in production).
func (e *Engine) UseStore(store Store) { e.store = store }

// SetRemote attaches the HeLLM MCP billing client.
func (e *Engine) SetRemote(remote RemoteBiller) {
	e.remoteMu.Lock()
	defer e.remoteMu.Unlock()
	e.remote = remote
}

func (e *Engine) planFor(ws *auth.Workspace) Plan {
	if plan, ok := e.plans[ws.Plan]; ok {
		return plan
	}
	return Plan{Name: ws.Plan, TokenLimit: 10_000_000, CycleDays: 7}
}

// initQuota seeds a quota from the workspace plan and any explicit override.
func (e *Engine) initQuota(ws *auth.Workspace) *WorkspaceQuota {
	plan := e.planFor(ws)
	limit := plan.TokenLimit
	if plan.PerMember {
		members := int64(len(ws.Members))
		if members < 1 {
			members = 1
		}
		if limit > 0 {
			limit *= members
		}
	}
	if ws.TokenLimit > 0 {
		limit = ws.TokenLimit
	}
	now := time.Now().UTC()
	days := plan.CycleDays
	if days <= 0 {
		days = 7
	}
	start := now
	end := start.AddDate(0, 0, days)
	return &WorkspaceQuota{
		WorkspaceID: ws.ID,
		PlanType:    plan.Name,
		TokenLimit:  limit,
		CycleStart:  start,
		CycleEnd:    end,
		LastUpdated: now,
		ByModel:     map[string]int64{},
	}
}

func (e *Engine) update(workspaceID string, fn func(*WorkspaceQuota) error) (*WorkspaceQuota, error) {
	ws, ok := e.workspaces.ByID(workspaceID)
	if !ok {
		return nil, fmt.Errorf("unknown workspace %q", workspaceID)
	}
	days := e.planFor(ws).CycleDays
	return e.store.Update(workspaceID, func() *WorkspaceQuota {
		return e.initQuota(ws)
	}, func(q *WorkspaceQuota) error {
		now := time.Now().UTC()
		if !now.Before(q.CycleEnd) {
			q.CycleStart, q.CycleEnd = nextCycle(q.CycleStart, q.CycleEnd, days, now)
			q.TokenUsed = 0
			q.Requests = 0
			q.ByModel = map[string]int64{}
		}
		return fn(q)
	})
}

// Ensure creates the quota if missing and returns a snapshot.
func (e *Engine) Ensure(workspaceID string) (*WorkspaceQuota, error) {
	q, err := e.update(workspaceID, func(*WorkspaceQuota) error { return nil })
	if err != nil {
		return nil, err
	}
	return q.snapshot(), nil
}

// Reserve atomically checks the limit and holds estimated tokens. It must be
// followed by Settle (with the actual usage) or Release.
func (e *Engine) Reserve(workspaceID string, estimate int64) (*WorkspaceQuota, error) {
	if estimate < 0 {
		estimate = 0
	}
	if remoteRemaining, unlimited, ok := e.remoteQuota(workspaceID); ok {
		if !unlimited && remoteRemaining < estimate {
			return nil, models.ErrQuotaExceeded(errors.New("estimated tokens exceed remaining quota"))
		}
	}
	return e.update(workspaceID, func(q *WorkspaceQuota) error {
		if q.Unlimited() {
			q.TokenUsed += estimate
			q.LastUpdated = time.Now().UTC()
			return nil
		}
		if q.TokenUsed+estimate > q.TokenLimit {
			return models.ErrQuotaExceeded(fmt.Errorf("need %d tokens, %d remaining", estimate, q.Remaining()))
		}
		q.TokenUsed += estimate
		q.LastUpdated = time.Now().UTC()
		return nil
	})
}

// Settle replaces a reservation with actual usage and records the request.
func (e *Engine) Settle(workspaceID string, reserved, actual int64, model string) error {
	if actual < 0 {
		actual = 0
	}
	_, err := e.update(workspaceID, func(q *WorkspaceQuota) error {
		q.TokenUsed += actual - reserved
		if q.TokenUsed < 0 {
			q.TokenUsed = 0
		}
		q.Requests++
		if q.ByModel == nil {
			q.ByModel = map[string]int64{}
		}
		q.ByModel[model] += actual
		q.LastUpdated = time.Now().UTC()
		return nil
	})
	if err != nil {
		return err
	}
	e.pushRemote(workspaceID, actual, model)
	return nil
}

// Release returns a reservation without recording usage.
func (e *Engine) Release(workspaceID string, reserved int64) {
	if reserved <= 0 {
		return
	}
	_, _ = e.update(workspaceID, func(q *WorkspaceQuota) error {
		q.TokenUsed -= reserved
		if q.TokenUsed < 0 {
			q.TokenUsed = 0
		}
		q.LastUpdated = time.Now().UTC()
		return nil
	})
}

// Charge deducts tokens without a prior reservation (used by MCP tools).
func (e *Engine) Charge(workspaceID string, tokens int) error {
	if tokens <= 0 {
		return nil
	}
	_, err := e.update(workspaceID, func(q *WorkspaceQuota) error {
		if !q.Unlimited() && q.TokenUsed+int64(tokens) > q.TokenLimit {
			return models.ErrQuotaExceeded(errors.New("quota exhausted"))
		}
		q.TokenUsed += int64(tokens)
		q.LastUpdated = time.Now().UTC()
		return nil
	})
	return err
}

// CheckQuota reports whether the workspace still has token budget.
func (e *Engine) CheckQuota(workspaceID string) (bool, error) {
	q, err := e.Ensure(workspaceID)
	if err != nil {
		return false, err
	}
	return q.Unlimited() || q.TokenUsed < q.TokenLimit, nil
}

// Quota returns a point-in-time quota snapshot.
func (e *Engine) Quota(workspaceID string) (*WorkspaceQuota, error) {
	return e.Ensure(workspaceID)
}

// QuotaOf is an alias used by the MCP quota service.
func (e *Engine) QuotaOf(workspaceID string) (*WorkspaceQuota, error) {
	return e.Ensure(workspaceID)
}

// UsageSummary is an alias used by the MCP quota service.
func (e *Engine) UsageSummary(workspaceID string) (*UsageReport, error) {
	return e.Usage(workspaceID)
}

// Usage returns a usage report for the current cycle.
func (e *Engine) Usage(workspaceID string) (*UsageReport, error) {
	q, err := e.Ensure(workspaceID)
	if err != nil {
		return nil, err
	}
	report := &UsageReport{
		WorkspaceID: q.WorkspaceID,
		PlanType:    q.PlanType,
		TokenLimit:  q.TokenLimit,
		TokenUsed:   q.TokenUsed,
		Remaining:   q.Remaining(),
		PercentUsed: q.PercentUsed(),
		CycleStart:  q.CycleStart,
		CycleEnd:    q.CycleEnd,
		Requests:    q.Requests,
		ByModel:     q.ByModel,
	}
	if report.ByModel == nil {
		report.ByModel = map[string]int64{}
	}
	return report, nil
}

func (e *Engine) remoteQuota(workspaceID string) (remaining int64, unlimited bool, ok bool) {
	e.remoteMu.Lock()
	remote, ttl := e.remote, e.remoteTTL
	snap, seen := e.remoteSeen[workspaceID]
	e.remoteMu.Unlock()
	if remote == nil {
		return 0, false, false
	}
	if seen && time.Since(snap.at) < ttl {
		return snap.remaining, snap.unlimited, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	remaining, unlimited, err := remote.CheckQuotaRemote(ctx, workspaceID)
	if err != nil {
		if e.log != nil {
			e.log.Warn("remote quota check failed, using local cache", "workspace", workspaceID, "error", err)
		}
		return 0, false, false
	}
	e.remoteMu.Lock()
	e.remoteSeen[workspaceID] = remoteSnapshot{remaining: remaining, unlimited: unlimited, at: time.Now()}
	e.remoteMu.Unlock()
	return remaining, unlimited, true
}

func (e *Engine) pushRemote(workspaceID string, actual int64, model string) {
	e.remoteMu.Lock()
	remote := e.remote
	e.remoteMu.Unlock()
	if remote == nil || actual <= 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := remote.DeductRemote(ctx, workspaceID, actual, "", model); err != nil && e.log != nil {
			e.log.Warn("remote billing deduction failed", "workspace", workspaceID, "tokens", actual, "error", err)
		}
	}()
}

var _ BillingEngine = (*Engine)(nil)
