// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/models"
)

func TestProjectRuns_RecurringCapsAtFive(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	task := &models.Task{ID: uuid.New(), Name: "hourly", Prompt: "p", Recurrence: "0 * * * *"}
	runs := projectRuns(task, now, time.Time{}, time.UTC)
	if len(runs) != upcomingPerTaskMax {
		t.Fatalf("expected %d occurrences, got %d", upcomingPerTaskMax, len(runs))
	}
	// Sorted ascending, all in the future, all flagged recurring.
	prev := now
	for _, r := range runs {
		if !r.Recurring {
			t.Fatalf("expected recurring=true, got false")
		}
		if !r.NextRun.After(prev) {
			t.Fatalf("occurrences not strictly increasing: %v then %v", prev, r.NextRun)
		}
		prev = r.NextRun
	}
}

func TestProjectRuns_RecurringHonorsTimezone(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	// 09:00 daily in New York → not 09:00 UTC.
	task := &models.Task{ID: uuid.New(), Recurrence: "0 9 * * *", Timezone: "America/New_York"}
	runs := projectRuns(task, now, time.Time{}, time.UTC)
	if len(runs) == 0 {
		t.Fatal("expected occurrences")
	}
	loc, _ := time.LoadLocation("America/New_York")
	got := runs[0].NextRun.In(loc)
	if got.Hour() != 9 {
		t.Fatalf("expected 09:00 in New York, got %02d:00 (%v)", got.Hour(), got)
	}
}

// A run's time is shown in the viewer's zone, so the page names the zone its
// cadence is read in beside it: the zone the projection (and the scheduler)
// used, which is the server's location for a task zone that no longer loads.
// A one-shot names none.
func TestProjectRuns_NamesTheZoneTheCronIsReadIn(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	server, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ zone, want string }{
		{"Europe/Prague", "Europe/Prague"},
		{"UTC", "UTC"},
		{"", "Asia/Tokyo"},
		{"Not/AZone", "Asia/Tokyo"},
	} {
		runs := projectRuns(&models.Task{ID: uuid.New(), Recurrence: "0 10 * * *", Timezone: tc.zone}, now, time.Time{}, server)
		if len(runs) == 0 {
			t.Fatalf("zone %q: expected occurrences", tc.zone)
		}
		for _, r := range runs {
			if r.Timezone != tc.want {
				t.Fatalf("zone %q: run names %q, want %q", tc.zone, r.Timezone, tc.want)
			}
		}
	}
	future := now.Add(time.Hour)
	one := projectRuns(&models.Task{ID: uuid.New(), ScheduledFor: &future, Timezone: "Europe/Prague"}, now, time.Time{}, server)
	if len(one) != 1 || one[0].Timezone != "" {
		t.Fatalf("a one-shot run names no zone: %+v", one)
	}
	body, err := json.Marshal(one[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), `"timezone"`) {
		t.Fatalf("a one-shot run's JSON carries a timezone: %s", body)
	}
}

func TestProjectRuns_OneShotFutureAndPast(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	future := now.Add(2 * time.Hour)
	past := now.Add(-2 * time.Hour)

	fut := projectRuns(&models.Task{ID: uuid.New(), ScheduledFor: &future}, now, time.Time{}, time.UTC)
	if len(fut) != 1 || fut[0].Recurring {
		t.Fatalf("expected 1 non-recurring future run, got %+v", fut)
	}
	if !fut[0].NextRun.Equal(future) {
		t.Fatalf("expected next_run=%v, got %v", future, fut[0].NextRun)
	}

	if pastRuns := projectRuns(&models.Task{ID: uuid.New(), ScheduledFor: &past}, now, time.Time{}, time.UTC); len(pastRuns) != 0 {
		t.Fatalf("expected past one-shot to project no runs, got %d", len(pastRuns))
	}
}

func TestProjectRuns_InvalidCronYieldsNothing(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	if runs := projectRuns(&models.Task{ID: uuid.New(), Recurrence: "not a cron"}, now, time.Time{}, time.UTC); len(runs) != 0 {
		t.Fatalf("expected 0 runs for an invalid cron, got %d", len(runs))
	}
}

// TestGetUpcomingRuns_HandlerReturnsSortedFeed seeds a recurring and a future
// one-shot task and asserts the endpoint returns them sorted by next_run.
func TestGetUpcomingRuns_HandlerReturnsSortedFeed(t *testing.T) {
	t.Parallel()

	_, store, cleanup := setupTestHandlerWithStore(t)
	defer cleanup()

	mux := chi.NewRouter()
	mux.Use(asSeededSession)
	h := New(Config{DefaultTaskModel: "test/model", AdminAPIKey: "test-admin-key", Version: "0.1.0"}, store, nil)
	mux.Group(func(rt chi.Router) {
		rt.Use(h.AdminAuthMiddleware)
		rt.Get("/tasks/upcoming", h.GetUpcomingRuns)
	})

	future := time.Now().UTC().Add(30 * time.Minute)
	recurring := &models.Task{ID: uuid.New(), Name: "daily", Prompt: "p", Status: models.TaskStatusScheduled, Recurrence: "0 9 * * *", Priority: 1, CreatedAt: time.Now().UTC()}
	oneShot := &models.Task{ID: uuid.New(), Name: "once", Prompt: "p", Status: models.TaskStatusScheduled, ScheduledFor: &future, Priority: 1, CreatedAt: time.Now().UTC()}
	if _, err := store.AddTask(recurring); err != nil {
		t.Fatalf("AddTask recurring: %v", err)
	}
	if _, err := store.AddTask(oneShot); err != nil {
		t.Fatalf("AddTask oneShot: %v", err)
	}

	req := httptest.NewRequest("GET", "/tasks/upcoming?limit=10", nil)
	req.Header.Set("X-API-Key", "test-admin-key")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Upcoming []UpcomingRun `json:"upcoming"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Upcoming) < 2 {
		t.Fatalf("expected at least 2 upcoming runs, got %d", len(resp.Upcoming))
	}
	for i := 1; i < len(resp.Upcoming); i++ {
		if resp.Upcoming[i].NextRun.Before(resp.Upcoming[i-1].NextRun) {
			t.Fatalf("runs not sorted ascending at %d", i)
		}
	}
}

func TestProjectRuns_HorizonProjectsWholeWindow(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	task := &models.Task{ID: uuid.New(), Recurrence: "0 * * * *"} // hourly
	horizon := now.Add(24 * time.Hour)
	runs := projectRuns(task, now, horizon, time.UTC)
	if len(runs) != 24 {
		t.Fatalf("expected 24 hourly occurrences inside the horizon, got %d", len(runs))
	}
	for _, r := range runs {
		if r.NextRun.After(horizon) {
			t.Fatalf("occurrence %v is past the horizon %v", r.NextRun, horizon)
		}
	}
}

func TestProjectRuns_HonorsRecurrenceUntil(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	until := now.Add(3*time.Hour + 30*time.Minute)
	task := &models.Task{ID: uuid.New(), Recurrence: "0 * * * *", RecurrenceUntil: &until}
	// Even with a week-long horizon, nothing past the task's own end date.
	runs := projectRuns(task, now, now.Add(7*24*time.Hour), time.UTC)
	if len(runs) != 3 {
		t.Fatalf("expected 3 occurrences up to recurrence_until, got %d", len(runs))
	}
	// Count-based mode honors it too.
	if legacy := projectRuns(task, now, time.Time{}, time.UTC); len(legacy) != 3 {
		t.Fatalf("expected 3 occurrences in count mode, got %d", len(legacy))
	}
}

func TestProjectRuns_HonorsRecurrenceRemaining(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	remaining := 2
	task := &models.Task{ID: uuid.New(), Recurrence: "0 * * * *", RecurrenceRemaining: &remaining}
	if runs := projectRuns(task, now, now.Add(7*24*time.Hour), time.UTC); len(runs) != 2 {
		t.Fatalf("expected the 2-run budget to cap the horizon projection, got %d", len(runs))
	}
	if runs := projectRuns(task, now, time.Time{}, time.UTC); len(runs) != 2 {
		t.Fatalf("expected the 2-run budget to cap the count projection, got %d", len(runs))
	}
}

// The row's scheduled_for is what the scheduler promotes on, so a recurring
// task that was postponed (an edit, a run_if skip backoff, a reconcile) must
// project THAT instant first and walk the cron from it. Seeding from now
// showed a run the scheduler would never make.
func TestProjectRuns_RecurringSeedsFromScheduledFor(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	// Daily at 09:00, but the row was pushed out to July 2nd 14:00 — past the
	// July 1st and July 2nd 09:00 fires a walk from now would have invented.
	postponed := time.Date(2026, 7, 2, 14, 0, 0, 0, time.UTC)
	task := &models.Task{ID: uuid.New(), Recurrence: "0 9 * * *", Timezone: "UTC", ScheduledFor: &postponed}
	runs := projectRuns(task, now, time.Time{}, time.UTC)
	if len(runs) != upcomingPerTaskMax {
		t.Fatalf("expected %d occurrences, got %d", upcomingPerTaskMax, len(runs))
	}
	if !runs[0].NextRun.Equal(postponed) || !runs[0].Recurring {
		t.Fatalf("first occurrence = %v (recurring=%v), want the row's scheduled_for %v", runs[0].NextRun, runs[0].Recurring, postponed)
	}
	if want := time.Date(2026, 7, 3, 9, 0, 0, 0, time.UTC); !runs[1].NextRun.Equal(want) {
		t.Fatalf("second occurrence = %v, want the first cron fire after scheduled_for (%v)", runs[1].NextRun, want)
	}

	// A due row (scheduled_for in the past) is about to be promoted; the walk
	// falls back to now, as the one-shot branch does.
	due := now.Add(-time.Hour)
	task.ScheduledFor = &due
	runs = projectRuns(task, now, time.Time{}, time.UTC)
	if len(runs) == 0 || !runs[0].NextRun.Equal(time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("due row should walk from now, got %+v", runs)
	}

	// The horizon and the recurrence_until end condition apply to the seeded
	// occurrence too.
	task.ScheduledFor = &postponed
	if runs := projectRuns(task, now, now.Add(24*time.Hour), time.UTC); len(runs) != 0 {
		t.Fatalf("scheduled_for beyond the horizon must project nothing, got %+v", runs)
	}
}

// TestProjectRunsUsesServerLocationForEmptyTimezone pins #1947: a recurring
// task with no timezone projects in the SERVER location — the zone the
// scheduler actually fires it in — not UTC, so the timeline matches real fires.
func TestProjectRunsUsesServerLocationForEmptyTimezone(t *testing.T) {
	t.Parallel()

	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	now := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	task := &models.Task{ID: uuid.New(), Recurrence: "0 9 * * *"}
	runs := projectRuns(task, now, time.Time{}, ny)
	if len(runs) == 0 {
		t.Fatal("no runs projected")
	}
	if got := runs[0].NextRun.In(ny); got.Hour() != 9 {
		t.Errorf("first run %v is not 09:00 in the server location", got)
	}
}
