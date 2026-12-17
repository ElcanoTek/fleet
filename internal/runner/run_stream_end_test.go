package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// endFrameProbe is an SSE client of a run's stream. When the run's end frame
// reaches it, it reads the task row, so a test can check the run recorded
// its outcome before it said how it ended.
type endFrameProbe struct {
	store  *storage.Storage
	taskID uuid.UUID
	header http.Header

	mu       sync.Mutex
	rowAtEnd models.TaskStatus
}

func (p *endFrameProbe) Header() http.Header { return p.header }
func (p *endFrameProbe) WriteHeader(int)     {}
func (p *endFrameProbe) Flush()              {}

func (p *endFrameProbe) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte(`"type":"status"`)) && !bytes.Contains(b, []byte(`"status":"running"`)) {
		if row, err := p.store.GetTask(p.taskID); err == nil && row != nil {
			p.mu.Lock()
			p.rowAtEnd = row.Status
			p.mu.Unlock()
		}
	}
	return len(b), nil
}

func (p *endFrameProbe) statusAtEnd() models.TaskStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rowAtEnd
}

// slowStatusWrites makes every write that moves taskID into one of statuses
// wait delay before it commits: a BEFORE UPDATE trigger sleeps. A run that
// told its stream's clients how it ended before it recorded that outcome is
// then caught every time, not by luck: the probe reads the row while the
// write is still asleep and uncommitted (a plain read does not wait on its
// lock). Each test runs on a database clone of its own, so the trigger
// reaches no other test.
func slowStatusWrites(t *testing.T, store *storage.Storage, taskID uuid.UUID, delay time.Duration, statuses ...models.TaskStatus) {
	t.Helper()
	quoted := make([]string, len(statuses))
	for i, st := range statuses {
		quoted[i] = "'" + string(st) + "'"
	}
	conn := store.DB().Conn()
	for _, stmt := range []string{
		fmt.Sprintf(`CREATE FUNCTION runner_test_slow_status_write() RETURNS trigger AS $$
			BEGIN
				IF NEW.id = '%s'::uuid AND NEW.status IN (%s) AND OLD.status IS DISTINCT FROM NEW.status THEN
					PERFORM pg_sleep(%g);
				END IF;
				RETURN NEW;
			END
			$$ LANGUAGE plpgsql`, taskID, strings.Join(quoted, ", "), delay.Seconds()),
		`CREATE TRIGGER runner_test_slow_status_write BEFORE UPDATE ON tasks
			FOR EACH ROW EXECUTE FUNCTION runner_test_slow_status_write()`,
	} {
		if _, err := conn.ExecContext(t.Context(), stmt); err != nil {
			t.Fatalf("install slow write: %v", err)
		}
	}
}

// runStreamWatch is what a test captures of one run's stream while it runs:
// the buffer, and a probe attached to it as a live client.
type runStreamWatch struct {
	buf      *taskStreamBuffer
	probe    *endFrameProbe
	detached chan struct{}
}

// watchRunStream attaches a probe to the stream of the run that is running
// taskID. Called from inside the run, so the buffer is this run's, and it
// returns once the probe is subscribed: it receives the end frame live.
func watchRunStream(t *testing.T, pool *Pool, store *storage.Storage, taskID uuid.UUID) *runStreamWatch {
	t.Helper()
	stream, ok := pool.StreamRegistry().Lookup(taskID)
	if !ok {
		t.Error("the run has no stream")
		return nil
	}
	w := &runStreamWatch{
		buf:      stream.(*taskStreamBuffer),
		probe:    &endFrameProbe{store: store, taskID: taskID, header: http.Header{}},
		detached: make(chan struct{}),
	}
	go func() {
		defer close(w.detached)
		_ = w.buf.Attach(context.Background(), 0, w.probe)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		w.buf.mu.Lock()
		subscribed := len(w.buf.subscribers) > 0
		w.buf.mu.Unlock()
		if subscribed {
			return w
		}
		if time.Now().After(deadline) {
			t.Error("the probe never subscribed to the run's stream")
			return w
		}
		time.Sleep(time.Millisecond)
	}
}

// assertRunStreamEnded checks how the run's stream ended: sealed, with exactly
// one end frame, last, saying want; the task holds wantRow; and the probe, a
// live client, was told only after the run recorded that outcome (the row
// already held wantRow when the frame reached it). It returns the end frame.
func assertRunStreamEnded(t *testing.T, w *runStreamWatch, store *storage.Storage, taskID uuid.UUID, want string, wantRow models.TaskStatus) map[string]any {
	t.Helper()
	waitFor(t, 10*time.Second, func() bool { return !w.buf.InFlight() })
	select {
	case <-w.detached:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream sealed but its client was not let go")
	}

	w.buf.mu.Lock()
	events := append([]taskStreamEvent(nil), w.buf.events...)
	w.buf.mu.Unlock()
	var ends []map[string]any
	var last map[string]any
	for _, ev := range events {
		var frame map[string]any
		if err := json.Unmarshal(ev.Data, &frame); err != nil {
			t.Fatalf("decode frame %q: %v", ev.Data, err)
		}
		last = frame
		if ev.Name == "status" && frame["status"] != "running" {
			ends = append(ends, frame)
		}
	}
	if len(ends) != 1 {
		t.Fatalf("end frames = %v, want exactly one (%q)", ends, want)
	}
	if got := ends[0]["status"]; got != want {
		t.Errorf("end frame says %v, want %q", got, want)
	}
	if last == nil || last["status"] != ends[0]["status"] || last["type"] != "status" {
		t.Errorf("last frame = %v, want the end frame", last)
	}

	if got := w.probe.statusAtEnd(); got != wantRow {
		t.Errorf("when the end frame reached a client the task was %s, want %s: the stream ended before the run recorded its outcome", got, wantRow)
	}
	row, err := store.GetTask(taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if row.Status != wantRow {
		t.Errorf("task status = %s, want %s", row.Status, wantRow)
	}
	return ends[0]
}

// Every way a run can end closes its stream the same way: the outcome is
// recorded, then exactly one end frame says how the run ended, in the word the
// task's stored outcome maps to (the word a replay of its stored log ends
// with), then the stream seals. A run that panicked used to seal its stream
// with no end frame (the frame's defer was registered after the run), and the
// Operations Center's live view polled it every 500 ms until it was evicted.
// A park whose write did not land said "sleeping" although the task was never
// parked.
func TestRunStreamEndsOnceOnEveryExitPath(t *testing.T) {
	t.Parallel()

	type runFunc func(t *testing.T, pool *Pool, store *storage.Storage, stopPool func(), ctx context.Context, tk *models.Task) (*models.LogSession, error)
	session := func(tk *models.Task) *models.LogSession {
		return &models.LogSession{ID: "s-" + tk.ID.String(), Messages: []models.LogMessage{{ID: "a1", Role: "assistant", Content: "Report sent."}}}
	}
	// stop is every stop's sequence, storage.StopTask with this pool's
	// interrupt registered as cmd/fleet registers it: the row is cancelled
	// with the attribution, then the live run is interrupted.
	stop := func(t *testing.T, pool *Pool, store *storage.Storage, id uuid.UUID) {
		t.Helper()
		store.SetRunStopper(pool.StopTask)
		if _, interrupted, err := store.StopTask(id, "alice", "stopped by alice"); err != nil || !interrupted {
			t.Errorf("StopTask: interrupted %v, err %v; want the run found and interrupted", interrupted, err)
		}
	}

	cases := []struct {
		name       string
		maxRetries int
		cfg        Config
		// setup runs before the pool starts.
		setup func(t *testing.T, pool *Pool, store *storage.Storage, task *models.Task)
		run   runFunc
		word  string
		row   models.TaskStatus
		// stoppedBy is the end frame's stopped_by, for a stopped run.
		stoppedBy string
	}{
		{
			name: "success",
			run: func(_ *testing.T, _ *Pool, _ *storage.Storage, _ func(), _ context.Context, tk *models.Task) (*models.LogSession, error) {
				return session(tk), nil
			},
			word: "succeeded", row: models.TaskStatusSuccess,
		},
		{
			name: "a run error, dead-lettered (a sandbox that could not start)",
			run: func(_ *testing.T, _ *Pool, _ *storage.Storage, _ func(), _ context.Context, _ *models.Task) (*models.LogSession, error) {
				return nil, errors.New("sandbox unavailable")
			},
			word: "failed", row: models.TaskStatusDeadLettered,
		},
		{
			name:       "a run error retried after a backoff",
			maxRetries: 2,
			run: func(_ *testing.T, _ *Pool, _ *storage.Storage, _ func(), _ context.Context, _ *models.Task) (*models.LogSession, error) {
				return nil, retryableErr()
			},
			word: "failed", row: models.TaskStatusScheduled,
		},
		{
			name: "a connector outage, re-run later",
			run: func(_ *testing.T, _ *Pool, _ *storage.Storage, _ func(), _ context.Context, _ *models.Task) (*models.LogSession, error) {
				return nil, fmt.Errorf("open MCP scope: %w", agentcore.ErrConnectorUnavailable)
			},
			word: "failed", row: models.TaskStatusScheduled,
		},
		{
			name:       "a self-audit abort",
			maxRetries: 3,
			run: func(_ *testing.T, _ *Pool, _ *storage.Storage, _ func(), _ context.Context, tk *models.Task) (*models.LogSession, error) {
				return session(tk), fmt.Errorf("%w: page unchanged, nothing published", agentcore.ErrAuditAborted)
			},
			word: "failed", row: models.TaskStatusError,
		},
		{
			name: "a panic in the run",
			// The panic's error is recorded by the worker's recovery, after
			// the run unwound: slowed, so a stream that ended first is caught.
			setup: func(t *testing.T, _ *Pool, store *storage.Storage, task *models.Task) {
				slowStatusWrites(t, store, task.ID, 2*time.Second, models.TaskStatusError)
			},
			run: func(_ *testing.T, _ *Pool, _ *storage.Storage, _ func(), _ context.Context, _ *models.Task) (*models.LogSession, error) {
				panic("run exploded")
			},
			word: "failed", row: models.TaskStatusError,
		},
		{
			name: "a panic before the success commit",
			setup: func(t *testing.T, pool *Pool, store *storage.Storage, task *models.Task) {
				pool.beforeSuccessCommit = func(*models.Task, uuid.UUID) { panic("bookkeeping exploded") }
				slowStatusWrites(t, store, task.ID, 2*time.Second, models.TaskStatusError)
			},
			run: func(_ *testing.T, _ *Pool, _ *storage.Storage, _ func(), _ context.Context, tk *models.Task) (*models.LogSession, error) {
				return session(tk), nil
			},
			word: "failed", row: models.TaskStatusError,
		},
		{
			name: "a panic after an operator stop",
			run: func(t *testing.T, pool *Pool, store *storage.Storage, _ func(), _ context.Context, tk *models.Task) (*models.LogSession, error) {
				stop(t, pool, store, tk.ID)
				panic("run exploded while stopping")
			},
			word: "stopped", row: models.TaskStatusCancelled, stoppedBy: "alice",
		},
		{
			name: "an operator stop",
			run: func(t *testing.T, pool *Pool, store *storage.Storage, _ func(), ctx context.Context, tk *models.Task) (*models.LogSession, error) {
				stop(t, pool, store, tk.ID)
				<-ctx.Done()
				return session(tk), nil
			},
			word: "stopped", row: models.TaskStatusCancelled, stoppedBy: "alice",
		},
		{
			// The run had already read its stop marker (there was none) and
			// was committing its success when the stop came in: the cancel
			// fences the success write off, and the stop is what ended it.
			name: "a stop that comes after the run read its markers",
			setup: func(t *testing.T, pool *Pool, store *storage.Storage, _ *models.Task) {
				pool.beforeSuccessCommit = func(tk *models.Task, _ uuid.UUID) { stop(t, pool, store, tk.ID) }
			},
			run: func(_ *testing.T, _ *Pool, _ *storage.Storage, _ func(), _ context.Context, tk *models.Task) (*models.LogSession, error) {
				return session(tk), nil
			},
			word: "stopped", row: models.TaskStatusCancelled, stoppedBy: "alice",
		},
		{
			name: "a wake park",
			run: func(_ *testing.T, pool *Pool, _ *storage.Storage, _ func(), _ context.Context, tk *models.Task) (*models.LogSession, error) {
				if err := pool.wakeHandlerFor(tk)(tools.WakeSpec{WakeAt: time.Now().Add(time.Hour)}); err != nil {
					return nil, err
				}
				return session(tk), nil
			},
			word: "sleeping", row: models.TaskStatusPausedAwaitingWake,
		},
		{
			name: "a wake park the database refuses",
			setup: func(t *testing.T, _ *Pool, store *storage.Storage, task *models.Task) {
				failStatusWrites(t, store, task.ID, 1<<30, "23514", models.TaskStatusPausedAwaitingWake)
			},
			run: func(_ *testing.T, pool *Pool, _ *storage.Storage, _ func(), _ context.Context, tk *models.Task) (*models.LogSession, error) {
				if err := pool.wakeHandlerFor(tk)(tools.WakeSpec{WakeAt: time.Now().Add(time.Hour)}); err != nil {
					return nil, err
				}
				return session(tk), nil
			},
			// Never parked: the row is left running, and lease recovery
			// dead-letters the finished run.
			word: "failed", row: models.TaskStatusRunning,
		},
		{
			name: "an ask pause",
			run: func(_ *testing.T, pool *Pool, _ *storage.Storage, _ func(), _ context.Context, tk *models.Task) (*models.LogSession, error) {
				pool.mu.Lock()
				pool.pauseRequested[tk.ID] = "which environment?"
				pool.mu.Unlock()
				return session(tk), nil
			},
			word: "paused", row: models.TaskStatusPausedAwaitingInput,
		},
		{
			name: "the wall-clock timeout",
			cfg:  Config{WallClockTimeout: 100 * time.Millisecond},
			run: func(_ *testing.T, _ *Pool, _ *storage.Storage, _ func(), ctx context.Context, _ *models.Task) (*models.LogSession, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
			word: "failed", row: models.TaskStatusError,
		},
		{
			name: "a shutdown that interrupts the run",
			cfg:  Config{DrainGrace: -1}, // force-cancels at once
			run: func(_ *testing.T, _ *Pool, _ *storage.Storage, stopPool func(), ctx context.Context, _ *models.Task) (*models.LogSession, error) {
				go stopPool()
				<-ctx.Done()
				return nil, ctx.Err()
			},
			word: "failed", row: models.TaskStatusError,
		},
		{
			name: "a success write that never lands before shutdown",
			cfg:  Config{DrainGrace: -1},
			setup: func(t *testing.T, pool *Pool, store *storage.Storage, task *models.Task) {
				failStatusWrites(t, store, task.ID, 1<<30, "57P01", models.TaskStatusSuccess)
				pool.outcomeShutdownWindow = 200 * time.Millisecond
			},
			run: func(_ *testing.T, _ *Pool, _ *storage.Storage, stopPool func(), _ context.Context, tk *models.Task) (*models.LogSession, error) {
				// Shut down while the success write is still being retried.
				go func() { time.Sleep(300 * time.Millisecond); stopPool() }()
				return session(tk), nil
			},
			// The row stays running, marked finished: lease recovery
			// dead-letters it rather than run it again.
			word: "failed", row: models.TaskStatusRunning,
		},
		{
			name: "a lost lease",
			run: func(t *testing.T, pool *Pool, store *storage.Storage, _ func(), ctx context.Context, tk *models.Task) (*models.LogSession, error) {
				// Recovery re-queued the task and a fresh claim took it.
				if _, err := store.DB().Conn().ExecContext(context.Background(),
					`UPDATE tasks SET lease_owner = $1 WHERE id = $2`, uuid.New().String(), tk.ID); err != nil {
					t.Errorf("steal lease: %v", err)
				}
				pool.renewActiveLeases()
				<-ctx.Done()
				return nil, ctx.Err()
			},
			// The task's outcome belongs to the claim that holds it now.
			word: "failed", row: models.TaskStatusRunning,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := newTestStore(t)
			task := seedOutcomeTask(t, store, tc.maxRetries)
			var pool *Pool
			var stopPool func()
			ready := make(chan struct{}) // stopPool is set
			watched := make(chan *runStreamWatch, 1)
			pool = newOutcomeTestPool(store, TaskRunnerFunc(func(ctx context.Context, tk *models.Task) (*models.LogSession, error) {
				<-ready
				select {
				case watched <- watchRunStream(t, pool, store, tk.ID):
				default:
					t.Error("the task ran twice")
				}
				return tc.run(t, pool, store, stopPool, ctx, tk)
			}), tc.cfg)
			if tc.setup != nil {
				tc.setup(t, pool, store, task)
			}
			stopPool = runPool(t, pool)
			close(ready)

			var w *runStreamWatch
			select {
			case w = <-watched:
			case <-time.After(10 * time.Second):
				t.Fatal("the task never ran")
			}
			if w == nil {
				t.FailNow()
			}
			end := assertRunStreamEnded(t, w, store, task.ID, tc.word, tc.row)
			if got, _ := end["stopped_by"].(string); got != tc.stoppedBy {
				t.Errorf("end frame stopped_by = %q, want %q", got, tc.stoppedBy)
			}
		})
	}
}

// runEndWord says, for each status a recorded outcome can leave a task in,
// the word the task stream's replay of that task ends with
// (handlers.streamEndStatus), and "failed" for a run that recorded nothing
// unless an operator stopped it.
func TestRunEndWord(t *testing.T) {
	t.Parallel()

	want := map[models.TaskStatus]string{
		models.TaskStatusPending:             "failed",
		models.TaskStatusScheduled:           "failed", // a retry waiting out its backoff
		models.TaskStatusLeased:              "failed",
		models.TaskStatusRunning:             "failed",
		models.TaskStatusPausedAwaitingInput: "paused",
		models.TaskStatusPausedAwaitingWake:  "sleeping",
		models.TaskStatusSuccess:             "succeeded",
		models.TaskStatusError:               "failed",
		models.TaskStatusCancelled:           "stopped",
		models.TaskStatusDeadLettered:        "failed",
	}
	for _, status := range models.AllTaskStatuses {
		w, ok := want[status]
		if !ok {
			t.Errorf("no expected end word for %s: add it here", status)
			continue
		}
		for _, stopped := range []bool{false, true} {
			// A recorded outcome is what the task holds, stopped or not.
			if got := runEndWord(status, stopped); got != w {
				t.Errorf("runEndWord(%s, stopped=%v) = %q, want %q", status, stopped, got, w)
			}
		}
	}
	if got := runEndWord("", false); got != "failed" {
		t.Errorf("no recorded outcome: %q, want failed", got)
	}
	if got := runEndWord("", true); got != "stopped" {
		t.Errorf("no recorded outcome after an operator stop: %q, want stopped", got)
	}
}
