package runner

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
	"github.com/ElcanoTek/fleet/internal/telemetry"
)

// An early failure (worktree, sandbox or MCP-scope prep) returns no session,
// so the pool stores a synthetic one. It still names the run and its trace,
// like a session the agent loop built (#2052).
func TestSyntheticLogCarriesRunAndTraceIDs(t *testing.T) {
	prev := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()); otel.SetTracerProvider(prev) })

	store := newTestStore(t)
	seeded := seedPending(t, store, 1)

	var mu sync.Mutex
	var runID, traceID string
	runner := TaskRunnerFunc(func(ctx context.Context, _ *models.Task) (*models.LogSession, error) {
		mu.Lock()
		runID, traceID = logging.Value(ctx, logging.KeyRunID), telemetry.TraceID(ctx)
		mu.Unlock()
		return nil, errors.New("sandbox prep failed")
	})

	pool := NewPool(store, runner, Config{MaxConcurrentAgents: 1, PollInterval: 20 * time.Millisecond, LeaseRenewInterval: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { pool.Run(ctx); close(done) }()

	var session *models.LogSession
	waitFor(t, 5*time.Second, func() bool {
		logs, _ := allLogs(store)
		session = logs[seeded[0].ID]
		return session != nil
	})
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if runID == "" || traceID == "" {
		t.Fatalf("the run's context carried run_id=%q trace_id=%q; want both", runID, traceID)
	}
	if session.ID != "session-synthetic-"+seeded[0].ID.String() {
		t.Fatalf("stored session %q, want the synthetic one", session.ID)
	}
	if session.RunID != runID || session.TraceID != traceID {
		t.Fatalf("synthetic session run_id=%q trace_id=%q, want %q / %q", session.RunID, session.TraceID, runID, traceID)
	}
}

// A stale run's synthetic log names its own run, not the claim that took the
// task over from it. The ids used to be looked up by task, so a run whose
// start was refused because the task had been claimed again stored its "lease
// lost" transcript under the next claim's run_id and trace. (Reaching this
// takes another process's lease recovery: see expireAndRecover.)
func TestStaleRunsSyntheticLogNamesItsOwnRun(t *testing.T) {
	prev := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()); otel.SetTracerProvider(prev) })

	store := newTestStore(t)
	task := seedOutcomeTask(t, store, 3) // recovery re-queues it

	type ids struct{ runID, traceID string }
	next := make(chan ids, 1)
	nextRunning := make(chan struct{})
	release := make(chan struct{})
	runner := TaskRunnerFunc(func(ctx context.Context, tk *models.Task) (*models.LogSession, error) {
		// Only the next claim reaches the agent: the first one's start is
		// refused below.
		next <- ids{logging.Value(ctx, logging.KeyRunID), telemetry.TraceID(ctx)}
		close(nextRunning)
		select {
		case <-release:
			return &models.LogSession{ID: "s-" + tk.ID.String()}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	pool := newOutcomeTestPool(store, runner, Config{MaxConcurrentAgents: 2, DrainGrace: -1})
	var mu sync.Mutex
	var claims []uuid.UUID
	pool.afterClaim = func(_ *models.Task, token uuid.UUID) {
		mu.Lock()
		claims = append(claims, token)
		mu.Unlock()
	}
	var reports atomic.Int32
	pool.afterStartReport = func(err error) error {
		if reports.Add(1) != 1 {
			return err
		}
		// The first run has reported its start. Now its lease is recovered
		// elsewhere and the pool claims the task again; once that claim's run
		// is going, the first run's start report reads as it would now: the
		// row is no longer its claim's.
		if _, err := store.DB().Conn().ExecContext(context.Background(),
			`UPDATE tasks SET lease_expires_at = now() - interval '1 minute' WHERE id = $1`, task.ID); err != nil {
			t.Errorf("expire the lease: %v", err)
		}
		if n, err := pool.RecoverExpiredLeases(); err != nil || n != 1 {
			t.Errorf("recover: n=%d err=%v, want 1, nil", n, err)
		}
		await(t, nextRunning, "the next claim's run")
		return storage.ErrTaskLeaseNotHeld
	}
	runPool(t, pool)

	var session *models.LogSession
	waitFor(t, 10*time.Second, func() bool {
		logs, _ := allLogs(store)
		session = logs[task.ID]
		return session != nil
	})
	nextIDs, ok := await(t, next, "the next claim's ids")
	if !ok {
		t.FailNow()
	}
	mu.Lock()
	first := claims[0].String()
	mu.Unlock()

	if session.ID != "session-synthetic-"+task.ID.String() {
		t.Fatalf("stored session %q, want the stale run's synthetic one", session.ID)
	}
	if session.RunID != first {
		t.Errorf("the stale run's synthetic session run_id = %q, want its own %q (the next claim's is %q)", session.RunID, first, nextIDs.runID)
	}
	if session.TraceID == "" || session.TraceID == nextIDs.traceID {
		t.Errorf("the stale run's synthetic session trace_id = %q, want its own trace (the next claim's is %q)", session.TraceID, nextIDs.traceID)
	}
	close(release)
}
