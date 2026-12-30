package db

// The sched side of budgets that stop everything (docs/BUDGETS.md).

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// A budget made without saying what it stops stops everything; saving an
// existing one without saying so changes nothing about it, whichever it is.
func TestUpsertBudget_StopsDefaultAndOmitted(t *testing.T) {
	t.Parallel()
	db := setupTestDB(t)
	ctx := context.Background()
	save := func(stops string, hard float64) *models.Budget {
		t.Helper()
		b, err := db.UpsertBudget(ctx, models.BudgetCreate{
			Scope: models.BudgetScopeUser, PrincipalID: "a@x.com", Window: models.BudgetWindowDay, HardUSD: f64(hard), Stops: stops,
		})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for i, step := range []struct{ send, want string }{
		{"", models.BudgetStopsEverything},
		{models.BudgetStopsNewTasks, models.BudgetStopsNewTasks},
		{"", models.BudgetStopsNewTasks},
		{models.BudgetStopsEverything, models.BudgetStopsEverything},
		{"", models.BudgetStopsEverything},
	} {
		if got := save(step.send, float64(i+1)).Stops; got != step.want {
			t.Errorf("step %d: sent %q, stored %q, want %q", i, step.send, got, step.want)
		}
	}
}

// The limit-reached message is claimed once per window. Changing the limit
// arms it again; changing only what the budget stops does not.
func TestMarkBudgetStopAlert_OncePerWindow(t *testing.T) {
	t.Parallel()
	db := setupTestDB(t)
	ctx := context.Background()
	save := func(stops string, hard float64) *models.Budget {
		t.Helper()
		b, err := db.UpsertBudget(ctx, models.BudgetCreate{
			Scope: models.BudgetScopeUser, PrincipalID: "a@x.com", Window: models.BudgetWindowDay, HardUSD: f64(hard), Stops: stops,
		})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := save(models.BudgetStopsEverything, 1)
	day := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	claim := func(ws time.Time, want bool) {
		t.Helper()
		if won, err := db.MarkBudgetStopAlert(ctx, b.ID, ws); err != nil || won != want {
			t.Fatalf("claim %v = %v, %v; want %v", ws, won, err, want)
		}
	}
	claim(day, true)
	claim(day, false)
	if got := save(models.BudgetStopsNewTasks, 1); got.StopAlertWindowStart == nil {
		t.Error("changing only what it stops armed the message again")
	}
	claim(day, false)
	claim(day.AddDate(0, 0, 1), true)
	if got := save("", 2); got.StopAlertWindowStart != nil {
		t.Error("a new limit did not arm the message again")
	}
}

// A check reads one principal by index; the page and the Usage report
// aggregate everyone. They must be the same sums (ADR-0046), for a user, a
// key, a range that cuts the spend, and nobody.
func TestPrincipalSpendMatchesUsage(t *testing.T) {
	t.Parallel()
	db := setupTestDB(t)
	ctx := context.Background()
	seedUsageFixture(t, db)
	for _, to := range []time.Time{usageTo, time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)} {
		for groupBy, principals := range map[string][]string{
			"user": {"alice@example.com", "nobody@example.com"},
			"key":  {"key-1", "key-2"},
		} {
			rows, err := db.TaskUsage(ctx, usageFrom, to, groupBy)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range principals {
				want := bucketMap(rows)[p]
				usd, tokens, err := db.PrincipalTaskSpend(ctx, usageFrom, to, groupBy, p)
				if err != nil {
					t.Fatal(err)
				}
				if !almostEqual(usd, want.TaskCostUSD) || tokens != want.PromptTokens+want.CompletionTokens {
					t.Errorf("%s %s to %v: %v credits, %d tokens; the report says %+v", groupBy, p, to, usd, tokens, want)
				}
			}
		}
	}
	if usd, _, err := db.PrincipalTaskSpend(ctx, usageFrom, usageTo, "user", "alice@example.com"); err != nil || !almostEqual(usd, 7) {
		t.Errorf("alice = %v, %v; want 7", usd, err)
	}
}

func TestBudgetHeldTasks(t *testing.T) {
	t.Parallel()
	db := setupTestDB(t)
	ctx := context.Background()
	alice, bob, key := uuid.New(), uuid.New(), "key-1"
	seedAccount(t, db, alice, "alice@example.com", "client")
	seedAccount(t, db, bob, "bob@example.com", "client")
	now := time.Now().UTC()
	soon, opens, later := now.Add(time.Hour), now.Add(2*time.Hour), now.Add(3*time.Hour)
	for _, task := range []models.Task{
		{Status: models.TaskStatusScheduled, CreatedBy: &alice},
		// Due once the budget is open again: it misses nothing.
		{Status: models.TaskStatusScheduled, CreatedBy: &alice, ScheduledFor: &later},
		{Status: models.TaskStatusScheduled, CreatedBy: &bob, ScheduledFor: &opens},
		{Status: models.TaskStatusScheduled, CreatedBy: &alice, CreatedByKeyID: &key},
		{Status: models.TaskStatusRunning, CreatedBy: &alice},
		{Status: models.TaskStatusScheduled, CreatedBy: &alice, TriggerType: models.TriggerTypeWebhook},
		{Status: models.TaskStatusScheduled, CreatedBy: &bob},
	} {
		task.ID, task.Prompt, task.CreatedAt = uuid.New(), "p", time.Now().UTC()
		if task.TriggerType == "" {
			task.TriggerType = models.TriggerTypeCron
		}
		if task.ScheduledFor == nil {
			task.ScheduledFor = &soon
		}
		if err := db.AddTask(ctx, &task); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		scope, who string
		want       int
	}{
		{models.BudgetScopeUser, "alice@example.com", 2},
		{models.BudgetScopeUser, "bob@example.com", 1},
		{models.BudgetScopeKey, key, 1},
	} {
		if n, err := db.BudgetHeldTasks(ctx, tc.scope, tc.who, opens); err != nil || n != tc.want {
			t.Errorf("%s %s holds %d (%v), want %d", tc.scope, tc.who, n, err, tc.want)
		}
	}
}

// A patrol's slot a budget holds is skipped to the next one. A timer has no
// next slot, so it waits, looks again, and starts when the budget opens; its
// history says once that it waited. Neither is a run, and neither counts as a
// failure for the automatic pause (docs/PATROL-ALERTS.md).
func TestChatScheduleBudgetSkip(t *testing.T) {
	t.Parallel()
	db := setupTestDB(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	insertChatSchedule(t, db, "patrol", "0 0 1 1 *", 0, "active", now.Add(-time.Minute).Unix(), 0, 0)
	insertChatSchedule(t, db, "timer", "", 60, "active", now.Add(-time.Minute).Unix(), 0, 1)

	pass := func(at time.Time, opens time.Time, wantFires int) {
		t.Helper()
		fires, err := db.ClaimDueChatSchedules(ctx, at, time.Minute, 25, nil)
		if err != nil || len(fires) != wantFires {
			t.Fatalf("claimed %+v, %v; want %d", fires, err, wantFires)
		}
		for _, f := range fires {
			if ok, err := db.SettleChatScheduleFire(ctx, f, models.ChatScheduleDelivery{
				Outcome: models.ChatScheduleBusy, Reason: models.ChatScheduleBusyBudget, OpensAt: opens.Unix(),
			}, at); err != nil || !ok {
				t.Fatalf("settle %s: %v, %v", f.ScheduleID, ok, err)
			}
		}
	}
	far := now.Add(24 * time.Hour)
	pass(now, far, 2)
	next, _ := models.NextChatScheduleRun("0 0 1 1 *", "UTC", now)
	if s := chatScheduleStateOf(t, db, "patrol"); s.status != "active" || s.runCount != 0 || s.nextRunAt != next.Unix() || s.leased {
		t.Errorf("patrol = %+v, want its next slot %d", s, next.Unix())
	}
	at := now.Add(chatScheduleBudgetRetry)
	if s := chatScheduleStateOf(t, db, "timer"); s.status != "active" || s.runCount != 0 || s.nextRunAt != at.Unix() {
		t.Errorf("timer = %+v, want another look at %d", s, at.Unix())
	}
	// Later looks: the wait is still one line of history, and the last look is
	// when the budget opens.
	pass(at, at.Add(90*time.Second), 1)
	if s := chatScheduleStateOf(t, db, "timer"); s.nextRunAt != at.Add(90*time.Second).Unix() {
		t.Errorf("timer looks again at %d, want when the budget opens %d", s.nextRunAt, at.Add(90*time.Second).Unix())
	}
	for _, id := range []string{"patrol", "timer"} {
		runs, err := db.ListChatScheduleRuns(ctx, id, 10)
		if err != nil || len(runs) != 1 || runs[0].Outcome != models.ChatScheduleBusy || runs[0].Reason != models.ChatScheduleBusyBudget {
			t.Errorf("%s history = %+v, %v; want one budget skip", id, runs, err)
		}
	}
	var results int
	if err := db.conn.QueryRow(`SELECT count(*) FROM chat_schedule_run_results`).Scan(&results); err != nil || results != 0 {
		t.Errorf("%d run results (%v): a skipped slot must not count towards the pause", results, err)
	}
	// Open again: the timer runs.
	fires, err := db.ClaimDueChatSchedules(ctx, at.Add(2*time.Minute), time.Minute, 25, nil)
	if err != nil || len(fires) != 1 || fires[0].ScheduleID != "timer" {
		t.Fatalf("after opening: %+v, %v", fires, err)
	}
}
