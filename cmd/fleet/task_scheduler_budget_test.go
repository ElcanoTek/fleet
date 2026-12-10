package main

// DB-backed test for the THIRD task-create path's budget gate (#601 part 2):
// the chat schedule_task seam (taskSchedulerProvider) must run the SAME shared
// enforcement POST /tasks and /tasks/batch run, keyed on the approving chat
// user's email — otherwise scheduling from chat would be a budget bypass.
// Gated on DATABASE_URL like the other DB-backed suites.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/httpapi"
	"github.com/ElcanoTek/fleet/internal/identity"
	"github.com/ElcanoTek/fleet/internal/sched/budget"
	scheddb "github.com/ElcanoTek/fleet/internal/sched/db"
	schedmodels "github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
)

func TestTaskSchedulerProvider_BudgetGate(t *testing.T) {
	t.Parallel()

	store := storage.New()
	store.SetDatabase(fleetdb.SchedDB(t))
	ctx := context.Background()

	// alice has a $10/day budget and has already spent $12 today — seeded as a
	// REAL task + iteration attributed to her user row, the same metering the
	// part-1 usage model aggregates.
	now := time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC)
	alice := &schedmodels.User{ID: uuid.New(), Username: "alice@example.com", Role: "client", CreatedAt: now}
	if _, err := store.Identity().CreateAccount(t.Context(), identity.NewAccount{ID: alice.ID, Email: alice.Username, Role: identity.RoleViewer, OpsScope: identity.OpsRun}); err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	task := &schedmodels.Task{ID: uuid.New(), Prompt: "seed", Status: schedmodels.TaskStatusSuccess, CreatedAt: now, CreatedBy: &alice.ID}
	if _, err := store.AddTask(task); err != nil {
		t.Fatalf("AddTask: %v", err)
	}
	if err := store.AddTaskIteration(ctx, &schedmodels.TaskIteration{
		ID: uuid.New(), TaskID: task.ID, IterationNumber: 1, Status: "completed",
		StartedAt: now.Add(-time.Hour), CostUSD: 12, PromptTokens: 100,
	}); err != nil {
		t.Fatalf("AddTaskIteration: %v", err)
	}
	if _, err := store.UpsertBudget(ctx, schedmodels.BudgetCreate{
		Scope: schedmodels.BudgetScopeUser, PrincipalID: "alice@example.com",
		Window: schedmodels.BudgetWindowDay, HardUSD: func() *float64 { v := 10.0; return &v }(),
	}); err != nil {
		t.Fatalf("UpsertBudget: %v", err)
	}

	enforcer := budget.New(budget.Config{Store: store, Now: func() time.Time { return now }})
	provider := taskSchedulerProvider(store, enforcer)

	// The budgeted user is refused BEFORE any task is created.
	_, err := provider(ctx, httpapi.TaskScheduleRequest{Prompt: "do the thing tomorrow", RequestedBy: "alice@example.com"})
	var exceeded *budget.ExceededError
	if !errors.As(err, &exceeded) {
		t.Fatalf("want ExceededError from the chat path, got %v", err)
	}
	_, total, err := store.GetTasksFiltered(scheddb.TaskFilter{}, 1, 0)
	if err != nil {
		t.Fatalf("GetTasksFiltered: %v", err)
	}
	if total != 1 { // only the seeded task
		t.Errorf("refused schedule_task must not create a task (have %d rows)", total)
	}

	// A different user (no budget) schedules fine — behavior unchanged.
	res, err := provider(ctx, httpapi.TaskScheduleRequest{
		Title: "Visible board title", Prompt: "unbudgeted user schedules", RequestedBy: "bob@example.com",
	})
	if err != nil {
		t.Fatalf("unbudgeted schedule_task: %v", err)
	}
	if res.ID == "" {
		t.Error("expected a created task id")
	}
	assertChatTaskTitle(t, store, res.ID, "Visible board title")

	// Attribution (#980): run-log reads are creator-scoped, so a chat-scheduled
	// task must record the approving user when that user exists in sched —
	// otherwise its own author cannot read its transcript.
	t.Run("attributes the task to the approving chat user", func(t *testing.T) {
		erin := &schedmodels.User{ID: uuid.New(), Username: "erin@example.com", Role: "client", CreatedAt: now}
		if _, err := store.Identity().CreateAccount(t.Context(), identity.NewAccount{ID: erin.ID, Email: erin.Username, Role: identity.RoleViewer, OpsScope: identity.OpsRun}); err != nil {
			t.Fatalf("CreateAccount: %v", err)
		}
		res, err := provider(ctx, httpapi.TaskScheduleRequest{
			Prompt: "attributed to erin", RequestedBy: "Erin@Example.com", // case-insensitive lookup
		})
		if err != nil {
			t.Fatalf("schedule_task: %v", err)
		}
		created, err := store.GetTask(uuid.MustParse(res.ID))
		if err != nil || created == nil {
			t.Fatalf("GetTask: %v", err)
		}
		if created.CreatedBy == nil || *created.CreatedBy != erin.ID {
			t.Fatalf("want created_by=%s, got %v", erin.ID, created.CreatedBy)
		}
	})

	// A chat user with no sched account falls through to an unattributed task
	// rather than failing the schedule — the pre-#980 behavior for that case.
	t.Run("unknown chat user leaves the task unattributed", func(t *testing.T) {
		res, err := provider(ctx, httpapi.TaskScheduleRequest{
			Prompt: "no sched account", RequestedBy: "nobody@example.com",
		})
		if err != nil {
			t.Fatalf("schedule_task: %v", err)
		}
		created, err := store.GetTask(uuid.MustParse(res.ID))
		if err != nil || created == nil {
			t.Fatalf("GetTask: %v", err)
		}
		if created.CreatedBy != nil {
			t.Fatalf("want an unattributed task, got created_by=%v", created.CreatedBy)
		}
	})

	// The explicit model is what the task records.
	t.Run("explicit model is pinned on the task", func(t *testing.T) {
		res, err := provider(ctx, httpapi.TaskScheduleRequest{
			Prompt: "pins its own model", RequestedBy: "dave@example.com", Model: "vendor/pinned",
		})
		if err != nil {
			t.Fatalf("schedule_task with an explicit model: %v", err)
		}
		created, err := store.GetTask(uuid.MustParse(res.ID))
		if err != nil || created == nil {
			t.Fatalf("GetTask: %v", err)
		}
		if created.Model == nil || *created.Model != "vendor/pinned" {
			t.Errorf("model = %v, want the explicit slug", created.Model)
		}
	})
}

func assertChatTaskTitle(t *testing.T, store *storage.Storage, taskID, wantTitle string) {
	t.Helper()
	createdFromChat, err := store.GetTask(uuid.MustParse(taskID))
	if err != nil || createdFromChat == nil {
		t.Fatalf("GetTask: %v", err)
	}
	if createdFromChat.Title != wantTitle {
		t.Errorf("chat-confirmed label persisted as title = %q", createdFromChat.Title)
	}
	if createdFromChat.Name != "" {
		t.Errorf("chat-confirmed label leaked into unique definition name = %q", createdFromChat.Name)
	}
}

// TestTaskSchedulerProvider_CarriesConnectors pins ADR-0068 at the seam: the
// conversation's connector selection becomes the task's mcp_selection verbatim
// (blank servers dropped), so the scheduled run binds the same connectors the
// chat had. Gated on DATABASE_URL like the budget test above.
func TestTaskSchedulerProvider_CarriesConnectors(t *testing.T) {
	t.Parallel()

	store := storage.New()
	store.SetDatabase(fleetdb.SchedDB(t))
	ctx := context.Background()
	provider := taskSchedulerProvider(store, budget.New(budget.Config{Store: store, Now: time.Now}))

	res, err := provider(ctx, httpapi.TaskScheduleRequest{
		Prompt:      "health scan with connectors",
		RequestedBy: "bob@example.com",
		Connectors:  []httpapi.TaskConnector{{Server: "email"}, {Server: "magnite_mcp", Account: "reklaim"}, {Server: " "}},
	})
	if err != nil {
		t.Fatalf("schedule_task: %v", err)
	}
	created, err := store.GetTask(uuid.MustParse(res.ID))
	if err != nil || created == nil {
		t.Fatalf("GetTask: %v", err)
	}
	want := schedmodels.MCPSelection{{Server: "email"}, {Server: "magnite_mcp", Account: "reklaim"}}
	if len(created.MCPSelection) != len(want) {
		t.Fatalf("mcp_selection = %+v, want %+v", created.MCPSelection, want)
	}
	for i := range want {
		if created.MCPSelection[i] != want[i] {
			t.Fatalf("mcp_selection[%d] = %+v, want %+v", i, created.MCPSelection[i], want[i])
		}
	}

	// No connectors still creates the task: an always-on-only run is legitimate.
	bare, err := provider(ctx, httpapi.TaskScheduleRequest{Prompt: "no connectors", RequestedBy: "bob@example.com"})
	if err != nil {
		t.Fatalf("schedule_task without connectors: %v", err)
	}
	if created, err := store.GetTask(uuid.MustParse(bare.ID)); err != nil || len(created.MCPSelection) != 0 {
		t.Fatalf("bare task mcp_selection = %+v err=%v", created.MCPSelection, err)
	}
}

// TestTaskSchedulerProvider_SavesAndReportsTheCardsZone: FU-12 (QA #2102).
// The schedule_task card names the zone the server snapshotted
// (storage.TaskTimezoneFor("")); the seam creates the task in that zone and
// reports the zone it was saved with, which the confirmation names. A card
// staged before the snapshot existed sends none and gets the default.
func TestTaskSchedulerProvider_SavesAndReportsTheCardsZone(t *testing.T) {
	t.Parallel()

	store := storage.New()
	store.SetDatabase(fleetdb.SchedDB(t))
	store.SetDefaultTaskTimezone("America/Sao_Paulo")
	provider := taskSchedulerProvider(store, budget.New(budget.Config{Store: store, Now: time.Now}))

	for _, tc := range []struct{ name, requested, want string }{
		{"the zone the card named", store.TaskTimezoneFor(""), "America/Sao_Paulo"},
		{"a legacy card with none gets the default", "", "America/Sao_Paulo"},
		{"a zone that does not load is saved as UTC, and said", "Mars/Olympus_Mons", "UTC"},
	} {
		res, err := provider(context.Background(), httpapi.TaskScheduleRequest{
			Prompt:      "weekday digest",
			Cron:        "0 9 * * 1-5",
			Timezone:    tc.requested,
			RequestedBy: "bob@example.com",
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		created, err := store.GetTask(uuid.MustParse(res.ID))
		if err != nil || created == nil {
			t.Fatalf("%s: GetTask: %v", tc.name, err)
		}
		if created.Timezone != tc.want || res.Timezone != tc.want {
			t.Errorf("%s: saved %q, reported %q, want %q", tc.name, created.Timezone, res.Timezone, tc.want)
		}
	}
}

// TestTaskSchedulerProvider_NamesTheCronProblem: a cron the person edited on
// the chat schedule_task approval card reaches the task store through this
// seam, and a refusal says what is wrong with it, in the task API's words.
// It used to read "recurrence must be a standard 5-field cron expression" for
// every one, even for minute 61 in five fields.
func TestTaskSchedulerProvider_NamesTheCronProblem(t *testing.T) {
	t.Parallel()

	store := storage.New()
	store.SetDatabase(fleetdb.SchedDB(t))
	provider := taskSchedulerProvider(store, budget.New(budget.Config{Store: store, Now: time.Now}))

	_, err := provider(context.Background(), httpapi.TaskScheduleRequest{
		Prompt:      "weekday digest",
		Cron:        "61 9 * * 1-5",
		RequestedBy: "bob@example.com",
	})
	const want = `invalid recurrence "61 9 * * 1-5": the minute field allows 0 to 59; 61 is out of range`
	if err == nil || err.Error() != want {
		t.Fatalf("schedule_task with minute 61: err = %v, want %q", err, want)
	}
}
