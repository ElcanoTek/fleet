package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/apikeys"
	"github.com/ElcanoTek/fleet/internal/sched/budget"
	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// triggerGate is a BudgetGate whose answer a test sets, and which remembers
// whom it was asked about.
type triggerGate struct {
	refusingBudgetGate
	err   error
	asked []models.BudgetPrincipals
}

func (g *triggerGate) CheckUnattended(_ context.Context, p models.BudgetPrincipals) error {
	g.asked = append(g.asked, p)
	return g.err
}

// An inbound webhook or email whose template's person or key has a budget at
// its limit starts nothing, on either route. The sender learns only that and
// when to retry, and the retry of the same delivery runs once the budget opens.
func TestTriggers_BudgetAtItsLimitStartsNothing(t *testing.T) {
	t.Parallel()
	_, store, cleanup := setupTestHandlerWithStore(t)
	t.Cleanup(cleanup)
	keyMgr, err := apikeys.NewManager(filepath.Join(t.TempDir(), "k.json"), filepath.Join(t.TempDir(), "a.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	gate := &triggerGate{}
	h := New(Config{DefaultTaskModel: "test/model", Version: "0.1.0"}, store, keyMgr)
	h.SetBudgetGate(gate)
	r := chi.NewRouter()
	r.Post("/triggers/{slug}", h.HandleWebhookTrigger)
	r.Post("/triggers/email/{slug}", h.HandleEmailTrigger)

	key := "key-1"
	task := &models.Task{ID: uuid.New(), Prompt: "p", Status: models.TaskStatusScheduled, Priority: models.PriorityNormal, TriggerType: models.TriggerTypeWebhook, CreatedByKeyID: &key}
	if _, err := store.AddTask(task); err != nil {
		t.Fatal(err)
	}
	hookSecret := "webhook-budget-secret-webhook-budget"
	if err := store.CreateTrigger(context.Background(), &models.TaskTrigger{ID: uuid.New(), TaskID: task.ID, Slug: "hook", Secret: hookSecret, Kind: models.TriggerKindWebhook}); err != nil {
		t.Fatal(err)
	}
	mailSecret := seedEmailTrigger(t, store, "mail", validPolicy(), false, nil)
	body, err := json.Marshal(goodEmail())
	if err != nil {
		t.Fatal(err)
	}

	for path, secret := range map[string]string{"/triggers/hook": hookSecret, "/triggers/email/mail": mailSecret} {
		send := func() (int, string, string) {
			w := postTrigger(r, path, body, map[string]string{"X-Hub-Signature-256": signBody(secret, body)})
			return w.Code, w.Header().Get("Retry-After"), w.Body.String()
		}
		before := taskCount(t, store)
		gate.err = &budget.ExceededError{
			Budget: models.Budget{Scope: models.BudgetScopeUser, PrincipalID: "alice@example.com"}, SpendUSD: 12.5, RetryAfter: 90 * time.Second,
		}
		code, retry, text := send()
		if code != http.StatusPaymentRequired || retry != "90" {
			t.Errorf("%s at the limit = %d, Retry-After %q; want 402 and 90", path, code, retry)
		}
		if strings.Contains(text, "alice") || strings.Contains(text, "12.5") {
			t.Errorf("%s tells the sender whose budget it is: %s", path, text)
		}
		gate.err = errors.New("down")
		if code, _, _ := send(); code != http.StatusInternalServerError {
			t.Errorf("%s unreadable = %d, want 500", path, code)
		}
		if n := taskCount(t, store); n != before {
			t.Errorf("%s spawned %d runs", path, n-before)
		}
		gate.err = nil
		if code, _, text := send(); code != http.StatusAccepted || taskCount(t, store) != before+1 {
			t.Errorf("%s after opening = %d (%s), want the same delivery to run", path, code, text)
		}
		// Delivered once more, at the limit again or with the budget
		// unreadable: it already ran, and a refusal would make the sender
		// retry it past the replay window.
		for _, gate.err = range []error{&budget.ExceededError{RetryAfter: time.Minute}, errors.New("down")} {
			if code, _, text := send(); code != http.StatusOK || !strings.Contains(text, "duplicate") || taskCount(t, store) != before+1 {
				t.Errorf("%s repeated with %v = %d (%s), want 200 duplicate and no run", path, gate.err, code, text)
			}
		}
	}
	found := false
	for _, p := range gate.asked {
		found = found || p.Key == key
	}
	if !found {
		t.Errorf("the webhook was not checked against its template's key: %+v", gate.asked)
	}
}

// A task another run created names only that run, so its budget is the one of
// whoever began the chain.
func TestTaskBudgetPrincipals_FollowsTheChain(t *testing.T) {
	t.Parallel()
	_, store, cleanup := setupTestHandlerWithStore(t)
	t.Cleanup(cleanup)
	key := "key-1"
	root := &models.Task{ID: uuid.New(), Prompt: "root", Status: models.TaskStatusSuccess, CreatedByKeyID: &key}
	child := &models.Task{ID: uuid.New(), Prompt: "child", Status: models.TaskStatusSuccess, CreatedByTaskID: &root.ID}
	leaf := &models.Task{ID: uuid.New(), Prompt: "leaf", Status: models.TaskStatusScheduled, CreatedByTaskID: &child.ID}
	for _, task := range []*models.Task{root, child, leaf} {
		if _, err := store.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if p, err := store.TaskBudgetPrincipals(context.Background(), leaf); err != nil || p.Key != key || p.User != "" {
		t.Errorf("principals = %+v, %v; want %s", p, err, key)
	}
}
