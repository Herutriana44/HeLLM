package billing

import (
	"errors"
	"sync"
	"time"
)

// WorkspaceQuota is the per-workspace token budget from PRD section 6.2.
type WorkspaceQuota struct {
	WorkspaceID string           `json:"workspace_id"`
	PlanType    string           `json:"plan_type"`
	TokenLimit  int64            `json:"token_limit"` // per cycle; <=0 means unlimited
	TokenUsed   int64            `json:"token_used"`
	CycleStart  time.Time        `json:"cycle_start"`
	CycleEnd    time.Time        `json:"cycle_end"`
	LastUpdated time.Time        `json:"last_updated"`
	Requests    int64            `json:"requests"`
	ByModel     map[string]int64 `json:"by_model,omitempty"`
}

// Unlimited reports whether the quota has no hard token cap (Enterprise).
func (q *WorkspaceQuota) Unlimited() bool { return q.TokenLimit <= 0 }

// Remaining returns tokens left in the current cycle. Unlimited quotas return
// the configured limit (or -1 when there is no limit at all).
func (q *WorkspaceQuota) Remaining() int64 {
	if q.Unlimited() {
		return -1
	}
	remaining := q.TokenLimit - q.TokenUsed
	if remaining < 0 {
		return 0
	}
	return remaining
}

// PercentUsed returns usage as a fraction of the cycle limit.
func (q *WorkspaceQuota) PercentUsed() float64 {
	if q.Unlimited() || q.TokenLimit == 0 {
		return 0
	}
	return float64(q.TokenUsed) / float64(q.TokenLimit) * 100
}

// Store is the persistence boundary for quotas. MemoryStore is the default;
// a Redis-backed implementation can replace it without touching the engine.
type Store interface {
	Update(workspaceID string, init func() *WorkspaceQuota, fn func(*WorkspaceQuota) error) (*WorkspaceQuota, error)
	Read(workspaceID string) (*WorkspaceQuota, bool)
}

// MemoryStore is a concurrency-safe in-process quota store.
type MemoryStore struct {
	mu sync.Mutex
	m  map[string]*WorkspaceQuota
}

// NewMemoryStore builds an empty quota store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{m: map[string]*WorkspaceQuota{}}
}

// Update runs fn while holding the store lock, creating the quota through init
// on first access.
func (s *MemoryStore) Update(workspaceID string, init func() *WorkspaceQuota, fn func(*WorkspaceQuota) error) (*WorkspaceQuota, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.m[workspaceID]
	if q == nil {
		q = init()
		if q == nil {
			return nil, errors.New("cannot initialize quota")
		}
		s.m[workspaceID] = q
	}
	if err := fn(q); err != nil {
		return q, err
	}
	return q, nil
}

// Read returns a snapshot copy of a workspace quota.
func (s *MemoryStore) Read(workspaceID string) (*WorkspaceQuota, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.m[workspaceID]
	if !ok {
		return nil, false
	}
	return q.snapshot(), true
}

func (q *WorkspaceQuota) snapshot() *WorkspaceQuota {
	cp := *q
	if q.ByModel != nil {
		cp.ByModel = make(map[string]int64, len(q.ByModel))
		for k, v := range q.ByModel {
			cp.ByModel[k] = v
		}
	}
	return &cp
}

// Plan describes a subscription plan from the PRD.
type Plan struct {
	Name       string
	TokenLimit int64 // per cycle per unit (member where PerMember is true)
	PerMember  bool
	CycleDays  int
}

// nextCycle advances a cycle window until it contains now.
func nextCycle(start, end time.Time, days int, now time.Time) (time.Time, time.Time) {
	if days <= 0 {
		days = 7
	}
	for !now.Before(end) {
		start = end
		end = start.AddDate(0, 0, days)
	}
	return start, end
}
