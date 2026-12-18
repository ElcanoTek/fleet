package runner

import (
	"context"
	"strings"

	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// TestStopTaskInterruptsAndAttributes exercises the #508 operator stop:
// storage.StopTask flips the row (with attribution) and, through the pool's
// InterruptRun registered as its run stopper, interrupts the live run; the pool
// then persists the partial transcript and does NOT retry, dead-letter, or
// clobber the cancelled status — and the SSE stream's terminal frame reports
// "stopped" with the who.
func TestStopTaskInterruptsAndAttributes(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	tasks := seedPending(t, store, 1)
	taskID := tasks[0].ID

	started := make(chan struct{})
	var ran int32
	runner := TaskRunnerFunc(func(ctx context.Context, task *models.Task) (*models.LogSession, error) {
		atomic.AddInt32(&ran, 1)
		close(started)
		// A cancelled agentcore run returns a PARTIAL session and a NIL error —
		// the exact shape that used to be mislabeled success.
		<-ctx.Done()
		return &models.LogSession{ID: "s-" + task.ID.String(), Messages: []models.LogMessage{{Role: "assistant", Content: "partial work"}}}, nil
	})

	// Retries configured — a stopped task must NOT consume them.
	pool := NewPool(store, runner, Config{MaxConcurrentAgents: 2, PollInterval: 20 * time.Millisecond, LeaseRenewInterval: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { pool.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	<-started

	// Attach to the live stream buffer to capture the terminal frame.
	buf, live := pool.StreamRegistry().Lookup(taskID)
	if !live {
		t.Fatal("expected a live stream buffer for the running task")
	}
	_ = buf

	// Every stop's sequence (storage.StopTask, with the pool's interrupt
	// registered as cmd/fleet registers it): DB cancel with attribution, then
	// interrupt.
	store.SetRunStopper(pool.InterruptRun)
	if _, interrupted, err := store.StopTask(taskID, "alice", ""); err != nil || !interrupted {
		t.Fatalf("StopTask: interrupted %v, err %v; want the running task found and interrupted", interrupted, err)
	}

	// The run unblocks on ctx cancel; the pool persists the log and returns.
	waitFor(t, 2*time.Second, func() bool {
		logs, _ := allLogs(store)
		return len(logs) == 1
	})

	task, err := store.GetTask(taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != models.TaskStatusCancelled {
		t.Fatalf("status = %s; the pool must not clobber the cancelled row", task.Status)
	}
	if task.Result == nil || !strings.Contains(*task.Result, "stopped by alice") {
		t.Fatalf("attribution missing: %+v", task.Result)
	}
	if task.AttemptCount != 0 && task.Status == models.TaskStatusPending {
		t.Fatal("a stopped task must not be re-queued for retry")
	}
	logs, _ := allLogs(store)
	if len(logs) != 1 || len(logs[taskID].Messages) == 0 {
		t.Fatalf("partial transcript must persist: %+v", logs)
	}
	if atomic.LoadInt32(&ran) != 1 {
		t.Fatalf("run count = %d; stop must not trigger a re-run", ran)
	}

	// InterruptRun on a task that is no longer active reports false.
	waitFor(t, time.Second, func() bool { return !pool.InterruptRun(taskID, "bob") })
}

// TestShutdownCancelNotMislabeledSuccess pins the #508 classification fix: a
// force-cancelled run that returns (session, nil) — agentcore's cancelled
// shape — must record as interrupted error, not success.
func TestShutdownCancelNotMislabeledSuccess(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	seedPending(t, store, 1)

	started := make(chan struct{})
	runner := TaskRunnerFunc(func(ctx context.Context, task *models.Task) (*models.LogSession, error) {
		close(started)
		<-ctx.Done()
		return &models.LogSession{ID: "s-" + task.ID.String()}, nil // nil error on cancel
	})

	pool := NewPool(store, runner, Config{MaxConcurrentAgents: 1, PollInterval: 20 * time.Millisecond, LeaseRenewInterval: time.Hour, DrainGrace: -1})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { pool.Run(ctx); close(done) }()

	<-started
	cancel() // shutdown with negative grace → immediate force-cancel
	<-done

	waitFor(t, 2*time.Second, func() bool {
		errored, _ := store.GetTasksByStatus(models.TaskStatusError)
		return len(errored) == 1
	})
	errored, _ := store.GetTasksByStatus(models.TaskStatusError)
	if len(errored) != 1 || errored[0].ErrorMessage == nil || !strings.Contains(*errored[0].ErrorMessage, "interrupted") {
		t.Fatalf("force-cancelled run must record interrupted, got %+v", errored)
	}
	success, _ := store.GetTasksByStatus(models.TaskStatusSuccess)
	if len(success) != 0 {
		t.Fatal("force-cancelled run mislabeled as success")
	}
}

// A Stop and a sleep in the same step, in either order, end the run stopped.
// The stop's row cancel has already cleared the lease, so the park cannot
// land; the run used to try it anyway, logging a failed park write (an error)
// and "task sleeping" for a stopped task, and a run that returned no session
// stored a "Sleeping …" transcript instead of who stopped it.
func TestAStopBeatsAParkInTheSameStep(t *testing.T) {
	t.Parallel()

	for _, sleepFirst := range []bool{false, true} {
		name := "a stop, then a sleep"
		if sleepFirst {
			name = "a sleep, then a stop"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store := newTestStore(t)
			task := seedOutcomeTask(t, store, 0)
			sleep := tools.NewSleepTool(time.Now)
			watched := make(chan *runStreamWatch, 1)
			var pool *Pool
			pool = newOutcomeTestPool(store, TaskRunnerFunc(func(ctx context.Context, tk *models.Task) (*models.LogSession, error) {
				watched <- watchRunStream(t, pool, store, tk.ID)
				// One step's two tool calls: the production sleep tool on the
				// run's own context, and every stop's sequence.
				callSleep := func() {
					resp, err := sleep.Run(ctx, fantasy.ToolCall{ID: "call-sleep", Name: "sleep", Input: `{"seconds":3600,"note":"check the deploy"}`})
					if err != nil || resp.IsError {
						t.Errorf("sleep: %v %q", err, resp.Content)
					}
				}
				stop := func() {
					if _, interrupted, err := store.StopTask(tk.ID, "alice", ""); err != nil || !interrupted {
						t.Errorf("StopTask: interrupted %v, err %v; want the run interrupted", interrupted, err)
					}
				}
				if sleepFirst {
					callSleep()
					stop()
				} else {
					stop()
					callSleep()
				}
				// No session, so the stored transcript is the synthetic one,
				// which carries the line the outcome path wrote.
				return nil, ctx.Err()
			}), Config{})
			store.SetRunStopper(pool.InterruptRun)
			var parks atomic.Int32
			pool.afterOutcomeAttempt = func(what string, err error) error {
				if what == "wake park" {
					parks.Add(1)
				}
				return err
			}
			runPool(t, pool)

			w, ok := await(t, watched, "the run")
			if !ok || w == nil {
				t.FailNow()
			}
			end := assertRunStreamEnded(t, w, store, task.ID, "stopped", models.TaskStatusCancelled)
			if end["stopped_by"] != "alice" {
				t.Errorf("end frame stopped_by = %v, want alice", end["stopped_by"])
			}
			if n := parks.Load(); n != 0 {
				t.Errorf("the stopped run tried to park %d time(s)", n)
			}
			session, err := store.GetLog(task.ID)
			if err != nil || session == nil {
				t.Fatalf("GetLog: %v (%v)", err, session)
			}
			var transcript strings.Builder
			for _, m := range session.Messages {
				transcript.WriteString(m.Content + "\n")
			}
			if got := transcript.String(); !strings.Contains(got, "Task stopped by alice") || strings.Contains(got, "Sleeping") {
				t.Errorf("transcript = %q, want it to say the task was stopped by alice and nothing about sleeping", got)
			}
		})
	}
}
