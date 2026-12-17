// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
)

// runStopperCall is one interrupt a stop asked the run stopper for.
type runStopperCall struct {
	id  uuid.UUID
	who string
}

// recordRunStopper registers a run stopper on store that records each call and
// reports a live run interrupted, standing in for the runner pool's InterruptRun.
func recordRunStopper(store *storage.Storage) func() []runStopperCall {
	var mu sync.Mutex
	var calls []runStopperCall
	store.SetRunStopper(func(id uuid.UUID, who string) bool {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, runStopperCall{id, who})
		return true
	})
	return func() []runStopperCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]runStopperCall(nil), calls...)
	}
}

// DELETE /tasks/{id} stops a running task through storage.StopTask: the row is
// cancelled with the attribution, and the run this process is executing is
// interrupted on behalf of the same principal. A refused cancel interrupts
// nothing.
func TestCancelTaskInterruptsTheLiveRun(t *testing.T) {
	t.Parallel()

	r, store, cleanup := setupTestHandlerWithStore(t)
	defer cleanup()
	calls := recordRunStopper(store)

	lease := uuid.New().String()
	expires := time.Now().UTC().Add(5 * time.Minute)
	running := &models.Task{ID: uuid.New(), Prompt: "a running job", Status: models.TaskStatusRunning, Priority: models.PriorityNormal,
		CreatedAt: time.Now().UTC(), LeaseOwner: &lease, LeaseExpiresAt: &expires}
	if _, err := store.AddTask(running); err != nil {
		t.Fatalf("AddTask: %v", err)
	}

	del := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, "/tasks/"+running.ID.String(), nil)
		req.Header.Set("X-API-Key", "test-admin-key")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	w := del()
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE /tasks/{id} = %d: %s", w.Code, w.Body.String())
	}
	var cancelled models.Task
	if err := json.NewDecoder(w.Body).Decode(&cancelled); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got := calls()
	if len(got) != 1 || got[0].id != running.ID || got[0].who == "" {
		t.Fatalf("run stopper calls = %+v, want one for the running task, attributed", got)
	}
	if cancelled.Status != models.TaskStatusCancelled || cancelled.Result == nil || *cancelled.Result != "stopped by "+got[0].who {
		t.Fatalf("cancelled task = %s / %v, want cancelled and attributed to %q like the interrupt", cancelled.Status, cancelled.Result, got[0].who)
	}

	// Stopping it again is refused, and no run is interrupted.
	if w := del(); w.Code != http.StatusBadRequest {
		t.Fatalf("second DELETE = %d, want 400: %s", w.Code, w.Body.String())
	}
	if got := calls(); len(got) != 1 {
		t.Fatalf("a refused stop reached the run stopper: %+v", got)
	}
}
