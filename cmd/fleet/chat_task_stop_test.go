package main

// A chat manage_tasks stop stops the run, not only the row (#2102). It used to
// call CancelTaskAtomic alone, so a running task kept going, its tool calls,
// MCP calls and emails included, until its next lease renewal (90 s by
// default) found the lease gone. The run then ended as a lost lease: its
// transcript said recovery had re-queued the task and its live view said
// "failed", while the row read CANCELLED. It now stops through
// storage.StopTask, the Background tasks page's stop, with the runner pool's
// interrupt wired in as cmd/fleet wires it.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/httpapi"
	"github.com/ElcanoTek/fleet/internal/identity"
	"github.com/ElcanoTek/fleet/internal/runner"
	schedmodels "github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
	"github.com/ElcanoTek/fleet/internal/tools"
)

func TestChatStopInterruptsTheRunningTask(t *testing.T) {
	t.Parallel()

	store := storage.New()
	store.SetDatabase(fleetdb.SchedDB(t))
	ctx := context.Background()

	const email = "digest-owner@example.com"
	owner, err := store.Identity().CreateAccount(ctx, identity.NewAccount{Email: email, Role: identity.RoleMember})
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	task := &schedmodels.Task{ID: uuid.New(), Title: "Weekly digest", Prompt: "Send the weekly digest.",
		Status: schedmodels.TaskStatusPending, Priority: schedmodels.PriorityNormal, CreatedAt: time.Now().UTC(), CreatedBy: &owner.ID}
	if _, err := store.AddTask(task); err != nil {
		t.Fatalf("AddTask: %v", err)
	}

	started := make(chan struct{})
	ended := make(chan error, 1)
	run := runner.TaskRunnerFunc(func(ctx context.Context, _ *schedmodels.Task) (*schedmodels.LogSession, error) {
		close(started)
		// A run busy with its work until something ends it.
		<-ctx.Done()
		ended <- context.Cause(ctx)
		// No session: the pool stores its own account of how the run ended,
		// which is what the transcript check below reads.
		return nil, ctx.Err()
	})
	pool := runner.NewPool(store, run, runner.Config{
		MaxConcurrentAgents: 1, PollInterval: 20 * time.Millisecond,
		// No renewal inside the test: a run the stop does not interrupt keeps
		// going, as it did until its next renewal (90 s by default).
		LeaseRenewInterval: time.Hour,
		// Without the fix the run is still going at cleanup; end it at once.
		DrainGrace: -1,
	})
	// What cmd/fleet wires beside SetLeaseHolder.
	store.SetRunStopper(pool.InterruptRun)
	poolCtx, stopPool := context.WithCancel(ctx)
	poolDone := make(chan struct{})
	go func() { pool.Run(poolCtx); close(poolDone) }()
	t.Cleanup(func() { stopPool(); <-poolDone })

	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the pool never started the task")
	}

	manage := taskManagerProvider(store)
	res, err := manage(ctx, httpapi.TaskMutationRequest{Action: tools.ManageTasksActionStop,
		TaskIDs: []string{task.ID.String()}, RequestedBy: email})
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if len(res.Changed) != 1 || res.Changed[0].ID != task.ID.String() || res.Changed[0].Detail != "stopped" || len(res.Skipped) != 0 {
		t.Fatalf("stop = %#v, want the running task reported stopped", res)
	}

	// The run is interrupted now, not at its next lease renewal.
	select {
	case cause := <-ended:
		if !errors.Is(cause, context.Canceled) || strings.Contains(cause.Error(), "lease") {
			t.Errorf("the run ended with %v, want the stop's plain cancel", cause)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run was still going 5s after the chat stop: the row was cancelled but the run was not interrupted")
	}

	// Its live stream ends "stopped", attributed to the person who approved
	// the stop, once the outcome is recorded.
	stream, ok := pool.StreamRegistry().Lookup(task.ID)
	if !ok {
		t.Fatal("the run's stream is gone")
	}
	deadline := time.Now().Add(5 * time.Second)
	for stream.InFlight() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if stream.InFlight() {
		t.Fatal("the run's stream did not end after the stop")
	}
	rec := httptest.NewRecorder()
	if err := stream.Attach(ctx, 0, rec); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	end := lastStatusFrame(t, rec.Body.String())
	if end["status"] != "stopped" || end["stopped_by"] != email {
		t.Errorf("the stream ended with %v, want status stopped, stopped_by %s", end, email)
	}

	// The row is cancelled with the chat attribution, and the transcript says
	// who stopped the run, not that its lease was lost.
	row, err := store.GetTask(task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if row.Status != schedmodels.TaskStatusCancelled || row.Result == nil || *row.Result != "stopped from chat by "+email {
		t.Errorf("row = %s / %v, want cancelled, stopped from chat by %s", row.Status, row.Result, email)
	}
	session, err := store.GetLog(task.ID)
	if err != nil || session == nil {
		t.Fatalf("GetLog: %v (%v)", err, session)
	}
	var transcript strings.Builder
	for _, m := range session.Messages {
		transcript.WriteString(m.Content + "\n")
	}
	if !strings.Contains(transcript.String(), "Task stopped by "+email) || strings.Contains(transcript.String(), "lease") {
		t.Errorf("transcript = %q, want it to say the run was stopped by %s and nothing about a lost lease", transcript.String(), email)
	}
}

// lastStatusFrame returns the data of the last status frame in an SSE body.
func lastStatusFrame(t *testing.T, body string) map[string]any {
	t.Helper()
	var last map[string]any
	var event string
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: ") && event == "status":
			var frame map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame); err != nil {
				t.Fatalf("status frame %q: %v", line, err)
			}
			last = frame
		}
	}
	if last == nil {
		t.Fatalf("no status frame in %q", body)
	}
	return last
}
