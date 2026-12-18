package runner

// Live SSE log streaming for in-progress scheduled tasks (#200).
//
// This is the scheduled-task analogue of internal/httpapi's turnBuffer: a
// per-task, in-memory event buffer that the HTTP layer's GET /tasks/{id}/stream
// handler can Attach to and tail while a task runs, with Last-Event-ID replay so
// a dropped browser EventSource reconnects without losing events. It deliberately
// mirrors turnBuffer's Emit/Attach/Finish (sans the Postgres persister — the
// authoritative captain's-log is still written to storage by submitLog at task
// completion exactly as before) so both code paths behave identically for the UI.
//
// The buffer satisfies agentcore.Observer, so the scheduled driver tees the run's
// real event stream into it via agentcore.WithStreamObserver — the SAME events the
// captain's-log writer consumes. No new event bus is invented and the interactive
// chat SSE is untouched.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// taskStreamRetainTTL is how long a finished task's buffer stays in the registry
// after Finish — long enough for a client that dropped mid-run (or that only
// connects right as the task ends) to attach and replay the complete stream. It
// mirrors the chat path's bufferRetainTTL intent at the 2-minute window the issue
// specifies; the orchestrator falls back to the persisted log after this window.
const taskStreamRetainTTL = 2 * time.Minute

// taskStreamMaxBytes caps a single task's in-memory event buffer (sliding window;
// oldest events evicted past the cap) so a chatty long run can't grow unbounded.
// Matches the chat default (5 MiB) — generous for a run log, bounded for safety.
const taskStreamMaxBytes = 5 << 20

// taskStreamHeartbeat pings an idle subscriber's socket so a long, quiet scheduled
// run (30+ minutes between events) doesn't trip an intermediary's idle timeout.
const taskStreamHeartbeat = 15 * time.Second

// taskStreamSubBuffer is the per-subscriber channel depth. A subscriber that
// can't keep up is evicted and reattaches from its Last-Event-ID (see Emit).
const taskStreamSubBuffer = 256

// taskStreamEvent is one already-serialized SSE frame. Data is the marshalled
// JSON payload so fan-out doesn't reserialize per subscriber (mirrors
// httpapi.bufferedEvent).
type taskStreamEvent struct {
	ID   uint64
	Name string
	Data []byte
}

// taskStreamBuffer is the single source of truth for one running task's event
// stream. Emit appends + fans out under a lock; Attach atomically snapshots the
// replay slice and registers a live subscription under the same lock so no event
// is missed between replay and live; Finish seals it (Emit becomes a no-op and all
// subscribers see EOF). It is the scheduled analogue of httpapi.turnBuffer.
type taskStreamBuffer struct {
	mu          sync.Mutex
	events      []taskStreamEvent
	subscribers map[uint64]chan taskStreamEvent
	nextSubID   uint64
	closed      bool
	// lastID is the id of the newest event emitted (the first gets lastID+1).
	// It outlives the sliding window, so ids stay monotonic after eviction,
	// and the registry starts it past every id an earlier run of the same
	// task used (see register).
	lastID uint64

	// maxBytes caps the cumulative size of buffered event Data (sliding window).
	// totalBytes tracks the running sum so eviction is O(evicted).
	maxBytes   int
	totalBytes int
}

// newTaskStreamBuffer builds an empty, open buffer.
func newTaskStreamBuffer() *taskStreamBuffer {
	return &taskStreamBuffer{
		subscribers: make(map[uint64]chan taskStreamEvent),
		maxBytes:    taskStreamMaxBytes,
	}
}

// Emit assigns a monotonic id, appends to the log, and non-blocking-sends to every
// live subscriber. A subscriber whose channel is full is evicted (it reattaches
// with Last-Event-ID and replays). Must NOT block — it runs on the agent's event
// path. After Finish it is a no-op.
func (b *taskStreamBuffer) Emit(event string, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		data = []byte(fmt.Sprintf(`{"marshal_error":%q}`, err.Error()))
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	// IDs are monotonic across the run even after eviction: count from the last
	// id emitted (not len(events), which shrinks when the window slides).
	b.lastID++
	ev := taskStreamEvent{ID: b.lastID, Name: event, Data: data}
	b.events = append(b.events, ev)
	b.totalBytes += len(data)

	// Sliding-window eviction: drop the oldest events once over the byte cap, always
	// keeping at least the newest so a reconnecting client still gets something.
	for b.maxBytes > 0 && b.totalBytes > b.maxBytes && len(b.events) > 1 {
		b.totalBytes -= len(b.events[0].Data)
		b.events = b.events[1:]
	}

	for subID, ch := range b.subscribers {
		select {
		case ch <- ev:
		default:
			close(ch)
			delete(b.subscribers, subID)
		}
	}
}

// Observe makes the buffer an agentcore.Observer so the scheduled run tees its
// real event stream here. It maps the run's internal event names onto the stable
// SSE event types the orchestrator UI tails (#200):
//
//   - text.delta   → agent_message  (an assistant output chunk)
//   - text.replace → agent_message with replace=true (authoritative final text)
//   - tool.call    → tool_call      (a tool invocation: name + raw JSON input)
//   - tool.result  → tool_result    (a tool result: name + output + error flag,
//     and not_run for a call not run because the run had ended)
//
// Reasoning / enforcement / context-pressure events are intentionally not
// forwarded to the live stream — they are loop internals, not run-log output the
// operator tails (the captain's-log writer still records the ones it persists).
// The lifecycle status events are emitted by the worker pool directly.
func (b *taskStreamBuffer) Observe(eventType string, payload map[string]any) {
	switch eventType {
	case "text.delta":
		text, _ := payload["text"].(string)
		if text == "" {
			return
		}
		b.Emit("agent_message", map[string]any{
			"type":    "agent_message",
			"role":    "assistant",
			"content": text,
		})
	case "text.replace":
		text, _ := payload["text"].(string)
		b.Emit("agent_message", map[string]any{
			"type":    "agent_message",
			"role":    "assistant",
			"content": text,
			"replace": true,
		})
	case "tool.call":
		b.Emit("tool_call", map[string]any{
			"type":    "tool_call",
			"call_id": payload["id"],
			"name":    payload["name"],
			"input":   payload["input"],
		})
	case "tool.result":
		isErr, _ := payload["is_err"].(bool)
		frame := map[string]any{
			"type":    "tool_result",
			"call_id": payload["id"],
			"name":    payload["name"],
			"output":  payload["text"],
			"error":   isErr,
		}
		// A call not run because the run had ended (agentcore's not_run):
		// the live view draws it as not run, as the stored log does.
		if notRun, _ := payload["not_run"].(bool); notRun {
			frame["not_run"] = true
		}
		b.Emit("tool_result", frame)
	case "fleet.context_checkpoint", "fleet.context_compacted", "fleet.completion_predicate":
		// The scheduled tool loop paused at the resend budget / the history was
		// compacted (docs/SCHEDULED-COMPACTION-CHECKPOINTS.md) / the task's
		// declared completion predicate finished the run without the model
		// verifier (docs/CONDITIONAL-TASK-COMPLETION.md). Forwarded so an
		// operator tailing the run sees why, instead of only finding the
		// breadcrumb in the session log afterwards.
		frame := map[string]any{"type": strings.TrimPrefix(eventType, "fleet.")}
		for k, v := range payload {
			frame[k] = v
		}
		b.Emit(frame["type"].(string), frame)
	}
}

// Finish seals the buffer: Emit becomes a no-op and every live subscriber channel
// is closed so its Attach goroutine sees EOF. Safe to call more than once; it
// reports true only on the call that actually sealed an open buffer, so the
// registry schedules the retain-window cleanup exactly once.
func (b *taskStreamBuffer) Finish() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false
	}
	b.closed = true
	for subID, ch := range b.subscribers {
		close(ch)
		delete(b.subscribers, subID)
	}
	return true
}

// InFlight reports whether the buffer is still open: Finish has not sealed it.
func (b *taskStreamBuffer) InFlight() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.closed
}

// Attach writes every event with ID > lastEventID to w in SSE framing, then
// streams subsequent events live until the buffer is sealed or ctx is cancelled
// (client disconnect). It sets the SSE headers + status line itself, so it must be
// called before any other write to w. Mirrors httpapi.turnBuffer.Attach.
func (b *taskStreamBuffer) Attach(ctx context.Context, lastEventID uint64, w http.ResponseWriter) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return errors.New("response writer does not support flushing")
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// Atomically grab the replay slice and register a live subscription under the
	// same lock the publisher uses, so no event is both replayed AND delivered live
	// (nor missed between them).
	b.mu.Lock()
	var replay []taskStreamEvent
	for _, e := range b.events {
		if e.ID > lastEventID {
			replay = append(replay, e)
		}
	}
	var ch chan taskStreamEvent
	var subID uint64
	if !b.closed {
		b.nextSubID++
		subID = b.nextSubID
		ch = make(chan taskStreamEvent, taskStreamSubBuffer)
		b.subscribers[subID] = ch
	}
	b.mu.Unlock()

	for _, e := range replay {
		if err := writeTaskStreamFrame(w, flusher, e); err != nil {
			b.unsubscribe(subID)
			return err
		}
	}

	// Buffer already sealed when we attached: replay is all there is.
	if ch == nil {
		return nil
	}

	var hb *time.Ticker
	var heartbeatC <-chan time.Time
	if taskStreamHeartbeat > 0 {
		hb = time.NewTicker(taskStreamHeartbeat)
		defer hb.Stop()
		heartbeatC = hb.C
	}

	for {
		select {
		case <-ctx.Done():
			b.unsubscribe(subID)
			return ctx.Err()
		case ev, ok := <-ch:
			if !ok {
				// Sealed by Finish — our subscription was closed.
				return nil
			}
			if err := writeTaskStreamFrame(w, flusher, ev); err != nil {
				b.unsubscribe(subID)
				return err
			}
			if hb != nil {
				hb.Reset(taskStreamHeartbeat)
			}
		case <-heartbeatC:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				b.unsubscribe(subID)
				return err
			}
			flusher.Flush()
		}
	}
}

func (b *taskStreamBuffer) unsubscribe(id uint64) {
	if id == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if ch, ok := b.subscribers[id]; ok {
		close(ch)
		delete(b.subscribers, id)
	}
}

// writeTaskStreamFrame formats one event as an SSE frame and flushes. A write
// error (client disconnect) propagates so Attach can unsubscribe.
func writeTaskStreamFrame(w http.ResponseWriter, flusher http.Flusher, e taskStreamEvent) error {
	if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.ID, e.Name, string(e.Data)); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}

// TaskStreamRegistry holds the live per-task stream buffers keyed by task UUID. A
// process has one (built by NewPool); the HTTP handler reaches it through an
// injected lookup so it can Attach a client to a running task. It is the
// scheduled analogue of httpapi.Server.inflight.
type TaskStreamRegistry struct {
	mu      sync.Mutex
	streams map[uuid.UUID]*taskStreamBuffer
}

// newTaskStreamRegistry builds an empty registry.
func newTaskStreamRegistry() *TaskStreamRegistry {
	return &TaskStreamRegistry{streams: make(map[uuid.UUID]*taskStreamBuffer)}
}

// register installs a fresh buffer for a task that is about to run and returns it.
//
// The new buffer's event ids start past every id an earlier run of the task
// could have used, so a client that reconnects with the last id it saw of that
// run (Last-Event-ID) cannot skip the first events of this one: from the wall
// clock in microseconds at registration (a run emits far fewer events than the
// microseconds it lasts, and the clock holds across a restart), or past the
// retained earlier buffer's last id if that is later (a clock stepped back).
func (r *TaskStreamRegistry) register(taskID uuid.UUID) *taskStreamBuffer {
	buf := newTaskStreamBuffer()
	base := uint64(max(time.Now().UnixMicro(), 0))
	r.mu.Lock()
	if prev, ok := r.streams[taskID]; ok {
		prev.mu.Lock()
		if prev.lastID >= base {
			base = prev.lastID + 1
		}
		prev.mu.Unlock()
	}
	buf.lastID = base
	r.streams[taskID] = buf
	r.mu.Unlock()
	return buf
}

// release seals the buffer and schedules its removal after the retain window, so a
// late-joining client can still replay the finished run before falling back to the
// persisted log. Idempotent: only the call that actually sealed the buffer arms
// the cleanup timer, so a defer + explicit call don't double-schedule.
func (r *TaskStreamRegistry) release(taskID uuid.UUID, buf *taskStreamBuffer) {
	if !buf.Finish() {
		return
	}
	time.AfterFunc(taskStreamRetainTTL, func() {
		r.mu.Lock()
		// Delete only if still the SAME buffer — a re-run of the task ID after the
		// window would have registered a new one we must not evict.
		if cur, ok := r.streams[taskID]; ok && cur == buf {
			delete(r.streams, taskID)
		}
		r.mu.Unlock()
	})
}

// Lookup returns the live (or recently-finished, still-retained) stream buffer for
// a task, or false when none exists. The HTTP handler uses it to decide between an
// SSE attach (live) and a one-shot replay of the persisted log (absent).
func (r *TaskStreamRegistry) Lookup(taskID uuid.UUID) (TaskStream, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	buf, ok := r.streams[taskID]
	if !ok {
		return nil, false
	}
	return buf, true
}

// TaskStream is the narrow read surface the HTTP handler needs from a buffer: it
// attaches a client to the live SSE stream with Last-Event-ID replay. Kept minimal
// so the handler doesn't depend on the buffer's internals.
type TaskStream interface {
	Attach(ctx context.Context, lastEventID uint64, w http.ResponseWriter) error
	// InFlight reports whether the run is still writing to the stream (it has
	// not been sealed): the handler serves a sealed one only for a row whose
	// run has ended, never as the stream of a run still to come.
	InFlight() bool
}

// runStream is one claimed run's live stream and what its end frame is decided
// from. tryClaim opens it before the run and ends it after everything the run
// does, a recovered panic's outcome write included (endRunStream), so every way
// a run ends closes its stream the same way: its outcome recorded, then one end
// frame, then the seal.
type runStream struct {
	buf *taskStreamBuffer
	// recorded is the status this run's recorded outcome left the task in
	// (recordOutcome notes it when a write lands); "" while there is none.
	recorded models.TaskStatus
	// stopped and stoppedBy carry the operator stop (#508) the run consumed.
	stopped   bool
	stoppedBy string
	// costUSD is what the run spent, for the end frame.
	costUSD float64
}

// runStreamKey carries a run's stream on its contexts.
type runStreamKey struct{}

// withRunStream puts the run's stream on ctx, so that recordOutcome notes on
// it the outcome every landed write records, whichever path wrote it.
func withRunStream(ctx context.Context, run *runStream) context.Context {
	return context.WithValue(ctx, runStreamKey{}, run)
}

// runStreamFrom returns the run's stream ctx carries, nil if none.
func runStreamFrom(ctx context.Context) *runStream {
	run, _ := ctx.Value(runStreamKey{}).(*runStream)
	return run
}

// openRunStream registers the live buffer of a run that is about to start.
func (p *Pool) openRunStream(taskID uuid.UUID) *runStream {
	return &runStream{buf: p.streams.register(taskID)}
}

// endRunStream writes a run's end frame and seals its stream; the registry then
// retains it briefly for late joiners. tryClaim defers it before its panic
// recovery, so it runs once the run's outcome is recorded, whichever way the
// run ended: an attached client always reads how the run ended, in the word the
// task's stored outcome maps to, before EOF. (A run that panicked used to seal
// its stream with no end frame — the frame's defer was registered after the
// run — and the Operations Center's live view polled it until it was evicted.)
// The handler relies on the same order: it serves a sealed stream only for a
// row that records how its run ended.
func (p *Pool) endRunStream(task *models.Task, token uuid.UUID, run *runStream) {
	stopped, stoppedBy := run.stopped, run.stoppedBy
	if !stopped {
		// An operator stop the run did not consume: it panicked first, or the
		// stop came in after it read its markers. The marker stays until
		// tryClaim's cleanup, which runs after this. Only a stop recorded
		// for this claim (claimMarker) is this run's.
		p.mu.Lock()
		if cur, ok := p.active[task.ID]; ok && cur.token == token {
			stoppedBy, stopped = markerFor(p.stopRequested, task.ID, token)
		}
		p.mu.Unlock()
	}
	word := runEndWord(run.recorded, stopped)
	frame := map[string]any{
		"type": "status", "status": word, "task_id": task.ID.String(), "cost_usd": run.costUSD,
	}
	if word == "stopped" {
		frame["stopped_by"] = stoppedBy
	}
	run.buf.Emit("status", frame)
	p.streams.release(task.ID, run.buf)
}

// runEndWord is the word a run's end frame says. For an outcome the run
// recorded, it is the word for the status that outcome left the task in — the
// word a replay of the stored log ends with (handlers.streamEndStatus) — and
// "failed" for a failure that sends the task to run again (SCHEDULED), which
// the stream cannot tell from one that ends it. A run that recorded no outcome
// was stopped by an operator, whose stop recorded the task cancelled, or did
// not finish: its lease was lost (the task's next state belongs to whoever
// holds it now), its outcome write never landed (lease recovery dead-letters
// it, or re-queues it when the write asked for another run), or it panicked
// and its error could not be recorded. Every stop goes through
// storage.StopTask, which calls this pool's InterruptRun; a run claimed in the
// instant before the pool tracked it finds its row cancelled when it starts
// and ends "stopped" without running (endUnstartedRun). Only a cancel written
// by another process, on a run already under way, reaches the run as a lost
// lease at its next renewal, so it reads "failed" while the task is
// CANCELLED. Fail closed: no run reads "succeeded", "sleeping" or "paused"
// unless that write landed.
func runEndWord(recorded models.TaskStatus, stopped bool) string {
	switch recorded {
	case models.TaskStatusSuccess:
		return "succeeded"
	case models.TaskStatusPausedAwaitingWake:
		return "sleeping"
	case models.TaskStatusPausedAwaitingInput:
		return "paused"
	case models.TaskStatusCancelled:
		return "stopped"
	case "":
		if stopped {
			return "stopped"
		}
		return "failed"
	default:
		// ERROR, DEAD_LETTERED, and SCHEDULED for a retry.
		return "failed"
	}
}

// Compile-time assertions: a buffer is both an Observer (the run tees into it) and
// a TaskStream (the handler attaches to it).
var (
	_ agentcore.Observer = (*taskStreamBuffer)(nil)
	_ TaskStream         = (*taskStreamBuffer)(nil)
)
