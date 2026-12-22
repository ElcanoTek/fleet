package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// TestUsageReportAdminGate mirrors TestSLAReportAdminGate: GET /admin/usage is
// registered behind AdminOrUserAuthMiddleware (so the web proxy path resolves a
// principal) but is admin-only, gated in-handler on PermissionAdmin. The admin
// API key OR an admin-role user passes; a non-admin member gets 403; an
// unauthenticated request gets 401 from the middleware.
func TestUsageReportAdminGate(t *testing.T) {
	t.Parallel()

	h, store := setupTest(t)

	addUser := func(username, role, token string) {
		t.Helper()
		seedOpsUser(t, store, uuid.New(), username, role, token)
	}
	addUser("usage-admin", "admin", "usage-admin-token")
	addUser("usage-client", "client", "usage-client-token")

	gated := asSeededSession(h.AdminOrUserAuthMiddleware(http.HandlerFunc(h.GetUsageReport)))

	cases := []struct {
		name   string
		header func(*http.Request)
		want   int
	}{
		{name: "no auth → 401", header: func(*http.Request) {}, want: http.StatusUnauthorized},
		{
			name:   "non-admin member → 403",
			header: func(r *http.Request) { r.Header.Set("Authorization", "Bearer usage-client-token") },
			want:   http.StatusForbidden,
		},
		{
			name:   "admin-role user → 200",
			header: func(r *http.Request) { r.Header.Set("Authorization", "Bearer usage-admin-token") },
			want:   http.StatusOK,
		},
		{
			name:   "admin API key → 200",
			header: func(r *http.Request) { r.Header.Set("X-API-Key", "admin-key") },
			want:   http.StatusOK,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/admin/usage", nil)
			tc.header(req)
			w := httptest.NewRecorder()
			gated.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("GET /admin/usage: got %d, want %d (body: %s)", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

// TestUsageReportParamValidation covers the query-param contract: the closed
// group_by set, the two timestamp formats, from<to, and the defaults.
func TestUsageReportParamValidation(t *testing.T) {
	t.Parallel()

	h, _ := setupTest(t)

	do := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/admin/usage"+query, nil)
		req.Header.Set("X-API-Key", "admin-key")
		w := httptest.NewRecorder()
		h.GetUsageReport(w, req)
		return w
	}

	bad := []struct{ name, query string }{
		{"unknown group_by", "?group_by=prompt"},
		{"sql in group_by", "?group_by=user%3B--"},
		{"bad from", "?from=yesterday"},
		{"bad to", "?to=2026-13-99"},
		{"from equals to", "?from=2026-06-01&to=2026-06-01"},
		{"from after to", "?from=2026-06-02&to=2026-06-01"},
	}
	for _, tc := range bad {
		t.Run(tc.name+" → 400", func(t *testing.T) {
			if w := do(tc.query); w.Code != http.StatusBadRequest {
				t.Fatalf("got %d, want 400 (body: %s)", w.Code, w.Body.String())
			}
		})
	}

	t.Run("defaults → user grouping over the trailing 30 days", func(t *testing.T) {
		w := do("")
		if w.Code != http.StatusOK {
			t.Fatalf("got %d, want 200 (body: %s)", w.Code, w.Body.String())
		}
		var rep models.UsageReport
		if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if rep.GroupBy != "user" {
			t.Errorf("default group_by = %q, want user", rep.GroupBy)
		}
		if got := rep.To.Sub(rep.From); got != 30*24*time.Hour {
			t.Errorf("default window = %v, want 720h", got)
		}
		// Chat provider not wired → tasks-only, and the report says so.
		if len(rep.Sources) != 1 || rep.Sources[0] != "tasks" {
			t.Errorf("sources = %v, want [tasks]", rep.Sources)
		}
		if rep.Note == "" {
			t.Error("honest-scope pricing note missing")
		}
	})

	t.Run("date-only and RFC3339 both accepted; window clamped to 366 days", func(t *testing.T) {
		w := do("?group_by=day&from=2020-01-01&to=2026-06-01T00:00:00Z")
		if w.Code != http.StatusOK {
			t.Fatalf("got %d, want 200 (body: %s)", w.Code, w.Body.String())
		}
		var rep models.UsageReport
		if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got := rep.To.Sub(rep.From); got != usageMaxWindow {
			t.Errorf("clamped window = %v, want %v", got, usageMaxWindow)
		}
	})
}

// TestUsageReportMergesChatSource exercises the ChatUsageProvider seam: chat
// rows merge into the task buckets by key, per-source subtotals survive, and a
// chat-side failure is a 500 (never a silent under-count).
func TestUsageReportMergesChatSource(t *testing.T) {
	t.Parallel()

	h, store := setupTest(t)
	ctx := context.Background()

	// Task side: one iteration by alice, $2, 200/20 tokens.
	alice := uuid.New()
	seedOpsUser(t, store, alice, "alice@example.com", "client", "")
	task := &models.Task{ID: uuid.New(), Prompt: "t", Status: models.TaskStatusSuccess, CreatedAt: time.Now().UTC(), CreatedBy: &alice}
	if err := store.DB().AddTask(ctx, task); err != nil {
		t.Fatalf("AddTask: %v", err)
	}
	it := &models.TaskIteration{ID: uuid.New(), TaskID: task.ID, IterationNumber: 1, StartedAt: time.Now().UTC().Add(-time.Hour), CostUSD: 2.0, PromptTokens: 200, CompletionTokens: 20, Status: "completed"}
	if err := store.DB().AddTaskIteration(ctx, it); err != nil {
		t.Fatalf("AddTaskIteration: %v", err)
	}

	// Chat side: same principal ($1, 100/10, 5 cached) plus a chat-only one.
	h.SetChatUsageProvider(func(_ context.Context, _, _ time.Time, groupBy string) ([]models.UsageBucket, error) {
		if groupBy != "user" {
			t.Errorf("chat provider called with group_by %q, want user", groupBy)
		}
		return []models.UsageBucket{
			{Key: "alice@example.com", ChatCostUSD: 1.0, PromptTokens: 100, CompletionTokens: 10, CachedTokens: 5, ChatTurns: 1},
			{Key: "bob@example.com", ChatCostUSD: 4.0, PromptTokens: 400, CompletionTokens: 40, ChatTurns: 2},
		}, nil
	})

	req := httptest.NewRequest("GET", "/admin/usage?group_by=user", nil)
	req.Header.Set("X-API-Key", "admin-key")
	w := httptest.NewRecorder()
	h.GetUsageReport(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d (body: %s)", w.Code, w.Body.String())
	}
	var rep models.UsageReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(rep.Sources) != 2 || rep.Sources[1] != "chat" {
		t.Errorf("sources = %v, want [tasks chat]", rep.Sources)
	}
	if len(rep.Buckets) != 2 {
		t.Fatalf("want 2 buckets, got %+v", rep.Buckets)
	}
	// Sorted by combined cost desc: bob ($4) before alice ($3).
	if rep.Buckets[0].Key != "bob@example.com" || rep.Buckets[1].Key != "alice@example.com" {
		t.Fatalf("bucket order wrong: %+v", rep.Buckets)
	}
	a := rep.Buckets[1]
	if a.CostUSD != 3.0 || a.TaskCostUSD != 2.0 || a.ChatCostUSD != 1.0 {
		t.Errorf("alice cost split wrong: %+v", a)
	}
	if a.PromptTokens != 300 || a.CompletionTokens != 30 || a.CachedTokens != 5 {
		t.Errorf("alice token merge wrong: %+v", a)
	}
	if a.TaskIterations != 1 || a.ChatTurns != 1 {
		t.Errorf("alice unit counts wrong: %+v", a)
	}
	// The chat part of the tokens is kept apart, so tokens split between
	// tasks and chat as cost does (Spend & Budgets' bars, #2105 QA): alice's
	// 330 tokens are 110 from chat and 220 from her task.
	if a.ChatPromptTokens != 100 || a.ChatCompletionTokens != 10 {
		t.Errorf("alice chat token split wrong: %+v", a)
	}
	if rep.Totals.CostUSD != 7.0 || rep.Totals.TaskIterations != 1 || rep.Totals.ChatTurns != 3 {
		t.Errorf("totals wrong: %+v", rep.Totals)
	}
	if rep.Totals.ChatPromptTokens != 500 || rep.Totals.ChatCompletionTokens != 50 {
		t.Errorf("totals chat token split wrong: %+v", rep.Totals)
	}
	var raw struct {
		Buckets []map[string]any `json:"buckets"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw: %v", err)
	}
	if got := raw.Buckets[1]["chat_completion_tokens"]; got != float64(10) {
		t.Errorf("chat_completion_tokens on the wire = %v, want 10", got)
	}

	t.Run("chat-side failure → 500, not a silent under-count", func(t *testing.T) {
		h.SetChatUsageProvider(func(context.Context, time.Time, time.Time, string) ([]models.UsageBucket, error) {
			return nil, errors.New("chat store down")
		})
		req := httptest.NewRequest("GET", "/admin/usage", nil)
		req.Header.Set("X-API-Key", "admin-key")
		w := httptest.NewRecorder()
		h.GetUsageReport(w, req)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("got %d, want 500", w.Code)
		}
	})
}

// TestUsageReportCSVExport: ?format=csv returns a text/csv attachment with the
// header row + a trailing TOTAL row; an unknown format is a 400.
func TestUsageReportCSVExport(t *testing.T) {
	t.Parallel()

	h, _ := setupTest(t)
	do := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/admin/usage"+query, nil)
		req.Header.Set("X-API-Key", "admin-key")
		w := httptest.NewRecorder()
		h.GetUsageReport(w, req)
		return w
	}

	w := do("?format=csv&group_by=user")
	if w.Code != http.StatusOK {
		t.Fatalf("csv: got %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	cd := w.Header().Get("Content-Disposition")
	if !strings.Contains(cd, "attachment; filename=") || !strings.Contains(cd, "fleet-usage-user-") {
		t.Errorf("Content-Disposition = %q", cd)
	}
	body := w.Body.String()
	// Header row names the group dimension + token columns; TOTAL row present.
	if !strings.HasPrefix(body, "user,label,cost_usd,") {
		t.Errorf("csv header = %q", strings.SplitN(body, "\n", 2)[0])
	}
	if !strings.Contains(body, "TOTAL") {
		t.Errorf("csv should end with a TOTAL row, got:\n%s", body)
	}

	// The filename names the report's window, not the download date (#2105 QA:
	// a 7-day and a 90-day export got the same name). `to` is exclusive, and a
	// window over 366 days is named as clamped, the window the rows cover.
	for _, tc := range []struct{ query, want string }{
		{"?format=csv&group_by=key&from=2026-08-12&to=2026-11-11", "fleet-usage-key-20260812-20261110.csv"},
		{"?format=csv&group_by=model&from=2020-01-01&to=2026-11-11", "fleet-usage-model-20251110-20261110.csv"},
	} {
		w := do(tc.query)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: got %d, want 200 (body: %s)", tc.query, w.Code, w.Body.String())
		}
		if cd := w.Header().Get("Content-Disposition"); !strings.Contains(cd, `filename="`+tc.want+`"`) {
			t.Errorf("%s: Content-Disposition = %q, want filename %s", tc.query, cd, tc.want)
		}
	}

	// Unknown format → 400.
	if w := do("?format=xlsx"); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown format: got %d, want 400", w.Code)
	}
	// Explicit json still works.
	if w := do("?format=json"); w.Code != http.StatusOK || w.Header().Get("Content-Type") == "text/csv; charset=utf-8" {
		t.Fatalf("json format should stay JSON, got %d ct=%q", w.Code, w.Header().Get("Content-Type"))
	}
}

// TestUsageReportKeepsRecordedSpendOnZeroRatedModels is F-81: the report
// sums each model's spend as recorded (a zero-rated model records $0 when it
// runs, so any cost on its bucket was billed) and never zeroes a bucket after
// the fact, so group_by=model totals the same as group_by=user and day over
// the same rows — the spend the budgets and the adoption report count.
func TestUsageReportKeepsRecordedSpendOnZeroRatedModels(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigurePricing(agentcore.PricingConfig{}) })
	agentcore.ConfigurePricing(agentcore.PricingConfig{
		Overrides: []agentcore.PricingOverride{
			{Model: "qwen/qwen3.6-plus"},
			{Model: "openrouter/qwen/qwen3.6-plus"},
		},
	})

	h, _ := setupTest(t)
	// Two turns, keyed by whatever the grouping asks for: $14.50 recorded on
	// qwen before it was rated $0, $25 on Opus.
	h.SetChatUsageProvider(func(_ context.Context, _, _ time.Time, groupBy string) ([]models.UsageBucket, error) {
		key := func(model string) string {
			switch groupBy {
			case "model":
				return model
			case "user":
				return "alice@example.com"
			case "day":
				return "2026-06-03"
			}
			return ""
		}
		return []models.UsageBucket{
			{Key: key("qwen/qwen3.6-plus"), ChatCostUSD: 14.50, PromptTokens: 1_000_000, CompletionTokens: 200_000, ChatTurns: 20},
			{Key: key("anthropic/claude-opus-4-6"), ChatCostUSD: 25.00, PromptTokens: 500_000, CompletionTokens: 100_000, ChatTurns: 5},
		}, nil
	})

	report := func(groupBy string) models.UsageReport {
		t.Helper()
		req := httptest.NewRequest("GET", "/admin/usage?group_by="+groupBy, nil)
		req.Header.Set("X-API-Key", "admin-key")
		w := httptest.NewRecorder()
		h.GetUsageReport(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("group_by=%s: got %d (body: %s)", groupBy, w.Code, w.Body.String())
		}
		var rep models.UsageReport
		if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return rep
	}

	byModel := report("model")
	for _, b := range byModel.Buckets {
		if b.Key == "qwen/qwen3.6-plus" && (b.CostUSD != 14.50 || b.ChatCostUSD != 14.50) {
			t.Errorf("zero-rated model bucket = %+v, want its recorded $14.50", b)
		}
	}
	for _, groupBy := range []string{"model", "user", "day"} {
		rep := report(groupBy)
		if rep.Totals.CostUSD != 39.50 || rep.Totals.ChatCostUSD != 39.50 {
			t.Errorf("group_by=%s totals = $%.2f (chat $%.2f), want $39.50 as every grouping", groupBy, rep.Totals.CostUSD, rep.Totals.ChatCostUSD)
		}
	}
}

func TestCSVWindowStamp(t *testing.T) {
	t.Parallel()
	day := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct{ from, to, want string }{
		// A preset: from a midnight to "now" — the last day is today.
		{"2026-11-03T00:00:00Z", "2026-11-10T21:14:47Z", "20261103-20261110"},
		// An exclusive midnight `to` ends the day before.
		{"2026-08-12T00:00:00Z", "2026-11-11T00:00:00Z", "20260812-20261110"},
		// A sub-day window stays on its one day.
		{"2026-11-08T23:59:59Z", "2026-11-09T00:00:00Z", "20261108-20261108"},
		// A non-UTC offset is named in UTC.
		{"2026-11-01T01:00:00+02:00", "2026-11-02T01:00:00+02:00", "20261031-20261101"},
	} {
		if got := csvWindowStamp(day(tc.from), day(tc.to)); got != tc.want {
			t.Errorf("csvWindowStamp(%s, %s) = %s, want %s", tc.from, tc.to, got, tc.want)
		}
	}
}

// TestUsageReportNamesKeysAndDeletedPrincipals pins the #2105 QA finding:
// grouped by API key the report showed only opaque key_ids, a deleted key
// looked like a live one, and a deleted account's task spend showed as a bare
// UUID (its chat spend under its email, like a live account's). The report
// now names them in label — the key's name, "(deleted key)", "(deleted
// account)" — with principal_deleted set for the UI, key stays the raw id,
// and the CSV carries the same label.
func TestUsageReportNamesKeysAndDeletedPrincipals(t *testing.T) {
	t.Parallel()

	h, store := setupTest(t)
	ctx := context.Background()

	live, _, err := h.apiKeys.CreateKey(ctx, "ci", []models.Permission{models.PermissionCreateTask}, nil, 0, nil, "")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	gone, _, err := h.apiKeys.CreateKey(ctx, "old-ci", []models.Permission{models.PermissionCreateTask}, nil, 0, nil, "")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	// A revoked key is still in the key store: named, not marked deleted.
	revoked, _, err := h.apiKeys.CreateKey(ctx, "retired-ci", []models.Permission{models.PermissionCreateTask}, nil, 0, nil, "")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	if err := h.apiKeys.RevokeKey(ctx, revoked.KeyID); err != nil {
		t.Fatalf("RevokeKey: %v", err)
	}
	// dave's account is deleted; erin's is deleted and re-created under the
	// same email, so her old task spend stays under the old id (marked) while
	// her email belongs to a live account again (unmarked).
	alice, dave, erinOld := uuid.New(), uuid.New(), uuid.New()
	seedOpsUser(t, store, alice, "alice@example.com", "client", "")
	seedOpsUser(t, store, dave, "dave@example.com", "client", "")
	seedOpsUser(t, store, erinOld, "erin@example.com", "client", "")

	for _, tc := range []struct {
		createdBy *uuid.UUID
		keyID     *string
	}{
		{keyID: &live.KeyID},
		{keyID: &gone.KeyID},
		{keyID: &revoked.KeyID},
		{createdBy: &alice},
		{createdBy: &dave},
		{createdBy: &erinOld},
	} {
		task := &models.Task{ID: uuid.New(), Prompt: "t", Status: models.TaskStatusSuccess, CreatedAt: time.Now().UTC(),
			CreatedBy: tc.createdBy, CreatedByKeyID: tc.keyID}
		if err := store.DB().AddTask(ctx, task); err != nil {
			t.Fatalf("AddTask: %v", err)
		}
		if err := store.DB().AddTaskIteration(ctx, &models.TaskIteration{ID: uuid.New(), TaskID: task.ID, IterationNumber: 1,
			StartedAt: time.Now().UTC().Add(-time.Hour), CostUSD: 1, PromptTokens: 10, CompletionTokens: 5, Status: "completed"}); err != nil {
			t.Fatalf("AddTaskIteration: %v", err)
		}
	}
	// Chat meters by email: dave's chat spend stays under it after the
	// account goes. hook@example.com never had an account: a webhook
	// trigger's notify_user runs chats under any address the bundle names.
	h.SetChatUsageProvider(func(_ context.Context, _, _ time.Time, groupBy string) ([]models.UsageBucket, error) {
		if groupBy != "user" {
			return nil, nil
		}
		return []models.UsageBucket{
			{Key: "alice@example.com", ChatCostUSD: 1, PromptTokens: 10, ChatTurns: 1},
			{Key: "dave@example.com", ChatCostUSD: 1, PromptTokens: 10, ChatTurns: 1},
			{Key: "erin@example.com", ChatCostUSD: 1, PromptTokens: 10, ChatTurns: 1},
			{Key: "hook@example.com", ChatCostUSD: 1, PromptTokens: 10, ChatTurns: 1},
		}, nil
	})

	// Delete the key and the accounts the way production does: the key leaves
	// the key store, which records it; an account deletion
	// (accountdelete.Delete) records the address in the key store first, then
	// the account row leaves core.users. The spend stays.
	if err := h.apiKeys.DeleteKey(ctx, gone.KeyID); err != nil {
		t.Fatalf("DeleteKey: %v", err)
	}
	for email, id := range map[string]uuid.UUID{"dave@example.com": dave, "erin@example.com": erinOld} {
		if _, err := h.apiKeys.BindUnboundUserKeys(ctx, email, id.String()); err != nil {
			t.Fatalf("record the deletion: %v", err)
		}
		if _, err := store.DB().Conn().ExecContext(ctx, `DELETE FROM core.users WHERE id = $1`, id); err != nil {
			t.Fatalf("delete account: %v", err)
		}
	}
	seedOpsUser(t, store, uuid.New(), "erin@example.com", "client", "")

	// Decoded into the wire names, so the test reads what any API client
	// reads.
	type named struct {
		Label            string `json:"label"`
		PrincipalDeleted bool   `json:"principal_deleted"`
		PrincipalMissing bool   `json:"principal_missing"`
	}
	report := func(groupBy string) map[string]named {
		t.Helper()
		req := httptest.NewRequest("GET", "/admin/usage?group_by="+groupBy, nil)
		req.Header.Set("X-API-Key", "admin-key")
		w := httptest.NewRecorder()
		h.GetUsageReport(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("group_by=%s: got %d (%s)", groupBy, w.Code, w.Body.String())
		}
		var rep struct {
			Buckets []struct {
				Key string `json:"key"`
				named
			} `json:"buckets"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
			t.Fatalf("decode: %v", err)
		}
		out := map[string]named{}
		for _, b := range rep.Buckets {
			out[b.Key] = b.named
		}
		return out
	}

	byKey := report("key")
	for key, want := range map[string]named{
		live.KeyID:    {"ci", false, false},
		gone.KeyID:    {"(deleted key)", true, false},
		revoked.KeyID: {"retired-ci", false, false},
		"":            {"", false, false}, // tasks with no key, and every chat turn
	} {
		if got, ok := byKey[key]; !ok || got != want {
			t.Errorf("group_by=key bucket %q = %+v (present %v), want %+v", key, got, ok, want)
		}
	}
	byUser := report("user")
	for key, want := range map[string]named{
		"alice@example.com": {"", false, false},
		dave.String():       {"(deleted account)", true, false},
		"dave@example.com":  {"(deleted account)", true, false},
		erinOld.String():    {"(deleted account)", true, false},
		"erin@example.com":  {"", false, false},
		// Nothing says this address ever had an account: not "deleted".
		"hook@example.com": {"(no account)", false, true},
		"":                 {"", false, false}, // the key-created tasks: no account at all
	} {
		if got, ok := byUser[key]; !ok || got != want {
			t.Errorf("group_by=user bucket %q = %+v (present %v), want %+v", key, got, ok, want)
		}
	}

	csvBody := func(groupBy string) string {
		t.Helper()
		req := httptest.NewRequest("GET", "/admin/usage?group_by="+groupBy+"&format=csv", nil)
		req.Header.Set("X-API-Key", "admin-key")
		w := httptest.NewRecorder()
		h.GetUsageReport(w, req)
		return w.Body.String()
	}
	body := csvBody("key")
	for _, want := range []string{"\n" + live.KeyID + ",ci,", "\n" + gone.KeyID + ",(deleted key),"} {
		if !strings.Contains(body, want) {
			t.Errorf("csv should carry the label (%q):\n%s", want, body)
		}
	}
	body = csvBody("user")
	for _, want := range []string{"\ndave@example.com,(deleted account),", "\nhook@example.com,(no account),"} {
		if !strings.Contains(body, want) {
			t.Errorf("csv should carry the label (%q):\n%s", want, body)
		}
	}
}

// TestMeterUserState pins the rule a user bucket is marked by. An account's
// email (in any case) is unmarked. The account-id fallback is a deleted
// account, with or without the account list (a live account's bucket is
// never an id). Any other email is a deleted account only when the key store
// recorded a deletion under it, and otherwise an address no account is known
// to have had; without the account list it is left unmarked.
func TestMeterUserState(t *testing.T) {
	t.Parallel()
	deleted := map[string]bool{"dave@example.com": true}
	roster := accountRoster{emails: map[string]bool{"alice@example.com": true}, deleted: deleted}
	noRoster := accountRoster{deleted: deleted}
	id := uuid.NewString()
	for _, tc := range []struct {
		key    string
		roster accountRoster
		want   principalState
	}{
		{"alice@example.com", roster, principalUnmarked},
		{"Alice@Example.com", roster, principalUnmarked},
		{"dave@example.com", roster, principalDeleted},
		{"Dave@Example.com", roster, principalDeleted},
		{"hook@example.com", roster, principalMissing},
		{id, roster, principalDeleted},
		{"", roster, principalUnmarked},
		{"dave@example.com", noRoster, principalUnmarked},
		{"hook@example.com", noRoster, principalUnmarked},
		{id, noRoster, principalDeleted},
		{"", noRoster, principalUnmarked},
		// The deletion marker is written before the database step, so an
		// address that holds an account again is that account's.
		{"alice@example.com", accountRoster{emails: roster.emails, deleted: map[string]bool{"alice@example.com": true}}, principalUnmarked},
	} {
		if got := tc.roster.meterUserState(tc.key); got != tc.want {
			t.Errorf("meterUserState(%q, roster=%v) = %v, want %v", tc.key, tc.roster.emails != nil, got, tc.want)
		}
	}
	// A budget's principal was typed in, not metered: an id there is not
	// known to have been an account. And it binds only to the account whose
	// stored email it is exactly (#2357), so a live account's email in other
	// capitals is no account's; a deleted one's stays a deleted account.
	for _, tc := range []struct {
		principal string
		roster    accountRoster
		want      principalState
	}{
		{id, roster, principalMissing},
		{"alice@example.com", roster, principalUnmarked},
		{"Alice@Example.com", roster, principalMissing},
		{" alice@example.com", roster, principalMissing},
		{"Dave@Example.com", roster, principalDeleted},
		{"hook@example.com", roster, principalMissing},
		{"Alice@Example.com", noRoster, principalUnmarked},
	} {
		if got := tc.roster.budgetUserState(tc.principal); got != tc.want {
			t.Errorf("budgetUserState(%q, roster=%v) = %v, want %v", tc.principal, tc.roster.emails != nil, got, tc.want)
		}
	}
}

// TestUsageReportSplitParamValidation: split= takes the closed set (model),
// only with group_by=day|week and only as JSON, and a report whose chat side
// is wired answers a split only with the chat side's split (never a silent
// under-count).
func TestUsageReportSplitParamValidation(t *testing.T) {
	t.Parallel()

	h, _ := setupTest(t)
	do := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/admin/usage"+query, nil)
		req.Header.Set("X-API-Key", "admin-key")
		w := httptest.NewRecorder()
		h.GetUsageReport(w, req)
		return w
	}
	for _, tc := range []struct{ name, query string }{
		{"unknown split", "?group_by=day&split=user"},
		{"sql in split", "?group_by=day&split=model%3B--"},
		{"split without a time grouping", "?split=model"},
		{"split by model of a model grouping", "?group_by=model&split=model"},
		{"split as CSV", "?group_by=week&split=model&format=csv"},
	} {
		t.Run(tc.name+" → 400", func(t *testing.T) {
			if w := do(tc.query); w.Code != http.StatusBadRequest {
				t.Fatalf("got %d, want 400 (body: %s)", w.Code, w.Body.String())
			}
		})
	}
	t.Run("an empty split is no split", func(t *testing.T) {
		w := do("?group_by=day&split=")
		var rep models.UsageReport
		if err := json.Unmarshal(w.Body.Bytes(), &rep); w.Code != http.StatusOK || err != nil || rep.Split != "" {
			t.Fatalf("got %d %+v (%v), want an unsplit report", w.Code, rep, err)
		}
	})

	t.Run("chat wired without its split → 500", func(t *testing.T) {
		h, _ := setupTest(t)
		h.SetChatUsageProvider(func(context.Context, time.Time, time.Time, string) ([]models.UsageBucket, error) {
			return nil, nil
		})
		req := httptest.NewRequest("GET", "/admin/usage?group_by=day&split=model", nil)
		req.Header.Set("X-API-Key", "admin-key")
		w := httptest.NewRecorder()
		h.GetUsageReport(w, req)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("got %d, want 500", w.Code)
		}
		h.SetChatUsageSplitProvider(func(context.Context, time.Time, time.Time, string, string) ([]models.UsageSplitRow, error) {
			return nil, errors.New("chat store down")
		})
		w = httptest.NewRecorder()
		h.GetUsageReport(w, req)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("chat split failure: got %d, want 500", w.Code)
		}
	})
}

// TestUsageReportSplitByModel: with split=model each day bucket carries its
// task and chat spend split by model, at the cost each recorded (a zero-rated
// model's recorded cost included, as on group_by=model), unpriced tokens
// marked, largest first; the bucket's own figures are the day's, and its
// models' costs add up to them; and totals carry the window's split.
func TestUsageReportSplitByModel(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigurePricing(agentcore.PricingConfig{}) })
	agentcore.ConfigurePricing(agentcore.PricingConfig{
		Overrides: []agentcore.PricingOverride{{Model: "free/model"}},
	})

	h, store := setupTest(t)
	ctx := context.Background()
	day := func(d, hour int) time.Time { return time.Date(2026, 6, d, hour, 0, 0, 0, time.UTC) }

	// Task side: $2 of billed/model on June 1; a model-less iteration on June 2.
	billed := "billed/model"
	task := &models.Task{ID: uuid.New(), Prompt: "t", Status: models.TaskStatusSuccess, CreatedAt: time.Now().UTC(), Model: &billed}
	bare := &models.Task{ID: uuid.New(), Prompt: "bare", Status: models.TaskStatusSuccess, CreatedAt: time.Now().UTC()}
	for _, tk := range []*models.Task{task, bare} {
		if err := store.DB().AddTask(ctx, tk); err != nil {
			t.Fatalf("AddTask: %v", err)
		}
	}
	for _, it := range []*models.TaskIteration{
		{ID: uuid.New(), TaskID: task.ID, IterationNumber: 1, StartedAt: day(1, 10), CostUSD: 2, PromptTokens: 200, CompletionTokens: 20, Status: "completed"},
		{ID: uuid.New(), TaskID: bare.ID, IterationNumber: 1, StartedAt: day(2, 10), PromptTokens: 30, CompletionTokens: 3, Status: "completed"},
	} {
		if err := store.DB().AddTaskIteration(ctx, it); err != nil {
			t.Fatalf("AddTaskIteration: %v", err)
		}
	}
	// Chat side: the meter's (day, model) cells as the chat store returns them.
	h.SetChatUsageProvider(func(context.Context, time.Time, time.Time, string) ([]models.UsageBucket, error) {
		t.Error("split=model read the unsplit chat summary")
		return nil, nil
	})
	h.SetChatUsageSplitProvider(func(_ context.Context, _, _ time.Time, groupBy, split string) ([]models.UsageSplitRow, error) {
		if groupBy != "day" || split != "model" {
			t.Errorf("chat split called with (%q, %q), want (day, model)", groupBy, split)
		}
		return []models.UsageSplitRow{
			{Bucket: "2026-06-01", Key: "billed/model", CostUSD: 1, PromptTokens: 100, CompletionTokens: 10, CachedTokens: 40, Units: 1},
			{Bucket: "2026-06-01", Key: "free/model", CostUSD: 0.5, PromptTokens: 1000, CompletionTokens: 100, Units: 2},
			{Bucket: "2026-06-02", Key: "", PromptTokens: 60, CompletionTokens: 6, Units: 1},
			{Bucket: "2026-06-02", Key: "native/model", PromptTokens: 500, CompletionTokens: 50, CachedTokens: 5, Units: 3},
		}, nil
	})

	req := httptest.NewRequest("GET", "/admin/usage?group_by=day&split=model&from=2026-06-01&to=2026-06-08", nil)
	req.Header.Set("X-API-Key", "admin-key")
	w := httptest.NewRecorder()
	h.GetUsageReport(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d (body: %s)", w.Code, w.Body.String())
	}
	var rep models.UsageReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if rep.GroupBy != "day" || rep.Split != "model" || len(rep.Sources) != 2 {
		t.Fatalf("report header = %+v", rep)
	}
	if len(rep.Buckets) != 2 || rep.Buckets[0].Key != "2026-06-01" || rep.Buckets[1].Key != "2026-06-02" {
		t.Fatalf("buckets = %+v, want June 1 then June 2", rep.Buckets)
	}
	d1, d2 := rep.Buckets[0], rep.Buckets[1]
	// The day's own figures, as group_by=day gives them (the zero-rated
	// model's recorded $0.50 included, as there and in its split).
	if d1.CostUSD != 3.5 || d1.TaskCostUSD != 2 || d1.ChatCostUSD != 1.5 || d1.PromptTokens != 1300 || d1.TaskIterations != 1 || d1.ChatTurns != 3 || d1.CachedTokens != 40 {
		t.Errorf("June 1 = %+v", d1)
	}
	want1 := []models.UsageModelSplit{
		{Key: "free/model", CostUSD: 0.5, PromptTokens: 1000, CompletionTokens: 100},
		{Key: "billed/model", CostUSD: 3, PromptTokens: 300, CompletionTokens: 30},
	}
	want2 := []models.UsageModelSplit{
		{Key: "native/model", PromptTokens: 500, CompletionTokens: 50, Unpriced: true},
		{Key: "", PromptTokens: 90, CompletionTokens: 9, Unpriced: true},
	}
	if !equalSplits(d1.Models, want1) {
		t.Errorf("June 1 models = %+v, want %+v", d1.Models, want1)
	}
	if !equalSplits(d2.Models, want2) {
		t.Errorf("June 2 models = %+v, want %+v", d2.Models, want2)
	}
	wantTotals := []models.UsageModelSplit{want1[0], want2[0], want1[1], want2[1]}
	if !equalSplits(rep.Totals.Models, wantTotals) {
		t.Errorf("totals models = %+v, want %+v", rep.Totals.Models, wantTotals)
	}
	if rep.Totals.CostUSD != 3.5 || rep.Totals.PromptTokens != 1890 || rep.Totals.ChatTurns != 7 || rep.Totals.TaskIterations != 2 {
		t.Errorf("totals = %+v", rep.Totals)
	}
}

func equalSplits(got, want []models.UsageModelSplit) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
