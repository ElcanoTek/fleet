package db

// DB-backed tests for the usage-analytics read model (#601 part 1): the
// task_iterations roll-up, grouped by the attribution each iteration carries.
// Gated on FLEET_TEST_DATABASE_URL like the rest of the package (setupTestDB
// skips without it).

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// seedUsageFixture inserts two users, three tasks (alice + key-1 on model-a,
// alice without a key on model-b, an orphan task with no creator on model-a)
// and four iterations spread across two ISO weeks:
//
//	it1  task1 (alice/key-1/model-a)  2026-06-01 (Mon)  $1.00  100/10
//	it2  task1 (alice/key-1/model-a)  2026-06-02 (Tue)  $2.00  200/20
//	it3  task2 (alice/—/model-b)      2026-06-08 (Mon)  $4.00  400/40
//	it4  task3 (—/—/model-a)          2026-06-08 (Mon)  $8.00  800/80
func seedUsageFixture(t *testing.T, db *Database) (alice uuid.UUID) {
	t.Helper()
	ctx := context.Background()

	alice = uuid.New()
	seedAccount(t, db, alice, "alice@example.com", "client")

	modelA, modelB, key1 := "model-a", "model-b", "key-1"
	task1 := &models.Task{ID: uuid.New(), Prompt: "t1", Status: models.TaskStatusSuccess, CreatedAt: time.Now().UTC(), CreatedBy: &alice, CreatedByKeyID: &key1, Model: &modelA}
	task2 := &models.Task{ID: uuid.New(), Prompt: "t2", Status: models.TaskStatusSuccess, CreatedAt: time.Now().UTC(), CreatedBy: &alice, Model: &modelB}
	task3 := &models.Task{ID: uuid.New(), Prompt: "t3", Status: models.TaskStatusSuccess, CreatedAt: time.Now().UTC(), Model: &modelA}
	for _, task := range []*models.Task{task1, task2, task3} {
		if err := db.AddTask(ctx, task); err != nil {
			t.Fatalf("AddTask: %v", err)
		}
	}

	day := func(d int) time.Time { return time.Date(2026, 6, d, 12, 0, 0, 0, time.UTC) }
	iters := []*models.TaskIteration{
		{ID: uuid.New(), TaskID: task1.ID, IterationNumber: 1, StartedAt: day(1), CostUSD: 1.0, PromptTokens: 100, CompletionTokens: 10, Status: "completed"},
		{ID: uuid.New(), TaskID: task1.ID, IterationNumber: 2, StartedAt: day(2), CostUSD: 2.0, PromptTokens: 200, CompletionTokens: 20, Status: "completed"},
		{ID: uuid.New(), TaskID: task2.ID, IterationNumber: 1, StartedAt: day(8), CostUSD: 4.0, PromptTokens: 400, CompletionTokens: 40, Status: "failed"},
		{ID: uuid.New(), TaskID: task3.ID, IterationNumber: 1, StartedAt: day(8), CostUSD: 8.0, PromptTokens: 800, CompletionTokens: 80, Status: "completed"},
	}
	for _, it := range iters {
		if err := db.AddTaskIteration(ctx, it); err != nil {
			t.Fatalf("AddTaskIteration: %v", err)
		}
	}
	return alice
}

func bucketMap(buckets []models.UsageBucket) map[string]models.UsageBucket {
	out := map[string]models.UsageBucket{}
	for _, b := range buckets {
		out[b.Key] = b
	}
	return out
}

func almostEqual(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

var (
	usageFrom = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	usageTo   = time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
)

// TestTaskUsageGroupByPrincipal covers the who-spent-it dimensions: user
// (including the deleted-user UUID fallback) and API key.
func TestTaskUsageGroupByPrincipal(t *testing.T) {
	t.Parallel()

	db := setupTestDB(t)
	defer db.Close()
	ctx := context.Background()
	alice := seedUsageFixture(t, db)

	from, to := usageFrom, usageTo

	t.Run("user", func(t *testing.T) {
		rows, err := db.TaskUsage(ctx, from, to, "user")
		if err != nil {
			t.Fatalf("TaskUsage: %v", err)
		}
		m := bucketMap(rows)
		if len(m) != 2 {
			t.Fatalf("want 2 user buckets, got %d: %+v", len(m), rows)
		}
		a := m["alice@example.com"]
		if !almostEqual(a.TaskCostUSD, 7.0) || a.PromptTokens != 700 || a.CompletionTokens != 70 || a.TaskIterations != 3 {
			t.Errorf("alice bucket wrong: %+v", a)
		}
		if !almostEqual(a.CostUSD, a.TaskCostUSD) {
			t.Errorf("CostUSD should mirror TaskCostUSD on the task side: %+v", a)
		}
		orphan := m[""]
		if !almostEqual(orphan.TaskCostUSD, 8.0) || orphan.TaskIterations != 1 {
			t.Errorf("orphan (no creator) bucket wrong: %+v", orphan)
		}
		_ = alice
	})

	t.Run("user falls back to UUID when the user row is gone", func(t *testing.T) {
		if _, err := db.conn.ExecContext(ctx, "DELETE FROM core.users WHERE id = $1", alice); err != nil {
			t.Fatalf("delete user: %v", err)
		}
		t.Cleanup(func() {
			seedAccount(t, db, alice, "alice@example.com", "client")
		})
		rows, err := db.TaskUsage(ctx, from, to, "user")
		if err != nil {
			t.Fatalf("TaskUsage: %v", err)
		}
		m := bucketMap(rows)
		if b, ok := m[alice.String()]; !ok || b.TaskIterations != 3 {
			t.Errorf("want deleted user's spend under its UUID, got %+v", rows)
		}
	})

	t.Run("key", func(t *testing.T) {
		rows, err := db.TaskUsage(ctx, from, to, "key")
		if err != nil {
			t.Fatalf("TaskUsage: %v", err)
		}
		m := bucketMap(rows)
		if !almostEqual(m["key-1"].TaskCostUSD, 3.0) || m["key-1"].TaskIterations != 2 {
			t.Errorf("key-1 bucket wrong: %+v", m["key-1"])
		}
		if !almostEqual(m[""].TaskCostUSD, 12.0) {
			t.Errorf("keyless bucket wrong: %+v", m[""])
		}
	})
}

// TestTaskUsageGroupByDimensions covers the what/when dimensions: model,
// project (which tasks don't have), day/week time bucketing, and the
// closed-set group_by validation.
func TestTaskUsageGroupByDimensions(t *testing.T) {
	t.Parallel()

	db := setupTestDB(t)
	defer db.Close()
	ctx := context.Background()
	seedUsageFixture(t, db)

	from, to := usageFrom, usageTo

	t.Run("model", func(t *testing.T) {
		rows, err := db.TaskUsage(ctx, from, to, "model")
		if err != nil {
			t.Fatalf("TaskUsage: %v", err)
		}
		m := bucketMap(rows)
		if !almostEqual(m["model-a"].TaskCostUSD, 11.0) || m["model-a"].TaskIterations != 3 {
			t.Errorf("model-a bucket wrong: %+v", m["model-a"])
		}
		if !almostEqual(m["model-b"].TaskCostUSD, 4.0) {
			t.Errorf("model-b bucket wrong: %+v", m["model-b"])
		}
	})

	t.Run("project rolls every task into the empty key", func(t *testing.T) {
		rows, err := db.TaskUsage(ctx, from, to, "project")
		if err != nil {
			t.Fatalf("TaskUsage: %v", err)
		}
		if len(rows) != 1 || rows[0].Key != "" || !almostEqual(rows[0].TaskCostUSD, 15.0) {
			t.Errorf("want one empty-key bucket with all task spend, got %+v", rows)
		}
	})

	t.Run("day", func(t *testing.T) {
		rows, err := db.TaskUsage(ctx, from, to, "day")
		if err != nil {
			t.Fatalf("TaskUsage: %v", err)
		}
		m := bucketMap(rows)
		if len(m) != 3 {
			t.Fatalf("want 3 day buckets, got %+v", rows)
		}
		if !almostEqual(m["2026-06-01"].TaskCostUSD, 1.0) || !almostEqual(m["2026-06-02"].TaskCostUSD, 2.0) || !almostEqual(m["2026-06-08"].TaskCostUSD, 12.0) {
			t.Errorf("day buckets wrong: %+v", m)
		}
	})

	t.Run("week", func(t *testing.T) {
		rows, err := db.TaskUsage(ctx, from, to, "week")
		if err != nil {
			t.Fatalf("TaskUsage: %v", err)
		}
		m := bucketMap(rows)
		// 2026-06-01 and 2026-06-08 are both Mondays → two ISO weeks.
		if len(m) != 2 {
			t.Fatalf("want 2 week buckets, got %+v", rows)
		}
		if !almostEqual(m["2026-06-01"].TaskCostUSD, 3.0) || !almostEqual(m["2026-06-08"].TaskCostUSD, 12.0) {
			t.Errorf("week buckets wrong: %+v", m)
		}
	})

	t.Run("invalid group_by errors", func(t *testing.T) {
		if _, err := db.TaskUsage(ctx, from, to, "prompt; DROP TABLE tasks"); err == nil {
			t.Fatal("want error for invalid group_by")
		}
	})
}

// TestTaskUsageByUserDay covers the adoption report's two-dimensional
// aggregation: rows keyed by (user, UTC day), the deleted-user/orphan
// provenance rules unchanged from TaskUsage, and [from, to) filtering.
func TestTaskUsageByUserDay(t *testing.T) {
	t.Parallel()

	db := setupTestDB(t)
	defer db.Close()
	ctx := context.Background()
	seedUsageFixture(t, db)

	rows, err := db.TaskUsageByUserDay(ctx, usageFrom, usageTo)
	if err != nil {
		t.Fatalf("TaskUsageByUserDay: %v", err)
	}
	// alice on June 1, 2, 8 + the orphan task on June 8 → 4 (user, day) rows.
	if len(rows) != 4 {
		t.Fatalf("want 4 user-day rows, got %+v", rows)
	}
	byKey := map[string]models.UserDayUsage{}
	for _, r := range rows {
		byKey[r.User+"|"+r.Day] = r
	}
	a1 := byKey["alice@example.com|2026-06-01"]
	if !almostEqual(a1.CostUSD, 1.0) || a1.PromptTokens != 100 || a1.CompletionTokens != 10 || a1.Units != 1 {
		t.Errorf("alice June 1 row wrong: %+v", a1)
	}
	a8 := byKey["alice@example.com|2026-06-08"]
	if !almostEqual(a8.CostUSD, 4.0) || a8.Units != 1 {
		t.Errorf("alice June 8 row wrong: %+v", a8)
	}
	orphan := byKey["|2026-06-08"]
	if !almostEqual(orphan.CostUSD, 8.0) || orphan.Units != 1 {
		t.Errorf("orphan June 8 row wrong: %+v", orphan)
	}

	// [June 2, June 8) keeps only alice's June 2 iteration.
	rows, err = db.TaskUsageByUserDay(ctx,
		time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("TaskUsageByUserDay: %v", err)
	}
	if len(rows) != 1 || rows[0].Day != "2026-06-02" || !almostEqual(rows[0].CostUSD, 2.0) {
		t.Errorf("range filter wrong: %+v", rows)
	}
}

func TestTaskUsageRangeFiltering(t *testing.T) {
	t.Parallel()

	db := setupTestDB(t)
	defer db.Close()
	ctx := context.Background()
	seedUsageFixture(t, db)

	// [June 2, June 8): keeps it2 only — from is inclusive, to exclusive, so
	// it3/it4 (started exactly June 8 12:00) are out when to is June 8 00:00.
	rows, err := db.TaskUsage(ctx,
		time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC),
		"user")
	if err != nil {
		t.Fatalf("TaskUsage: %v", err)
	}
	if len(rows) != 1 || !almostEqual(rows[0].TaskCostUSD, 2.0) || rows[0].TaskIterations != 1 {
		t.Errorf("range filter wrong: %+v", rows)
	}

	// Empty window → no buckets.
	rows, err = db.TaskUsage(ctx,
		time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC),
		"user")
	if err != nil {
		t.Fatalf("TaskUsage: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("want no buckets outside the range, got %+v", rows)
	}
}

// TestTaskUsageSplit covers split=model on the task side: each (day or week,
// model) cell, a bucket boundary on each side of Sunday→Monday midnight UTC,
// an iteration with no model under the empty key, and both totals: a time
// bucket's cells add up to TaskUsage's day/week bucket and a model's cells to
// its group_by=model bucket.
func TestTaskUsageSplit(t *testing.T) {
	t.Parallel()

	db := setupTestDB(t)
	defer db.Close()
	ctx := context.Background()
	seedUsageFixture(t, db)

	// The last instant of Sunday June 7 and the first of Monday June 8, on
	// model-b; and one iteration of a task with no model.
	modelB := "model-b"
	edge := &models.Task{ID: uuid.New(), Prompt: "edge", Status: models.TaskStatusSuccess, CreatedAt: time.Now().UTC(), Model: &modelB}
	bare := &models.Task{ID: uuid.New(), Prompt: "bare", Status: models.TaskStatusSuccess, CreatedAt: time.Now().UTC()}
	for _, task := range []*models.Task{edge, bare} {
		if err := db.AddTask(ctx, task); err != nil {
			t.Fatalf("AddTask: %v", err)
		}
	}
	for _, it := range []*models.TaskIteration{
		{ID: uuid.New(), TaskID: edge.ID, IterationNumber: 1, StartedAt: time.Date(2026, 6, 7, 23, 59, 59, 999_000_000, time.UTC), CostUSD: 0.5, PromptTokens: 50, CompletionTokens: 5, Status: "completed"},
		{ID: uuid.New(), TaskID: edge.ID, IterationNumber: 2, StartedAt: time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC), CostUSD: 0.25, PromptTokens: 25, CompletionTokens: 2, Status: "completed"},
		{ID: uuid.New(), TaskID: bare.ID, IterationNumber: 1, StartedAt: time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC), PromptTokens: 7, CompletionTokens: 1, Status: "completed"},
	} {
		if err := db.AddTaskIteration(ctx, it); err != nil {
			t.Fatalf("AddTaskIteration: %v", err)
		}
	}

	type cell struct {
		cost               float64
		prompt, completion int64
		units              int64
	}
	for _, tc := range []struct {
		groupBy string
		want    map[string]cell // "bucket|model"
	}{
		{"day", map[string]cell{
			"2026-06-01|model-a": {1, 100, 10, 1},
			"2026-06-02|":        {0, 7, 1, 1},
			"2026-06-02|model-a": {2, 200, 20, 1},
			"2026-06-07|model-b": {0.5, 50, 5, 1},
			"2026-06-08|model-a": {8, 800, 80, 1},
			"2026-06-08|model-b": {4.25, 425, 42, 2},
		}},
		{"week", map[string]cell{
			"2026-06-01|":        {0, 7, 1, 1},
			"2026-06-01|model-a": {3, 300, 30, 2},
			"2026-06-01|model-b": {0.5, 50, 5, 1},
			"2026-06-08|model-a": {8, 800, 80, 1},
			"2026-06-08|model-b": {4.25, 425, 42, 2},
		}},
	} {
		t.Run(tc.groupBy, func(t *testing.T) {
			rows, err := db.TaskUsageSplit(ctx, usageFrom, usageTo, tc.groupBy, "model")
			if err != nil {
				t.Fatalf("TaskUsageSplit: %v", err)
			}
			got := map[string]cell{}
			byBucket, byModel := map[string]cell{}, map[string]cell{}
			add := func(m map[string]cell, k string, r models.UsageSplitRow) {
				c := m[k]
				m[k] = cell{c.cost + r.CostUSD, c.prompt + r.PromptTokens, c.completion + r.CompletionTokens, c.units + r.Units}
			}
			for _, r := range rows {
				if _, dup := got[r.Bucket+"|"+r.Key]; dup {
					t.Errorf("cell %s|%s returned twice", r.Bucket, r.Key)
				}
				got[r.Bucket+"|"+r.Key] = cell{r.CostUSD, r.PromptTokens, r.CompletionTokens, r.Units}
				add(byBucket, r.Bucket, r)
				add(byModel, r.Key, r)
			}
			if len(got) != len(tc.want) {
				t.Errorf("cells = %+v, want %+v", got, tc.want)
			}
			for k, w := range tc.want {
				g, ok := got[k]
				if !ok || !almostEqual(g.cost, w.cost) || g.prompt != w.prompt || g.completion != w.completion || g.units != w.units {
					t.Errorf("cell %s = %+v (present %v), want %+v", k, g, ok, w)
				}
			}
			// The cells add up to the one-dimensional reports.
			for dim, sums := range map[string]map[string]cell{tc.groupBy: byBucket, "model": byModel} {
				buckets, err := db.TaskUsage(ctx, usageFrom, usageTo, dim)
				if err != nil {
					t.Fatalf("TaskUsage(%s): %v", dim, err)
				}
				if len(buckets) != len(sums) {
					t.Errorf("group_by=%s has %d buckets, the split sums to %d", dim, len(buckets), len(sums))
				}
				for _, b := range buckets {
					s := sums[b.Key]
					if !almostEqual(s.cost, b.TaskCostUSD) || s.prompt != b.PromptTokens || s.completion != b.CompletionTokens || s.units != b.TaskIterations {
						t.Errorf("group_by=%s bucket %q = %+v, the split sums to %+v", dim, b.Key, b, s)
					}
				}
			}
		})
	}

	t.Run("only a time bucket split by model", func(t *testing.T) {
		for _, args := range [][2]string{{"user", "model"}, {"model", "model"}, {"day", "user"}, {"day", "model; DROP TABLE tasks"}, {"week; DROP TABLE tasks", "model"}} {
			if _, err := db.TaskUsageSplit(ctx, usageFrom, usageTo, args[0], args[1]); err == nil {
				t.Errorf("TaskUsageSplit(%q, %q) = nil error, want a refusal", args[0], args[1])
			}
		}
	})
}
