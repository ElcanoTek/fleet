package main

// DB-backed: GET /admin/usage split=model — the Models & Cost chart's model
// mix per day or week (#2105 QA) — over the seams cmd/fleet wires in
// production (the chat store's usage summaries into the usage report), with
// task and chat spend in one window. Each day or week bucket must be the one
// group_by=day|week reports, start where it starts, and split into the models
// group_by=model reports, named and priced the same, including the empty key
// that collects deleted chats, default-model turns and model-less iterations.

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/identity"
	"github.com/ElcanoTek/fleet/internal/sched/handlers"
	schedmodels "github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
)

func TestUsageSplitByModelMatchesModelAndTimeReports(t *testing.T) {
	t.Parallel()
	db := fleetdb.New(t)
	chatStore := db.Chat(t)
	schedStore := storage.New()
	schedStore.SetDatabase(db.SchedDB(t))
	seedUsageSplit(t, schedStore, chatStore)

	h := handlers.New(handlers.Config{AdminAPIKey: "test-admin-key"}, schedStore, nil)
	h.SetChatUsageProvider(chatUsageProvider(chatStore))
	h.SetChatUsageSplitProvider(chatUsageSplitProvider(chatStore))
	get := func(t *testing.T, query string) schedmodels.UsageReport {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/admin/usage?"+query, nil)
		req.Header.Set("X-API-Key", "test-admin-key")
		w := httptest.NewRecorder()
		h.GetUsageReport(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /admin/usage?%s = %d: %s", query, w.Code, w.Body.String())
		}
		var rep schedmodels.UsageReport
		if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		return rep
	}

	for _, tc := range []struct {
		groupBy, window string
		// Each bucket's models, in the report's order.
		want map[string][]string
	}{
		// Sunday 23:59:59 is June 7, Monday 00:00 June 8.
		{"day", "from=2026-06-01&to=2026-06-15", map[string][]string{
			"2026-06-07": {"vendor/model-a", ""},
			"2026-06-08": {"vendor/model-a"},
			"2026-06-09": {"vendor/model-c:free", "vendor/model-b", ""},
		}},
		// From a Wednesday: the first week bucket is its Monday's (June 1),
		// holding the Sunday spend; Monday 00:00 starts the June 8 week.
		{"week", "from=2026-06-03&to=2026-06-15", map[string][]string{
			"2026-06-01": {"vendor/model-a", ""},
			"2026-06-08": {"vendor/model-c:free", "vendor/model-b", "vendor/model-a", ""},
		}},
	} {
		t.Run(tc.groupBy, func(t *testing.T) {
			split := get(t, "group_by="+tc.groupBy+"&split=model&"+tc.window)
			plain := get(t, "group_by="+tc.groupBy+"&"+tc.window)
			byModel := get(t, "group_by=model&"+tc.window)
			if split.Split != "model" || plain.Split != "" {
				t.Fatalf("split = %q / %q, want model / none", split.Split, plain.Split)
			}
			checkSplitMatchesTimeReport(t, tc.groupBy, split, plain, tc.want)
			checkSplitMatchesModelReport(t, split, byModel)
			checkSplitPricing(t, split)
		})
	}
}

// seedUsageSplit records alice's task and chat spend for the split test.
func seedUsageSplit(t *testing.T, schedStore *storage.Storage, chatStore *store.Store) {
	t.Helper()
	ctx := context.Background()
	const account = "alice@example.com"
	aliceID := uuid.New()
	if _, err := schedStore.Identity().CreateAccount(ctx, identity.NewAccount{ID: aliceID, Email: account, Role: identity.RoleMember, OpsScope: identity.OpsRun}); err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	at := func(day, hour, minute, second int) time.Time {
		return time.Date(2026, 6, day, hour, minute, second, 0, time.UTC)
	}

	// Task spend: model-a on each side of Sunday June 7 → Monday June 8
	// midnight UTC, model-b on Tuesday, and an iteration with no model.
	modelA, modelB := "vendor/model-a", "vendor/model-b"
	for _, seed := range []struct {
		model  *string
		start  time.Time
		cost   float64
		tokens int64
	}{
		{&modelA, at(7, 23, 59, 59), 1, 100},
		{&modelA, at(8, 0, 0, 0), 2, 200},
		{&modelB, at(9, 12, 0, 0), 4, 400},
		{nil, at(9, 13, 0, 0), 0, 30},
	} {
		task := &schedmodels.Task{ID: uuid.New(), Prompt: "seed", Status: schedmodels.TaskStatusSuccess, CreatedAt: seed.start, CreatedBy: &aliceID, Model: seed.model}
		if _, err := schedStore.AddTask(task); err != nil {
			t.Fatalf("AddTask: %v", err)
		}
		if err := schedStore.AddTaskIteration(ctx, &schedmodels.TaskIteration{
			ID: uuid.New(), TaskID: task.ID, IterationNumber: 1, Status: "completed",
			StartedAt: seed.start, CostUSD: seed.cost, PromptTokens: seed.tokens, CompletionTokens: seed.tokens / 10,
		}); err != nil {
			t.Fatalf("AddTaskIteration: %v", err)
		}
	}

	// Chat spend: a model-a chat on Monday, a zero-rated model's chat on
	// Tuesday, a default-model chat on Tuesday, and a deleted chat's turn on
	// Sunday (its conversation row is gone; it ran on the default model).
	conv := func(model string) string {
		c, err := chatStore.CreateConversation(ctx, account, "c", "", model, false)
		if err != nil {
			t.Fatalf("CreateConversation: %v", err)
		}
		return c.ID
	}
	for _, m := range []store.TurnMetric{
		{ConversationID: conv(modelA), CompletedAt: at(8, 10, 0, 0).Unix(), CostUSD: 0.5, PromptTokens: 50, CompletionTokens: 5, CachedTokens: 20, Model: modelA},
		{ConversationID: conv("vendor/model-c:free"), CompletedAt: at(9, 10, 0, 0).Unix(), PromptTokens: 800, CompletionTokens: 80, Model: "vendor/model-c:free"},
		{ConversationID: conv(""), CompletedAt: at(9, 11, 0, 0).Unix(), CostUSD: 0.75, PromptTokens: 75, CompletionTokens: 7},
		{ConversationID: uuid.NewString(), CompletedAt: at(7, 22, 0, 0).Unix(), PromptTokens: 60, CompletionTokens: 6},
	} {
		m.UserEmail = account
		if err := chatStore.RecordTurn(ctx, m); err != nil {
			t.Fatalf("RecordTurn: %v", err)
		}
	}
}

func nearUSD(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func splitTokens(prompt, completion int64) int64 { return prompt + completion }

// checkSplitMatchesTimeReport: the split's buckets are group_by=day|week's,
// figure for figure, each split into the wanted models, whose tokens add up
// to the bucket's.
func checkSplitMatchesTimeReport(t *testing.T, groupBy string, split, plain schedmodels.UsageReport, want map[string][]string) {
	t.Helper()
	if len(split.Buckets) != len(plain.Buckets) || len(split.Buckets) != len(want) {
		t.Fatalf("split buckets %+v, plain %+v, want %d", split.Buckets, plain.Buckets, len(want))
	}
	for i, b := range split.Buckets {
		p := plain.Buckets[i]
		if b.Key != p.Key || !nearUSD(b.CostUSD, p.CostUSD) || !nearUSD(b.TaskCostUSD, p.TaskCostUSD) || !nearUSD(b.ChatCostUSD, p.ChatCostUSD) ||
			b.PromptTokens != p.PromptTokens || b.CompletionTokens != p.CompletionTokens || b.CachedTokens != p.CachedTokens ||
			b.TaskIterations != p.TaskIterations || b.ChatTurns != p.ChatTurns {
			t.Errorf("split bucket %+v differs from group_by=%s bucket %+v", b, groupBy, p)
		}
		if p.Models != nil {
			t.Errorf("unsplit bucket %s carries models %+v", p.Key, p.Models)
		}
		var keys []string
		var sum int64
		var cost float64
		for _, m := range b.Models {
			keys = append(keys, m.Key)
			sum += splitTokens(m.PromptTokens, m.CompletionTokens)
			cost += m.CostUSD
		}
		if !slices.Equal(keys, want[b.Key]) {
			t.Errorf("bucket %s models %q, want %q", b.Key, keys, want[b.Key])
		}
		if sum != splitTokens(b.PromptTokens, b.CompletionTokens) {
			t.Errorf("bucket %s: its models hold %d tokens, the bucket %d", b.Key, sum, splitTokens(b.PromptTokens, b.CompletionTokens))
		}
		// Each model's part is its recorded cost, so the costs add up too.
		if !nearUSD(cost, b.CostUSD) {
			t.Errorf("bucket %s: its models cost %v, the bucket %v", b.Key, cost, b.CostUSD)
		}
	}
	if !nearUSD(split.Totals.CostUSD, plain.Totals.CostUSD) || split.Totals.PromptTokens != plain.Totals.PromptTokens ||
		split.Totals.CompletionTokens != plain.Totals.CompletionTokens || split.Totals.ChatTurns != plain.Totals.ChatTurns ||
		split.Totals.TaskIterations != plain.Totals.TaskIterations {
		t.Errorf("totals %+v differ from group_by=%s totals %+v", split.Totals, groupBy, plain.Totals)
	}
}

// checkSplitMatchesModelReport: the models are group_by=model's, the
// window's split on the totals and the buckets' parts summed, model by model.
func checkSplitMatchesModelReport(t *testing.T, split, byModel schedmodels.UsageReport) {
	t.Helper()
	summed := map[string]schedmodels.UsageModelSplit{}
	for _, b := range split.Buckets {
		for _, m := range b.Models {
			s := summed[m.Key]
			s.CostUSD += m.CostUSD
			s.PromptTokens += m.PromptTokens
			s.CompletionTokens += m.CompletionTokens
			summed[m.Key] = s
		}
	}
	if len(split.Totals.Models) != len(byModel.Buckets) || len(summed) != len(byModel.Buckets) {
		t.Fatalf("totals models %+v / summed %+v, want group_by=model's %+v", split.Totals.Models, summed, byModel.Buckets)
	}
	total := map[string]schedmodels.UsageModelSplit{}
	for _, m := range split.Totals.Models {
		total[m.Key] = m
	}
	for _, mb := range byModel.Buckets {
		for name, got := range map[string]schedmodels.UsageModelSplit{"totals": total[mb.Key], "buckets": summed[mb.Key]} {
			if !nearUSD(got.CostUSD, mb.CostUSD) || got.PromptTokens != mb.PromptTokens || got.CompletionTokens != mb.CompletionTokens {
				t.Errorf("model %q in the %s = %+v, group_by=model = %+v", mb.Key, name, got, mb)
			}
		}
	}
}

// checkSplitPricing: the empty key holds the deleted chat's turn, the
// default-model chat and the model-less task. The deleted chat's bucket (the
// Sunday) recorded no cost for it, so its part is unpriced; over the window
// the default-model chat's $0.75 prices it. The zero-rated model is never
// unpriced, nor is a billed model.
func checkSplitPricing(t *testing.T, split schedmodels.UsageReport) {
	t.Helper()
	total := map[string]schedmodels.UsageModelSplit{}
	for _, m := range split.Totals.Models {
		total[m.Key] = m
	}
	sunday := split.Buckets[0]
	if len(sunday.Models) != 2 || sunday.Models[1].Key != "" || !sunday.Models[1].Unpriced || sunday.Models[1].CostUSD != 0 ||
		splitTokens(sunday.Models[1].PromptTokens, sunday.Models[1].CompletionTokens) != 66 {
		t.Errorf("bucket %s models = %+v, want the deleted chat's 66 tokens unpriced under the empty key", sunday.Key, sunday.Models)
	}
	if m := total[""]; m.Unpriced || m.CostUSD != 0.75 {
		t.Errorf("empty key = %+v, want the default-model chat's 0.75", m)
	}
	if m := total["vendor/model-c:free"]; m.Unpriced || m.CostUSD != 0 {
		t.Errorf("zero-rated model = %+v, want 0 and priced", m)
	}
	if m := total["vendor/model-a"]; m.Unpriced || !nearUSD(m.CostUSD, 3.5) {
		t.Errorf("model-a = %+v, want $3.50 priced", m)
	}
}
