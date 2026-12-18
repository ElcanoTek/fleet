package runner

import (
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/storage"
)

// newOutcomeTestPool builds a pool for the outcome-write tests: one slot, a
// fast poll, no lease renewals (a test drives lease expiry itself), and
// outcome retries spaced in milliseconds so a test covers several attempts
// without waiting out the production backoff.
func newOutcomeTestPool(store *storage.Storage, runner TaskRunner, cfg Config) *Pool {
	if cfg.MaxConcurrentAgents == 0 {
		cfg.MaxConcurrentAgents = 1
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = 20 * time.Millisecond
	}
	if cfg.LeaseRenewInterval == 0 {
		cfg.LeaseRenewInterval = time.Hour
	}
	p := NewPool(store, runner, cfg)
	p.outcomeRetryBase = time.Millisecond
	p.outcomeRetryMax = 20 * time.Millisecond
	return p
}

// heldClaim returns the lease token of the claim the pool holds taskID under:
// called from inside a run, that run's own claim.
func heldClaim(pool *Pool, taskID uuid.UUID) uuid.UUID {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	return pool.active[taskID].token
}

// requestAskPause records an ask pause for the claim the pool holds taskID
// under, as the removed ask tool's handler did (ADR-0111 removed the tool;
// the park path stays): called from inside a run, it parks that run.
func requestAskPause(pool *Pool, taskID uuid.UUID, question string) {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	pool.pauseRequested[taskID] = claimMarker[string]{token: pool.active[taskID].token, value: question}
}
