package handlers

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
)

// fakeStream is a trivial TaskStream double: it replays a fixed set of preformatted
// SSE frames (honoring lastEventID) so the handler's live path is exercised without
// the worker pool. flushRecorder below captures the output.
type fakeStream struct {
	frames []string // each already an SSE "id: N\nevent: X\ndata: …\n\n" block, 1-indexed by position
	sealed bool     // the run has finished writing it (the registry keeps it for late joiners)
}

func (f *fakeStream) InFlight() bool { return !f.sealed }

func (f *fakeStream) Attach(_ context.Context, lastEventID uint64, w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for i, frame := range f.frames {
		if uint64(i+1) <= lastEventID {
			continue
		}
		if _, err := fmt.Fprint(w, frame); err != nil {
			return err
		}
	}
	return nil
}

type flushRecorder struct {
	mu   sync.Mutex
	hdr  http.Header
	code int
	buf  bytes.Buffer
}

func newFlushRecorder() *flushRecorder       { return &flushRecorder{hdr: http.Header{}} }
func (r *flushRecorder) Header() http.Header { return r.hdr }
func (r *flushRecorder) WriteHeader(c int)   { r.code = c }
func (r *flushRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}
func (r *flushRecorder) Flush() {}
func (r *flushRecorder) Body() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.String()
}

func streamRouter(h *Handlers) *chi.Mux {
	r := chi.NewRouter()
	r.Use(asSeededSession)
	r.Get("/tasks/{task_id}/stream", h.StreamTaskLogs)
	return r
}

// addStreamTask persists the task row the stream endpoint's authorization gate
// resolves (#980): a transcript is only readable per-task, so the handler now
// loads the task on every path, live buffer or stored replay. In production the
// row always exists — a task cannot be running without one — so these fixtures
// persist it rather than streaming an id the scheduler never knew about.
func addStreamTask(t *testing.T, store *storage.Storage, taskID uuid.UUID, status models.TaskStatus) {
	t.Helper()
	if _, err := store.AddTask(&models.Task{
		ID:        taskID,
		Prompt:    "streamed task",
		Status:    status,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("AddTask: %v", err)
	}
}

// TestStreamTaskLogs_LivePath: when the task is in flight the handler attaches to
// the injected live buffer and streams its frames.
func TestStreamTaskLogs_LivePath(t *testing.T) {
	t.Parallel()

	h, store := setupTest(t)
	taskID := uuid.New()
	addStreamTask(t, store, taskID, models.TaskStatusRunning)
	stream := &fakeStream{frames: []string{
		"id: 1\nevent: status\ndata: {\"status\":\"running\"}\n\n",
		"id: 2\nevent: agent_message\ndata: {\"content\":\"hi\"}\n\n",
	}}
	h.SetTaskStreamProvider(func(id uuid.UUID) (TaskStream, bool) {
		if id == taskID {
			return stream, true
		}
		return nil, false
	})

	req := httptest.NewRequest("GET", "/tasks/"+taskID.String()+"/stream", nil)
	req.Header.Set("X-API-Key", "admin-key")
	rw := newFlushRecorder()
	streamRouter(h).ServeHTTP(rw, req)

	body := rw.Body()
	if !strings.Contains(body, "event: agent_message") || !strings.Contains(body, "event: status") {
		t.Errorf("live stream frames missing:\n%s", body)
	}
}

// TestStreamTaskLogs_LastEventIDReplay: the Last-Event-ID header is parsed and
// forwarded to Attach so a reconnect resumes past the events already seen.
func TestStreamTaskLogs_LastEventIDReplay(t *testing.T) {
	t.Parallel()

	h, store := setupTest(t)
	taskID := uuid.New()
	addStreamTask(t, store, taskID, models.TaskStatusRunning)
	stream := &fakeStream{frames: []string{
		"id: 1\nevent: a\ndata: {}\n\n",
		"id: 2\nevent: b\ndata: {}\n\n",
		"id: 3\nevent: c\ndata: {}\n\n",
	}}
	h.SetTaskStreamProvider(func(uuid.UUID) (TaskStream, bool) { return stream, true })

	req := httptest.NewRequest("GET", "/tasks/"+taskID.String()+"/stream", nil)
	req.Header.Set("X-API-Key", "admin-key")
	req.Header.Set("Last-Event-ID", "2")
	rw := newFlushRecorder()
	streamRouter(h).ServeHTTP(rw, req)

	body := rw.Body()
	if strings.Contains(body, "event: a") || strings.Contains(body, "event: b") {
		t.Errorf("events <= Last-Event-ID should be skipped:\n%s", body)
	}
	if !strings.Contains(body, "event: c") {
		t.Errorf("event after Last-Event-ID should replay:\n%s", body)
	}
}

// TestStreamTaskLogs_FallbackToStoredLog: with no live buffer the handler replays
// the persisted log as SSE frames, ending with a terminal status. Requires the DB.
func TestStreamTaskLogs_FallbackToStoredLog(t *testing.T) {
	t.Parallel()

	h, store := setupTest(t)
	taskID := uuid.New()
	addStreamTask(t, store, taskID, models.TaskStatusSuccess)
	if _, err := store.AddLog(taskID, &models.LogSession{
		ID:    "sess-1",
		Title: "t",
		Cost:  0.42,
		Messages: []models.LogMessage{
			{ID: "m1", Role: "assistant", Content: "doing the work", ToolCalls: []models.LogToolCall{{ID: "c1", Name: "bash", Arguments: "{}"}, {ID: "c2", Name: "write_file", Arguments: "{}"}}},
			{ID: "m2", Role: "tool", Content: "failed", ToolCallID: strptr("c1"), IsError: true},
			// A call the run ended before starting replays with the live frame's not_run.
			{ID: "m3", Role: "tool", Content: "Not run: the run ended before this call started, so it did nothing.", ToolCallID: strptr("c2"), IsError: true, NotRun: true},
		},
	}); err != nil {
		t.Fatalf("AddLog: %v", err)
	}
	// No provider wired → always falls back to the stored log.

	req := httptest.NewRequest("GET", "/tasks/"+taskID.String()+"/stream", nil)
	req.Header.Set("X-API-Key", "admin-key")
	rw := newFlushRecorder()
	streamRouter(h).ServeHTTP(rw, req)

	body := rw.Body()
	for _, want := range []string{"event: tool_call", "event: agent_message", "event: tool_result", `"name":"bash"`, `"error":true`, "event: status", `"status":"succeeded"`, `"cost_usd":0.42`} {
		if !strings.Contains(body, want) {
			t.Errorf("stored-log replay missing %q:\n%s", want, body)
		}
	}
	if n := strings.Count(body, `"not_run":true`); n != 1 {
		t.Errorf("stored-log replay carries not_run on %d frame(s), want only the call that was not run:\n%s", n, body)
	}
}

// TestStreamEndStatus: a row that records how its last run ended maps to the
// word that run's last frame used (runner runEndWord), so a replay
// reads as the live stream did; a parked task replayed as "succeeded" showed
// a sleeping run as finished. Every finished status maps, so a new one cannot
// fall through to "no run ended", and a row whose run is still to come or
// under way maps to nothing.
func TestStreamEndStatus(t *testing.T) {
	t.Parallel()

	want := map[models.TaskStatus]string{
		models.TaskStatusSuccess:             "succeeded",
		models.TaskStatusCancelled:           "stopped",
		models.TaskStatusError:               "failed",
		models.TaskStatusDeadLettered:        "failed",
		models.TaskStatusPausedAwaitingWake:  "sleeping",
		models.TaskStatusPausedAwaitingInput: "paused",
	}
	for _, status := range models.AllTaskStatuses {
		word, ok := streamEndStatus(status)
		if w, ended := want[status]; ended {
			if !ok || word != w {
				t.Errorf("streamEndStatus(%q) = %q, %v; want %q, true", status, word, ok, w)
			}
			continue
		}
		if ok {
			t.Errorf("streamEndStatus(%q) = %q, true; a run still to come or under way has no end to report", status, word)
		}
		if status.IsTerminal() {
			t.Errorf("terminal status %q has no stream word", status)
		}
	}
}

// TestStreamTaskLogs_NoRunInFlight: a row whose run is still to come or under
// way is streamed only from a run in flight. Its stored log and a sealed
// buffer the registry still keeps belong to an earlier attempt (a retry in
// backoff, a woken task, a recovered lease), and replaying them told a
// watcher of the next run that it had ended: the stored log's last frame said
// "succeeded". It answers 404 instead, as a run about to register its stream
// does, so a client retries. A row whose run ended keeps both replays.
func TestStreamTaskLogs_NoRunInFlight(t *testing.T) {
	t.Parallel()

	h, store := setupTest(t)
	streams := map[uuid.UUID]TaskStream{}
	h.SetTaskStreamProvider(func(id uuid.UUID) (TaskStream, bool) {
		s, ok := streams[id]
		return s, ok
	})
	sealed := func(status string) TaskStream {
		return &fakeStream{sealed: true, frames: []string{
			"id: 1\nevent: status\ndata: {\"status\":\"running\"}\n\n",
			"id: 2\nevent: status\ndata: {\"status\":\"" + status + "\"}\n\n",
		}}
	}
	stream := func(taskID uuid.UUID) (int, string) {
		req := httptest.NewRequest("GET", "/tasks/"+taskID.String()+"/stream", nil)
		req.Header.Set("X-API-Key", "admin-key")
		rw := newFlushRecorder()
		streamRouter(h).ServeHTTP(rw, req)
		return rw.code, rw.Body()
	}
	// task persists a row with the transcript of an earlier run.
	task := func(status models.TaskStatus) uuid.UUID {
		id := uuid.New()
		addStreamTask(t, store, id, status)
		if _, err := store.AddLog(id, &models.LogSession{ID: "earlier-" + id.String(), Title: "t", Messages: []models.LogMessage{
			{ID: "m1", Role: "assistant", Content: "an earlier attempt"},
		}}); err != nil {
			t.Fatalf("AddLog: %v", err)
		}
		return id
	}

	for _, status := range []models.TaskStatus{
		models.TaskStatusPending, models.TaskStatusScheduled, models.TaskStatusLeased, models.TaskStatusRunning,
	} {
		noBuffer := task(status)
		if code, body := stream(noBuffer); code != http.StatusNotFound || strings.Contains(body, "event: status") {
			t.Errorf("%s row, no buffer: got %d, want 404 without a replay:\n%s", status, code, body)
		}
		earlierBuffer := task(status)
		streams[earlierBuffer] = sealed("failed")
		if code, body := stream(earlierBuffer); code != http.StatusNotFound || strings.Contains(body, "event: status") {
			t.Errorf("%s row, sealed buffer of an earlier run: got %d, want 404:\n%s", status, code, body)
		}
	}

	// A run in flight is streamed live, whatever its row says.
	running := task(models.TaskStatusLeased)
	streams[running] = &fakeStream{frames: []string{"id: 1\nevent: status\ndata: {\"status\":\"running\"}\n\n"}}
	if code, body := stream(running); code != http.StatusOK || !strings.Contains(body, `"status":"running"`) {
		t.Errorf("in-flight run: got %d, want its live frames:\n%s", code, body)
	}

	// A row whose run ended replays it: the sealed buffer while it is kept,
	// the stored log after.
	slept := task(models.TaskStatusPausedAwaitingWake)
	streams[slept] = sealed("sleeping")
	if code, body := stream(slept); code != http.StatusOK || !strings.Contains(body, `"status":"sleeping"`) {
		t.Errorf("parked row, sealed buffer: got %d, want its frames:\n%s", code, body)
	}
	for status, word := range map[models.TaskStatus]string{
		models.TaskStatusPausedAwaitingWake: "sleeping",
		models.TaskStatusDeadLettered:       "failed",
		models.TaskStatusSuccess:            "succeeded",
	} {
		if code, body := stream(task(status)); code != http.StatusOK || !strings.Contains(body, `"status":"`+word+`"`) {
			t.Errorf("%s row, stored log: got %d, want a replay ending %q:\n%s", status, code, word, body)
		}
	}
}

// TestStreamTaskLogs_RunEndsDuringLookup: a run that ends between the
// handler's read of the row (still running) and its lookup of the stream (now
// sealed) is served its sealed buffer, ending in how it ended, rather than a
// 404 for a run that is not in flight: the row read again records the end.
func TestStreamTaskLogs_RunEndsDuringLookup(t *testing.T) {
	t.Parallel()

	h, store := setupTest(t)
	taskID := uuid.New()
	addStreamTask(t, store, taskID, models.TaskStatusRunning)
	h.SetTaskStreamProvider(func(id uuid.UUID) (TaskStream, bool) {
		if id != taskID {
			return nil, false
		}
		// The run records its end, then seals its stream.
		task, err := store.GetTask(taskID)
		if err != nil {
			t.Errorf("GetTask: %v", err)
			return nil, false
		}
		task.Status = models.TaskStatusSuccess
		if _, err := store.UpdateTask(task); err != nil {
			t.Errorf("UpdateTask: %v", err)
		}
		return &fakeStream{sealed: true, frames: []string{
			"id: 1\nevent: status\ndata: {\"status\":\"running\"}\n\n",
			"id: 2\nevent: status\ndata: {\"status\":\"succeeded\"}\n\n",
		}}, true
	})

	req := httptest.NewRequest("GET", "/tasks/"+taskID.String()+"/stream", nil)
	req.Header.Set("X-API-Key", "admin-key")
	rw := newFlushRecorder()
	streamRouter(h).ServeHTTP(rw, req)

	if rw.code != http.StatusOK || !strings.Contains(rw.Body(), `"status":"succeeded"`) {
		t.Errorf("got %d, want the ended run's sealed stream:\n%s", rw.code, rw.Body())
	}
}

// TestStreamTaskLogs_NotFound: an unknown task with no live buffer and no stored
// log returns 404.
func TestStreamTaskLogs_NotFound(t *testing.T) {
	t.Parallel()

	h, _ := setupTest(t)
	req := httptest.NewRequest("GET", "/tasks/"+uuid.New().String()+"/stream", nil)
	req.Header.Set("X-API-Key", "admin-key")
	rw := httptest.NewRecorder()
	streamRouter(h).ServeHTTP(rw, req)
	if rw.Code != http.StatusNotFound {
		t.Errorf("expected 404 for unknown task, got %d: %s", rw.Code, rw.Body.String())
	}
}

// TestStreamTaskLogs_Forbidden: a request without view-logs permission is rejected
// before any stream lookup or DB access.
func TestStreamTaskLogs_Forbidden(t *testing.T) {
	t.Parallel()

	h, _ := setupTest(t)
	called := false
	h.SetTaskStreamProvider(func(uuid.UUID) (TaskStream, bool) { called = true; return nil, false })

	req := httptest.NewRequest("GET", "/tasks/"+uuid.New().String()+"/stream", nil)
	// No X-API-Key and no user/key context → unauthenticated principal, no permission.
	rw := httptest.NewRecorder()
	streamRouter(h).ServeHTTP(rw, req)
	if rw.Code != http.StatusForbidden {
		t.Errorf("expected 403 without permission, got %d: %s", rw.Code, rw.Body.String())
	}
	if called {
		t.Error("stream lookup must not run for an unauthorized request")
	}
}

func strptr(s string) *string { return &s }
