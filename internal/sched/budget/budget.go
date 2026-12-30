// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

// Package budget enforces per-principal rolling budgets (#601 part 2,
// docs/BUDGETS.md).
//
// A budget ({scope: user|key, principal, window: day|week|month,
// soft/hard bounds in dollars AND tokens}) is evaluated by the ONE Enforcer
// every path shares, before the work starts:
//
//   - CheckCreate gates the creation of a task: POST /tasks, POST
//     /tasks/batch, the chat schedule_task approval seam. Every budget counts.
//   - CheckStart and CheckUnattended gate everything else that starts work: a
//     chat turn, a patrol or timer slot, the next run of a recurring task, a
//     run another run or an inbound event starts. Only a budget that stops
//     "everything" counts (models.BudgetStopsEverything).
//
// None of them ever looks at work already running: spend passes the limit by
// what is under way when it is reached.
//
// Governance invariants this package preserves:
//
//   - No second accounting path. The principal's current-window spend is
//     recomputed from the metering the governed core already persists — the
//     #601 part-1 usage read model (task_iterations via Store.TaskUsage, chat
//     turn_metrics via the ChatUsage seam). The budgets table stores only
//     configuration + the soft-alert dedup marker. Both meters outlive what
//     they describe: spend recorded for a task or a chat turn keeps counting
//     after the task or conversation is deleted or pruned by retention
//     (task_iterations carries its own creator/key attribution, migration
//     0210; turn_metrics its user, chat migration 038).
//   - Budgets only NARROW. The gate can only refuse work the global ceilings
//     would have allowed, never permit more: a budget's hard bounds are clamped
//     at check time against the LIVE global ceilings (Ceilings reads
//     FLEET_MAX_COST_USD / FLEET_MAX_TOTAL_TOKENS through the #286 hot-reload
//     accessors), so a budget row can never be more permissive than the
//     box-wide ceiling. The per-run enforcement inside agentcore is untouched.
//   - Nil/absent budget = today's behavior. With no budget rows matching the
//     principals (for CheckStart: none that stops everything) the gate
//     returns nil after one indexed SELECT; no
//     usage aggregation runs and nothing is refused.
//   - Exactly one soft alert per window crossing. The crossing marker is
//     persisted (budgets.soft_alert_window_start) and claimed with a
//     conditional UPDATE, so concurrent creates race to one alert and a
//     process restart cannot re-alert.
package budget

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/identity"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/notify"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// Store is the persistence surface the Enforcer needs, satisfied by
// *storage.Storage. Kept an interface so the enforcement logic is testable
// against a fake and the package stays free of a storage import.
type Store interface {
	// BudgetsFor returns the budgets matching a create's principals; empty
	// arguments match nothing.
	BudgetsFor(ctx context.Context, user, key string) ([]models.Budget, error)
	// ListBudgets returns every configured budget (for GET /admin/budgets).
	ListBudgets(ctx context.Context) ([]models.Budget, error)
	// TaskUsage is the part-1 aggregation over task_iterations (which keep
	// counting after their task is deleted), for the budgets page.
	TaskUsage(ctx context.Context, from, to time.Time, groupBy string) ([]models.UsageBucket, error)
	// MarkBudgetSoftAlert claims the once-per-window soft alert.
	MarkBudgetSoftAlert(ctx context.Context, id uuid.UUID, windowStart time.Time) (bool, error)
	// PrincipalTaskSpend is one principal's bucket of TaskUsage, read by
	// index: what a check uses.
	PrincipalTaskSpend(ctx context.Context, from, to time.Time, groupBy, principal string) (usd float64, tokens int64, err error)
	// MarkBudgetStopAlert claims the once-per-window limit-reached message.
	MarkBudgetStopAlert(ctx context.Context, id uuid.UUID, windowStart time.Time) (bool, error)
	// BudgetHeldTasks counts the scheduled tasks an exhausted budget holds:
	// those due before it opens.
	BudgetHeldTasks(ctx context.Context, scope, principalID string, opens time.Time) (int, error)
}

// ChatUsage aggregates the chat store's turn_metrics over [from, to) for one
// group_by value — the same seam shape as handlers.ChatUsageProvider, injected
// by cmd/fleet because the chat store is a separate database. nil = chat
// metering unavailable; budgets then bound task-side spend only (and the docs
// say so).
type ChatUsage func(ctx context.Context, from, to time.Time, groupBy string) ([]models.UsageBucket, error)

// ChatSpend is one account's bucket of ChatUsage(group_by=user), read by
// index: the chat half of a check on a user budget. Chat has no API-key
// dimension, so a key budget never asks it.
type ChatSpend func(ctx context.Context, from, to time.Time, user string) (usd float64, tokens int64, err error)

// ChatHolding counts what an exhausted "everything" budget holds in one
// account's chats until it opens: queued messages, and the active patrols and
// timers due before then.
type ChatHolding func(ctx context.Context, user string, opens time.Time) (queued, patrols int, err error)

// Notifier is the alert seam (email/webhook/Web Push fan-out today), satisfied
// by *notify.Notifier. A nil Notifier still claims the crossing marker — the
// "one alert per window" state must not depend on delivery being configured.
type Notifier interface {
	Notify(ctx context.Context, ev notify.Event) error
}

// Config wires an Enforcer.
type Config struct {
	Store     Store
	ChatUsage ChatUsage
	// ChatSpend must be wired wherever ChatUsage is: without it a check
	// aggregates every account's chat usage to read one.
	ChatSpend ChatSpend
	// ChatHolding fills the chat half of BudgetStatus.Holding; nil leaves it
	// zero.
	ChatHolding ChatHolding
	Notifier    Notifier
	// TellPerson sends a user budget's account its own email that the limit
	// was reached, once per window. The Notifier's channels reach the
	// deployment's list and the person's browser; nil sends no such email.
	TellPerson func(ctx context.Context, e *ExceededError)
	// Ceilings returns the LIVE global ceilings (FLEET_MAX_COST_USD,
	// FLEET_MAX_TOTAL_TOKENS) — cmd/fleet passes the #286 hot-reload accessors
	// so a reload is honored on the very next check. 0 = that ceiling is
	// disabled (no clamp). nil Ceilings = no clamp at all.
	Ceilings func() (maxCostUSD float64, maxTotalTokens int)
	// Now overrides the clock (tests: window rollover). nil = time.Now.
	Now func() time.Time
	// SyncNotify makes an alert fire synchronously inside the check instead of from a detached goroutine. For deterministic tests only; the
	// production default keeps SMTP latency out of the create request.
	SyncNotify bool
}

// Enforcer is the shared budget gate. Safe for concurrent use: all mutable
// state (the alert marker) lives in the database.
type Enforcer struct {
	cfg Config
}

// New builds the Enforcer. Store must be non-nil; the other seams degrade as
// documented on Config.
func New(cfg Config) *Enforcer {
	return &Enforcer{cfg: cfg}
}

// ExceededError is the hard-refusal: the principal's current-window spend has
// reached the budget's (globally-clamped) hard bound. Create paths map it to
// HTTP 402 with Error() as the body and WindowEnd driving Retry-After.
type ExceededError struct {
	Budget      models.Budget
	SpendUSD    float64
	SpendTokens int64
	// LimitUSD/LimitTokens are the EFFECTIVE bounds that refused (after the
	// global-ceiling clamp); nil = that measure did not refuse.
	LimitUSD    *float64
	LimitTokens *int64
	// WindowEnd is when the window rolls over and new work is accepted again.
	WindowEnd time.Time
	// RetryAfter is the wait until WindowEnd measured with the ENFORCER's
	// clock, so the wire header agrees with the window math even under an
	// injected test clock (#630 — a real-clock time.Until(WindowEnd) in the
	// handler went permanently negative once the hardcoded test date passed).
	RetryAfter time.Duration
}

// Error is the refusal the create paths answer, and the web UI shows it
// translated (web/src/app/lib/i18n/backend-messages.json), so each case is one
// whole format rather than reasons joined into another: an English phrase
// passed in as a value would stay English there.
func (e *ExceededError) Error() string {
	until := e.WindowEnd.UTC().Format(time.RFC3339)
	switch {
	case e.LimitUSD != nil && e.LimitTokens != nil:
		return fmt.Sprintf("budget exceeded for %s %q (%s window): spent %.4f credits of the %.2f-credit hard cap; used %d of the %d-token hard cap; new work is refused until %s",
			e.Budget.Scope, e.Budget.PrincipalID, e.Budget.Window, e.SpendUSD, *e.LimitUSD, e.SpendTokens, *e.LimitTokens, until)
	case e.LimitUSD != nil:
		return fmt.Sprintf("budget exceeded for %s %q (%s window): spent %.4f credits of the %.2f-credit hard cap; new work is refused until %s",
			e.Budget.Scope, e.Budget.PrincipalID, e.Budget.Window, e.SpendUSD, *e.LimitUSD, until)
	case e.LimitTokens != nil:
		return fmt.Sprintf("budget exceeded for %s %q (%s window): used %d of the %d-token hard cap; new work is refused until %s",
			e.Budget.Scope, e.Budget.PrincipalID, e.Budget.Window, e.SpendTokens, *e.LimitTokens, until)
	default:
		return fmt.Sprintf("budget exceeded for %s %q (%s window); new work is refused until %s",
			e.Budget.Scope, e.Budget.PrincipalID, e.Budget.Window, until)
	}
}

// windowStart returns the UTC start of the calendar window containing now.
// Weeks start Monday 00:00 UTC, matching date_trunc('week') in the part-1
// usage queries, so enforcement and the report agree on boundaries.
func windowStart(now time.Time, window string) time.Time {
	n := now.UTC()
	day := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)
	switch window {
	case models.BudgetWindowWeek:
		return day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
	case models.BudgetWindowMonth:
		return time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, time.UTC)
	default: // models.BudgetWindowDay — the DB CHECK constrains the set.
		return day
	}
}

// windowEnd returns the exclusive end of the window starting at start.
func windowEnd(start time.Time, window string) time.Time {
	switch window {
	case models.BudgetWindowWeek:
		return start.AddDate(0, 0, 7)
	case models.BudgetWindowMonth:
		return start.AddDate(0, 1, 0)
	default:
		return start.AddDate(0, 0, 1)
	}
}

// groupByForScope maps a budget scope to the part-1 usage group_by whose bucket
// keys carry that principal id.
func groupByForScope(scope string) string {
	if scope == models.BudgetScopeKey {
		return "key"
	}
	return "user"
}

func (e *Enforcer) now() time.Time {
	if e.cfg.Now != nil {
		return e.cfg.Now()
	}
	return time.Now()
}

// spendCache memoizes one CheckCreate/Statuses call's usage aggregations by
// (group_by, window start): several budgets for the same principal set often
// share a window, and each aggregation is two queries (tasks + chat).
type spendCache map[string]map[string][2]float64 // cacheKey → bucketKey → {usd, tokens}

// spendFor sums the principal's current-window spend from BOTH persisted
// meters: dollars and tokens (prompt + completion — the coverage-independent
// measure, since native-provider runs accrue $0 without a pricing override).
func (e *Enforcer) spendFor(ctx context.Context, cache spendCache, groupBy string, ws, we time.Time, principalID string) (float64, int64, error) {
	// The end is part of the key: a day and a week window can share a start
	// (any Monday) while aggregating different ranges.
	key := groupBy + "|" + ws.Format(time.RFC3339) + "|" + we.Format(time.RFC3339)
	buckets, ok := cache[key]
	if !ok {
		buckets = map[string][2]float64{}
		taskRows, err := e.cfg.Store.TaskUsage(ctx, ws, we, groupBy)
		if err != nil {
			return 0, 0, fmt.Errorf("aggregate task usage: %w", err)
		}
		var chatRows []models.UsageBucket
		if e.cfg.ChatUsage != nil {
			chatRows, err = e.cfg.ChatUsage(ctx, ws, we, groupBy)
			if err != nil {
				return 0, 0, fmt.Errorf("aggregate chat usage: %w", err)
			}
		}
		for _, r := range append(taskRows, chatRows...) {
			// A user row is summed under its person's account key, so spend a
			// meter holds under other capitals counts toward the account's
			// budget (models.UsageBucketKey). principalID is looked up as
			// stored: a user budget is saved under the account's email.
			k := models.UsageBucketKey(groupBy, r.Key)
			agg := buckets[k]
			// Task rows carry TaskCostUSD, chat rows ChatCostUSD; summing both
			// fields per row is source-agnostic and never double-counts.
			agg[0] += r.TaskCostUSD + r.ChatCostUSD
			agg[1] += float64(r.PromptTokens + r.CompletionTokens)
			buckets[k] = agg
		}
		cache[key] = buckets
	}
	agg := buckets[principalID]
	return agg[0], int64(agg[1]), nil
}

// principalSpend is spendFor for one budget's principal, read by index: the
// same rows and the same sums (TestPrincipalSpendMatchesUsage).
func (e *Enforcer) principalSpend(ctx context.Context, b models.Budget, ws, we time.Time) (float64, int64, error) {
	groupBy := groupByForScope(b.Scope)
	usd, tokens, err := e.cfg.Store.PrincipalTaskSpend(ctx, ws, we, groupBy, b.PrincipalID)
	if err != nil {
		return 0, 0, fmt.Errorf("read task spend: %w", err)
	}
	if b.Scope != models.BudgetScopeUser {
		return usd, tokens, nil
	}
	switch {
	case e.cfg.ChatSpend != nil:
		u, t, err := e.cfg.ChatSpend(ctx, ws, we, b.PrincipalID)
		if err != nil {
			return 0, 0, fmt.Errorf("read chat spend: %w", err)
		}
		usd, tokens = usd+u, tokens+t
	case e.cfg.ChatUsage != nil:
		rows, err := e.cfg.ChatUsage(ctx, ws, we, groupBy)
		if err != nil {
			return 0, 0, fmt.Errorf("aggregate chat usage: %w", err)
		}
		for _, r := range rows {
			if models.UsageBucketKey(groupBy, r.Key) == b.PrincipalID {
				usd, tokens = usd+r.ChatCostUSD, tokens+r.PromptTokens+r.CompletionTokens
			}
		}
	}
	return usd, tokens, nil
}

// Ceilings are the live per-run ceilings, which cap every budget's hard limit.
func (e *Enforcer) Ceilings() models.BudgetCeilings {
	if e == nil || e.cfg.Ceilings == nil {
		return models.BudgetCeilings{}
	}
	return models.NewBudgetCeilings(e.cfg.Ceilings())
}

// effectiveHard is a budget's hard bounds under the live ceilings.
func (e *Enforcer) effectiveHard(b models.Budget) (usd *float64, tokens *int64) {
	return e.Ceilings().EffectiveHard(b)
}

// CheckCreate is the shared task-create gate. It looks up every budget matching
// the create's principals, recomputes each budget's current-window spend from
// the persisted metering, fires the once-per-window soft alert on a crossing,
// and returns *ExceededError when a hard bound (clamped to the live global
// ceilings) is already reached. A nil return admits the create; any other
// non-ExceededError error is an infrastructure failure the caller should
// surface as a 500 (fail closed: an unverifiable budget does not admit work).
func (e *Enforcer) CheckCreate(ctx context.Context, p models.BudgetPrincipals) error {
	return e.check(ctx, p, false)
}

// CheckStart is the gate for work a person starts themselves and is told
// about on the spot: a chat message, Send now, Edit, Retry, Run now. It is
// CheckCreate over the budgets that stop everything, with the same results.
func (e *Enforcer) CheckStart(ctx context.Context, p models.BudgetPrincipals) error {
	return e.check(ctx, p, true)
}

// CheckUnattended is CheckStart for work that starts by itself: a patrol or
// timer slot, a queued message, the next run of a recurring task, a run an
// inbound event or another run starts. Nobody is watching it be refused, so
// the first refusal of a window also tells the budget's person, once.
func (e *Enforcer) CheckUnattended(ctx context.Context, p models.BudgetPrincipals) error {
	err := e.CheckStart(ctx, p)
	var exceeded *ExceededError
	if errors.As(err, &exceeded) {
		e.tellStopped(ctx, exceeded)
	}
	return err
}

func (e *Enforcer) check(ctx context.Context, p models.BudgetPrincipals, startsOnly bool) error {
	if e == nil {
		return nil
	}
	// The user is matched as accounts are keyed: a user budget's principal is
	// the account's email (ResolvePrincipal), and a create can name its user
	// in other capitals (a chat a webhook trigger started runs as its
	// notify_user).
	user := identity.NormalizeEmail(p.User)
	key := strings.TrimSpace(p.Key)
	if user == "" && key == "" {
		return nil
	}
	budgets, err := e.cfg.Store.BudgetsFor(ctx, user, key)
	if err != nil {
		return fmt.Errorf("look up budgets: %w", err)
	}
	now := e.now()
	// Of several exhausted budgets the one that opens last is the answer:
	// "try again at" must be a time at which trying again can work.
	var refused *ExceededError
	for _, b := range budgets {
		if startsOnly && b.Stops != models.BudgetStopsEverything {
			continue
		}
		ws := windowStart(now, b.Window)
		we := windowEnd(ws, b.Window)
		spendUSD, spendTokens, err := e.principalSpend(ctx, b, ws, we)
		if err != nil {
			return err
		}
		e.maybeSoftAlert(ctx, b, ws, spendUSD, spendTokens)
		if exceeded := e.exceeded(b, now, we, spendUSD, spendTokens); exceeded != nil &&
			(refused == nil || exceeded.WindowEnd.After(refused.WindowEnd)) {
			refused = exceeded
		}
	}
	if refused != nil {
		return refused
	}
	return nil
}

// exceeded is the refusal for a budget whose spend has reached a hard bound,
// nil while it has not.
func (e *Enforcer) exceeded(b models.Budget, now, we time.Time, spendUSD float64, spendTokens int64) *ExceededError {
	hardUSD, hardTokens := e.effectiveHard(b)
	x := &ExceededError{Budget: b, SpendUSD: spendUSD, SpendTokens: spendTokens, WindowEnd: we, RetryAfter: we.Sub(now)}
	if hardUSD != nil && spendUSD >= *hardUSD {
		x.LimitUSD = hardUSD
	}
	if hardTokens != nil && spendTokens >= *hardTokens {
		x.LimitTokens = hardTokens
	}
	if x.LimitUSD == nil && x.LimitTokens == nil {
		return nil
	}
	return x
}

// tellStopped sends the once-per-window message that a budget reached its
// limit and is holding work. Claimed before it is sent, like the soft alert,
// and as best-effort: it never changes what the check answers.
func (e *Enforcer) tellStopped(ctx context.Context, x *ExceededError) {
	b := x.Budget
	ws := windowStart(e.now(), b.Window)
	if b.StopAlertWindowStart != nil && b.StopAlertWindowStart.Equal(ws) {
		return
	}
	won, err := e.cfg.Store.MarkBudgetStopAlert(ctx, b.ID, ws)
	if err != nil {
		logging.From(ctx).Error("budget: failed to claim the limit-reached message", "budget_id", b.ID, "err", err)
		return
	}
	if !won {
		return
	}
	ev := notify.Event{
		TaskID:  b.ID.String(),
		Name:    fmt.Sprintf("Budget limit reached: %s %s (%s window)", b.Scope, b.PrincipalID, b.Window),
		Status:  notify.StatusProgress,
		CostUSD: fmt.Sprintf("%.4f", x.SpendUSD),
		Message: StoppedMessage(x),
		Kind:    notify.KindBudgetLimit,
	}
	if b.Scope == models.BudgetScopeUser {
		ev.Audience = b.PrincipalID
	}
	e.deliver(ctx, "budget.limit-reached", b.ID, func(ctx context.Context) error {
		if e.cfg.TellPerson != nil && b.Scope == models.BudgetScopeUser {
			e.cfg.TellPerson(ctx, x)
		}
		if e.cfg.Notifier == nil {
			return nil
		}
		return e.cfg.Notifier.Notify(ctx, ev)
	})
}

// stoppedWork names the work an "everything" budget stops, for a sentence that
// says so. A key's budget never stops chat or patrols: they run on a person's
// account and carry no key.
func stoppedWork(scope string) string {
	if scope == models.BudgetScopeKey {
		return "new tasks, scheduled runs and triggers of this key"
	}
	return "new chat messages, patrols, scheduled runs and tasks"
}

// StoppedMessage says what an exhausted "everything" budget does until it
// opens, for the notification and the email.
func StoppedMessage(x *ExceededError) string {
	what := stoppedWork(x.Budget.Scope)
	return fmt.Sprintf("The %s budget of %s %s has reached its limit. %s wait, are skipped or are refused until %s, or until the limit is raised. Work already running is not cut off.",
		x.Budget.Window, x.Budget.Scope, x.Budget.PrincipalID, strings.ToUpper(what[:1])+what[1:], x.WindowEnd.UTC().Format("2006-01-02 15:04 UTC"))
}

// SkipReason is what a held scheduled task records as its last skip reason
// while it has a run to come.
// One whole format, like Error: the browser shows it translated.
func (e *ExceededError) SkipReason() string {
	return fmt.Sprintf("the budget of %s has reached its limit; runs go on after %s, or when the limit is raised",
		e.Budget.PrincipalID, e.WindowEnd.UTC().Format("2006-01-02 15:04 UTC"))
}

// EndReason is what a recurring task records instead when the skipped run was
// its last one: nothing goes on, whenever the budget opens.
func (e *ExceededError) EndReason() string {
	return fmt.Sprintf("the task ended: its last run was skipped because the budget of %s had reached its limit",
		e.Budget.PrincipalID)
}

// deliver runs one alert's sending off the caller's path (in it, for
// SyncNotify): a slow mail server must not delay the work being checked.
func (e *Enforcer) deliver(ctx context.Context, name string, id uuid.UUID, send func(context.Context) error) {
	run := func(ctx context.Context) {
		if err := send(ctx); err != nil {
			logging.From(ctx).Error("budget: alert delivery failed", "alert", name, "budget_id", id, "err", err)
		}
	}
	if e.cfg.SyncNotify {
		run(ctx)
		return
	}
	safe.Go(name, func() {
		nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		defer cancel()
		run(nctx)
	})
}

// maybeSoftAlert fires the once-per-window soft alert when a soft bound is
// crossed. The persisted marker is claimed FIRST (conditional UPDATE — see
// db.MarkBudgetSoftAlert), then delivery fires; alerting is best-effort and
// must never block or fail a create, so claim/delivery errors are logged only.
func (e *Enforcer) maybeSoftAlert(ctx context.Context, b models.Budget, ws time.Time, spendUSD float64, spendTokens int64) {
	crossedUSD := b.SoftUSD != nil && spendUSD >= *b.SoftUSD
	crossedTokens := b.SoftTokens != nil && spendTokens >= *b.SoftTokens
	if !crossedUSD && !crossedTokens {
		return
	}
	if b.SoftAlertWindowStart != nil && b.SoftAlertWindowStart.Equal(ws) {
		return // already alerted for this window (fast path off the loaded row)
	}
	won, err := e.cfg.Store.MarkBudgetSoftAlert(ctx, b.ID, ws)
	if err != nil {
		logging.From(ctx).Error("budget: failed to claim soft alert for budget", "budget_id", b.ID, "err", err)
		return
	}
	if !won || e.cfg.Notifier == nil {
		return
	}
	ev := notify.Event{
		TaskID:  b.ID.String(),
		Name:    fmt.Sprintf("Budget alert: %s %s (%s window)", b.Scope, b.PrincipalID, b.Window),
		Status:  notify.StatusProgress,
		CostUSD: fmt.Sprintf("%.4f", spendUSD),
		Message: e.softAlertMessage(b, spendUSD, spendTokens),
		Kind:    notify.KindBudgetAlert,
	}
	if b.Scope == models.BudgetScopeUser {
		// The user principal is the sched username — an email on a standard
		// deployment — so the per-user Web Push channel can route to them. The
		// deployment-wide email/webhook channels ignore Audience entirely.
		ev.Audience = b.PrincipalID
	}
	e.deliver(ctx, "budget.soft-alert", b.ID, func(ctx context.Context) error {
		return e.cfg.Notifier.Notify(ctx, ev)
	})
}

// softAlertMessage renders the human line for the soft-crossing notification.
// It reports both measures — dollars depend on pricing coverage (#289), tokens
// do not — plus what happens at the hard bound, at the number it applies at.
func (e *Enforcer) softAlertMessage(b models.Budget, spendUSD float64, spendTokens int64) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Spend for %s %q in the current %s window has crossed its soft budget: %.4f credits",
		b.Scope, b.PrincipalID, b.Window, spendUSD)
	if b.SoftUSD != nil {
		fmt.Fprintf(&sb, " (soft %.2f credits)", *b.SoftUSD)
	}
	fmt.Fprintf(&sb, ", %d tokens", spendTokens)
	if b.SoftTokens != nil {
		fmt.Fprintf(&sb, " (soft %d)", *b.SoftTokens)
	}
	sb.WriteString(".")
	if hardUSD, hardTokens := e.effectiveHard(b); hardUSD != nil || hardTokens != nil {
		if b.Stops == models.BudgetStopsEverything {
			what := stoppedWork(b.Scope)
			fmt.Fprintf(&sb, " %s%s will be held at the hard bound", strings.ToUpper(what[:1]), what[1:])
		} else {
			sb.WriteString(" New task creation will be refused at the hard bound")
		}
		if hardUSD != nil {
			fmt.Fprintf(&sb, " %.2f credits", *hardUSD)
		}
		if hardTokens != nil {
			fmt.Fprintf(&sb, " %d tokens", *hardTokens)
		}
		sb.WriteString(".")
	}
	return sb.String()
}

// Statuses evaluates every configured budget for GET /admin/budgets: current
// window bounds, live spend from the persisted metering, the effective
// (globally-clamped) hard bounds, and whether this window's soft alert fired.
// Read-only — it never claims the alert marker.
func (e *Enforcer) Statuses(ctx context.Context) ([]models.BudgetStatus, error) {
	budgets, err := e.cfg.Store.ListBudgets(ctx)
	if err != nil {
		return nil, fmt.Errorf("list budgets: %w", err)
	}
	now := e.now()
	cache := spendCache{}
	out := make([]models.BudgetStatus, 0, len(budgets))
	for _, b := range budgets {
		ws := windowStart(now, b.Window)
		we := windowEnd(ws, b.Window)
		spendUSD, spendTokens, err := e.spendFor(ctx, cache, groupByForScope(b.Scope), ws, we, b.PrincipalID)
		if err != nil {
			return nil, err
		}
		hardUSD, hardTokens := e.effectiveHard(b)
		exhausted := e.exceeded(b, now, we, spendUSD, spendTokens) != nil
		var holding *models.BudgetHolding
		if exhausted && b.Stops == models.BudgetStopsEverything {
			if holding, err = e.holding(ctx, b, we); err != nil {
				return nil, err
			}
		}
		out = append(out, models.BudgetStatus{
			Budget:              b,
			WindowStart:         ws,
			WindowEnd:           we,
			SpendUSD:            spendUSD,
			SpendTokens:         spendTokens,
			EffectiveHardUSD:    hardUSD,
			EffectiveHardTokens: hardTokens,
			SoftAlerted:         b.SoftAlertWindowStart != nil && b.SoftAlertWindowStart.Equal(ws),
			Exhausted:           exhausted,
			Holding:             holding,
		})
	}
	return out, nil
}

// holding counts what an exhausted "everything" budget holds until it opens.
func (e *Enforcer) holding(ctx context.Context, b models.Budget, opens time.Time) (*models.BudgetHolding, error) {
	tasks, err := e.cfg.Store.BudgetHeldTasks(ctx, b.Scope, b.PrincipalID, opens)
	if err != nil {
		return nil, fmt.Errorf("count held tasks: %w", err)
	}
	h := &models.BudgetHolding{ScheduledTasks: tasks}
	if e.cfg.ChatHolding != nil && b.Scope == models.BudgetScopeUser {
		if h.QueuedMessages, h.Patrols, err = e.cfg.ChatHolding(ctx, b.PrincipalID, opens); err != nil {
			return nil, fmt.Errorf("count held chat work: %w", err)
		}
	}
	return h, nil
}
