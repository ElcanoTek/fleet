package runner

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// A run whose row stops being its claim's between the claim's commit and the
// pool tracking it never starts. The window is real: a stop that lands in it
// cancels the row (clearing the lease) while its InterruptRun finds nothing to
// interrupt yet. The run used to log the refused start report and run the agent
// anyway, its tool calls and emails included, until its next lease renewal or
// its end, with a live view that ended "failed" while the row read cancelled.
// Now a cancelled row ends the run "stopped", attributed from the stop's
// record, and a row lease recovery took ends it as a lost lease; neither calls
// the agent.
func TestRunWhoseRowWasTakenBeforeItStartedNeverRuns(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		// take runs in the window between the claim's commit and the run's
		// entry in active.
		take func(t *testing.T, pool *Pool, task *models.Task, token uuid.UUID)
		word string
		row  models.TaskStatus
		// stoppedBy is the end frame's stopped_by; log is a line the
		// transcript holds.
		stoppedBy, log string
	}{
		{
			name: "a stop through StopTask",
			take: func(t *testing.T, pool *Pool, task *models.Task, _ uuid.UUID) {
				_, interrupted, err := pool.store.StopTask(task.ID, "alice@example.com", "chat")
				if err != nil {
					t.Errorf("StopTask: %v", err)
				}
				if interrupted {
					t.Error("InterruptRun reached a run the pool does not track yet: the test no longer lands in the window")
				}
			},
			word: "stopped", row: models.TaskStatusCancelled,
			stoppedBy: "alice@example.com", log: "Task stopped by alice@example.com",
		},
		{
			name: "a lease taken by recovery",
			take: func(t *testing.T, pool *Pool, task *models.Task, _ uuid.UUID) {
				if _, err := pool.store.DB().Conn().ExecContext(t.Context(),
					`UPDATE tasks SET lease_owner = $2 WHERE id = $1`, task.ID, uuid.NewString()); err != nil {
					t.Errorf("take the lease: %v", err)
				}
			},
			word: "failed", row: models.TaskStatusLeased,
			log: "this run's lease was lost",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := newTestStore(t)
			taskID := seedPending(t, store, 1)[0].ID

			var ran atomic.Int32
			runner := TaskRunnerFunc(func(_ context.Context, task *models.Task) (*models.LogSession, error) {
				ran.Add(1)
				return &models.LogSession{ID: "s-" + task.ID.String(), Messages: []models.LogMessage{{Role: "assistant", Content: "Digest sent."}}}, nil
			})
			pool := NewPool(store, runner, Config{MaxConcurrentAgents: 1, PollInterval: 20 * time.Millisecond, LeaseRenewInterval: time.Hour})
			store.SetRunStopper(pool.InterruptRun)
			var took atomic.Bool
			pool.afterClaim = func(task *models.Task, token uuid.UUID) {
				if took.CompareAndSwap(false, true) {
					tc.take(t, pool, task, token)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { pool.Run(ctx); close(done) }()
			defer func() { cancel(); <-done }()

			// The run's stream opens once the run is tracked, and ends after
			// its outcome is recorded.
			var buf *taskStreamBuffer
			waitFor(t, 10*time.Second, func() bool {
				stream, ok := pool.StreamRegistry().Lookup(taskID)
				if !ok || stream.InFlight() {
					return false
				}
				buf = stream.(*taskStreamBuffer)
				return true
			})

			if n := ran.Load(); n != 0 {
				t.Errorf("the agent ran %d time(s) for a run whose row was no longer its claim's", n)
			}
			buf.mu.Lock()
			events := append([]taskStreamEvent(nil), buf.events...)
			buf.mu.Unlock()
			var end map[string]any
			for _, ev := range events {
				var frame map[string]any
				if err := json.Unmarshal(ev.Data, &frame); err != nil {
					t.Fatalf("decode frame %q: %v", ev.Data, err)
				}
				if ev.Name == "status" {
					end = frame
				}
			}
			if end["status"] != tc.word {
				t.Errorf("the stream ended %v, want %q", end, tc.word)
			}
			if tc.stoppedBy != "" && end["stopped_by"] != tc.stoppedBy {
				t.Errorf("the stream's stopped_by = %v, want %q", end["stopped_by"], tc.stoppedBy)
			}

			row, err := store.GetTask(taskID)
			if err != nil {
				t.Fatalf("GetTask: %v", err)
			}
			if row.Status != tc.row {
				t.Errorf("task status = %s, want %s left as it was", row.Status, tc.row)
			}
			session, err := store.GetLog(taskID)
			if err != nil || session == nil {
				t.Fatalf("GetLog: %v (%v)", err, session)
			}
			var transcript strings.Builder
			for _, m := range session.Messages {
				transcript.WriteString(m.Content + "\n")
			}
			if !strings.Contains(transcript.String(), tc.log) {
				t.Errorf("transcript = %q, want it to say %q", transcript.String(), tc.log)
			}
		})
	}
}

// A run's markers (a stop, an ask pause, a wake park) are keyed by task, so
// they are a run's only while the pool's active entry carries that run's claim
// token (#581). A stale run (its lease recovered, the task re-claimed under a
// new token) must leave them to the fresh claim's run, or the stale run ends
// "stopped" or parked in its place and the run they were meant for loses them.
// And each marker names the claim it was recorded for: one recorded for an
// earlier claim, still there when the next claim takes over, is not the next
// claim's, or that run ends stopped or parked on a request it never made.
func TestRunMarkersAreTakenOnlyByTheClaimThatHoldsTheTask(t *testing.T) {
	t.Parallel()

	taskID, stale, fresh := uuid.New(), uuid.New(), uuid.New()
	markAll := func(pool *Pool, claim uuid.UUID) {
		pool.stopRequested[taskID] = claimMarker[string]{token: claim, value: "alice"}
		pool.pauseRequested[taskID] = claimMarker[string]{token: claim, value: "which environment?"}
		pool.wakeRequested[taskID] = claimMarker[tools.WakeSpec]{token: claim, value: tools.WakeSpec{Note: "later"}}
	}
	pool := &Pool{
		active:         map[uuid.UUID]activeRun{taskID: {token: fresh}},
		stopRequested:  map[uuid.UUID]claimMarker[string]{},
		pauseRequested: map[uuid.UUID]claimMarker[string]{},
		wakeRequested:  map[uuid.UUID]claimMarker[tools.WakeSpec]{},
	}
	markAll(pool, fresh)

	if m := pool.takeRunMarkers(taskID, stale); m.stopped || m.paused || m.wakeParked {
		t.Fatalf("a stale claim took the fresh claim's markers: %+v", m)
	}
	m := pool.takeRunMarkers(taskID, fresh)
	if !m.stopped || m.stoppedBy != "alice" || !m.paused || m.pauseQuestion != "which environment?" || !m.wakeParked || m.wake.Note != "later" {
		t.Fatalf("the claim holding the task got %+v, want all three markers", m)
	}
	if m := pool.takeRunMarkers(taskID, fresh); m.stopped || m.paused || m.wakeParked {
		t.Fatalf("the markers were taken twice: %+v", m)
	}

	// Recorded for the stale claim while it still held the task; the fresh
	// claim took over before the stale run read them.
	markAll(pool, stale)
	if m := pool.takeRunMarkers(taskID, fresh); m.stopped || m.paused || m.wakeParked {
		t.Fatalf("the fresh claim took markers recorded for the stale one: %+v", m)
	}
	if n := len(pool.stopRequested) + len(pool.pauseRequested) + len(pool.wakeRequested); n != 0 {
		t.Errorf("%d marker(s) of the stale claim left behind; the fresh claim's take drops them", n)
	}

	delete(pool.active, taskID)
	pool.stopRequested[taskID] = claimMarker[string]{token: fresh, value: "bob"}
	if m := pool.takeRunMarkers(taskID, fresh); m.stopped {
		t.Fatal("a claim no longer in active took a stop marker")
	}
}
