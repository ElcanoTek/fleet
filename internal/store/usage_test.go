package store

// DB-backed tests for the chat side of the usage-analytics read model (#601
// part 1): the turn_metrics roll-up. Gated on FLEET_TEST_DATABASE_URL like the
// rest of the package (newTestStore skips without it).

import (
	"context"
	"math"
	"testing"
	"time"
)

// seedChatUsage inserts one project ("Growth"), three conversations (alice on
// model-x in the project, alice on the default model, bob on model-x) and four
// turns:
//
//	turn1  alice / model-x / Growth   2026-06-01  $1.00  100/10, 5 cached
//	turn2  alice / model-x / Growth   2026-06-02  $2.00  200/20, 0 cached
//	turn3  alice / "" (default) / —   2026-06-08  $4.00  400/40, 0 cached
//	turn4  bob   / model-x / —        2026-06-08  $8.00  800/80, 7 cached, cancelled
func seedChatUsage(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()

	proj, err := s.CreateProject(ctx, &Project{OwnerEmail: "alice@example.com", Name: "Growth"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	convProj, err := s.CreateProjectConversation(ctx, "alice@example.com", "c1", "", "model-x", false, proj.ID, nil)
	if err != nil {
		t.Fatalf("CreateProjectConversation: %v", err)
	}
	convDefault, err := s.CreateConversation(ctx, "alice@example.com", "c2", "", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	convBob, err := s.CreateConversation(ctx, "bob@example.com", "c3", "", "model-x", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	day := func(d int) int64 { return time.Date(2026, 6, d, 12, 0, 0, 0, time.UTC).Unix() }
	turns := []TurnMetric{
		{ConversationID: convProj.ID, UserEmail: "alice@example.com", CompletedAt: day(1), CostUSD: 1.0, PromptTokens: 100, CompletionTokens: 10, CachedTokens: 5, Model: "model-x"},
		{ConversationID: convProj.ID, UserEmail: "alice@example.com", CompletedAt: day(2), CostUSD: 2.0, PromptTokens: 200, CompletionTokens: 20, Model: "model-x"},
		{ConversationID: convDefault.ID, UserEmail: "alice@example.com", CompletedAt: day(8), CostUSD: 4.0, PromptTokens: 400, CompletionTokens: 40},
		{ConversationID: convBob.ID, UserEmail: "bob@example.com", CompletedAt: day(8), CostUSD: 8.0, PromptTokens: 800, CompletionTokens: 80, CachedTokens: 7, Cancelled: true, Model: "model-x"},
	}
	for _, m := range turns {
		if err := s.RecordTurn(ctx, m); err != nil {
			t.Fatalf("RecordTurn: %v", err)
		}
	}
}

func usageRowMap(rows []UsageRow) map[string]UsageRow {
	out := map[string]UsageRow{}
	for _, r := range rows {
		out[r.Key] = r
	}
	return out
}

func usageAlmostEqual(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

var (
	chatUsageFrom = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	chatUsageTo   = time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
)

// TestUsageByUserDay covers the adoption report's chat-side two-dimensional
// aggregation: rows keyed by (user_email, UTC day), cancelled turns counted,
// and [from, to) filtering on completed_at.
func TestUsageByUserDay(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com", "bob@example.com")
	seedChatUsage(t, s)
	ctx := context.Background()

	rows, err := s.UsageByUserDay(ctx, chatUsageFrom, chatUsageTo)
	if err != nil {
		t.Fatalf("UsageByUserDay: %v", err)
	}
	// alice on June 1, 2, 8 + bob on June 8 → 4 (user, day) rows.
	if len(rows) != 4 {
		t.Fatalf("want 4 user-day rows, got %+v", rows)
	}
	byKey := map[string]UserDayUsage{}
	for _, r := range rows {
		byKey[r.User+"|"+r.Day] = r
	}
	a1 := byKey["alice@example.com|2026-06-01"]
	if !usageAlmostEqual(a1.CostUSD, 1.0) || a1.PromptTokens != 100 || a1.CachedTokens != 5 || a1.Turns != 1 {
		t.Errorf("alice June 1 row wrong: %+v", a1)
	}
	// bob's only turn is cancelled — it still counts (the cost was spent).
	b8 := byKey["bob@example.com|2026-06-08"]
	if !usageAlmostEqual(b8.CostUSD, 8.0) || b8.PromptTokens != 800 || b8.CachedTokens != 7 || b8.Turns != 1 {
		t.Errorf("bob June 8 row wrong: %+v", b8)
	}

	// [June 2, June 8) keeps only alice's June 2 turn.
	rows, err = s.UsageByUserDay(ctx,
		time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("UsageByUserDay: %v", err)
	}
	if len(rows) != 1 || rows[0].Day != "2026-06-02" || !usageAlmostEqual(rows[0].CostUSD, 2.0) {
		t.Errorf("range filter wrong: %+v", rows)
	}
}

// TestUsageSummaryGroupByPrincipal covers the who/where dimensions: user email
// and project (id + name label).
func TestUsageSummaryGroupByPrincipal(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com", "bob@example.com")
	ctx := context.Background()
	seedChatUsage(t, s)

	from, to := chatUsageFrom, chatUsageTo

	t.Run("user", func(t *testing.T) {
		rows, err := s.UsageSummary(ctx, from, to, "user")
		if err != nil {
			t.Fatalf("UsageSummary: %v", err)
		}
		m := usageRowMap(rows)
		if len(m) != 2 {
			t.Fatalf("want 2 user buckets, got %+v", rows)
		}
		a := m["alice@example.com"]
		if !usageAlmostEqual(a.CostUSD, 7.0) || a.PromptTokens != 700 || a.CompletionTokens != 70 || a.CachedTokens != 5 || a.Turns != 3 {
			t.Errorf("alice bucket wrong: %+v", a)
		}
		// Cancelled turns still count — their cost was spent.
		b := m["bob@example.com"]
		if !usageAlmostEqual(b.CostUSD, 8.0) || b.Turns != 1 || b.CachedTokens != 7 {
			t.Errorf("bob bucket wrong (cancelled turn must count): %+v", b)
		}
	})

	t.Run("project", func(t *testing.T) {
		rows, err := s.UsageSummary(ctx, from, to, "project")
		if err != nil {
			t.Fatalf("UsageSummary: %v", err)
		}
		m := usageRowMap(rows)
		if len(m) != 2 {
			t.Fatalf("want 2 project buckets, got %+v", rows)
		}
		var growth UsageRow
		for key, r := range m {
			if key != "" {
				growth = r
			}
		}
		if growth.Label != "Growth" || !usageAlmostEqual(growth.CostUSD, 3.0) || growth.Turns != 2 {
			t.Errorf("project bucket wrong: %+v", growth)
		}
		if noProj := m[""]; !usageAlmostEqual(noProj.CostUSD, 12.0) || noProj.Turns != 2 {
			t.Errorf("no-project bucket wrong: %+v", noProj)
		}
	})
}

// TestUsageSummarySurvivesConversationDeletion protects the accounting/content
// boundary: deleting chat content must not erase the cost and tokens already
// spent. Migration 038 intentionally removes turn_metrics' cascade for this.
func TestUsageSummarySurvivesConversationDeletion(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "admin@example.com")
	ctx := context.Background()
	s.softDelete = false

	conv, err := s.CreateConversation(ctx, "admin@example.com", "temporary", "", "model-x", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	metric := TurnMetric{
		ConversationID:   conv.ID,
		UserEmail:        "admin@example.com",
		CompletedAt:      time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC).Unix(),
		CostUSD:          1.25,
		PromptTokens:     120,
		CompletionTokens: 30,
	}
	if err := s.RecordTurn(ctx, metric); err != nil {
		t.Fatalf("RecordTurn: %v", err)
	}
	if err := s.Delete(ctx, "admin@example.com", conv.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	rows, err := s.UsageSummary(ctx, chatUsageFrom, chatUsageTo, "user")
	if err != nil {
		t.Fatalf("UsageSummary: %v", err)
	}
	got := usageRowMap(rows)["admin@example.com"]
	if !usageAlmostEqual(got.CostUSD, 1.25) || got.PromptTokens != 120 || got.CompletionTokens != 30 || got.Turns != 1 {
		t.Fatalf("usage after conversation deletion = %+v, want preserved metric", got)
	}
}

// TestUsageSummaryGroupByDimensions covers the what/when dimensions: model,
// key (which chat doesn't have), day/week time bucketing, and the closed-set
// group_by validation.
func TestUsageSummaryGroupByDimensions(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com", "bob@example.com")
	ctx := context.Background()
	seedChatUsage(t, s)

	from, to := chatUsageFrom, chatUsageTo

	t.Run("model", func(t *testing.T) {
		rows, err := s.UsageSummary(ctx, from, to, "model")
		if err != nil {
			t.Fatalf("UsageSummary: %v", err)
		}
		m := usageRowMap(rows)
		if !usageAlmostEqual(m["model-x"].CostUSD, 11.0) || m["model-x"].Turns != 3 {
			t.Errorf("model-x bucket wrong: %+v", m["model-x"])
		}
		if !usageAlmostEqual(m[""].CostUSD, 4.0) {
			t.Errorf("default-model bucket wrong: %+v", m[""])
		}
	})

	t.Run("key has no chat dimension", func(t *testing.T) {
		rows, err := s.UsageSummary(ctx, from, to, "key")
		if err != nil {
			t.Fatalf("UsageSummary: %v", err)
		}
		if len(rows) != 1 || rows[0].Key != "" || !usageAlmostEqual(rows[0].CostUSD, 15.0) {
			t.Errorf("want all chat spend under the empty key, got %+v", rows)
		}
	})

	t.Run("day", func(t *testing.T) {
		rows, err := s.UsageSummary(ctx, from, to, "day")
		if err != nil {
			t.Fatalf("UsageSummary: %v", err)
		}
		m := usageRowMap(rows)
		if len(m) != 3 {
			t.Fatalf("want 3 day buckets, got %+v", rows)
		}
		if !usageAlmostEqual(m["2026-06-01"].CostUSD, 1.0) || !usageAlmostEqual(m["2026-06-02"].CostUSD, 2.0) || !usageAlmostEqual(m["2026-06-08"].CostUSD, 12.0) {
			t.Errorf("day buckets wrong: %+v", m)
		}
	})

	t.Run("week", func(t *testing.T) {
		rows, err := s.UsageSummary(ctx, from, to, "week")
		if err != nil {
			t.Fatalf("UsageSummary: %v", err)
		}
		m := usageRowMap(rows)
		// 2026-06-01 and 2026-06-08 are both Mondays → two ISO weeks.
		if len(m) != 2 {
			t.Fatalf("want 2 week buckets, got %+v", rows)
		}
		if !usageAlmostEqual(m["2026-06-01"].CostUSD, 3.0) || !usageAlmostEqual(m["2026-06-08"].CostUSD, 12.0) {
			t.Errorf("week buckets wrong: %+v", m)
		}
	})

	t.Run("invalid group_by errors", func(t *testing.T) {
		if _, err := s.UsageSummary(ctx, from, to, "email; DROP TABLE core.users"); err == nil {
			t.Fatal("want error for invalid group_by")
		}
	})
}

func TestUsageSummaryRangeFiltering(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com", "bob@example.com")
	ctx := context.Background()
	seedChatUsage(t, s)

	// [June 2, June 8): keeps turn2 only.
	rows, err := s.UsageSummary(ctx,
		time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC),
		"user")
	if err != nil {
		t.Fatalf("UsageSummary: %v", err)
	}
	if len(rows) != 1 || !usageAlmostEqual(rows[0].CostUSD, 2.0) || rows[0].Turns != 1 {
		t.Errorf("range filter wrong: %+v", rows)
	}

	rows, err = s.UsageSummary(ctx,
		time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC),
		"user")
	if err != nil {
		t.Fatalf("UsageSummary: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("want no buckets outside the range, got %+v", rows)
	}
}

// TestUsageSummarySplit covers split=model on the chat side: each (day or
// week, model) cell keyed by the model the turn recorded, a deleted chat's
// turns kept under theirs, a default-model chat's turns under the empty key,
// a bucket boundary on each
// side of Sunday→Monday midnight UTC, and both totals: a time bucket's cells
// add up to UsageSummary's day/week row and a model's cells to its
// group_by=model row.
func TestUsageSummarySplit(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com", "bob@example.com")
	ctx := context.Background()
	seedChatUsage(t, s)

	// A model-y chat whose last turn ends the last second of Sunday June 7,
	// then is deleted; and a live model-y chat whose turn ends at the first
	// second of Monday June 8.
	gone, err := s.CreateConversation(ctx, "bob@example.com", "gone", "", "model-y", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	live, err := s.CreateConversation(ctx, "bob@example.com", "live", "", "model-y", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	for _, m := range []TurnMetric{
		{ConversationID: gone.ID, UserEmail: "bob@example.com", CompletedAt: time.Date(2026, 6, 7, 23, 59, 59, 0, time.UTC).Unix(), CostUSD: 0.5, PromptTokens: 50, CompletionTokens: 5, Model: "model-y"},
		{ConversationID: live.ID, UserEmail: "bob@example.com", CompletedAt: time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC).Unix(), CostUSD: 0.25, PromptTokens: 25, CompletionTokens: 2, Model: "model-y"},
	} {
		if err := s.RecordTurn(ctx, m); err != nil {
			t.Fatalf("RecordTurn: %v", err)
		}
	}
	s.softDelete = false
	if err := s.Delete(ctx, "bob@example.com", gone.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	type cell struct {
		cost                       float64
		prompt, completion, cached int64
		turns                      int64
	}
	for _, tc := range []struct {
		groupBy string
		want    map[string]cell // "bucket|model"
	}{
		{"day", map[string]cell{
			"2026-06-01|model-x": {1, 100, 10, 5, 1},
			"2026-06-02|model-x": {2, 200, 20, 0, 1},
			"2026-06-07|model-y": {0.5, 50, 5, 0, 1},
			"2026-06-08|":        {4, 400, 40, 0, 1},
			"2026-06-08|model-x": {8, 800, 80, 7, 1},
			"2026-06-08|model-y": {0.25, 25, 2, 0, 1},
		}},
		{"week", map[string]cell{
			"2026-06-01|model-x": {3, 300, 30, 5, 2},
			"2026-06-01|model-y": {0.5, 50, 5, 0, 1},
			"2026-06-08|":        {4, 400, 40, 0, 1},
			"2026-06-08|model-x": {8, 800, 80, 7, 1},
			"2026-06-08|model-y": {0.25, 25, 2, 0, 1},
		}},
	} {
		t.Run(tc.groupBy, func(t *testing.T) {
			rows, err := s.UsageSummarySplit(ctx, chatUsageFrom, chatUsageTo, tc.groupBy, "model")
			if err != nil {
				t.Fatalf("UsageSummarySplit: %v", err)
			}
			got := map[string]cell{}
			byBucket, byModel := map[string]cell{}, map[string]cell{}
			add := func(m map[string]cell, k string, r UsageSplitRow) {
				c := m[k]
				m[k] = cell{c.cost + r.CostUSD, c.prompt + r.PromptTokens, c.completion + r.CompletionTokens, c.cached + r.CachedTokens, c.turns + r.Units}
			}
			for _, r := range rows {
				if _, dup := got[r.Bucket+"|"+r.Key]; dup {
					t.Errorf("cell %s|%s returned twice", r.Bucket, r.Key)
				}
				got[r.Bucket+"|"+r.Key] = cell{r.CostUSD, r.PromptTokens, r.CompletionTokens, r.CachedTokens, r.Units}
				add(byBucket, r.Bucket, r)
				add(byModel, r.Key, r)
			}
			if len(got) != len(tc.want) {
				t.Errorf("cells = %+v, want %+v", got, tc.want)
			}
			for k, w := range tc.want {
				g, ok := got[k]
				if !ok || !usageAlmostEqual(g.cost, w.cost) || g.prompt != w.prompt || g.completion != w.completion || g.cached != w.cached || g.turns != w.turns {
					t.Errorf("cell %s = %+v (present %v), want %+v", k, g, ok, w)
				}
			}
			// The cells add up to the one-dimensional summaries.
			for dim, sums := range map[string]map[string]cell{tc.groupBy: byBucket, "model": byModel} {
				summary, err := s.UsageSummary(ctx, chatUsageFrom, chatUsageTo, dim)
				if err != nil {
					t.Fatalf("UsageSummary(%s): %v", dim, err)
				}
				if len(summary) != len(sums) {
					t.Errorf("group_by=%s has %d rows, the split sums to %d", dim, len(summary), len(sums))
				}
				for _, r := range summary {
					c := sums[r.Key]
					if !usageAlmostEqual(c.cost, r.CostUSD) || c.prompt != r.PromptTokens || c.completion != r.CompletionTokens || c.cached != r.CachedTokens || c.turns != r.Turns {
						t.Errorf("group_by=%s row %q = %+v, the split sums to %+v", dim, r.Key, r, c)
					}
				}
			}
		})
	}

	t.Run("only a time bucket split by model", func(t *testing.T) {
		for _, args := range [][2]string{{"user", "model"}, {"model", "model"}, {"day", "project"}, {"day", "model; DROP TABLE turn_metrics"}, {"week; DROP TABLE turn_metrics", "model"}} {
			if _, err := s.UsageSummarySplit(ctx, chatUsageFrom, chatUsageTo, args[0], args[1]); err == nil {
				t.Errorf("UsageSummarySplit(%q, %q) = nil error, want a refusal", args[0], args[1])
			}
		}
	})
}

// TestUsageSummaryKeepsEachTurnsModel is F-81: a chat runs $50 of turns on a
// paid model, then switches to a zero-rated one. The report names each turn's
// model by the model it ran on, so the paid spend stays on the paid model in
// group_by=model and split=model (the /analytics billed spend reads them) and
// is not filed under the zero-rated model, where it would count as included.
// A row recorded before the column existed (model NULL) still falls back to
// the conversation's model.
func TestUsageSummaryKeepsEachTurnsModel(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com")
	ctx := context.Background()

	const paid, free = "anthropic/claude-opus-4-6", "meta-llama/llama-4-maverick:free"
	conv, err := s.CreateConversation(ctx, "alice@example.com", "switched", "", paid, false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	legacy, err := s.CreateConversation(ctx, "alice@example.com", "legacy", "", "model-z", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	at := time.Date(2026, 6, 3, 12, 0, 0, 0, time.UTC).Unix()
	if err := s.RecordTurn(ctx, TurnMetric{ConversationID: conv.ID, UserEmail: "alice@example.com", CompletedAt: at, CostUSD: 50, PromptTokens: 1000, CompletionTokens: 100, Model: paid}); err != nil {
		t.Fatalf("RecordTurn: %v", err)
	}
	if err := s.SetModel(ctx, "alice@example.com", conv.ID, free); err != nil {
		t.Fatalf("SetModel: %v", err)
	}
	if err := s.RecordTurn(ctx, TurnMetric{ConversationID: conv.ID, UserEmail: "alice@example.com", CompletedAt: at + 60, PromptTokens: 500, CompletionTokens: 50, Model: free}); err != nil {
		t.Fatalf("RecordTurn: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO turn_metrics (conversation_id, user_email, completed_at, cost_usd) VALUES ($1, 'alice@example.com', $2, 7)`, legacy.ID, at); err != nil {
		t.Fatalf("insert a row with no model: %v", err)
	}

	rows, err := s.UsageSummary(ctx, chatUsageFrom, chatUsageTo, "model")
	if err != nil {
		t.Fatalf("UsageSummary: %v", err)
	}
	m := usageRowMap(rows)
	if len(m) != 3 || !usageAlmostEqual(m[paid].CostUSD, 50) || m[paid].Turns != 1 ||
		!usageAlmostEqual(m[free].CostUSD, 0) || m[free].Turns != 1 || !usageAlmostEqual(m["model-z"].CostUSD, 7) {
		t.Errorf("group_by=model = %+v, want $50 on %s, $0 on %s, $7 on model-z", rows, paid, free)
	}

	cells, err := s.UsageSummarySplit(ctx, chatUsageFrom, chatUsageTo, "day", "model")
	if err != nil {
		t.Fatalf("UsageSummarySplit: %v", err)
	}
	byModel := map[string]float64{}
	for _, c := range cells {
		byModel[c.Key] += c.CostUSD
	}
	if len(byModel) != 3 || !usageAlmostEqual(byModel[paid], 50) || !usageAlmostEqual(byModel[free], 0) || !usageAlmostEqual(byModel["model-z"], 7) {
		t.Errorf("split=model = %+v, want $50 on %s, $0 on %s, $7 on model-z", cells, paid, free)
	}
}
