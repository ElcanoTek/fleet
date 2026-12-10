package main

// DB-backed: one person whose chat spend a meter stored in other capitals —
// a webhook trigger's chat ran under its notify_user exactly as the bundle
// wrote it — is still one row on Analytics → Spend & Budgets grouped by User
// and one budget principal, over the seams cmd/fleet wires in production (the
// chat store's usage summary into the usage report and the budget enforcer).

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/httpapi"
	"github.com/ElcanoTek/fleet/internal/identity"
	"github.com/ElcanoTek/fleet/internal/sched/budget"
	"github.com/ElcanoTek/fleet/internal/sched/handlers"
	schedmodels "github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
)

func TestCapitalisedChatOwnerIsOneUsageRowAndOneBudgetPrincipal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := fleetdb.New(t)
	chatStore := db.Chat(t)
	schedStore := storage.New()
	schedStore.SetDatabase(db.SchedDB(t))

	now := time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC)
	const account = "alice@example.com"
	aliceID := uuid.New()
	if _, err := schedStore.Identity().CreateAccount(ctx, identity.NewAccount{ID: aliceID, Email: account, Role: identity.RoleMember, OpsScope: identity.OpsRun}); err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	// $3 of task spend, attributed to the account.
	task := &schedmodels.Task{ID: uuid.New(), Prompt: "seed", Status: schedmodels.TaskStatusSuccess, CreatedAt: now, CreatedBy: &aliceID}
	if _, err := schedStore.AddTask(task); err != nil {
		t.Fatalf("AddTask: %v", err)
	}
	if err := schedStore.AddTaskIteration(ctx, &schedmodels.TaskIteration{
		ID: uuid.New(), TaskID: task.ID, IterationNumber: 1, Status: "completed",
		StartedAt: now.Add(-time.Hour), CostUSD: 3, PromptTokens: 30,
	}); err != nil {
		t.Fatalf("AddTaskIteration: %v", err)
	}
	// $2 of chat spend in the account's own chat, and $6 a webhook trigger's
	// chat stored under the bundle's capitals. Written as raw rows: that is
	// the form a meter may hold (a value the database cannot rewrite, or one
	// written before fleet keyed the trigger's user).
	raw, err := sql.Open("pgx", db.ChatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	for _, m := range []struct {
		user string
		cost float64
	}{{account, 2}, {"Alice@Example.com", 6}} {
		if _, err := raw.Exec(`INSERT INTO chat.turn_metrics (conversation_id, user_email, completed_at, cost_usd, prompt_tokens)
			VALUES ($1, $2, $3, $4, 10)`, uuid.NewString(), m.user, now.Add(-30*time.Minute).Unix(), m.cost); err != nil {
			t.Fatalf("seed chat spend: %v", err)
		}
	}
	chatUsage := chatUsageProvider(chatStore)

	t.Run("one usage row", func(t *testing.T) {
		h := handlers.New(handlers.Config{AdminAPIKey: "test-admin-key"}, schedStore, nil)
		h.SetChatUsageProvider(chatUsage)
		req := httptest.NewRequest(http.MethodGet, "/admin/usage?group_by=user&from=2026-07-02&to=2026-07-03", nil)
		req.Header.Set("X-API-Key", "test-admin-key")
		w := httptest.NewRecorder()
		h.GetUsageReport(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /admin/usage = %d: %s", w.Code, w.Body.String())
		}
		var rep schedmodels.UsageReport
		if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		if len(rep.Buckets) != 1 {
			t.Fatalf("buckets = %+v, want the account's one row", rep.Buckets)
		}
		b := rep.Buckets[0]
		if b.Key != account || b.PrincipalDeleted || b.TaskCostUSD != 3 || b.ChatCostUSD != 8 || b.CostUSD != 11 || b.ChatTurns != 2 {
			t.Errorf("row = %+v, want %s with $3 of tasks and both chat turns ($8)", b, account)
		}
	})

	t.Run("one budget principal", func(t *testing.T) {
		hard := 10.0
		if _, err := schedStore.UpsertBudget(ctx, schedmodels.BudgetCreate{
			Scope: schedmodels.BudgetScopeUser, PrincipalID: account,
			Window: schedmodels.BudgetWindowDay, HardUSD: &hard,
		}); err != nil {
			t.Fatalf("UpsertBudget: %v", err)
		}
		enforcer := budget.New(budget.Config{Store: schedStore, ChatUsage: budget.ChatUsage(chatUsage), Now: func() time.Time { return now }})

		// $11 against a $10 day: refused for the account however its email
		// is written.
		for _, user := range []string{account, "Alice@Example.com", " ALICE@example.com "} {
			var exceeded *budget.ExceededError
			if err := enforcer.CheckCreate(ctx, schedmodels.BudgetPrincipals{User: user}); !errors.As(err, &exceeded) {
				t.Errorf("CheckCreate(%q) = %v, want the day budget refusing it", user, err)
			} else if exceeded.SpendUSD != 11 {
				t.Errorf("CheckCreate(%q) counted $%v, want $11 (tasks and both chats)", user, exceeded.SpendUSD)
			}
		}
		statuses, err := enforcer.Statuses(ctx)
		if err != nil {
			t.Fatalf("Statuses: %v", err)
		}
		if len(statuses) != 1 || statuses[0].SpendUSD != 11 {
			t.Errorf("budget statuses = %+v, want the one budget at $11", statuses)
		}

		// A schedule_task from a chat the trigger started is the same gate.
		_, err = taskSchedulerProvider(schedStore, enforcer)(ctx, httpapi.TaskScheduleRequest{
			Prompt: "from the webhook's chat", RequestedBy: "Alice@Example.com",
		})
		var exceeded *budget.ExceededError
		if !errors.As(err, &exceeded) {
			t.Errorf("schedule_task as Alice@Example.com = %v, want the account's budget refusing it", err)
		}
	})
}
