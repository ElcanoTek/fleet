// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package handlers

// DB-backed tests for per-principal rolling budgets (#601 part 2): the
// /admin/budgets CRUD surface and the shared create gate on BOTH in-process
// HTTP create paths (POST /tasks, POST /tasks/batch) — the chat schedule_task
// seam is covered in cmd/fleet, where it is wired. Spend is seeded as REAL
// task_iterations rows so enforcement is exercised over the same persisted
// metering the part-1 usage read model aggregates: hard-refuse, soft-alert
// exactly once per window crossing (surviving a "restart" — a fresh enforcer
// over the same DB), window rollover, the fail-safe clamp against the live
// global ceilings, and unchanged behavior with no budget configured.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/notify"
	"github.com/ElcanoTek/fleet/internal/sched/apikeys"
	"github.com/ElcanoTek/fleet/internal/sched/budget"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
)

// recordingNotifier captures budget soft alerts (the enforcer runs with
// SyncNotify in tests, so no polling is needed).
type recordingNotifier struct {
	mu     sync.Mutex
	events []notify.Event
}

func (n *recordingNotifier) Notify(_ context.Context, ev notify.Event) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.events = append(n.events, ev)
	return nil
}

func (n *recordingNotifier) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.events)
}

// budgetTestEnv is one wired handler + enforcer over the shared test database,
// with the clock and the live global ceilings injectable per test.
type budgetTestEnv struct {
	r        *chi.Mux
	store    *storage.Storage
	keyMgr   *apikeys.Manager
	notifier *recordingNotifier
	now      time.Time
	ceilUSD  float64
	ceilTok  int
}

func setupBudgetEnv(t *testing.T) (*budgetTestEnv, func()) {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "sched-budget-*")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	store := storage.New()
	if err := store.Initialize(fleetdb.New(t).SchedDSN(), fleetdb.SchedPool()); err != nil {
		os.RemoveAll(tmpDir)
		t.Fatalf("storage init: %v", err)
	}

	keyMgr, err := apikeys.NewManager(
		filepath.Join(tmpDir, "api_keys.json"),
		filepath.Join(tmpDir, "audit_log.jsonl"),
	)
	if err != nil {
		store.Close()
		os.RemoveAll(tmpDir)
		t.Fatalf("key manager: %v", err)
	}

	env := &budgetTestEnv{
		store:    store,
		keyMgr:   keyMgr,
		notifier: &recordingNotifier{},
		// A fixed mid-window instant so seeded iterations land in the current
		// day/week/month deterministically. 2026-07-02 is a Thursday.
		now: time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC),
	}

	h := New(Config{DefaultTaskModel: "test/model",
		AdminAPIKey: "test-admin-key",
		Version:     "0.1.0",
	}, store, keyMgr)
	h.SetBudgetGate(env.newEnforcer())

	r := chi.NewRouter()
	r.Use(asSeededSession)
	r.Post("/tasks", h.CreateTask)
	r.Post("/tasks/batch", h.CreateTaskBatch)
	// Import is the third bulk-create path and runs the same budget gate, so
	// the harness must reach it to assert that (and that a dry run does NOT).
	// Unlike CreateTask — which resolves its creator from the request itself —
	// this handler reads the principal from the CONTEXT, so it needs the same
	// auth middleware the real router puts in front of it.
	r.With(h.AdminOrUserAuthMiddleware).Post("/tasks/import", h.HandleTaskImport)
	// Deleting a finished task must leave its spend counting toward the
	// creator's budgets (TestBudgetCountsSpendOfDeletedTasks).
	r.With(h.AdminOrUserAuthMiddleware).Delete("/tasks/{task_id}/permanent", h.DeleteTask)
	// The CRUD endpoints gate in-handler on PermissionAdmin (like
	// /admin/usage), so the test router registers them bare and calls them
	// with the admin API key.
	r.Get("/admin/budgets", h.ListBudgets)
	r.Post("/admin/budgets", h.UpsertBudget)
	r.Delete("/admin/budgets/{budget_id}", h.DeleteBudget)
	env.r = r

	cleanup := func() {
		store.Close()
		os.RemoveAll(tmpDir)
	}
	return env, cleanup
}

// newEnforcer builds an enforcer over the env's live pointers — a SECOND call
// with the same env models a process restart (fresh memory, same database).
func (env *budgetTestEnv) newEnforcer() *budget.Enforcer {
	return budget.New(budget.Config{
		Store:      env.store,
		Notifier:   env.notifier,
		SyncNotify: true,
		Now:        func() time.Time { return env.now },
		Ceilings:   func() (float64, int) { return env.ceilUSD, env.ceilTok },
	})
}

// seedKeySpend persists a task attributed to keyID with one iteration of the
// given cost/tokens inside the current day window — real rows in the same
// tables the part-1 usage model aggregates.
func (env *budgetTestEnv) seedKeySpend(t *testing.T, keyID string, costUSD float64, tokens int64) {
	t.Helper()
	ctx := context.Background()
	task := &models.Task{ID: uuid.New(), Prompt: "seeded spend", Status: models.TaskStatusSuccess,
		CreatedAt: env.now.Add(-2 * time.Hour), CreatedByKeyID: &keyID}
	if _, err := env.store.AddTask(task); err != nil {
		t.Fatalf("AddTask: %v", err)
	}
	if err := env.store.AddTaskIteration(ctx, &models.TaskIteration{
		ID: uuid.New(), TaskID: task.ID, IterationNumber: 1, Status: "completed",
		StartedAt: env.now.Add(-time.Hour), CostUSD: costUSD, PromptTokens: tokens,
	}); err != nil {
		t.Fatalf("AddTaskIteration: %v", err)
	}
}

func (env *budgetTestEnv) createKey(t *testing.T) (keyID, raw string) {
	t.Helper()
	// create_task AND view_tasks: an untyped (legacy) key needs view_tasks to
	// clear AdminOrUserAuthMiddleware, which the context-reading handlers sit
	// behind, and a real create key carries both anyway. The budget gate keys
	// on spend, not permissions, so this does not soften any assertion here.
	key, raw, err := env.keyMgr.CreateKey(context.Background(), "budgeted",
		[]models.Permission{models.PermissionCreateTask, models.PermissionViewTasks}, nil, 0, nil, "")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	return key.KeyID, raw
}

func (env *budgetTestEnv) do(t *testing.T, method, path, body, apiKey string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if apiKey != "" {
		req.Header.Set("X-API-Key", apiKey)
	}
	w := httptest.NewRecorder()
	env.r.ServeHTTP(w, req)
	return w
}

func (env *budgetTestEnv) putBudget(t *testing.T, body string) models.Budget {
	t.Helper()
	w := env.do(t, "POST", "/admin/budgets", body, "test-admin-key")
	if w.Code != http.StatusOK {
		t.Fatalf("POST /admin/budgets: got %d (%s)", w.Code, w.Body.String())
	}
	var b models.Budget
	if err := json.NewDecoder(w.Body).Decode(&b); err != nil {
		t.Fatalf("decode budget: %v", err)
	}
	return b
}

func TestBudgetCRUDEndpoints(t *testing.T) {
	t.Parallel()

	env, cleanup := setupBudgetEnv(t)
	defer cleanup()

	// Non-admin callers are refused; malformed budgets are 400.
	if w := env.do(t, "GET", "/admin/budgets", "", ""); w.Code != http.StatusForbidden {
		t.Errorf("unauthenticated list: got %d, want 403", w.Code)
	}
	for _, bad := range []string{
		`{"scope":"team","principal_id":"x","window":"day","hard_usd":1}`,
		`{"scope":"project","principal_id":"proj-1","window":"day","hard_usd":1}`,
		`{"scope":"user","principal_id":"x","window":"hour","hard_usd":1}`,
		`{"scope":"user","principal_id":"","window":"day","hard_usd":1}`,
		`{"scope":"user","principal_id":"x","window":"day"}`,
		`{"scope":"user","principal_id":"x","window":"day","hard_usd":-1}`,
		`{"scope":"user","principal_id":"x","window":"day","soft_usd":5,"hard_usd":1}`,
		`{"scope":"user","principal_id":"x","window":"day","soft_tokens":50,"hard_tokens":10}`,
	} {
		if w := env.do(t, "POST", "/admin/budgets", bad, "test-admin-key"); w.Code != http.StatusBadRequest {
			t.Errorf("invalid budget %s: got %d, want 400 (%s)", bad, w.Code, w.Body.String())
		}
	}

	// A user budget names an existing account (TestBudgetUpsertRequiresExistingPrincipal).
	seedOpsUser(t, env.store, uuid.New(), "alice@example.com", "client", "")
	b := env.putBudget(t, `{"scope":"user","principal_id":"alice@example.com","window":"month","soft_usd":5,"hard_usd":10,"soft_tokens":1000,"hard_tokens":2000}`)
	if b.Scope != models.BudgetScopeUser || b.Window != models.BudgetWindowMonth || b.HardUSD == nil || *b.HardUSD != 10 {
		t.Fatalf("unexpected budget: %+v", b)
	}

	// The list surfaces live evaluation fields (zero spend so far).
	w := env.do(t, "GET", "/admin/budgets", "", "test-admin-key")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /admin/budgets: got %d (%s)", w.Code, w.Body.String())
	}
	var listResp struct {
		Budgets []models.BudgetStatus `json:"budgets"`
	}
	if err := json.NewDecoder(w.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listResp.Budgets) != 1 {
		t.Fatalf("want 1 budget, got %d", len(listResp.Budgets))
	}
	s := listResp.Budgets[0]
	if !s.WindowStart.Equal(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("window_start = %v, want 2026-07-01", s.WindowStart)
	}
	if s.SpendUSD != 0 || s.SpendTokens != 0 || s.SoftAlerted {
		t.Errorf("fresh budget should show zero spend and no alert: %+v", s)
	}

	if w := env.do(t, "DELETE", "/admin/budgets/"+b.ID.String(), "", "test-admin-key"); w.Code != http.StatusOK {
		t.Errorf("delete: got %d (%s)", w.Code, w.Body.String())
	}
	if w := env.do(t, "DELETE", "/admin/budgets/"+b.ID.String(), "", "test-admin-key"); w.Code != http.StatusNotFound {
		t.Errorf("delete missing: got %d, want 404", w.Code)
	}
}

// TestBudgetListNamesPrincipals pins the #2105 QA finding: the budgets table
// showed a key budget's bare key_id, and a budget whose key or account had
// been deleted looked like a live limit. GET /admin/budgets now names them in
// principal_label, with principal_deleted set for a principal the key store
// recorded as deleted or, for a key, one a task or task iteration names as
// its creating key. A budget saved before principals were checked on save
// may name a key_id or email that never existed: nothing says one was
// deleted, so it is "(no such key)" / "(no account)" with principal_missing,
// never "deleted". A live account's email saved in other capitals binds to
// no account (the gate matches it as saved) and is missing too.
func TestBudgetListNamesPrincipals(t *testing.T) {
	t.Parallel()

	env, cleanup := setupBudgetEnv(t)
	defer cleanup()
	ctx := context.Background()
	keyID, _ := env.createKey(t) // named "budgeted"
	gone := uuid.New()
	seedOpsUser(t, env.store, uuid.New(), "erin@example.com", "client", "")
	seedOpsUser(t, env.store, gone, "gone@example.com", "client", "")
	env.putBudget(t, `{"scope":"key","principal_id":"`+keyID+`","window":"day","hard_usd":10}`)
	env.putBudget(t, `{"scope":"user","principal_id":"erin@example.com","window":"day","hard_usd":10}`)
	env.putBudget(t, `{"scope":"user","principal_id":"gone@example.com","window":"day","hard_usd":10}`)
	// Saved straight to the store, as a budget saved before #2125 checked
	// principals could be: a mistyped key_id and an address with no account.
	// And a key deleted before the key store recorded key deletions: the
	// store has neither the key nor a record of it, but a task it created
	// ran two months ago (the task since pruned, its iteration kept), so it
	// was a key.
	hard := 10.0
	oldKey := "key_deleted_long_ago"
	oldTask := &models.Task{ID: uuid.New(), Prompt: "old work", Status: models.TaskStatusSuccess,
		CreatedAt: env.now.Add(-60 * 24 * time.Hour), CreatedByKeyID: &oldKey}
	if _, err := env.store.AddTask(oldTask); err != nil {
		t.Fatalf("AddTask: %v", err)
	}
	if err := env.store.AddTaskIteration(ctx, &models.TaskIteration{
		ID: uuid.New(), TaskID: oldTask.ID, IterationNumber: 1, Status: models.IterationStatusPassed,
		StartedAt: env.now.Add(-60 * 24 * time.Hour), CostUSD: 0.5, PromptTokens: 100,
	}); err != nil {
		t.Fatalf("AddTaskIteration: %v", err)
	}
	if _, err := env.store.DB().Conn().ExecContext(ctx, `DELETE FROM tasks WHERE id = $1`, oldTask.ID); err != nil {
		t.Fatalf("prune the old task: %v", err)
	}
	// Another, whose only trace is a scheduled task that never ran.
	unranKey := "key_deleted_before_its_task_ran"
	unran := &models.Task{ID: uuid.New(), Prompt: "never ran", Status: models.TaskStatusPending,
		CreatedAt: env.now.Add(-30 * 24 * time.Hour), CreatedByKeyID: &unranKey}
	if _, err := env.store.AddTask(unran); err != nil {
		t.Fatalf("AddTask: %v", err)
	}
	for _, bc := range []models.BudgetCreate{
		{Scope: models.BudgetScopeKey, PrincipalID: "key_never", Window: "day", HardUSD: &hard},
		{Scope: models.BudgetScopeKey, PrincipalID: oldKey, Window: "day", HardUSD: &hard},
		{Scope: models.BudgetScopeKey, PrincipalID: unranKey, Window: "day", HardUSD: &hard},
		{Scope: models.BudgetScopeUser, PrincipalID: "never@example.com", Window: "day", HardUSD: &hard},
		// A live account's email in other capitals: the budget gate matches a
		// principal as saved, so this one binds to no account (#2357).
		{Scope: models.BudgetScopeUser, PrincipalID: "Erin@Example.com", Window: "day", HardUSD: &hard},
	} {
		if _, err := env.store.UpsertBudget(ctx, bc); err != nil {
			t.Fatalf("UpsertBudget: %v", err)
		}
	}

	// Decoded into the wire names, so the test reads what any API client
	// reads.
	type named struct {
		Label   string `json:"principal_label"`
		Deleted bool   `json:"principal_deleted"`
		Missing bool   `json:"principal_missing"`
	}
	list := func() map[string]named {
		t.Helper()
		w := env.do(t, "GET", "/admin/budgets", "", "test-admin-key")
		if w.Code != http.StatusOK {
			t.Fatalf("GET /admin/budgets: %d (%s)", w.Code, w.Body.String())
		}
		var resp struct {
			Budgets []struct {
				PrincipalID string `json:"principal_id"`
				named
			} `json:"budgets"`
		}
		if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		out := map[string]named{}
		for _, b := range resp.Budgets {
			out[b.PrincipalID] = b.named
		}
		return out
	}

	legacy := map[string]named{
		"key_never":         {"(no such key)", false, true},
		oldKey:              {"(deleted key)", true, false},
		unranKey:            {"(deleted key)", true, false},
		"never@example.com": {"(no account)", false, true},
		"Erin@Example.com":  {"(no account)", false, true},
	}
	want := map[string]named{
		keyID:              {"budgeted", false, false},
		"erin@example.com": {"", false, false},
		"gone@example.com": {"", false, false},
	}
	maps.Copy(want, legacy)
	if got := list(); !reflect.DeepEqual(got, want) {
		t.Fatalf("labels = %+v, want %+v (the key named, live accounts unlabeled)", got, want)
	}

	// Delete the key and the account the way production does (the key store
	// records each deletion: accountdelete binds the address's keys first):
	// their budgets stay listed, now marked deleted.
	if err := env.keyMgr.DeleteKey(ctx, keyID); err != nil {
		t.Fatalf("DeleteKey: %v", err)
	}
	if _, err := env.keyMgr.BindUnboundUserKeys(ctx, "gone@example.com", gone.String()); err != nil {
		t.Fatalf("record the deletion: %v", err)
	}
	if _, err := env.store.DB().Conn().ExecContext(ctx, `DELETE FROM core.users WHERE email = $1`, "gone@example.com"); err != nil {
		t.Fatalf("delete account: %v", err)
	}
	want = map[string]named{
		keyID:              {"(deleted key)", true, false},
		"erin@example.com": {"", false, false},
		"gone@example.com": {"(deleted account)", true, false},
	}
	maps.Copy(want, legacy)
	if got := list(); !reflect.DeepEqual(got, want) {
		t.Fatalf("labels after deletion = %+v, want %+v", got, want)
	}
}

// TestGoneKeyEvidenceAsksOncePerKey: the budgets table's deleted-key evidence
// is looked up once per key_id and process (the lookup reads two unindexed
// tables, and a key found named stays named while one found unnamed gains
// no task), a failed lookup is not remembered,
// and a nil cache passes every call through.
func TestGoneKeyEvidenceAsksOncePerKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var asked [][]string
	fail := false
	lookup := func(_ context.Context, ids []string) (map[string]bool, error) {
		asked = append(asked, ids)
		if fail {
			return nil, errors.New("lookup failed")
		}
		return map[string]bool{"key_ran": true}, nil
	}
	c := newGoneKeyEvidence()
	for range 2 {
		got, err := c.metered(ctx, lookup, []string{"key_ran", "key_never"})
		if err != nil || !reflect.DeepEqual(got, map[string]bool{"key_ran": true, "key_never": false}) {
			t.Fatalf("metered = %v, %v", got, err)
		}
	}
	fail = true
	if _, err := c.metered(ctx, lookup, []string{"key_ran", "key_new"}); err == nil {
		t.Fatal("a failed lookup was not reported")
	}
	fail = false
	if got, err := c.metered(ctx, lookup, []string{"key_new"}); err != nil || got["key_new"] {
		t.Fatalf("metered after a failed lookup = %v, %v", got, err)
	}
	want := [][]string{{"key_ran", "key_never"}, {"key_new"}, {"key_new"}}
	if !reflect.DeepEqual(asked, want) {
		t.Fatalf("lookups = %v, want %v (each key once, a failure asked again)", asked, want)
	}
	var none *goneKeyEvidence
	for range 2 {
		if _, err := none.metered(ctx, lookup, []string{"key_ran"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(asked) != 5 {
		t.Fatalf("a nil cache remembered: %d lookups, want 5", len(asked))
	}
}

// TestBudgetPrincipalLabelsWithoutKeyStore: with no key store wired there is
// nothing to name a key budget from, so its label is left empty rather than
// every key budget being called deleted.
func TestBudgetPrincipalLabelsWithoutKeyStore(t *testing.T) {
	t.Parallel()
	statuses := []models.BudgetStatus{{Budget: models.Budget{Scope: models.BudgetScopeKey, PrincipalID: "key_abc"}}}
	(&Handlers{}).labelBudgetPrincipals(context.Background(), statuses)
	if s := statuses[0]; s.PrincipalLabel != "" || s.PrincipalDeleted || s.PrincipalMissing {
		t.Fatalf("key budget without a key store labelled %q (deleted %v, missing %v), want unlabelled", s.PrincipalLabel, s.PrincipalDeleted, s.PrincipalMissing)
	}
}

// TestBudgetUpsertRequiresExistingPrincipal pins the #2105 QA finding: a
// budget whose principal_id names no account or key used to save and list as
// "ok" with $0 spend while bounding nothing (a mistyped email, a key id from
// the wrong box). It is now a 400 that names the principal, nothing is saved,
// and an account email in any case is stored as the account's own email so
// the budget actually binds. A key that can never create a task again
// (revoked) or at all (no create_task) is refused for the same reason; a
// disabled account is not, because it can be re-enabled.
func TestBudgetUpsertRequiresExistingPrincipal(t *testing.T) {
	t.Parallel()

	env, cleanup := setupBudgetEnv(t)
	defer cleanup()
	ctx := context.Background()
	keyID, _ := env.createKey(t)
	revokedID, _ := env.createKey(t)
	if err := env.keyMgr.RevokeKey(ctx, revokedID); err != nil {
		t.Fatalf("RevokeKey: %v", err)
	}
	readonly, _, err := env.keyMgr.CreateKey(ctx, "viewer", []models.Permission{models.PermissionViewTasks}, nil, 0, nil, "")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	seedOpsUser(t, env.store, uuid.New(), "alice@example.com", "client", "")
	// A chat-only account (no Operations Center access) is a valid principal:
	// its chat schedule_task creates run through the same gate.
	seedOpsUser(t, env.store, uuid.New(), "carol@example.com", "", "")
	seedOpsUser(t, env.store, uuid.New(), "frank@example.com", "client", "")
	if _, err := env.store.DB().Conn().ExecContext(ctx, `UPDATE core.users SET enabled = false WHERE email = $1`, "frank@example.com"); err != nil {
		t.Fatalf("disable frank: %v", err)
	}

	for _, tc := range []struct{ body, wantInMsg string }{
		{`{"scope":"user","principal_id":"alcie@example.com","window":"day","hard_usd":1}`, `no account with email \"alcie@example.com\"`},
		{`{"scope":"key","principal_id":"key_doesnotexist","window":"day","hard_usd":1}`, `no API key with key_id \"key_doesnotexist\"`},
		{`{"scope":"key","principal_id":"` + revokedID + `","window":"day","hard_usd":1}`, `is revoked or expired`},
		{`{"scope":"key","principal_id":"` + readonly.KeyID + `","window":"day","hard_usd":1}`, `cannot create tasks`},
	} {
		w := env.do(t, "POST", "/admin/budgets", tc.body, "test-admin-key")
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400 (%s)", tc.body, w.Code, w.Body.String())
			continue
		}
		if !strings.Contains(w.Body.String(), tc.wantInMsg) {
			t.Errorf("%s: body %s should contain %s", tc.body, w.Body.String(), tc.wantInMsg)
		}
	}
	if got, err := env.store.ListBudgets(ctx); err != nil || len(got) != 0 {
		t.Fatalf("refused budgets must not be saved: got %d rows (err %v)", len(got), err)
	}

	// Mixed case resolves to the stored email.
	b := env.putBudget(t, `{"scope":"user","principal_id":"  Alice@Example.COM ","window":"day","hard_usd":1}`)
	if b.PrincipalID != "alice@example.com" {
		t.Errorf("principal_id = %q, want the account's stored email alice@example.com", b.PrincipalID)
	}
	env.putBudget(t, `{"scope":"user","principal_id":"carol@example.com","window":"day","hard_usd":1}`)
	env.putBudget(t, `{"scope":"user","principal_id":"frank@example.com","window":"day","hard_usd":1}`)
	env.putBudget(t, `{"scope":"key","principal_id":"`+keyID+`","window":"day","hard_usd":10}`)

	// And the canonicalised user budget binds: alice's create is refused once
	// her window spend reaches the bound — before the fix a budget saved as
	// "Alice@Example.COM" never matched her lowercase username.
	seedOpsUser(t, env.store, uuid.New(), "dana@example.com", "client", "tok-budget-dana")
	env.putBudget(t, `{"scope":"user","principal_id":"DANA@example.com","window":"day","hard_tokens":0}`)
	req := httptest.NewRequest("POST", "/tasks", bytes.NewBufferString(`{"prompt":"dana over a zero-token bound"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer tok-budget-dana")
	rec := httptest.NewRecorder()
	env.r.ServeHTTP(rec, req)
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("dana's create under a canonicalised zero-token budget: got %d, want 402 (%s)", rec.Code, rec.Body.String())
	}
}

// TestBudgetUpsertFailsClosedWithoutKeyStore: with no key store wired a key
// budget cannot be checked, so it is a 500 and nothing is saved — never a
// budget accepted unverified. (Production always wires one; this pins the
// fallback.)
func TestBudgetUpsertFailsClosedWithoutKeyStore(t *testing.T) {
	t.Parallel()

	env, cleanup := setupBudgetEnv(t)
	defer cleanup()
	h := New(Config{DefaultTaskModel: "test/model", AdminAPIKey: "test-admin-key", Version: "0.1.0"}, env.store, nil)
	req := httptest.NewRequest("POST", "/admin/budgets",
		bytes.NewBufferString(`{"scope":"key","principal_id":"key_anything","window":"day","hard_usd":1}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", "test-admin-key")
	w := httptest.NewRecorder()
	h.UpsertBudget(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("key budget with no key store: got %d, want 500 (%s)", w.Code, w.Body.String())
	}
	if got, err := env.store.ListBudgets(context.Background()); err != nil || len(got) != 0 {
		t.Fatalf("an unverified budget must not be saved: got %d rows (err %v)", len(got), err)
	}
}

// TestBudgetHardRefusal_SingleAndBatch is the hard-bound acceptance criterion
// for the two HTTP create paths: once the key's window spend reaches hard_usd,
// POST /tasks and POST /tasks/batch refuse with 402 + Retry-After — and the
// window rollover lifts the refusal.
func TestBudgetHardRefusal_SingleAndBatch(t *testing.T) {
	t.Parallel()

	env, cleanup := setupBudgetEnv(t)
	defer cleanup()
	keyID, raw := env.createKey(t)

	// Under the bound: creates pass.
	env.putBudget(t, `{"scope":"key","principal_id":"`+keyID+`","window":"day","hard_usd":10}`)
	env.seedKeySpend(t, keyID, 9.5, 100)
	if w := env.do(t, "POST", "/tasks", `{"prompt":"under the hard bound"}`, raw); w.Code != http.StatusOK {
		t.Fatalf("under bound: got %d, want 200 (%s)", w.Code, w.Body.String())
	}

	// Cross the bound and both paths refuse.
	env.seedKeySpend(t, keyID, 0.5, 100)
	w := env.do(t, "POST", "/tasks", `{"prompt":"over the hard bound"}`, raw)
	if w.Code != http.StatusPaymentRequired {
		t.Fatalf("single create over bound: got %d, want 402 (%s)", w.Code, w.Body.String())
	}
	if w.Header().Get("Retry-After") == "" {
		t.Error("402 should carry Retry-After pointing at the window rollover")
	}
	wb := env.do(t, "POST", "/tasks/batch", `{"tasks":[{"prompt":"batched over the bound"}]}`, raw)
	if wb.Code != http.StatusPaymentRequired {
		t.Fatalf("batch create over bound: got %d, want 402 (%s)", wb.Code, wb.Body.String())
	}

	// Import is a bulk create and refuses the same way...
	envelope := `{"version":1,"tasks":[{"name":"imported-over-bound","prompt":"p","schedule_kind":"once"}]}`
	if wi := env.do(t, "POST", "/tasks/import", envelope, raw); wi.Code != http.StatusPaymentRequired {
		t.Fatalf("import over bound: got %d, want 402 (%s)", wi.Code, wi.Body.String())
	}
	// ...but a DRY RUN writes no row and spends nothing, so the budget must not
	// deny the validation-only plan. Refusing it would withhold "what would this
	// import do" from an operator at exactly the moment they are over budget and
	// most need to look before acting.
	wd := env.do(t, "POST", "/tasks/import?dry_run=true", envelope, raw)
	if wd.Code == http.StatusPaymentRequired {
		t.Fatalf("dry-run import refused on budget: %s", wd.Body.String())
	}
	if wd.Code != http.StatusOK && wd.Code != http.StatusMultiStatus {
		t.Fatalf("dry-run import: got %d, want 200/207 (%s)", wd.Code, wd.Body.String())
	}
	if !strings.Contains(wd.Body.String(), `"dry_run":true`) {
		t.Errorf("dry-run response should report dry_run: %s", wd.Body.String())
	}

	// The admin key carries no budget principal and is unaffected.
	if w := env.do(t, "POST", "/tasks", `{"prompt":"admin task unaffected"}`, "test-admin-key"); w.Code != http.StatusOK {
		t.Fatalf("admin create: got %d, want 200 (%s)", w.Code, w.Body.String())
	}

	// Window rollover: the next UTC day the same key creates again.
	env.now = env.now.AddDate(0, 0, 1)
	if w := env.do(t, "POST", "/tasks", `{"prompt":"new window admits work"}`, raw); w.Code != http.StatusOK {
		t.Fatalf("after rollover: got %d, want 200 (%s)", w.Code, w.Body.String())
	}
}

// TestBudgetTokenHardRefusal: budgets bound by TOKENS refuse even when dollar
// spend is zero (the #289 honest-scope case — native-provider runs accrue $0
// without a pricing override).
func TestBudgetTokenHardRefusal(t *testing.T) {
	t.Parallel()

	env, cleanup := setupBudgetEnv(t)
	defer cleanup()
	keyID, raw := env.createKey(t)

	env.putBudget(t, `{"scope":"key","principal_id":"`+keyID+`","window":"week","hard_tokens":1000}`)
	env.seedKeySpend(t, keyID, 0, 1000)
	if w := env.do(t, "POST", "/tasks", `{"prompt":"token-bound refusal"}`, raw); w.Code != http.StatusPaymentRequired {
		t.Fatalf("token bound: got %d, want 402 (%s)", w.Code, w.Body.String())
	}
}

// TestBudgetSoftAlert_OncePerWindow_AcrossRestart: the soft crossing fires
// exactly ONE notify alert per window — repeat creates in the window stay
// silent, a process restart (fresh enforcer, same DB) cannot re-alert because
// the marker is persisted, and the next window re-arms.
func TestBudgetSoftAlert_OncePerWindow_AcrossRestart(t *testing.T) {
	t.Parallel()

	env, cleanup := setupBudgetEnv(t)
	defer cleanup()
	keyID, raw := env.createKey(t)

	env.putBudget(t, `{"scope":"key","principal_id":"`+keyID+`","window":"day","soft_usd":5,"hard_usd":100}`)
	env.seedKeySpend(t, keyID, 6, 100)

	// First create over the soft bound: admitted + exactly one alert.
	if w := env.do(t, "POST", "/tasks", `{"prompt":"first soft crossing"}`, raw); w.Code != http.StatusOK {
		t.Fatalf("soft crossing must admit: got %d (%s)", w.Code, w.Body.String())
	}
	if got := env.notifier.count(); got != 1 {
		t.Fatalf("after first crossing: %d alerts, want 1", got)
	}
	// Repeats in the same window: no duplicates.
	for i := 0; i < 3; i++ {
		if w := env.do(t, "POST", "/tasks", `{"prompt":"repeat create in window"}`, raw); w.Code != http.StatusOK {
			t.Fatalf("repeat create: got %d (%s)", w.Code, w.Body.String())
		}
	}
	if got := env.notifier.count(); got != 1 {
		t.Fatalf("after repeats: %d alerts, want still 1", got)
	}

	// "Restart": a brand-new enforcer over the same database must see the
	// persisted marker and stay silent.
	h2 := New(Config{DefaultTaskModel: "test/model", AdminAPIKey: "test-admin-key", Version: "0.1.0"}, env.store, env.keyMgr)
	h2.SetBudgetGate(env.newEnforcer())
	r2 := chi.NewRouter()
	r2.Use(asSeededSession)
	r2.Post("/tasks", h2.CreateTask)
	req := httptest.NewRequest("POST", "/tasks", bytes.NewBufferString(`{"prompt":"create after restart"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", raw)
	w2 := httptest.NewRecorder()
	r2.ServeHTTP(w2, req)
	if w2.Code != http.StatusOK {
		t.Fatalf("create after restart: got %d (%s)", w2.Code, w2.Body.String())
	}
	if got := env.notifier.count(); got != 1 {
		t.Fatalf("after restart: %d alerts, want still 1 (marker is persisted)", got)
	}

	// Next window: spend seeded in the new day crosses again → second alert.
	env.now = env.now.AddDate(0, 0, 1)
	env.seedKeySpend(t, keyID, 6, 100)
	if w := env.do(t, "POST", "/tasks", `{"prompt":"crossing in the next window"}`, raw); w.Code != http.StatusOK {
		t.Fatalf("next-window create: got %d (%s)", w.Code, w.Body.String())
	}
	if got := env.notifier.count(); got != 2 {
		t.Fatalf("after next-window crossing: %d alerts, want 2", got)
	}
}

// TestBudgetNeverExceedsGlobalCeiling: fail-safe composition with #286 — a
// budget hard bound ABOVE the live global ceiling is clamped down to it, and a
// live reload of the ceiling is honored on the very next create.
func TestBudgetNeverExceedsGlobalCeiling(t *testing.T) {
	t.Parallel()

	env, cleanup := setupBudgetEnv(t)
	defer cleanup()
	keyID, raw := env.createKey(t)

	// Budget says $1000/day; the live global ceiling says $3. Spend $5.
	env.ceilUSD = 3
	env.putBudget(t, `{"scope":"key","principal_id":"`+keyID+`","window":"day","hard_usd":1000}`)
	env.seedKeySpend(t, keyID, 5, 100)
	if w := env.do(t, "POST", "/tasks", `{"prompt":"clamped by the global ceiling"}`, raw); w.Code != http.StatusPaymentRequired {
		t.Fatalf("budget above global ceiling: got %d, want 402 (%s)", w.Code, w.Body.String())
	}

	// The list gives the live ceilings, for the form's warning; one that is
	// off is left out.
	if w := env.do(t, "GET", "/admin/budgets", "", "test-admin-key"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ceilings":{"max_cost_usd":3}`) {
		t.Errorf("GET /admin/budgets = %d %s, want the live ceilings", w.Code, w.Body.String())
	}

	// Hot-reload raising the global (#286): read live, the budget's own bound
	// governs again and $5 < $1000 admits.
	env.ceilUSD = 5000
	if w := env.do(t, "POST", "/tasks", `{"prompt":"admitted after live ceiling raise"}`, raw); w.Code != http.StatusOK {
		t.Fatalf("after live raise: got %d, want 200 (%s)", w.Code, w.Body.String())
	}
}

// TestNoBudgetBehaviorUnchanged: with the gate wired but no budget rows, every
// create path behaves exactly as before — no refusal, no alert.
func TestNoBudgetBehaviorUnchanged(t *testing.T) {
	t.Parallel()

	env, cleanup := setupBudgetEnv(t)
	defer cleanup()
	keyID, raw := env.createKey(t)
	env.seedKeySpend(t, keyID, 12345, 99999999)

	if w := env.do(t, "POST", "/tasks", `{"prompt":"no budget, no gate"}`, raw); w.Code != http.StatusOK {
		t.Fatalf("single create: got %d, want 200 (%s)", w.Code, w.Body.String())
	}
	if w := env.do(t, "POST", "/tasks/batch", `{"tasks":[{"prompt":"batch with no budget"}]}`, raw); w.Code != http.StatusOK {
		t.Fatalf("batch create: got %d, want 200 (%s)", w.Code, w.Body.String())
	}
	if got := env.notifier.count(); got != 0 {
		t.Fatalf("no budget must never alert, got %d events", got)
	}
}
