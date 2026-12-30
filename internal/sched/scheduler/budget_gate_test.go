package scheduler

// The budget check a due task passes before it is promoted (docs/BUDGETS.md).

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/budget"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
)

func dueTask(t *testing.T, store *storage.Storage, prompt, recurrence string) uuid.UUID {
	t.Helper()
	past := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	task := &models.Task{
		ID: uuid.New(), Prompt: prompt, Status: models.TaskStatusScheduled, CreatedAt: time.Now().UTC(),
		Recurrence: recurrence, Timezone: "UTC", ScheduledFor: &past,
	}
	key := "key-" + prompt // each its own principal
	task.CreatedByKeyID = &key
	if _, err := store.AddTaskWithContext(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	return task.ID
}

func taskNow(t *testing.T, store *storage.Storage, id uuid.UUID) *models.Task {
	t.Helper()
	task, err := store.GetTask(id)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestBudgetGate_SkipsRecurringHoldsOneShotAndLetsBothGoOn(t *testing.T) {
	t.Parallel()
	s, store := newTestScheduler(t)
	recurring, oneShot, other := dueTask(t, store, "recurring", "@hourly"), dueTask(t, store, "one-shot", ""), dueTask(t, store, "other", "")

	held := true
	s.SetStartGate(func(_ context.Context, task *models.Task) error {
		if !held || task.Prompt == "other" {
			return nil
		}
		return &budget.ExceededError{Budget: models.Budget{PrincipalID: "alice@example.com"}, WindowEnd: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
	})
	s.ProcessScheduledTasks()
	s.ProcessScheduledTasks()

	if got := taskNow(t, store, other); got.Status != models.TaskStatusPending {
		t.Errorf("another person's task = %s, want pending", got.Status)
	}
	r := taskNow(t, store, recurring)
	if r.Status != models.TaskStatusScheduled || r.SkipCount != 1 || r.ScheduledFor == nil || !r.ScheduledFor.After(time.Now()) {
		t.Errorf("recurring task = %s, %d skips, next %v; want one skip and its next slot", r.Status, r.SkipCount, r.ScheduledFor)
	}
	if r.LastSkipReason == nil || !strings.Contains(*r.LastSkipReason, "alice@example.com") || !strings.Contains(*r.LastSkipReason, "2030-01-01 00:00 UTC") {
		t.Errorf("skip reason = %v, want whose budget and when it opens", r.LastSkipReason)
	}
	o := taskNow(t, store, oneShot)
	if o.Status != models.TaskStatusScheduled || o.SkipCount != 1 || o.ScheduledFor == nil || o.ScheduledFor.After(time.Now()) {
		t.Errorf("one-shot = %s, %d skips, due %v; want it still due, recorded once", o.Status, o.SkipCount, o.ScheduledFor)
	}

	held = false
	if _, err := store.DB().Conn().Exec("UPDATE tasks SET scheduled_for = now() - interval '1 minute' WHERE id = $1", recurring); err != nil {
		t.Fatal(err)
	}
	s.ProcessScheduledTasks()
	for _, id := range []uuid.UUID{recurring, oneShot} {
		if got := taskNow(t, store, id); got.Status != models.TaskStatusPending {
			t.Errorf("%s after the budget opened = %s, want pending", got.Prompt, got.Status)
		}
	}
}

// The last occurrence before a recurring task's end date: skipped, it ends the
// task, which says why its run never happened.
func TestBudgetGate_LastOccurrenceEndsWithTheReason(t *testing.T) {
	t.Parallel()
	s, store := newTestScheduler(t)
	id := dueTask(t, store, "ending", "@hourly")
	if _, err := store.DB().Conn().Exec("UPDATE tasks SET recurrence_until = now() - interval '30 minutes' WHERE id = $1", id); err != nil {
		t.Fatal(err)
	}
	s.SetStartGate(func(context.Context, *models.Task) error {
		return &budget.ExceededError{Budget: models.Budget{PrincipalID: "alice@example.com"}, WindowEnd: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
	})
	s.ProcessScheduledTasks()
	got := taskNow(t, store, id)
	if got.Status != models.TaskStatusCancelled || got.CompletedAt == nil {
		t.Fatalf("task = %s, completed %v; want it ended", got.Status, got.CompletedAt)
	}
	if got.SkipCount != 1 || got.LastSkipAt == nil || got.LastSkipReason == nil {
		t.Fatalf("%d skips at %v, reason %v; want one with its reason", got.SkipCount, got.LastSkipAt, got.LastSkipReason)
	}
	// Not the reason of a task that has runs to come.
	if want := "the task ended: its last run was skipped because the budget of alice@example.com had reached its limit"; *got.LastSkipReason != want {
		t.Errorf("reason = %q, want %q", *got.LastSkipReason, want)
	}
}

// A budget that cannot be read starts nothing and records nothing: the task
// stays due for the next pass.
func TestBudgetGate_UnreadableLeavesTheTaskDue(t *testing.T) {
	t.Parallel()
	s, store := newTestScheduler(t)
	id := dueTask(t, store, "recurring", "@hourly")
	due := taskNow(t, store, id).ScheduledFor
	s.SetStartGate(func(context.Context, *models.Task) error { return errors.New("down") })
	s.ProcessScheduledTasks()
	if got := taskNow(t, store, id); got.Status != models.TaskStatusScheduled || got.SkipCount != 0 || !got.ScheduledFor.Equal(*due) {
		t.Errorf("task = %s, %d skips, due %v; want it untouched", got.Status, got.SkipCount, got.ScheduledFor)
	}
}

// Many due tasks of one person ask once per pass.
func TestBudgetGate_AsksOncePerPrincipal(t *testing.T) {
	t.Parallel()
	s, store := newTestScheduler(t)
	for range 3 {
		dueTask(t, store, "same", "")
	}
	asked := 0
	s.SetStartGate(func(context.Context, *models.Task) error { asked++; return nil })
	s.ProcessScheduledTasks()
	if asked != 1 {
		t.Errorf("asked %d times for one principal", asked)
	}
}

// Run now over a budget at its limit is refused, and does not run later.
func TestChatSchedules_BudgetRejectsRunNow(t *testing.T) {
	t.Parallel()
	s, d := newEngineScheduler(t)
	d.budget = true
	addChatSchedule(t, s, "p1", "active", time.Now().Add(time.Hour).Unix())
	if _, err := s.RunChatScheduleNow(context.Background(), "p1"); !errors.Is(err, models.ErrChatScheduleBudget) {
		t.Fatalf("Run now = %v, want ErrChatScheduleBudget", err)
	}
	if n, leased := runCountOf(t, s, "p1"); n != 0 || leased {
		t.Errorf("run count %d, leased %v; want nothing left in flight", n, leased)
	}
}
