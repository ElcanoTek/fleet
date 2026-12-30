package budget

// Budgets whose hard limit stops everything (docs/BUDGETS.md), against the
// fake Store: which budgets each check reads, who is told and how often, and
// what the budgets page is given.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/notify"
	"github.com/ElcanoTek/fleet/internal/sched/models"
)

const stopsUser = "alice@example.com"

func stopsBudget(stops, window string, hard float64) models.Budget {
	return models.Budget{ID: uuid.New(), Scope: models.BudgetScopeUser, PrincipalID: stopsUser, Window: window, HardUSD: f64(hard), Stops: stops}
}

func mustExceed(t *testing.T, err error) *ExceededError {
	t.Helper()
	var x *ExceededError
	if !errors.As(err, &x) {
		t.Fatalf("got %v, want an ExceededError", err)
	}
	return x
}

// A "new tasks" budget refuses creating tasks and nothing else; an
// "everything" budget refuses both. Nobody else is affected by either.
func TestCheckStart_OnlyBudgetsThatStopEverything(t *testing.T) {
	ctx := context.Background()
	me := models.BudgetPrincipals{User: stopsUser}
	spent := []models.UsageBucket{taskSpend(stopsUser, 5, 0)}

	narrow := &fakeStore{budgets: []models.Budget{stopsBudget(models.BudgetStopsNewTasks, models.BudgetWindowDay, 5)}, taskUsage: spent}
	e := New(Config{Store: narrow, SyncNotify: true})
	if err := e.CheckStart(ctx, me); err != nil {
		t.Errorf("a new-tasks budget held a chat message: %v", err)
	}
	if err := e.CheckUnattended(ctx, me); err != nil {
		t.Errorf("a new-tasks budget held a slot: %v", err)
	}
	if narrow.usageCalls != 0 {
		t.Errorf("a budget that cannot answer was still summed (%d reads)", narrow.usageCalls)
	}
	mustExceed(t, e.CheckCreate(ctx, me))

	e = New(Config{Store: &fakeStore{budgets: []models.Budget{stopsBudget(models.BudgetStopsEverything, models.BudgetWindowDay, 5)}, taskUsage: spent}, SyncNotify: true})
	for name, check := range map[string]func(context.Context, models.BudgetPrincipals) error{
		"create": e.CheckCreate, "start": e.CheckStart, "unattended": e.CheckUnattended,
	} {
		mustExceed(t, check(ctx, me))
		if err := check(ctx, models.BudgetPrincipals{User: "bob@example.com"}); err != nil {
			t.Errorf("%s: another person was refused: %v", name, err)
		}
	}
}

// Of several exhausted budgets the answer is the one that opens last, so
// "opens again at" is a time at which trying again can work.
func TestCheck_AnswersWithTheBudgetThatOpensLast(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	month := stopsBudget(models.BudgetStopsEverything, models.BudgetWindowMonth, 5)
	for _, budgets := range [][]models.Budget{
		{stopsBudget(models.BudgetStopsEverything, models.BudgetWindowDay, 1), month},
		{month, stopsBudget(models.BudgetStopsEverything, models.BudgetWindowDay, 1)},
	} {
		e := New(Config{Store: &fakeStore{budgets: budgets, taskUsage: []models.UsageBucket{taskSpend(stopsUser, 9, 0)}}, Now: func() time.Time { return now }})
		x := mustExceed(t, e.CheckStart(context.Background(), models.BudgetPrincipals{User: stopsUser}))
		if want := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC); !x.WindowEnd.Equal(want) || x.RetryAfter != want.Sub(now) {
			t.Errorf("opens at %v (in %v), want %v", x.WindowEnd, x.RetryAfter, want)
		}
	}
}

// Work nobody watches being held tells the budget's person once per window,
// however many slots it holds. A person who sees their own message refused is
// not told a second way.
func TestCheckUnattended_TellsThePersonOncePerWindow(t *testing.T) {
	now := time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC)
	notifier := &fakeNotifier{}
	var told []*ExceededError
	e := New(Config{
		Store:      &fakeStore{budgets: []models.Budget{stopsBudget(models.BudgetStopsEverything, models.BudgetWindowDay, 5)}, taskUsage: []models.UsageBucket{taskSpend(stopsUser, 6, 0)}},
		Notifier:   notifier,
		TellPerson: func(_ context.Context, x *ExceededError) { told = append(told, x) },
		SyncNotify: true, Now: func() time.Time { return now },
	})
	me := models.BudgetPrincipals{User: stopsUser}

	mustExceed(t, e.CheckStart(context.Background(), me))
	if len(notifier.events)+len(told) != 0 {
		t.Fatalf("an answered refusal also sent %d notifications and %d emails", len(notifier.events), len(told))
	}
	for range 4 {
		mustExceed(t, e.CheckUnattended(context.Background(), me))
	}
	if len(notifier.events) != 1 || len(told) != 1 {
		t.Fatalf("4 held slots sent %d notifications and %d emails, want 1 and 1", len(notifier.events), len(told))
	}
	ev := notifier.events[0]
	if ev.Kind != notify.KindBudgetLimit || ev.Audience != stopsUser || !strings.HasPrefix(ev.Name, "Budget limit reached: ") {
		t.Errorf("unexpected event: %+v", ev)
	}
	if !strings.Contains(ev.Message, "2026-07-03 00:00 UTC") {
		t.Errorf("the message does not say when it opens: %q", ev.Message)
	}

	now = now.AddDate(0, 0, 1)
	mustExceed(t, e.CheckUnattended(context.Background(), me))
	if len(notifier.events) != 2 || len(told) != 2 {
		t.Errorf("the next window sent %d notifications and %d emails in all, want 2 and 2", len(notifier.events), len(told))
	}
}

// Spend that cannot be read is not an open budget, for either half.
func TestCheckStart_UnreadableSpendIsAnError(t *testing.T) {
	b := []models.Budget{stopsBudget(models.BudgetStopsEverything, models.BudgetWindowDay, 5)}
	down := errors.New("down")
	for name, e := range map[string]*Enforcer{
		"tasks": New(Config{Store: &fakeStore{budgets: b, spendErr: down}}),
		"chat": New(Config{Store: &fakeStore{budgets: b}, ChatSpend: func(context.Context, time.Time, time.Time, string) (float64, int64, error) {
			return 0, 0, down
		}}),
	} {
		err := e.CheckStart(context.Background(), models.BudgetPrincipals{User: stopsUser})
		var x *ExceededError
		if err == nil || errors.As(err, &x) {
			t.Errorf("%s: got %v, want a plain error", name, err)
		}
	}
}

// Without a budget a check is the one lookup: neither meter is read.
func TestCheckStart_NoBudgetReadsNoSpend(t *testing.T) {
	st := &fakeStore{}
	chat := 0
	e := New(Config{Store: st, ChatSpend: func(context.Context, time.Time, time.Time, string) (float64, int64, error) { chat++; return 0, 0, nil }})
	if err := e.CheckStart(context.Background(), models.BudgetPrincipals{User: stopsUser}); err != nil {
		t.Fatal(err)
	}
	if st.usageCalls != 0 || chat != 0 {
		t.Errorf("read the task meter %d and the chat meter %d times", st.usageCalls, chat)
	}
}

// The page says what is stopped only for a budget that stops it now.
func TestStatuses_HoldingOnlyForAnExhaustedEverythingBudget(t *testing.T) {
	open := stopsBudget(models.BudgetStopsEverything, models.BudgetWindowMonth, 50)
	st := &fakeStore{
		budgets: []models.Budget{
			stopsBudget(models.BudgetStopsEverything, models.BudgetWindowDay, 5),
			stopsBudget(models.BudgetStopsNewTasks, models.BudgetWindowDay, 5), open,
		},
		taskUsage: []models.UsageBucket{taskSpend(stopsUser, 6, 0)},
		held:      3,
	}
	now := time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC)
	var asked time.Time
	e := New(Config{Store: st, Now: func() time.Time { return now },
		ChatHolding: func(_ context.Context, _ string, opens time.Time) (int, int, error) { asked = opens; return 2, 1, nil }})
	got, err := e.Statuses(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Counted up to the end of the day's window, for tasks as for chat.
	if end := time.Date(2026, 7, 3, 0, 0, 0, 0, time.UTC); !asked.Equal(end) || !st.heldUntil.Equal(end) {
		t.Errorf("counted work due before %v (chat) and %v (tasks), want %v", asked, st.heldUntil, end)
	}
	if h := got[0].Holding; !got[0].Exhausted || h == nil || *h != (models.BudgetHolding{QueuedMessages: 2, Patrols: 1, ScheduledTasks: 3}) {
		t.Errorf("exhausted everything budget: exhausted=%v holding=%+v", got[0].Exhausted, h)
	}
	if !got[1].Exhausted || got[1].Holding != nil {
		t.Errorf("a new-tasks budget holds nothing: %+v", got[1])
	}
	if got[2].Exhausted || got[2].Holding != nil {
		t.Errorf("an open budget is not exhausted: %+v", got[2])
	}
}

// A key's budget never stops chat or patrols, which run on a person's account
// and carry no key, so none of its messages say it does.
func TestMessages_AKeyBudgetNamesTheKeysWork(t *testing.T) {
	for _, tc := range []struct {
		scope       string
		says, never string
	}{
		{models.BudgetScopeUser, "new chat messages, patrols, scheduled runs and tasks", "this key"},
		{models.BudgetScopeKey, "new tasks, scheduled runs and triggers of this key", "chat messages, patrols"},
	} {
		b := models.Budget{ID: uuid.New(), Scope: tc.scope, PrincipalID: "p-1", Window: models.BudgetWindowDay,
			SoftUSD: f64(1), HardUSD: f64(5), Stops: models.BudgetStopsEverything}
		e := New(Config{Store: &fakeStore{}})
		for name, text := range map[string]string{
			"limit reached": StoppedMessage(&ExceededError{Budget: b}),
			"soft alert":    e.softAlertMessage(b, 2, 10),
		} {
			if text = strings.ToLower(text); !strings.Contains(text, tc.says) || strings.Contains(text, tc.never) {
				t.Errorf("%s budget, %s: %s", tc.scope, name, text)
			}
		}
	}
}

// A budget above a per-run ceiling applies at the ceiling, and every message
// that names a hard limit names that one: a person told "500" while their work
// stops at 50 would not know why.
func TestMessages_NameTheLimitThatApplies(t *testing.T) {
	now := time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC)
	tokens := int64(77777)
	b := models.Budget{ID: uuid.New(), Scope: models.BudgetScopeUser, PrincipalID: "alice@example.com", Window: models.BudgetWindowMonth,
		SoftUSD: f64(1), HardUSD: f64(500), HardTokens: &tokens, Stops: models.BudgetStopsEverything}
	notifier := &fakeNotifier{}
	store := &fakeStore{budgets: []models.Budget{b}, taskUsage: []models.UsageBucket{taskSpend("alice@example.com", 60, 9000)}}
	e := New(Config{Store: store, Notifier: notifier, SyncNotify: true, Now: func() time.Time { return now },
		Ceilings: func() (float64, int) { return 50, 8888 }})
	if c := e.Ceilings(); c.MaxCostUSD == nil || *c.MaxCostUSD != 50 || c.MaxTotalTokens == nil || *c.MaxTotalTokens != 8888 {
		t.Errorf("Ceilings() = %+v, want 50 and 8888", c)
	}

	err := e.CheckUnattended(context.Background(), models.BudgetPrincipals{User: "alice@example.com"})
	var x *ExceededError
	if !errors.As(err, &x) {
		t.Fatalf("want ExceededError at the ceiling, got %v", err)
	}
	if len(notifier.events) != 2 {
		t.Fatalf("%d messages, want the soft alert and the limit-reached one", len(notifier.events))
	}
	texts := map[string]string{"refusal": x.Error(), "skip reason": x.SkipReason(), "limit reached": notifier.events[1].Message, "soft alert": notifier.events[0].Message}
	for name, text := range texts {
		if strings.Contains(text, "500") || strings.Contains(text, "77777") {
			t.Errorf("%s names the saved limit: %s", name, text)
		}
	}
	for _, name := range []string{"refusal", "soft alert"} {
		if !strings.Contains(texts[name], "50.00") || !strings.Contains(texts[name], "8888") {
			t.Errorf("%s does not name the limit that applies: %s", name, texts[name])
		}
	}

	// No ceiling, no cap.
	if c := models.NewBudgetCeilings(0, 0); c.MaxCostUSD != nil || c.MaxTotalTokens != nil {
		t.Errorf("a ceiling that is off = %+v, want none", c)
	}
}
