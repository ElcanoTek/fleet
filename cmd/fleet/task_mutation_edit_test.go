package main

// DB-backed regression for the chat manage_tasks adapter's write path: an
// approved "update" used to go through storage.UpdateTask — an unlocked
// full-row upsert fed the task read moments earlier — which wrote stale
// status/lease/result columns back over a run the scheduler and runner had
// since advanced (the #1104 double-execution shape). It now builds a TaskEdit
// and goes through UpdateEditableTask, which locks the row and refuses a task
// that is no longer pending/scheduled, and it validates a new cron before
// storing it. Gated on DATABASE_URL like the other DB-backed suites.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/httpapi"
	"github.com/ElcanoTek/fleet/internal/identity"
	schedmodels "github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
	"github.com/ElcanoTek/fleet/internal/tools"
)

func TestApplyTaskMutation_LockedEditPath(t *testing.T) {
	t.Parallel()

	store := storage.New()
	store.SetDatabase(fleetdb.SchedDB(t))
	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("a running task is refused, not rewound", func(t *testing.T) {
		lease := uuid.New().String()
		running := &schedmodels.Task{ID: uuid.New(), Prompt: "the long-running job", Status: schedmodels.TaskStatusRunning,
			Priority: schedmodels.PriorityNormal, CreatedAt: now, LeaseOwner: &lease}
		if _, err := store.AddTask(running); err != nil {
			t.Fatalf("AddTask: %v", err)
		}
		_, err := applyTaskMutation(ctx, store, running, httpapi.TaskMutationRequest{Prompt: "a rewritten prompt"})
		if err == nil || !strings.Contains(err.Error(), "no longer be edited") {
			t.Fatalf("mutating a running task: err=%v, want a 'no longer be edited' refusal", err)
		}
		got, err := store.GetTask(running.ID)
		if err != nil {
			t.Fatalf("reload: %v", err)
		}
		if got.Status != schedmodels.TaskStatusRunning || got.Prompt != "the long-running job" {
			t.Fatalf("refused mutation reached the live row: status=%s prompt=%q", got.Status, got.Prompt)
		}
	})

	t.Run("a scheduled task takes a validated cron and refreshes its next fire", func(t *testing.T) {
		future := now.Add(time.Hour)
		scheduled := &schedmodels.Task{ID: uuid.New(), Prompt: "the nightly job", Status: schedmodels.TaskStatusScheduled,
			ScheduledFor: &future, Recurrence: "0 9 * * *", Timezone: "UTC", Priority: schedmodels.PriorityNormal, CreatedAt: now}
		if _, err := store.AddTask(scheduled); err != nil {
			t.Fatalf("AddTask: %v", err)
		}

		// Refused with what is wrong with it, in the task API's words.
		const fourFields = `invalid recurrence "every day at nine": a cron expression has 5 fields (minute, hour, day of month, month, day of week); this one has 4`
		if _, err := applyTaskMutation(ctx, store, scheduled, httpapi.TaskMutationRequest{Cron: "every day at nine"}); err == nil || err.Error() != fourFields {
			t.Fatalf("an unparseable cron must be refused before it is stored: err = %v, want %q", err, fourFields)
		}
		unchanged, err := store.GetTask(scheduled.ID)
		if err != nil || unchanged.Recurrence != "0 9 * * *" {
			t.Fatalf("refused cron reached the row: recurrence=%q err=%v", unchanged.Recurrence, err)
		}

		detail, err := applyTaskMutation(ctx, store, scheduled, httpapi.TaskMutationRequest{Cron: "0 10 * * *", Model: "test/model"})
		if err != nil {
			t.Fatalf("applyTaskMutation: %v", err)
		}
		if !strings.Contains(detail, "schedule 0 10 * * *") || !strings.Contains(detail, "model test/model") {
			t.Fatalf("detail = %q, want the schedule and model changes named", detail)
		}
		got, err := store.GetTask(scheduled.ID)
		if err != nil {
			t.Fatalf("reload: %v", err)
		}
		if got.Recurrence != "0 10 * * *" || got.Model == nil || *got.Model != "test/model" {
			t.Fatalf("edit not applied: recurrence=%q model=%v", got.Recurrence, got.Model)
		}
		if got.Status != schedmodels.TaskStatusScheduled || got.ScheduledFor == nil || !got.ScheduledFor.After(now) || got.ScheduledFor.UTC().Hour() != 10 {
			t.Fatalf("next fire not refreshed from the new cron: status=%s scheduled_for=%v", got.Status, got.ScheduledFor)
		}
	})

	// The task keeps its zone, so the report names the zone the new cron is
	// read in, and the model can say "10:00 São Paulo time" rather than a
	// bare "10:00" the user reads as their own. A CRON_TZ= prefix names its own.
	t.Run("the report names the zone the new schedule is read in", func(t *testing.T) {
		future := now.Add(time.Hour)
		saoPaulo := &schedmodels.Task{ID: uuid.New(), Prompt: "the morning digest", Status: schedmodels.TaskStatusScheduled,
			ScheduledFor: &future, Recurrence: "0 9 * * *", Timezone: "America/Sao_Paulo", Priority: schedmodels.PriorityNormal, CreatedAt: now}
		if _, err := store.AddTask(saoPaulo); err != nil {
			t.Fatalf("AddTask: %v", err)
		}
		detail, err := applyTaskMutation(ctx, store, saoPaulo, httpapi.TaskMutationRequest{Cron: "0 10 * * 1-5"})
		if err != nil {
			t.Fatalf("applyTaskMutation: %v", err)
		}
		if want := "schedule 0 10 * * 1-5 (time zone America/Sao_Paulo)"; detail != want {
			t.Fatalf("detail = %q, want %q", detail, want)
		}
		got, err := store.GetTask(saoPaulo.ID)
		if err != nil {
			t.Fatalf("reload: %v", err)
		}
		detail, err = applyTaskMutation(ctx, store, got, httpapi.TaskMutationRequest{Cron: "CRON_TZ=Asia/Tokyo 0 8 * * *"})
		if err != nil {
			t.Fatalf("applyTaskMutation: %v", err)
		}
		if want := "schedule CRON_TZ=Asia/Tokyo 0 8 * * *"; detail != want {
			t.Fatalf("detail = %q, want %q", detail, want)
		}
		// An interval reads the same in every zone and names none.
		if got, err = store.GetTask(saoPaulo.ID); err != nil {
			t.Fatalf("reload: %v", err)
		}
		detail, err = applyTaskMutation(ctx, store, got, httpapi.TaskMutationRequest{Cron: "*/30 * * * *"})
		if err != nil {
			t.Fatalf("applyTaskMutation: %v", err)
		}
		if want := "schedule */30 * * * *"; detail != want {
			t.Fatalf("detail = %q, want %q", detail, want)
		}
	})
}

// A user asked for a small change to a scheduled email; the model, unable to
// read the stored prompt, retyped it and dropped its rules. Edits apply to the
// stored text, and an edit that does not match leaves the task alone.
func TestApplyTaskMutation_PromptEdits(t *testing.T) {
	t.Parallel()

	store := storage.New()
	store.SetDatabase(fleetdb.SchedDB(t))
	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("prompt edits apply to the stored prompt and keep the rest", func(t *testing.T) {
		future := now.Add(time.Hour)
		stored := "Pull the last 7 days.\nNever pass a country filter.\nColumns: date, spend."
		task := &schedmodels.Task{ID: uuid.New(), Prompt: stored, Status: schedmodels.TaskStatusScheduled,
			ScheduledFor: &future, Recurrence: "0 6 * * *", Timezone: "UTC", Priority: schedmodels.PriorityNormal, CreatedAt: now}
		if _, err := store.AddTask(task); err != nil {
			t.Fatalf("AddTask: %v", err)
		}

		_, err := applyTaskMutation(ctx, store, task, httpapi.TaskMutationRequest{
			PromptEdits: []tools.PromptEdit{{Old: "Columns: date, spend.", New: "Columns: date, spend, trend."}, {Old: "a rule nobody wrote", New: "x"}},
		})
		if err == nil || !strings.Contains(err.Error(), "prompt edit 2") {
			t.Fatalf("err = %v, want edit 2 refused", err)
		}
		if got, _ := store.GetTask(task.ID); got == nil || got.Prompt != stored {
			t.Fatalf("a refused edit reached the row: %+v", got)
		}

		detail, err := applyTaskMutation(ctx, store, task, httpapi.TaskMutationRequest{
			PromptEdits:  []tools.PromptEdit{{Old: "last 7 days", New: "last 14 days"}},
			PromptAppend: "Add a 14-day trend section.",
		})
		if err != nil {
			t.Fatalf("applyTaskMutation: %v", err)
		}
		if detail != "prompt (1 edit, text appended)" {
			t.Errorf("detail = %q", detail)
		}
		got, err := store.GetTask(task.ID)
		if err != nil {
			t.Fatalf("reload: %v", err)
		}
		want := "Pull the last 14 days.\nNever pass a country filter.\nColumns: date, spend.\n\nAdd a 14-day trend section."
		if got.Prompt != want {
			t.Fatalf("prompt = %q, want %q", got.Prompt, want)
		}
		if got.Recurrence != "0 6 * * *" || got.Status != schedmodels.TaskStatusScheduled {
			t.Fatalf("an edit touched more than the prompt: recurrence=%q status=%s", got.Recurrence, got.Status)
		}

		// An edit that empties the prompt is refused for that task.
		if _, err := applyTaskMutation(ctx, store, got, httpapi.TaskMutationRequest{
			PromptEdits: []tools.PromptEdit{{Old: got.Prompt, New: ""}},
		}); err == nil || !strings.Contains(err.Error(), "no prompt") {
			t.Fatalf("emptying the prompt: err = %v, want the no-prompt refusal", err)
		}
		// One that leaves it under the API's minimum length is refused by
		// that bound.
		if _, err := applyTaskMutation(ctx, store, got, httpapi.TaskMutationRequest{
			PromptEdits: []tools.PromptEdit{{Old: got.Prompt, New: "ok"}},
		}); err == nil || !strings.Contains(err.Error(), "at least") {
			t.Fatalf("a 2-byte prompt: err = %v, want the length bound", err)
		}
		if again, _ := store.GetTask(task.ID); again == nil || again.Prompt != want {
			t.Fatalf("a refused edit reached the row: %+v", again)
		}

		// Edited down to whitespace passes a byte-length bound; it is refused
		// as an empty prompt, and the row keeps its prompt.
		var wipe []tools.PromptEdit
		for _, l := range strings.Split(want, "\n") {
			if l != "" {
				wipe = append(wipe, tools.PromptEdit{Old: l, New: " "})
			}
		}
		if _, err := applyTaskMutation(ctx, store, got, httpapi.TaskMutationRequest{PromptEdits: wipe}); err == nil ||
			err.Error() != "the edits would leave this task with no prompt; nothing changed" {
			t.Fatalf("whitespace-only result: err = %v, want the no-prompt refusal", err)
		}
		if again, _ := store.GetTask(task.ID); again == nil || again.Prompt != want {
			t.Fatalf("a refused edit reached the row: %+v", again)
		}
	})
}

// match.model is applied in memory, so it must see every page the storage
// filter returns: matches past the first page were silently dropped.
func TestResolveManagedTasksModelPagesThroughAllRows(t *testing.T) {
	t.Parallel()

	store := storage.New()
	store.SetDatabase(fleetdb.SchedDB(t))
	ctx := context.Background()
	now := time.Now().UTC()
	owner, err := store.Identity().CreateAccount(ctx, identity.NewAccount{Email: "pager@example.com", Role: identity.RoleMember})
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	add := func(model string, n int) {
		for i := 0; i < n; i++ {
			m := model
			// One shared created_at, as a batch or an import produces: the
			// pages must still partition the rows (created_at, id order).
			task := &schedmodels.Task{ID: uuid.New(), Prompt: "a job", Status: schedmodels.TaskStatusPending,
				Priority: schedmodels.PriorityNormal, CreatedAt: now, CreatedBy: &owner.ID, Model: &m}
			if _, err := store.AddTask(task); err != nil {
				t.Fatalf("AddTask: %v", err)
			}
		}
	}
	add("old/model", 2)
	add("other/model", managedTasksScanPage+5)
	add("old/model", 1)

	got, err := resolveManagedTasks(store, httpapi.TaskMutationRequest{Match: &httpapi.TaskMutationMatch{Model: "old/model"}}, &owner.ID)
	if err != nil {
		t.Fatalf("resolveManagedTasks: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("matched %d tasks on old/model, want all 3 across pages", len(got))
	}

	add("old/model", tools.MaxManagedTasks)
	if _, err := resolveManagedTasks(store, httpapi.TaskMutationRequest{Match: &httpapi.TaskMutationMatch{Model: "old/model"}}, &owner.ID); err == nil ||
		!strings.Contains(err.Error(), fmt.Sprintf("matches %d tasks, above the %d-task limit", tools.MaxManagedTasks+3, tools.MaxManagedTasks)) {
		t.Fatalf("err = %v, want the cap refusal", err)
	}
}

// A recurring job leaves one finished row per run behind it, each carrying the
// job's title, prompt, tags and model, so a match used to resolve the job's
// whole history alongside its one live occurrence: an hourly job a day old was
// refused as "26 tasks, above the 25-task limit" with nothing left to narrow,
// show read every past run's prompt, and a tag edit rewrote the history. A
// match now resolves only tasks that have not finished; an explicit id still
// reaches any task.
func TestResolveManagedTasksMatchSkipsFinishedOccurrences(t *testing.T) {
	t.Parallel()

	store := storage.New()
	store.SetDatabase(fleetdb.SchedDB(t))
	ctx := context.Background()
	now := time.Now().UTC()
	owner, err := store.Identity().CreateAccount(ctx, identity.NewAccount{Email: "hourly@example.com", Role: identity.RoleMember})
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	model := "test/triage"
	occurrence := func(title string, lineage uuid.UUID, status schedmodels.TaskStatus, at time.Time) *schedmodels.Task {
		m := model
		task := &schedmodels.Task{ID: uuid.New(), LineageID: lineage, Title: title, Prompt: title + ": sort the inbox",
			Status: status, Recurrence: "0 * * * *", Timezone: "UTC", Tags: []string{"inbox"}, Model: &m,
			Priority: schedmodels.PriorityNormal, CreatedAt: at, CreatedBy: &owner.ID}
		switch {
		case status.IsTerminal():
			task.CompletedAt = &at
		case status == schedmodels.TaskStatusScheduled:
			next := now.Add(time.Hour)
			task.ScheduledFor = &next
		}
		if _, err := store.AddTask(task); err != nil {
			t.Fatalf("AddTask: %v", err)
		}
		return task
	}

	// One more finished run than the cap, every terminal status among them,
	// then the occurrence the scheduler is waiting to fire.
	hourly := uuid.New()
	var finished []*schedmodels.Task
	for i := 0; i <= tools.MaxManagedTasks; i++ {
		status := schedmodels.TerminalTaskStatuses[i%len(schedmodels.TerminalTaskStatuses)]
		finished = append(finished, occurrence("Hourly Inbox Triage", hourly, status, now.Add(time.Duration(i-30)*time.Hour)))
	}
	live := occurrence("Hourly Inbox Triage", hourly, schedmodels.TaskStatusScheduled, now)

	for name, match := range map[string]httpapi.TaskMutationMatch{
		"query": {Query: "Hourly Inbox Triage"},
		"tag":   {Query: "Hourly Inbox Triage", Tag: "inbox"},
		"model": {Query: "Hourly Inbox Triage", Model: model},
	} {
		got, err := resolveManagedTasks(store, httpapi.TaskMutationRequest{Match: &match}, &owner.ID)
		if err != nil {
			t.Fatalf("match by %s: %v, want only the live occurrence", name, err)
		}
		if len(got) != 1 || got[0].ID != live.ID {
			t.Fatalf("match by %s resolved %d tasks, want only the live occurrence %s", name, len(got), live.ID)
		}
	}

	// The line is finished or not, not editable or not: a run in progress is
	// the job's only live row until it finishes, so it is still matched.
	nightly := uuid.New()
	occurrence("Nightly Digest", nightly, schedmodels.TaskStatusSuccess, now.Add(-24*time.Hour))
	running := occurrence("Nightly Digest", nightly, schedmodels.TaskStatusRunning, now)
	got, err := resolveManagedTasks(store, httpapi.TaskMutationRequest{Match: &httpapi.TaskMutationMatch{Query: "Nightly Digest"}}, &owner.ID)
	if err != nil || len(got) != 1 || got[0].ID != running.ID {
		t.Fatalf("match on a running job = %d tasks, err %v; want only the running occurrence", len(got), err)
	}

	// An explicit id names exactly one task, finished or not.
	got, err = resolveManagedTasks(store, httpapi.TaskMutationRequest{TaskIDs: []string{finished[0].ID.String()}}, &owner.ID)
	if err != nil || len(got) != 1 || got[0].ID != finished[0].ID {
		t.Fatalf("explicit id of a finished run = %d tasks, err %v; want that run", len(got), err)
	}

	// Through the provider, a tag edit by match changes the live occurrence
	// and leaves every finished run's tags as they were.
	manage := taskManagerProvider(store)
	res, err := manage(ctx, httpapi.TaskMutationRequest{Action: tools.ManageTasksActionUpdate,
		Match: &httpapi.TaskMutationMatch{Query: "Hourly Inbox Triage"}, AddTags: []string{"triage"}, RequestedBy: "hourly@example.com"})
	if err != nil {
		t.Fatalf("update by match: %v", err)
	}
	if res.Matched != 1 || len(res.Changed) != 1 || res.Changed[0].ID != live.ID.String() || len(res.Skipped) != 0 {
		t.Fatalf("update by match = %#v, want only the live occurrence changed", res)
	}
	for _, task := range finished {
		if again, _ := store.GetTask(task.ID); again == nil || len(again.Tags) != 1 || again.Tags[0] != "inbox" {
			t.Fatalf("a finished run's tags changed: %+v", again)
		}
	}
}

func TestTaskSnapshot(t *testing.T) {
	t.Parallel()
	m := "x-ai/grok-4.6"
	task := &schedmodels.Task{ID: uuid.New(), Prompt: "p", Status: schedmodels.TaskStatusScheduled, Recurrence: "0 6 * * *",
		Timezone: "UTC", Model: &m, Tags: []string{"email"}}
	got := taskSnapshot(task, "Daily email")
	if got.ID != task.ID.String() || got.Label != "Daily email" || got.Prompt != "p" || got.Cron != "0 6 * * *" ||
		got.Model != m || got.Status != "scheduled" || len(got.Tags) != 1 {
		t.Fatalf("snapshot = %#v", got)
	}
}

// show runs through the update's own resolution and ownership filter: the
// requester reads the prompts of their own tasks, and someone else's task named
// by id is reported without its prompt. Nothing is written either way.
func TestTaskManagerProviderShow(t *testing.T) {
	t.Parallel()

	store := storage.New()
	store.SetDatabase(fleetdb.SchedDB(t))
	ctx := context.Background()
	now := time.Now().UTC()

	owner, err := store.Identity().CreateAccount(ctx, identity.NewAccount{Email: "owner@example.com", Role: identity.RoleMember})
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	other, err := store.Identity().CreateAccount(ctx, identity.NewAccount{Email: "other@example.com", Role: identity.RoleMember})
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	future := now.Add(time.Hour)
	mine := &schedmodels.Task{ID: uuid.New(), Title: "Morning email", Prompt: "Morning email. Never pass a country filter.",
		Status: schedmodels.TaskStatusScheduled, ScheduledFor: &future, Recurrence: "0 6 * * *", Timezone: "UTC",
		Priority: schedmodels.PriorityNormal, CreatedAt: now, CreatedBy: &owner.ID}
	// No title or name: the report label would otherwise fall back to the
	// prompt's first line, which must not leak through a skipped row.
	theirs := &schedmodels.Task{ID: uuid.New(), Prompt: "Morning email for someone else.",
		Status: schedmodels.TaskStatusScheduled, ScheduledFor: &future, Recurrence: "0 6 * * *", Timezone: "UTC",
		Priority: schedmodels.PriorityNormal, CreatedAt: now, CreatedBy: &other.ID}
	for _, task := range []*schedmodels.Task{mine, theirs} {
		if _, err := store.AddTask(task); err != nil {
			t.Fatalf("AddTask: %v", err)
		}
	}
	manage := taskManagerProvider(store)

	res, err := manage(ctx, httpapi.TaskMutationRequest{Action: tools.ManageTasksActionShow,
		Match: &httpapi.TaskMutationMatch{Query: "Morning email"}, RequestedBy: "owner@example.com"})
	if err != nil {
		t.Fatalf("show by match: %v", err)
	}
	if len(res.Shown) != 1 || res.Shown[0].ID != mine.ID.String() || res.Shown[0].Prompt != mine.Prompt || res.Shown[0].Cron != "0 6 * * *" {
		t.Fatalf("show by match = %#v, want only the requester's own task", res.Shown)
	}
	if len(res.Changed) != 0 {
		t.Fatalf("show reported changes: %#v", res.Changed)
	}

	res, err = manage(ctx, httpapi.TaskMutationRequest{Action: tools.ManageTasksActionShow,
		TaskIDs: []string{theirs.ID.String()}, RequestedBy: "owner@example.com"})
	if err != nil {
		t.Fatalf("show by id: %v", err)
	}
	if len(res.Shown) != 0 || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0].Detail, "did not create") {
		t.Fatalf("show of someone else's task = %#v, want it skipped without its prompt", res)
	}
	if strings.Contains(res.Skipped[0].Label, "someone else") || res.Skipped[0].Label != notYourTaskLabel {
		t.Fatalf("skipped label = %q, want no content of someone else's task", res.Skipped[0].Label)
	}
	for _, task := range []*schedmodels.Task{mine, theirs} {
		if got, _ := store.GetTask(task.ID); got == nil || got.Prompt != task.Prompt {
			t.Fatalf("show wrote to a task: %+v", got)
		}
	}
}

// A selector over the cap is answered with what it matched. show returns the
// overview, update is refused with the same facts and changes nothing, and
// neither counts or names a task somebody else created.
func TestManageTasksOverTheCapReturnsAnOverview(t *testing.T) {
	t.Parallel()

	store := storage.New()
	store.SetDatabase(fleetdb.SchedDB(t))
	ctx := context.Background()
	account := func(email string) uuid.UUID {
		a, err := store.Identity().CreateAccount(ctx, identity.NewAccount{Email: email, Role: identity.RoleMember})
		if err != nil {
			t.Fatalf("CreateAccount: %v", err)
		}
		return a.ID
	}
	me, them := account("me@example.com"), account("them@example.com")
	add := func(owner uuid.UUID, name, cron, tag string, at *time.Time, n int) {
		for i := range n {
			model := "test/model"
			task := &schedmodels.Task{ID: uuid.New(), Title: fmt.Sprintf("%s %d", name, i), Prompt: "report: never pass a country filter",
				Status: schedmodels.TaskStatusPending, Recurrence: cron, Timezone: "UTC", ScheduledFor: at, Tags: []string{tag}, Model: &model,
				Priority: schedmodels.PriorityNormal, CreatedAt: time.Now().UTC(), CreatedBy: &owner}
			if at != nil {
				task.Status = schedmodels.TaskStatusScheduled
			}
			if _, err := store.AddTask(task); err != nil {
				t.Fatalf("AddTask: %v", err)
			}
		}
	}
	later := time.Now().UTC().Add(24 * time.Hour)
	add(me, "Hourly", "0 * * * *", "ops", &later, 20)
	add(me, "Once", "", "ops", &later, 4)
	add(me, "Now", "", "adhoc", nil, 1)
	add(them, "Private", "5 5 * * *", "secret", &later, 7)

	run := taskManagerProvider(store)
	show := httpapi.TaskMutationRequest{Action: tools.ManageTasksActionShow, RequestedBy: "me@example.com", Match: &httpapi.TaskMutationMatch{Query: "report"}}
	res, err := run(ctx, show)
	if err != nil || res.Overview != nil || len(res.Shown) != tools.MaxManagedTasks {
		t.Fatalf("exactly at the cap: %+v, %v", res, err)
	}

	add(me, "Now again", "", "adhoc", nil, 2)
	res, err = run(ctx, show)
	if err != nil {
		t.Fatalf("show over the cap: %v", err)
	}
	o := res.Overview
	if o == nil || res.Matched != 27 || o.Matched != 27 || len(res.Shown) != 0 || len(o.Sample) != tools.MaxManagedTasks {
		t.Fatalf("overview = %+v (matched %d, shown %d)", o, res.Matched, len(res.Shown))
	}
	for name, got := range map[string][2][]tools.TaskFacet{
		"status":   {o.ByStatus, {{Value: "scheduled", Tasks: 24}, {Value: "pending", Tasks: 3}}},
		"owner":    {o.ByOwner, {{Value: "you", Tasks: 27}}},
		"kind":     {o.ByKind, {{Value: "recurring", Tasks: 20}, {Value: "one_time", Tasks: 4}, {Value: "run_now", Tasks: 3}}},
		"schedule": {o.BySchedule, {{Value: "0 * * * *", Tasks: 20}}},
		"tag":      {o.ByTag, {{Value: "ops", Tasks: 24}, {Value: "adhoc", Tasks: 3}}},
		"model":    {o.ByModel, {{Value: "test/model", Tasks: 27}}},
	} {
		if fmt.Sprint(got[0]) != fmt.Sprint(got[1]) {
			t.Errorf("by %s = %v, want %v", name, got[0], got[1])
		}
	}

	update := show
	update.Action, update.AddTags = tools.ManageTasksActionUpdate, []string{"touched"}
	_, err = run(ctx, update)
	var tooMany *tools.TooManyTasksError
	if !errors.As(err, &tooMany) || !strings.Contains(err.Error(), "matches 27 tasks, above the 25-task limit") {
		t.Fatalf("update over the cap: %v", err)
	}
	if text := err.Error() + fmt.Sprint(*o); strings.Contains(text, "Private") || strings.Contains(text, "secret") || strings.Contains(text, "country filter") {
		t.Errorf("another person's task or a prompt leaked: %s", text)
	}
	touched, err := resolveManagedTasks(store, httpapi.TaskMutationRequest{Match: &httpapi.TaskMutationMatch{Tag: "touched"}}, &me)
	if err != nil || len(touched) != 0 {
		t.Errorf("a refused update changed %d tasks (%v)", len(touched), err)
	}
	// The overview is enough to narrow in one step.
	update.Match = &httpapi.TaskMutationMatch{Query: "report", Tag: o.ByTag[1].Value}
	if res, err := run(ctx, update); err != nil || len(res.Changed) != 3 {
		t.Errorf("narrowed update: %+v, %v", res, err)
	}
}
