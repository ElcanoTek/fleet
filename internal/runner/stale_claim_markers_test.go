package runner

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// expireAndRecover expires the task's lease and runs lease recovery, which
// re-queues the task (its retry budget is not spent) while the run that held
// it is still executing: the pool then claims it again. That is another
// process's recovery: these tests' store has no lease holder
// (Storage.SetLeaseHolder), so recovery does not know the run is live. In a
// supported deployment (one control-plane process, ADR-0122) this process's
// own recovery skips a row a live run here holds, and no re-claim happens
// while the old run runs; the tests pin that marker and cancel ownership per
// claim does not depend on it.
func expireAndRecover(t *testing.T, pool *Pool, store *storage.Storage, taskID uuid.UUID) {
	t.Helper()
	if _, err := store.DB().Conn().ExecContext(t.Context(),
		`UPDATE tasks SET lease_expires_at = now() - interval '1 minute' WHERE id = $1`, taskID); err != nil {
		t.Fatalf("expire the lease: %v", err)
	}
	if n, err := pool.RecoverExpiredLeases(); err != nil || n != 1 {
		t.Fatalf("recover: n=%d err=%v, want 1, nil", n, err)
	}
}

// await receives from ch (or sees it closed) within 10 s, and reports false
// after an error otherwise, so a test that went wrong early fails instead of
// leaving a run, or the claim loop, blocked for good.
func await[T any](t *testing.T, ch <-chan T, what string) (T, bool) {
	t.Helper()
	select {
	case v := <-ch:
		return v, true
	case <-time.After(10 * time.Second):
		t.Errorf("timed out waiting for %s", what)
		var zero T
		return zero, false
	}
}

// Once a run's context is cancelled, the step's remaining tool calls are still
// dispatched; any that reach the sandbox or an MCP server fail on the
// cancelled context, but sleep records its park in process without consulting
// it. So a stale run (its lease lost, the task claimed again by the same pool)
// can still call sleep while the next claim of the task is running. Its wake
// handler used to act on the task, not its own claim: it cancelled the next
// claim's run and recorded a park that run then took as its own, so the task
// parked on the stale run's note and the next run's work was dropped. The
// handler is the claim's now. (Reaching this takes another process's lease
// recovery: see expireAndRecover.)
func TestAStaleRunsSleepLeavesTheNextClaimAlone(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		// beforeTracked: the stale run calls sleep in the window between the
		// next claim's commit and its entry in the pool's active map, when
		// the pool still holds the stale claim. Otherwise it calls sleep once
		// the next claim's run has started.
		beforeTracked bool
		// refused: the sleep tool tells the stale run it could not park.
		refused bool
	}{
		{name: "after the next claim is tracked", refused: true},
		// The pool still holds the stale claim, so its park is recorded:
		// for the stale claim alone, which never parks (its lease is gone).
		{name: "before the next claim is tracked", beforeTracked: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := newTestStore(t)
			task := seedOutcomeTask(t, store, 3) // recovery re-queues it

			sleep := tools.NewSleepTool(time.Now)
			var calls atomic.Int32
			staleStarted := make(chan struct{})
			callSleep := make(chan struct{})
			slept := make(chan fantasy.ToolResponse, 1)
			sleepReturned := make(chan struct{})
			nextStarted := make(chan context.Context, 1)
			nextTracked := make(chan struct{})
			release := make(chan struct{})
			runner := TaskRunnerFunc(func(ctx context.Context, tk *models.Task) (*models.LogSession, error) {
				switch calls.Add(1) {
				case 1: // the claim that goes stale
					close(staleStarted)
					if _, ok := await(t, callSleep, "the go-ahead to call sleep"); !ok {
						return nil, ctx.Err()
					}
					// The production tool, on the stale run's own context:
					// its wake handler is the one the runner installed.
					resp, err := sleep.Run(ctx, fantasy.ToolCall{
						ID: "call-sleep", Name: "sleep",
						Input: `{"seconds":3600,"note":"check the deploy"}`,
					})
					if err != nil {
						t.Errorf("sleep: %v", err)
					}
					slept <- resp
					close(sleepReturned)
					// Return only once the next claim is tracked, so the
					// stale run reads its markers after the takeover.
					await(t, nextTracked, "the next claim to be tracked")
					return nil, ctx.Err()
				case 2: // the next claim
					close(nextTracked)
					nextStarted <- ctx
					select {
					case <-release:
						return &models.LogSession{ID: "s-" + tk.ID.String(), Messages: []models.LogMessage{{ID: "a1", Role: "assistant", Content: "Report sent."}}}, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				default:
					t.Error("the task ran a third time")
					return nil, nil
				}
			})
			// DrainGrace -1: a test that fails early shuts the pool down at
			// once, cancelling whatever run it left waiting.
			pool := newOutcomeTestPool(store, runner, Config{MaxConcurrentAgents: 2, DrainGrace: -1})
			var claims atomic.Int32
			pool.afterClaim = func(*models.Task, uuid.UUID) {
				if claims.Add(1) == 2 && tc.beforeTracked {
					close(callSleep)
					await(t, sleepReturned, "the stale run's sleep to return")
				}
			}
			runPool(t, pool)

			if _, ok := await(t, staleStarted, "the task's first run"); !ok {
				t.FailNow()
			}
			expireAndRecover(t, pool, store, task.ID)
			nextCtx, ok := await(t, nextStarted, "the pool to claim the task again")
			if !ok {
				t.FailNow()
			}
			if !tc.beforeTracked {
				close(callSleep)
			}
			resp, ok := await(t, slept, "the stale run's sleep")
			if !ok {
				t.FailNow()
			}

			if refused := resp.IsError && strings.Contains(resp.Content, "could not park"); refused != tc.refused {
				t.Errorf("the stale run's sleep answered %q (error %v), want refused = %v", resp.Content, resp.IsError, tc.refused)
			}
			if nextCtx.Err() != nil {
				t.Errorf("the stale run's sleep cancelled the next claim's run (%v)", context.Cause(nextCtx))
			}

			close(release)
			waitFor(t, 10*time.Second, func() bool { return pool.ActiveTasks() == 0 })
			row, err := store.GetTask(task.ID)
			if err != nil {
				t.Fatalf("GetTask: %v", err)
			}
			if row.Status != models.TaskStatusSuccess {
				t.Errorf("task status = %s, want %s: the next claim's run ended on the stale run's sleep", row.Status, models.TaskStatusSuccess)
			}
			if row.WakeCycles != 0 || row.WakeNote != "" {
				t.Errorf("wake_cycles = %d, wake_note = %q, want no park", row.WakeCycles, row.WakeNote)
			}
		})
	}
}

// A stop reaches the claim the pool holds for the task when it lands (the
// caller knows only the task): its marker is that claim's, and its cancel
// that claim's context. If the task's next claim takes over before the
// stopped run reads its markers, the next run is neither cancelled nor ended
// "stopped" by a stop it was never sent. (In production the stop has
// cancelled the row by then, so the next claim's start is refused and it
// reads who stopped it from the record: TestAStopInTheNextClaimsWindow.)
func TestAStopIsTheClaimItReached(t *testing.T) {
	t.Parallel()

	taskID, first, next := uuid.New(), uuid.New(), uuid.New()
	pool := NewPool(nil, nil, Config{MaxConcurrentAgents: 1})
	claim := func(token uuid.UUID) context.Context {
		ctx, cancel := context.WithCancelCause(t.Context())
		pool.mu.Lock()
		pool.active[taskID] = activeRun{token: token, cancel: func() { cancel(nil) }, cancelCause: cancel}
		pool.mu.Unlock()
		return ctx
	}

	firstCtx := claim(first)
	if !pool.InterruptRun(taskID, "alice") {
		t.Fatal("InterruptRun found no run")
	}
	if firstCtx.Err() == nil {
		t.Error("the stop did not cancel the claim it reached")
	}
	nextCtx := claim(next) // the next claim takes over (tryClaim's overwrite)
	if m := pool.takeRunMarkers(taskID, next); m.stopped {
		t.Errorf("the next claim took the stop sent to the one before it (stopped by %q)", m.stoppedBy)
	}
	if nextCtx.Err() != nil {
		t.Error("the stop sent to one claim cancelled the next")
	}

	// A stop that lands now reaches the claim that holds the task now.
	if !pool.InterruptRun(taskID, "bob") {
		t.Fatal("InterruptRun found no run")
	}
	if nextCtx.Err() == nil {
		t.Error("a stop that landed while the next claim held the task did not cancel it")
	}
	if m := pool.takeRunMarkers(taskID, next); !m.stopped || m.stoppedBy != "bob" {
		t.Errorf("the next claim's markers = %+v, want stopped by bob", m)
	}
}

// The one ordering in which a stop meets two claims (it takes another
// process's lease recovery, see expireAndRecover): the task's next claim
// commits while the stale run still holds it in the pool, and the stop lands
// in between. The interrupt reaches the stale run, and the next run never
// starts: its start report is refused (the row is cancelled), and it ends
// stopped, attributed from the stop's record rather than from the stale
// claim's marker.
func TestAStopInTheNextClaimsWindow(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	task := seedOutcomeTask(t, store, 3)

	var calls atomic.Int32
	staleStarted := make(chan struct{})
	var pool *Pool
	holder := func(taskID uuid.UUID) uuid.UUID {
		pool.mu.Lock()
		defer pool.mu.Unlock()
		return pool.active[taskID].token
	}
	runner := TaskRunnerFunc(func(ctx context.Context, tk *models.Task) (*models.LogSession, error) {
		if calls.Add(1) == 1 {
			mine := holder(tk.ID)
			close(staleStarted)
			<-ctx.Done()
			// Return only once the next claim is tracked, so the stale run
			// reads its markers after the takeover.
			deadline := time.Now().Add(10 * time.Second)
			for holder(tk.ID) == mine && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			return nil, ctx.Err()
		}
		t.Error("the next claim's run started on a stopped task")
		return nil, nil
	})
	pool = newOutcomeTestPool(store, runner, Config{MaxConcurrentAgents: 2, DrainGrace: -1})
	store.SetRunStopper(pool.InterruptRun)
	var claims atomic.Int32
	pool.afterClaim = func(tk *models.Task, _ uuid.UUID) {
		if claims.Add(1) != 2 {
			return
		}
		_, interrupted, err := store.StopTask(tk.ID, "alice@example.com", "chat")
		if err != nil || !interrupted {
			t.Errorf("StopTask: interrupted %v, err %v; want the stale run interrupted", interrupted, err)
		}
	}
	runPool(t, pool)

	if _, ok := await(t, staleStarted, "the task's first run"); !ok {
		t.FailNow()
	}
	expireAndRecover(t, pool, store, task.ID)
	waitFor(t, 10*time.Second, func() bool { return claims.Load() == 2 && pool.ActiveTasks() == 0 })

	row, err := store.GetTask(task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if row.Status != models.TaskStatusCancelled {
		t.Errorf("task status = %s, want %s", row.Status, models.TaskStatusCancelled)
	}
	session, err := store.GetLog(task.ID)
	if err != nil || session == nil {
		t.Fatalf("GetLog: %v (%v)", err, session)
	}
	var transcript strings.Builder
	for _, m := range session.Messages {
		transcript.WriteString(m.Content + "\n")
	}
	if !strings.Contains(transcript.String(), "Task stopped by alice@example.com") {
		t.Errorf("transcript = %q, want the stop attributed to alice@example.com", transcript.String())
	}
}
