package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// TestAdoptionReportAdminGate mirrors TestUsageReportAdminGate: the adoption
// report is global across all users' activity, so it carries the exact same
// posture — AdminOrUserAuthMiddleware for proxy reachability, PermissionAdmin
// enforced in-handler.
func TestAdoptionReportAdminGate(t *testing.T) {
	t.Parallel()

	h, store := setupTest(t)

	seedOpsUser(t, store, uuid.New(), "adopt-admin", "admin", "adopt-admin-token")
	seedOpsUser(t, store, uuid.New(), "adopt-client", "client", "adopt-client-token")

	gated := asSeededSession(h.AdminOrUserAuthMiddleware(http.HandlerFunc(h.GetAdoptionReport)))

	cases := []struct {
		name   string
		header func(*http.Request)
		want   int
	}{
		{name: "no auth → 401", header: func(*http.Request) {}, want: http.StatusUnauthorized},
		{
			name:   "non-admin member → 403",
			header: func(r *http.Request) { r.Header.Set("Authorization", "Bearer adopt-client-token") },
			want:   http.StatusForbidden,
		},
		{
			name:   "admin-role user → 200",
			header: func(r *http.Request) { r.Header.Set("Authorization", "Bearer adopt-admin-token") },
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
			req := httptest.NewRequest("GET", "/admin/usage/adoption", nil)
			tc.header(req)
			w := httptest.NewRecorder()
			gated.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("GET /admin/usage/adoption: got %d, want %d (body: %s)", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

// TestAdoptionReportParamValidation covers the query-param contract: the two
// timestamp formats, from<to, the defaults, and the 366-day clamp — the
// /admin/usage rules verbatim (there is no group_by here; the grouping is
// fixed at user × day).
func TestAdoptionReportParamValidation(t *testing.T) {
	t.Parallel()

	h, _ := setupTest(t)

	do := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/admin/usage/adoption"+query, nil)
		req.Header.Set("X-API-Key", "admin-key")
		w := httptest.NewRecorder()
		h.GetAdoptionReport(w, req)
		return w
	}

	bad := []struct{ name, query string }{
		{"bad from", "?from=yesterday"},
		{"bad to", "?to=2026-13-99"},
		{"from equals to", "?from=2026-06-01&to=2026-06-01"},
		{"from after to", "?from=2026-06-02&to=2026-06-01"},
		{"unknown format", "?format=xlsx"},
	}
	for _, tc := range bad {
		t.Run(tc.name+" → 400", func(t *testing.T) {
			if w := do(tc.query); w.Code != http.StatusBadRequest {
				t.Fatalf("got %d, want 400 (body: %s)", w.Code, w.Body.String())
			}
		})
	}

	t.Run("defaults → trailing 30 days, prev window immediately before", func(t *testing.T) {
		w := do("")
		if w.Code != http.StatusOK {
			t.Fatalf("got %d, want 200 (body: %s)", w.Code, w.Body.String())
		}
		var rep models.AdoptionReport
		if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got := rep.To.Sub(rep.From); got != 30*24*time.Hour {
			t.Errorf("default window = %v, want 720h", got)
		}
		if got := rep.From.Sub(rep.PrevFrom); got != 30*24*time.Hour {
			t.Errorf("prev window = %v, want 720h", got)
		}
		// The chat seam not wired → no chat source, and the report says so;
		// the seat roster is the identity table itself (#2049 M4), always read.
		if strings.Join(rep.Sources, ",") != "tasks,accounts" {
			t.Errorf("sources = %v, want [tasks accounts]", rep.Sources)
		}
		if rep.Note == "" || !strings.Contains(rep.Note, "adoption signal") {
			t.Errorf("honest-scope note missing or incomplete: %q", rep.Note)
		}
		// The day axis spans the window even with no activity at all.
		if len(rep.Days) < 30 || len(rep.Days) > 31 {
			t.Errorf("day axis = %d entries, want 30-31", len(rep.Days))
		}
	})

	t.Run("window clamped to 366 days", func(t *testing.T) {
		w := do("?from=2020-01-01&to=2026-06-01T00:00:00Z")
		if w.Code != http.StatusOK {
			t.Fatalf("got %d, want 200 (body: %s)", w.Code, w.Body.String())
		}
		var rep models.AdoptionReport
		if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got := rep.To.Sub(rep.From); got != usageMaxWindow {
			t.Errorf("clamped window = %v, want %v", got, usageMaxWindow)
		}
		if got := len(rep.Days); got != 366 {
			t.Errorf("day axis = %d entries, want 366", got)
		}
	})
}

// TestAdoptionReportMergesSources exercises the full merge: task metering from
// the sched DB, chat metering + the account roster through their seams,
// per-user daily series, previous-window comparators, and the inactive-seat
// roster.
func TestAdoptionReportMergesSources(t *testing.T) {
	t.Parallel()

	h, store := setupTest(t)
	ctx := context.Background()

	// Fixed window: June 2026 (30 days), prev window = May 3 – June 1.
	const query = "?from=2026-06-01&to=2026-07-01"

	// Task side: alice runs one iteration on June 2 — $2, 200/20 tokens.
	// The seat roster is the identity table itself (#2049 M4): the three
	// actives-or-formers plus dave, who has never used it.
	alice := uuid.New()
	for _, seat := range []struct {
		id      uuid.UUID
		email   string
		created time.Time
	}{
		{alice, "alice@example.com", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		{uuid.New(), "bob@example.com", time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)},
		{uuid.New(), "carol@example.com", time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)},
		{uuid.New(), "dave@example.com", time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)},
	} {
		seedOpsUser(t, store, seat.id, seat.email, "client", "")
		if _, err := store.DB().Conn().ExecContext(ctx, `UPDATE core.users SET created_at = $2 WHERE email = $1`, seat.email, seat.created.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	task := &models.Task{ID: uuid.New(), Prompt: "t", Status: models.TaskStatusSuccess, CreatedAt: time.Now().UTC(), CreatedBy: &alice}
	if err := store.DB().AddTask(ctx, task); err != nil {
		t.Fatalf("AddTask: %v", err)
	}
	it := &models.TaskIteration{ID: uuid.New(), TaskID: task.ID, IterationNumber: 1, StartedAt: time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC), CostUSD: 2.0, PromptTokens: 200, CompletionTokens: 20, Status: "completed"}
	if err := store.DB().AddTaskIteration(ctx, it); err != nil {
		t.Fatalf("AddTaskIteration: %v", err)
	}

	// Chat side: alice chats June 1 + June 2, bob chats June 3 only. In the
	// previous window alice and carol were active (carol has since churned).
	h.SetChatUserDayUsageProvider(func(_ context.Context, from, _ time.Time) ([]models.UserDayUsage, error) {
		if from.Format("2006-01-02") == "2026-06-01" {
			return []models.UserDayUsage{
				{User: "alice@example.com", Day: "2026-06-01", CostUSD: 1.0, PromptTokens: 100, CompletionTokens: 10, CachedTokens: 5, Units: 1},
				{User: "alice@example.com", Day: "2026-06-02", CostUSD: 0.5, PromptTokens: 50, CompletionTokens: 5, Units: 1},
				{User: "bob@example.com", Day: "2026-06-03", CostUSD: 4.0, PromptTokens: 400, CompletionTokens: 40, Units: 2},
			}, nil
		}
		return []models.UserDayUsage{
			{User: "alice@example.com", Day: "2026-05-10", CostUSD: 3.0, PromptTokens: 300, CompletionTokens: 30, Units: 2},
			{User: "carol@example.com", Day: "2026-05-12", CostUSD: 1.0, PromptTokens: 100, CompletionTokens: 10, Units: 1},
		}, nil
	})

	req := httptest.NewRequest("GET", "/admin/usage/adoption"+query, nil)
	req.Header.Set("X-API-Key", "admin-key")
	w := httptest.NewRecorder()
	h.GetAdoptionReport(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d (body: %s)", w.Code, w.Body.String())
	}
	var rep models.AdoptionReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if want := []string{"tasks", "chat", "accounts"}; strings.Join(rep.Sources, ",") != strings.Join(want, ",") {
		t.Errorf("sources = %v, want %v", rep.Sources, want)
	}
	if len(rep.Days) != 30 || rep.Days[0] != "2026-06-01" || rep.Days[29] != "2026-06-30" {
		t.Fatalf("day axis wrong: %d entries, first %q last %q", len(rep.Days), rep.Days[0], rep.Days[len(rep.Days)-1])
	}
	assertAdoptionUsers(t, &rep)
	assertAdoptionDailyAndTotals(t, &rep)

	// Inactive roster: carol (churned) and dave (never active), sorted.
	if len(rep.InactiveUsers) != 2 || rep.InactiveUsers[0].Email != "carol@example.com" || rep.InactiveUsers[1].Email != "dave@example.com" {
		t.Errorf("inactive roster wrong: %+v", rep.InactiveUsers)
	}
}

// assertAdoptionUsers checks the per-user rows of the merged fixture:
// token-first ordering, the task/chat splits, activity fields, the aligned
// daily series, and the previous-window comparators.
func assertAdoptionUsers(t *testing.T, rep *models.AdoptionReport) {
	t.Helper()
	// Leaderboard sorts token volume first: bob (440) before alice (385).
	if len(rep.Users) != 2 {
		t.Fatalf("want 2 user rows, got %+v", rep.Users)
	}
	if rep.Users[0].User != "bob@example.com" || rep.Users[1].User != "alice@example.com" {
		t.Fatalf("user order wrong: %s, %s", rep.Users[0].User, rep.Users[1].User)
	}

	a := rep.Users[1]
	if a.CostUSD != 3.5 || a.TaskCostUSD != 2.0 || a.ChatCostUSD != 1.5 {
		t.Errorf("alice cost split wrong: %+v", a)
	}
	if a.PromptTokens != 350 || a.CompletionTokens != 35 || a.CachedTokens != 5 {
		t.Errorf("alice token merge wrong: %+v", a)
	}
	if a.TaskIterations != 1 || a.ChatTurns != 2 {
		t.Errorf("alice unit counts wrong: %+v", a)
	}
	// Active June 1 (chat) and June 2 (chat + task) → 2 active days.
	if a.ActiveDays != 2 || a.LastActive != "2026-06-02" {
		t.Errorf("alice activity wrong: %+v", a)
	}
	// Daily series is index-aligned: June 1 = 110 chat tokens; June 2 = 55
	// chat + 220 task = 275; everything else 0.
	if len(a.DailyTokens) != 30 || a.DailyTokens[0] != 110 || a.DailyTokens[1] != 275 || a.DailyTokens[2] != 0 {
		t.Errorf("alice daily series wrong: %v", a.DailyTokens)
	}
	// Previous-window comparators.
	if a.PrevCostUSD != 3.0 || a.PrevTokens != 330 {
		t.Errorf("alice prev comparators wrong: %+v", a)
	}
	b := rep.Users[0]
	if b.PrevCostUSD != 0 || b.PrevTokens != 0 || b.ActiveDays != 1 || b.LastActive != "2026-06-03" {
		t.Errorf("bob row wrong: %+v", b)
	}
}

// assertAdoptionDailyAndTotals checks the daily trend rows and the report
// roll-up of the merged fixture.
func assertAdoptionDailyAndTotals(t *testing.T, rep *models.AdoptionReport) {
	t.Helper()
	// Daily trend: June 2 carries alice's chat + task activity.
	d2 := rep.Daily[1]
	if d2.Day != "2026-06-02" || d2.Tokens != 275 || d2.CostUSD != 2.5 || d2.Actions != 2 || d2.ActiveUsers != 1 {
		t.Errorf("June 2 daily trend wrong: %+v", d2)
	}
	d3 := rep.Daily[2]
	if d3.ActiveUsers != 1 || d3.Actions != 2 || d3.Tokens != 440 {
		t.Errorf("June 3 daily trend wrong: %+v", d3)
	}

	tot := rep.Totals
	if tot.ActiveUsers != 2 || tot.PrevActiveUsers != 2 || tot.NewActiveUsers != 1 {
		t.Errorf("headcounts wrong: %+v", tot)
	}
	if tot.RegisteredUsers != 4 {
		t.Errorf("registered = %d, want 4", tot.RegisteredUsers)
	}
	if tot.CostUSD != 7.5 || tot.Tokens != 825 || tot.PrevCostUSD != 4.0 || tot.PrevTokens != 440 {
		t.Errorf("totals wrong: %+v", tot)
	}
	if tot.ChatTurns != 4 || tot.TaskIterations != 1 || tot.CachedTokens != 5 {
		t.Errorf("unit totals wrong: %+v", tot)
	}
}

// TestAdoptionReportSeamFailures: a failing chat or roster seam is a 500 —
// never a silent under-count or a zero seat denominator.
func TestAdoptionReportSeamFailures(t *testing.T) {
	t.Parallel()

	h, _ := setupTest(t)

	do := func() int {
		req := httptest.NewRequest("GET", "/admin/usage/adoption", nil)
		req.Header.Set("X-API-Key", "admin-key")
		w := httptest.NewRecorder()
		h.GetAdoptionReport(w, req)
		return w.Code
	}

	t.Run("chat-side failure → 500, not a silent under-count", func(t *testing.T) {
		h.SetChatUserDayUsageProvider(func(context.Context, time.Time, time.Time) ([]models.UserDayUsage, error) {
			return nil, errors.New("chat store down")
		})
		if code := do(); code != http.StatusInternalServerError {
			t.Fatalf("got %d, want 500", code)
		}
	})

	t.Run("roster failure → 500, not a zero denominator", func(t *testing.T) {
		h.SetChatUserDayUsageProvider(nil)
		_ = h.storage.DB().Conn().Close()
		if code := do(); code != http.StatusInternalServerError {
			t.Fatalf("got %d, want 500", code)
		}
	})
}

// TestAdoptionUnattributedSpend: the empty user (spend with no account, such
// as a task created with an API key) is listed and totaled — spend never
// disappears — but never counts toward the adoption headcounts, the window's
// or a day's.
func TestAdoptionUnattributedSpend(t *testing.T) {
	t.Parallel()

	from := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC)
	rep := buildAdoptionReport(from, to, from.AddDate(0, 0, -7),
		[]models.UserDayUsage{
			{User: "", Day: "2026-06-02", CostUSD: 8.0, PromptTokens: 800, CompletionTokens: 80, Units: 1},
			{User: "alice@example.com", Day: "2026-06-02", CostUSD: 1.0, PromptTokens: 100, CompletionTokens: 10, Units: 1},
		},
		nil,
		[]models.UserDayUsage{{User: "", Day: "2026-05-28", CostUSD: 2.0, PromptTokens: 200, Units: 1}},
		nil, nil, nil, []string{"tasks"})

	if len(rep.Users) != 2 || rep.Users[0].User != "" {
		t.Fatalf("unattributed row missing or misplaced: %+v", rep.Users)
	}
	if rep.Totals.ActiveUsers != 1 || rep.Totals.PrevActiveUsers != 0 || rep.Totals.NewActiveUsers != 1 {
		t.Errorf("headcounts must exclude the unattributed bucket: %+v", rep.Totals)
	}
	if rep.Totals.CostUSD != 9.0 || rep.Totals.PrevCostUSD != 2.0 {
		t.Errorf("unattributed spend must still be totaled: %+v", rep.Totals)
	}
	// The day's headcount follows the same rule: alice alone, while the day's
	// tokens and cost carry both rows (#2105 QA).
	if d := rep.Daily[1]; d.Day != "2026-06-02" || d.ActiveUsers != 1 || d.Tokens != 990 || d.CostUSD != 9.0 {
		t.Errorf("June 2 must count alice only and total both rows: %+v", d)
	}
}

// TestAdoptionDailyActiveUsersCountsPeopleOnly pins the #2105 QA finding on
// Team Adoption's "Active users per day": a day whose only activity was
// background tasks created with an API key (no user, no chat) showed 1 active
// user, while the Active users tile rightly left that spend out. A day's
// headcount now counts people only, like the totals, and the day's tokens,
// cost and actions still carry the keyed tasks' spend.
func TestAdoptionDailyActiveUsersCountsPeopleOnly(t *testing.T) {
	t.Parallel()

	h, store := setupTest(t)
	ctx := context.Background()

	// Window June 1-7 2026; the previous window is May 25-31.
	const query = "?from=2026-06-01&to=2026-06-08"
	alice := uuid.New()
	seedOpsUser(t, store, alice, "alice@example.com", "client", "")
	seedOpsUser(t, store, uuid.New(), "bob@example.com", "client", "")

	keyID := "key_" + uuid.NewString()[:8]
	iteration := func(createdBy *uuid.UUID, createdByKey *string, at time.Time, cost float64, prompt, completion int64) {
		t.Helper()
		task := &models.Task{ID: uuid.New(), Prompt: "t", Status: models.TaskStatusSuccess, CreatedAt: at, CreatedBy: createdBy, CreatedByKeyID: createdByKey, Timezone: "UTC"}
		if err := store.DB().AddTask(ctx, task); err != nil {
			t.Fatalf("AddTask: %v", err)
		}
		it := &models.TaskIteration{ID: uuid.New(), TaskID: task.ID, IterationNumber: 1, StartedAt: at, CostUSD: cost, PromptTokens: prompt, CompletionTokens: completion, Status: "completed"}
		if err := store.DB().AddTaskIteration(ctx, it); err != nil {
			t.Fatalf("AddTaskIteration: %v", err)
		}
	}
	// June 2: two background tasks created with the API key, nothing else.
	iteration(nil, &keyID, time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC), 0.25, 300, 30)
	iteration(nil, &keyID, time.Date(2026, 6, 2, 15, 0, 0, 0, time.UTC), 0.5, 200, 20)
	// June 3: alice's own task beside another keyed one.
	iteration(&alice, nil, time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC), 1.0, 100, 10)
	iteration(nil, &keyID, time.Date(2026, 6, 3, 11, 0, 0, 0, time.UTC), 0.25, 100, 10)
	// The previous window: keyed spend only.
	iteration(nil, &keyID, time.Date(2026, 5, 30, 10, 0, 0, 0, time.UTC), 2.0, 400, 40)
	// Chat: alice on June 4 only.
	h.SetChatUserDayUsageProvider(func(_ context.Context, from, _ time.Time) ([]models.UserDayUsage, error) {
		if from.Format("2006-01-02") == "2026-06-01" {
			return []models.UserDayUsage{{User: "alice@example.com", Day: "2026-06-04", CostUSD: 0.5, PromptTokens: 50, CompletionTokens: 5, Units: 1}}, nil
		}
		return nil, nil
	})

	req := httptest.NewRequest("GET", "/admin/usage/adoption"+query, nil)
	req.Header.Set("X-API-Key", "admin-key")
	w := httptest.NewRecorder()
	h.GetAdoptionReport(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d (body: %s)", w.Code, w.Body.String())
	}
	var rep models.AdoptionReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(rep.Daily) != 7 {
		t.Fatalf("daily trend = %d days, want 7", len(rep.Daily))
	}
	assertPeopleOnlyDaily(t, &rep)
	assertPeopleOnlyTotals(t, &rep)
}

// assertPeopleOnlyDaily checks the daily trend of the API-key fixture: the
// keyed tasks' spend counts in each day's figures, never in its headcount.
func assertPeopleOnlyDaily(t *testing.T, rep *models.AdoptionReport) {
	t.Helper()
	// June 2: no person was active, but the keyed tasks' spend is the day's.
	if d := rep.Daily[1]; d.Day != "2026-06-02" || d.ActiveUsers != 0 || d.Tokens != 550 || d.CostUSD != 0.75 || d.Actions != 2 {
		t.Errorf("June 2 = %+v, want 0 active users with 550 tokens, 0.75 cost, 2 actions", d)
	}
	// June 3: alice, once, beside the keyed task; June 4: alice's chat.
	if d := rep.Daily[2]; d.Day != "2026-06-03" || d.ActiveUsers != 1 || d.Tokens != 220 || d.Actions != 2 {
		t.Errorf("June 3 = %+v, want 1 active user with 220 tokens, 2 actions", d)
	}
	if d := rep.Daily[3]; d.Day != "2026-06-04" || d.ActiveUsers != 1 {
		t.Errorf("June 4 = %+v, want 1 active user", d)
	}
	// No day counts more people than the whole window does.
	for _, d := range rep.Daily {
		if d.ActiveUsers > rep.Totals.ActiveUsers {
			t.Errorf("%s counts %d active users, more than the window's %d", d.Day, d.ActiveUsers, rep.Totals.ActiveUsers)
		}
	}
}

// assertPeopleOnlyTotals checks the roll-up of the API-key fixture: the keyed
// spend of either window is listed and totaled but is nobody.
func assertPeopleOnlyTotals(t *testing.T, rep *models.AdoptionReport) {
	t.Helper()
	// The headcounts: alice is the one active person (new: no previous
	// activity), the keyed spend of either window is nobody; bob is the one
	// seat not yet active.
	tot := rep.Totals
	if tot.ActiveUsers != 1 || tot.PrevActiveUsers != 0 || tot.NewActiveUsers != 1 || tot.RegisteredUsers != 2 {
		t.Errorf("headcounts = %+v, want 1 active, 0 previous, 1 new of 2 seats", tot)
	}
	if len(rep.InactiveUsers) != 1 || rep.InactiveUsers[0].Email != "bob@example.com" {
		t.Errorf("inactive roster = %+v, want bob only", rep.InactiveUsers)
	}
	// The keyed spend is still listed and totaled.
	if tot.Tokens != 825 || tot.CostUSD != 2.5 || tot.TaskIterations != 4 || tot.PrevTokens != 440 || tot.PrevCostUSD != 2.0 {
		t.Errorf("totals = %+v, want the keyed spend counted", tot)
	}
	var keyed *models.AdoptionUser
	for i := range rep.Users {
		if rep.Users[i].User == "" {
			keyed = &rep.Users[i]
		}
	}
	if keyed == nil || keyed.TaskIterations != 3 || keyed.PromptTokens+keyed.CompletionTokens != 660 || keyed.ActiveDays != 2 {
		t.Errorf("the keyed spend's row = %+v, want 3 iterations, 660 tokens on 2 days", keyed)
	}
}

// TestAdoptionReportCSVExport: ?format=csv returns a text/csv attachment with
// the per-user header row + a trailing TOTAL row.
func TestAdoptionReportCSVExport(t *testing.T) {
	t.Parallel()

	h, _ := setupTest(t)
	req := httptest.NewRequest("GET", "/admin/usage/adoption?format=csv", nil)
	req.Header.Set("X-API-Key", "admin-key")
	w := httptest.NewRecorder()
	h.GetAdoptionReport(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("csv: got %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	cd := w.Header().Get("Content-Disposition")
	if !strings.Contains(cd, "attachment; filename=") || !strings.Contains(cd, "fleet-adoption-") {
		t.Errorf("Content-Disposition = %q", cd)
	}
	body := w.Body.String()
	if !strings.HasPrefix(body, "user,tokens,") {
		t.Errorf("csv header = %q", strings.SplitN(body, "\n", 2)[0])
	}
	if !strings.Contains(body, "TOTAL") {
		t.Errorf("csv should end with a TOTAL row, got:\n%s", body)
	}

	// Named for its window (#2105 QA), like the usage CSV; `to` is exclusive.
	wr := httptest.NewRequest("GET", "/admin/usage/adoption?format=csv&from=2026-10-01&to=2026-11-01", nil)
	wr.Header.Set("X-API-Key", "admin-key")
	ww := httptest.NewRecorder()
	h.GetAdoptionReport(ww, wr)
	if ww.Code != http.StatusOK {
		t.Fatalf("windowed csv: got %d, want 200 (body: %s)", ww.Code, ww.Body.String())
	}
	if cd := ww.Header().Get("Content-Disposition"); !strings.Contains(cd, `filename="fleet-adoption-20261001-20261031.csv"`) {
		t.Errorf("Content-Disposition = %q, want the window 20261001-20261031", cd)
	}
}

// TestAdoptionMarksDeletedAccounts pins the #2105 QA finding on the adoption
// leaderboard: a deleted account's task spend showed as a bare UUID and its
// chat spend under its email, both looking like live accounts. A user that is
// not among the seats (every account) is now marked, in the JSON and in the
// CSV's trailing label column: "(deleted account)" with principal_deleted for
// an account id and for an email the key store recorded a deletion under,
// "(no account)" with principal_missing for an email nothing says was ever an
// account (a webhook trigger's notify_user).
func TestAdoptionMarksDeletedAccounts(t *testing.T) {
	t.Parallel()

	from := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC)
	daveID := uuid.NewString()
	seats := []models.AdoptionSeat{{Email: "alice@example.com", CreatedAt: from.AddDate(0, -1, 0)}}
	rep := buildAdoptionReport(from, to, from.AddDate(0, 0, -7),
		[]models.UserDayUsage{
			{User: "", Day: "2026-06-02", PromptTokens: 50, Units: 1},
			{User: "alice@example.com", Day: "2026-06-02", PromptTokens: 100, Units: 1},
			{User: daveID, Day: "2026-06-03", PromptTokens: 200, Units: 1},
		},
		[]models.UserDayUsage{
			{User: "dave@example.com", Day: "2026-06-03", PromptTokens: 300, Units: 1},
			{User: "Hook@Example.com", Day: "2026-06-04", PromptTokens: 400, Units: 1},
		},
		nil, nil, seats, map[string]bool{"dave@example.com": true}, []string{"tasks", "chat", "accounts"})

	type named struct {
		label            string
		deleted, missing bool
	}
	got := map[string]named{}
	for _, u := range rep.Users {
		got[u.User] = named{u.Label, u.PrincipalDeleted, u.PrincipalMissing}
	}
	want := map[string]named{
		"":                  {"", false, false},
		"alice@example.com": {"", false, false},
		daveID:              {"(deleted account)", true, false},
		"dave@example.com":  {"(deleted account)", true, false},
		"hook@example.com":  {"(no account)", false, true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("labels = %+v, want %+v", got, want)
	}

	w := httptest.NewRecorder()
	writeAdoptionCSV(w, rep)
	lines := strings.Split(strings.TrimSpace(w.Body.String()), "\n")
	if !strings.HasSuffix(lines[0], ",prev_cost_usd,label") {
		t.Errorf("csv header = %q, want the label column last", lines[0])
	}
	for prefix, label := range map[string]string{
		daveID + ",":        "(deleted account)",
		"dave@example.com,": "(deleted account)",
		"hook@example.com,": "(no account)",
	} {
		found := false
		for _, l := range lines[1:] {
			if strings.HasPrefix(l, prefix) {
				found = true
				if !strings.HasSuffix(l, ","+label) {
					t.Errorf("csv row %q should end with the label %q", l, label)
				}
			}
		}
		if !found {
			t.Errorf("csv has no row for %q:\n%s", prefix, w.Body.String())
		}
	}
}

// TestAdoptionDeletedAccountIsNotAPerson pins the #2105 QA decision on a
// deleted account in Team Adoption: its task spend (under the account id) and
// its chat spend (under its email) are two rows, and each counted as an
// active user — one former person counted twice, as a seat it no longer
// holds, so the adoption rate could pass 100%. Its rows stay listed, marked
// and totaled, but it is never a person in any headcount: a day's, the
// window's, the previous window's or the new users'.
func TestAdoptionDeletedAccountIsNotAPerson(t *testing.T) {
	t.Parallel()

	h, store := setupTest(t)
	ctx := context.Background()

	// Window June 1-7 2026; the previous window is May 25-31.
	const query = "?from=2026-06-01&to=2026-06-08"
	alice, dave := uuid.New(), uuid.New()
	seedOpsUser(t, store, alice, "alice@example.com", "client", "")
	seedOpsUser(t, store, uuid.New(), "bob@example.com", "client", "")
	seedOpsUser(t, store, dave, "dave@example.com", "client", "")

	iteration := func(createdBy uuid.UUID, at time.Time, cost float64, prompt, completion int64) {
		t.Helper()
		task := &models.Task{ID: uuid.New(), Prompt: "t", Status: models.TaskStatusSuccess, CreatedAt: at, CreatedBy: &createdBy, Timezone: "UTC"}
		if err := store.DB().AddTask(ctx, task); err != nil {
			t.Fatalf("AddTask: %v", err)
		}
		it := &models.TaskIteration{ID: uuid.New(), TaskID: task.ID, IterationNumber: 1, StartedAt: at, CostUSD: cost, PromptTokens: prompt, CompletionTokens: completion, Status: "completed"}
		if err := store.DB().AddTaskIteration(ctx, it); err != nil {
			t.Fatalf("AddTaskIteration: %v", err)
		}
	}
	// June 2: dave and alice each run a task.
	iteration(dave, time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC), 1.0, 100, 10)
	iteration(alice, time.Date(2026, 6, 2, 10, 0, 0, 0, time.UTC), 1.0, 100, 10)
	// Chat: dave on June 2 and 3, alice on June 3, bob on June 4. In the
	// previous window dave and alice chatted, so neither is new; dave's
	// task row has no previous activity under the account id.
	h.SetChatUserDayUsageProvider(func(_ context.Context, from, _ time.Time) ([]models.UserDayUsage, error) {
		if from.Format("2006-01-02") == "2026-06-01" {
			return []models.UserDayUsage{
				{User: "dave@example.com", Day: "2026-06-02", CostUSD: 0.5, PromptTokens: 50, CompletionTokens: 5, Units: 1},
				{User: "dave@example.com", Day: "2026-06-03", CostUSD: 0.5, PromptTokens: 50, CompletionTokens: 5, Units: 1},
				{User: "alice@example.com", Day: "2026-06-03", CostUSD: 0.5, PromptTokens: 50, CompletionTokens: 5, Units: 1},
				{User: "bob@example.com", Day: "2026-06-04", CostUSD: 0.5, PromptTokens: 50, CompletionTokens: 5, Units: 1},
			}, nil
		}
		return []models.UserDayUsage{
			{User: "dave@example.com", Day: "2026-05-29", CostUSD: 1.0, PromptTokens: 100, CompletionTokens: 10, Units: 1},
			{User: "alice@example.com", Day: "2026-05-27", CostUSD: 1.0, PromptTokens: 100, CompletionTokens: 10, Units: 1},
		}, nil
	})
	// Delete dave's account the way production does: accountdelete records
	// the address in the key store, then the account row leaves core.users.
	// The spend stays.
	if _, err := h.apiKeys.BindUnboundUserKeys(ctx, "dave@example.com", dave.String()); err != nil {
		t.Fatalf("record the deletion: %v", err)
	}
	if _, err := store.DB().Conn().ExecContext(ctx, `DELETE FROM core.users WHERE id = $1`, dave); err != nil {
		t.Fatalf("delete account: %v", err)
	}

	req := httptest.NewRequest("GET", "/admin/usage/adoption"+query, nil)
	req.Header.Set("X-API-Key", "admin-key")
	w := httptest.NewRecorder()
	h.GetAdoptionReport(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d (body: %s)", w.Code, w.Body.String())
	}
	var rep models.AdoptionReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(rep.Daily) != 7 {
		t.Fatalf("daily trend = %d days, want 7", len(rep.Daily))
	}
	assertDeletedAccountRows(t, &rep, dave.String())
	assertDeletedAccountHeadcounts(t, &rep)
}

// TestAdoptionAddressWithNoAccountIsNotADeletedAccount pins the #2105 QA
// finding made while fixing the deleted-account headcounts: chat spend under
// an address that never had an account — a webhook trigger's notify_user
// naming an outside address — was marked "(deleted account)", though nobody
// deleted anything. Only an address the key store recorded an account
// deletion under is a deleted account; any other address no account has is
// "(no account)" with principal_missing, in the JSON and the CSV. Neither
// counts as a person.
func TestAdoptionAddressWithNoAccountIsNotADeletedAccount(t *testing.T) {
	t.Parallel()

	h, store := setupTest(t)
	ctx := context.Background()
	alice, dave := uuid.New(), uuid.New()
	seedOpsUser(t, store, alice, "alice@example.com", "client", "")
	seedOpsUser(t, store, dave, "dave@example.com", "client", "")
	h.SetChatUserDayUsageProvider(func(_ context.Context, from, _ time.Time) ([]models.UserDayUsage, error) {
		if from.Format("2006-01-02") != "2026-06-01" {
			return nil, nil
		}
		return []models.UserDayUsage{
			{User: "alice@example.com", Day: "2026-06-02", PromptTokens: 100, Units: 1},
			{User: "dave@example.com", Day: "2026-06-02", PromptTokens: 100, Units: 1},
			{User: "Hook@Example.com", Day: "2026-06-03", PromptTokens: 100, Units: 1},
		}, nil
	})
	if _, err := h.apiKeys.BindUnboundUserKeys(ctx, "dave@example.com", dave.String()); err != nil {
		t.Fatalf("record the deletion: %v", err)
	}
	if _, err := store.DB().Conn().ExecContext(ctx, `DELETE FROM core.users WHERE id = $1`, dave); err != nil {
		t.Fatalf("delete account: %v", err)
	}

	get := func(format string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", "/admin/usage/adoption?from=2026-06-01&to=2026-06-08"+format, nil)
		req.Header.Set("X-API-Key", "admin-key")
		w := httptest.NewRecorder()
		h.GetAdoptionReport(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("got %d (body: %s)", w.Code, w.Body.String())
		}
		return w
	}
	// Decoded into the wire names, so the test reads what any API client
	// reads.
	type mark struct {
		Label            string `json:"label"`
		PrincipalDeleted bool   `json:"principal_deleted"`
		PrincipalMissing bool   `json:"principal_missing"`
	}
	var rep struct {
		Users []struct {
			User string `json:"user"`
			mark
		} `json:"users"`
		Totals struct {
			ActiveUsers int64 `json:"active_users"`
		} `json:"totals"`
	}
	if err := json.Unmarshal(get("").Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got := map[string]mark{}
	for _, u := range rep.Users {
		got[u.User] = u.mark
	}
	want := map[string]mark{
		"alice@example.com": {},
		"dave@example.com":  {"(deleted account)", true, false},
		"hook@example.com":  {"(no account)", false, true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rows = %+v, want %+v", got, want)
	}
	if rep.Totals.ActiveUsers != 1 {
		t.Errorf("active users = %d, want alice alone", rep.Totals.ActiveUsers)
	}
	body := get("&format=csv").Body.String()
	for _, line := range []string{"dave@example.com,", "hook@example.com,"} {
		label := want[strings.TrimSuffix(line, ",")].Label
		found := false
		for _, l := range strings.Split(body, "\n") {
			if strings.HasPrefix(l, line) {
				found = true
				if !strings.HasSuffix(l, ","+label) {
					t.Errorf("csv row %q should end with %q", l, label)
				}
			}
		}
		if !found {
			t.Errorf("csv has no row for %q:\n%s", line, body)
		}
	}
}

// assertDeletedAccountRows checks that the deleted account's two rows are
// still listed and marked, and that its spend is in every day's figures and
// in the totals.
func assertDeletedAccountRows(t *testing.T, rep *models.AdoptionReport, daveID string) {
	t.Helper()
	got := map[string]models.AdoptionUser{}
	for _, u := range rep.Users {
		got[u.User] = u
	}
	for key, tokens := range map[string]int64{daveID: 110, "dave@example.com": 110} {
		u, ok := got[key]
		if !ok || !u.PrincipalDeleted || u.Label != "(deleted account)" || u.PromptTokens+u.CompletionTokens != tokens {
			t.Errorf("deleted account row %q = %+v (listed %v), want marked with %d tokens", key, u, ok, tokens)
		}
	}
	// June 2: dave's task and chat beside alice's task, all in the figures.
	if d := rep.Daily[1]; d.Day != "2026-06-02" || d.Tokens != 275 || d.CostUSD != 2.5 || d.Actions != 3 {
		t.Errorf("June 2 = %+v, want 275 tokens, 2.5 cost, 3 actions", d)
	}
	tot := rep.Totals
	if tot.Tokens != 440 || tot.CostUSD != 4.0 || tot.TaskIterations != 2 || tot.ChatTurns != 4 || tot.PrevTokens != 220 || tot.PrevCostUSD != 2.0 {
		t.Errorf("totals = %+v, want the deleted account's spend counted", tot)
	}
}

// assertDeletedAccountHeadcounts checks that no headcount counts the deleted
// account: alice and bob are the two people, both seats, both active.
func assertDeletedAccountHeadcounts(t *testing.T, rep *models.AdoptionReport) {
	t.Helper()
	for i, want := range []int64{0, 1, 1, 1, 0, 0, 0} {
		if d := rep.Daily[i]; d.ActiveUsers != want {
			t.Errorf("%s counts %d active users, want %d (alice, alice, bob on June 2-4)", d.Day, d.ActiveUsers, want)
		}
	}
	tot := rep.Totals
	// alice was active before (chat in May) and bob is new; dave was active in
	// both windows but is no longer anyone.
	if tot.ActiveUsers != 2 || tot.PrevActiveUsers != 1 || tot.NewActiveUsers != 1 || tot.RegisteredUsers != 2 {
		t.Errorf("headcounts = %+v, want 2 active, 1 previous, 1 new of 2 seats", tot)
	}
	// The tab's adoption rate is active users over seats: 2 of 2, never more.
	if tot.ActiveUsers > tot.RegisteredUsers {
		t.Errorf("%d active users of %d seats: the adoption rate passes 100%%", tot.ActiveUsers, tot.RegisteredUsers)
	}
	if len(rep.InactiveUsers) != 0 {
		t.Errorf("inactive roster = %+v, want none: both seats were active", rep.InactiveUsers)
	}
}

// TestAdoptionPerson pins the one rule every adoption headcount asks: a key
// is a person only if it names a live account. With the roster that is
// exactly a key among the seats (in any letter case), so neither a deleted
// account nor an address that never had one counts; without it only an
// account id is known not to be a live account, so an email still counts.
func TestAdoptionPerson(t *testing.T) {
	t.Parallel()

	deleted := map[string]bool{"dave@example.com": true}
	roster := accountRoster{emails: map[string]bool{"alice@example.com": true}, deleted: deleted}
	noRoster := accountRoster{deleted: deleted}
	id := uuid.NewString()
	cases := []struct {
		name   string
		user   string
		roster accountRoster
		want   bool
	}{
		{"spend with no account", "", roster, false},
		{"spend with no account, no roster", "", noRoster, false},
		{"a seat", "alice@example.com", roster, true},
		{"a seat in another letter case", "Alice@Example.com", roster, true},
		{"a deleted account's email", "dave@example.com", roster, false},
		{"an address that never had an account", "hook@example.com", roster, false},
		{"a deleted account's id", id, roster, false},
		{"a deleted account's id, no roster", id, noRoster, false},
		{"an email, no roster", "dave@example.com", noRoster, true},
		{"another email, no roster", "hook@example.com", noRoster, true},
	}
	for _, tc := range cases {
		if got := adoptionPerson(tc.user, tc.roster); got != tc.want {
			t.Errorf("%s: adoptionPerson(%q) = %v, want %v", tc.name, tc.user, got, tc.want)
		}
	}
}

// TestAdoptionRecreatedAccount pins what the keying means for an account
// deleted and made again with the same email: the old account's tasks stay
// under its old id, a deleted account's row that is nobody, while its chats,
// keyed by email, are the new account's and count as that one person.
func TestAdoptionRecreatedAccount(t *testing.T) {
	t.Parallel()

	from := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC)
	oldID := uuid.NewString()
	seats := []models.AdoptionSeat{{Email: "erin@example.com", CreatedAt: from.AddDate(0, 0, 3)}}
	rep := buildAdoptionReport(from, to, from.AddDate(0, 0, -7),
		[]models.UserDayUsage{{User: oldID, Day: "2026-06-02", PromptTokens: 100, Units: 1}},
		[]models.UserDayUsage{
			{User: "erin@example.com", Day: "2026-06-02", PromptTokens: 50, Units: 1},
			{User: "erin@example.com", Day: "2026-06-05", PromptTokens: 50, Units: 1},
		},
		nil, nil, seats, nil, []string{"tasks", "chat", "accounts"})

	deleted := map[string]bool{}
	for _, u := range rep.Users {
		deleted[u.User] = u.PrincipalDeleted
	}
	if !reflect.DeepEqual(deleted, map[string]bool{oldID: true, "erin@example.com": false}) {
		t.Errorf("rows = %+v, want the old id marked and the email not", deleted)
	}
	if d := rep.Daily[1]; d.ActiveUsers != 1 || d.Tokens != 150 {
		t.Errorf("June 2 = %+v, want erin once with both rows' 150 tokens", d)
	}
	if rep.Totals.ActiveUsers != 1 || rep.Totals.RegisteredUsers != 1 || len(rep.InactiveUsers) != 0 {
		t.Errorf("totals = %+v, inactive %+v: want erin, the one seat, active", rep.Totals, rep.InactiveUsers)
	}
}

// TestAdoptionMergesEmailCase pins that one person is one row, one headcount
// and one seat whatever capitals a meter stored the email in: a webhook
// trigger's chat turns carry its notify_user as the bundle writes it, beside
// the account's own lower-case email.
func TestAdoptionMergesEmailCase(t *testing.T) {
	t.Parallel()

	from := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC)
	seats := []models.AdoptionSeat{
		{Email: "alice@example.com", CreatedAt: from.AddDate(0, -1, 0)},
		{Email: "bob@example.com", CreatedAt: from.AddDate(0, -1, 0)},
	}
	rep := buildAdoptionReport(from, to, from.AddDate(0, 0, -7),
		[]models.UserDayUsage{{User: "alice@example.com", Day: "2026-06-02", PromptTokens: 100, Units: 1}},
		[]models.UserDayUsage{
			{User: "Alice@Example.com", Day: "2026-06-02", PromptTokens: 50, Units: 1},
			{User: "Bob@Example.com", Day: "2026-06-03", PromptTokens: 50, Units: 1},
		},
		nil,
		[]models.UserDayUsage{{User: "BOB@example.com", Day: "2026-05-30", PromptTokens: 10, Units: 1}},
		seats, nil, []string{"tasks", "chat", "accounts"})

	if len(rep.Users) != 2 || rep.Users[0].User != "alice@example.com" || rep.Users[0].PromptTokens != 150 || rep.Users[0].PrincipalDeleted {
		t.Fatalf("rows = %+v, want alice's two rows merged into one live account row", rep.Users)
	}
	// A row only a meter with capitals fed is shown under the account's email.
	if rep.Users[1].User != "bob@example.com" || rep.Users[1].PrincipalDeleted {
		t.Errorf("bob's row = %+v, want it under bob@example.com, a live account", rep.Users[1])
	}
	if d := rep.Daily[1]; d.ActiveUsers != 1 {
		t.Errorf("June 2 = %+v, want alice once", d)
	}
	tot := rep.Totals
	if tot.ActiveUsers != 2 || tot.RegisteredUsers != 2 || tot.PrevActiveUsers != 1 || tot.NewActiveUsers != 1 {
		t.Errorf("headcounts = %+v, want 2 of 2 seats active, bob from before, alice new", tot)
	}
	if len(rep.InactiveUsers) != 0 {
		t.Errorf("inactive roster = %+v, want none: both seats were active", rep.InactiveUsers)
	}
}
