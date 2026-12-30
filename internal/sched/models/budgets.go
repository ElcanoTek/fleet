package models

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Budget scopes (#601 part 2): WHO a budget bounds. The closed set doubles as
// the validation gate — an unknown scope is rejected before it reaches SQL.
const (
	// BudgetScopeUser bounds a user principal, keyed by the sched username
	// (an email on a standard deployment, matching the usage report's
	// group_by=user bucket key on both meters).
	BudgetScopeUser = "user"
	// BudgetScopeKey bounds a scoped API key, keyed by the key id
	// (tasks.created_by_key_id).
	BudgetScopeKey = "key"
)

// Budget windows (#601 part 2): the UTC calendar window spend is summed over.
// All windows are calendar-aligned (a "day" is the UTC day, a "week" starts
// Monday 00:00 UTC — matching date_trunc('week') in the part-1 usage queries —
// and a "month" is the UTC calendar month), so the enforcement window and the
// usage report's time buckets agree on boundaries.
const (
	BudgetWindowDay   = "day"
	BudgetWindowWeek  = "week"
	BudgetWindowMonth = "month"
)

// What a budget's hard limit stops (Budget.Stops, docs/BUDGETS.md).
const (
	// BudgetStopsNewTasks refuses only the creation of new tasks: what every
	// budget did before there was a choice, and what those budgets keep.
	BudgetStopsNewTasks = "new_tasks"
	// BudgetStopsEverything also holds the person's chat turns, patrol and
	// timer slots, the next runs of their recurring tasks and the runs other
	// work starts for them. A new budget does this unless it says otherwise.
	BudgetStopsEverything = "everything"
)

// budgetScopes / budgetWindows / budgetStops are the closed validation sets
// for BudgetCreate.
var (
	budgetStops   = map[string]bool{BudgetStopsNewTasks: true, BudgetStopsEverything: true}
	budgetScopes  = map[string]bool{BudgetScopeUser: true, BudgetScopeKey: true}
	budgetWindows = map[string]bool{BudgetWindowDay: true, BudgetWindowWeek: true, BudgetWindowMonth: true}
)

// Budget is one per-principal rolling budget row (#601 part 2): soft/hard
// bounds in dollars AND tokens over a calendar window for one {scope,
// principal}. Nil bounds are unconfigured. Spend is never accumulated on the
// row — enforcement recomputes the current-window spend from the persisted
// metering (the part-1 usage read model) at each task-create, so this can
// never drift into a second accounting path. SoftAlertWindowStart is the
// persisted dedup marker: the window start the one soft alert was fired for.
type Budget struct {
	ID          uuid.UUID `json:"id"`
	Scope       string    `json:"scope"`
	PrincipalID string    `json:"principal_id"`
	Window      string    `json:"window"`
	SoftUSD     *float64  `json:"soft_usd,omitempty"`
	HardUSD     *float64  `json:"hard_usd,omitempty"`
	SoftTokens  *int64    `json:"soft_tokens,omitempty"`
	HardTokens  *int64    `json:"hard_tokens,omitempty"`
	// Stops is what the hard limit stops: BudgetStopsNewTasks or
	// BudgetStopsEverything.
	Stops string `json:"stops"`
	// SoftAlertWindowStart/SoftAlertAt record the once-per-window soft alert:
	// the window it fired for and when. Cleared on upsert so editing a budget
	// re-arms its alert for the current window.
	SoftAlertWindowStart *time.Time `json:"soft_alert_window_start,omitempty"`
	SoftAlertAt          *time.Time `json:"soft_alert_at,omitempty"`
	// StopAlertWindowStart is the window whose "limit reached" message was
	// sent: one per window, however many slots the limit holds.
	StopAlertWindowStart *time.Time `json:"stop_alert_window_start,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
}

// BudgetCreate is the POST /admin/budgets body (#601 part 2). It upserts on
// (scope, principal_id, window) — one budget per principal per window kind.
type BudgetCreate struct {
	Scope       string   `json:"scope"`
	PrincipalID string   `json:"principal_id"`
	Window      string   `json:"window"`
	SoftUSD     *float64 `json:"soft_usd,omitempty"`
	HardUSD     *float64 `json:"hard_usd,omitempty"`
	SoftTokens  *int64   `json:"soft_tokens,omitempty"`
	HardTokens  *int64   `json:"hard_tokens,omitempty"`
	// Stops is what the hard limit stops: "new_tasks" or "everything".
	// Omitted, a new budget gets "everything" and an existing one keeps what
	// it has.
	Stops string `json:"stops,omitempty"`
}

// maxBudgetPrincipalIDLen bounds the principal id (an email, key id, or project
// id — none legitimately longer than this) so a runaway body can't bloat the row.
const maxBudgetPrincipalIDLen = 320

// Validate rejects a malformed budget: unknown scope/window, empty principal,
// negative bounds, no bounds at all, or a soft bound above its hard bound (an
// alert threshold you can never reach before refusal is a misconfiguration).
func (bc *BudgetCreate) Validate() error {
	if !budgetScopes[bc.Scope] {
		return fmt.Errorf("scope must be one of user|key (got %q)", bc.Scope)
	}
	if !budgetWindows[bc.Window] {
		return fmt.Errorf("window must be one of day|week|month (got %q)", bc.Window)
	}
	if bc.Stops != "" && !budgetStops[bc.Stops] {
		return fmt.Errorf("stops must be one of new_tasks|everything (got %q)", bc.Stops)
	}
	bc.PrincipalID = strings.TrimSpace(bc.PrincipalID)
	if bc.PrincipalID == "" {
		return fmt.Errorf("principal_id is required")
	}
	if len(bc.PrincipalID) > maxBudgetPrincipalIDLen {
		return fmt.Errorf("principal_id exceeds %d characters", maxBudgetPrincipalIDLen)
	}
	for name, v := range map[string]*float64{"soft_usd": bc.SoftUSD, "hard_usd": bc.HardUSD} {
		if v != nil && (*v < 0 || math.IsNaN(*v) || math.IsInf(*v, 0)) {
			return fmt.Errorf("%s must be a non-negative finite number", name)
		}
	}
	for name, v := range map[string]*int64{"soft_tokens": bc.SoftTokens, "hard_tokens": bc.HardTokens} {
		if v != nil && *v < 0 {
			return fmt.Errorf("%s must be non-negative", name)
		}
	}
	if bc.SoftUSD == nil && bc.HardUSD == nil && bc.SoftTokens == nil && bc.HardTokens == nil {
		return fmt.Errorf("at least one of soft_usd, hard_usd, soft_tokens, hard_tokens is required")
	}
	if bc.SoftUSD != nil && bc.HardUSD != nil && *bc.SoftUSD > *bc.HardUSD {
		return fmt.Errorf("soft_usd must not exceed hard_usd")
	}
	if bc.SoftTokens != nil && bc.HardTokens != nil && *bc.SoftTokens > *bc.HardTokens {
		return fmt.Errorf("soft_tokens must not exceed hard_tokens")
	}
	return nil
}

// BudgetStatus is one row of GET /admin/budgets: the configured budget plus its
// live evaluation — the current window's [start, end), the spend recomputed
// from the persisted metering, the EFFECTIVE hard bounds after the fail-safe
// clamp against the live global ceilings (#286; a budget can only narrow, never
// exceed FLEET_MAX_COST_USD / FLEET_MAX_TOTAL_TOKENS), and whether the
// once-per-window soft alert has fired for the current window.
type BudgetStatus struct {
	Budget
	WindowStart         time.Time `json:"window_start"`
	WindowEnd           time.Time `json:"window_end"`
	SpendUSD            float64   `json:"spend_usd"`
	SpendTokens         int64     `json:"spend_tokens"`
	EffectiveHardUSD    *float64  `json:"effective_hard_usd,omitempty"`
	EffectiveHardTokens *int64    `json:"effective_hard_tokens,omitempty"`
	SoftAlerted         bool      `json:"soft_alerted"`
	// Exhausted: a hard limit is reached, so what Stops names is refused
	// until WindowEnd.
	Exhausted bool `json:"exhausted"`
	// Holding is what an exhausted "everything" budget holds now; absent for
	// any other budget.
	Holding *BudgetHolding `json:"holding,omitempty"`
	// PrincipalLabel names PrincipalID when the id alone does not say who it
	// is (#2105 QA): a key budget's key name (a revoked key keeps its name),
	// or, when the key store has no such key_id or no account has the user
	// budget's email, an English mark: "(deleted key)" / "(deleted account)"
	// with PrincipalDeleted set when the key store recorded its deletion or,
	// for a key, a task or task iteration names it as its creating key;
	// "(no such key)" / "(no account)" with PrincipalMissing set otherwise —
	// no deletion of it is known, and it may never have existed. A user
	// budget's email is compared as saved, as the gate matches it, so one
	// saved under a live account's email in another form binds to no account
	// and is missing. Empty for a budget saved under a live account's email
	// (the email is the principal) and when the lookup could not run
	// (handlers.labelBudgetPrincipals).
	PrincipalLabel   string `json:"principal_label,omitempty"`
	PrincipalDeleted bool   `json:"principal_deleted,omitempty"`
	PrincipalMissing bool   `json:"principal_missing,omitempty"`
}

// BudgetCeilings are the live per-run ceilings, which also cap every budget's
// hard limit (ADR-0046): what the budget form warns with before a limit above
// them is saved. Absent: there is no such ceiling.
type BudgetCeilings struct {
	MaxCostUSD     *float64 `json:"max_cost_usd,omitempty"`
	MaxTotalTokens *int64   `json:"max_total_tokens,omitempty"`
}

// NewBudgetCeilings reads the settings' form, where 0 is no ceiling.
func NewBudgetCeilings(maxCostUSD float64, maxTotalTokens int) BudgetCeilings {
	var c BudgetCeilings
	if maxCostUSD > 0 {
		c.MaxCostUSD = &maxCostUSD
	}
	if maxTotalTokens > 0 {
		t := int64(maxTotalTokens)
		c.MaxTotalTokens = &t
	}
	return c
}

// EffectiveHard is b's hard limits as they apply: each the smaller of the
// saved one and its ceiling, so a budget never authorizes more than the
// box-wide ceiling permits. Soft limits only time an alert and are not capped.
func (c BudgetCeilings) EffectiveHard(b Budget) (usd *float64, tokens *int64) {
	usd, tokens = b.HardUSD, b.HardTokens
	if usd != nil && c.MaxCostUSD != nil && *c.MaxCostUSD < *usd {
		usd = c.MaxCostUSD
	}
	if tokens != nil && c.MaxTotalTokens != nil && *c.MaxTotalTokens < *tokens {
		tokens = c.MaxTotalTokens
	}
	return usd, tokens
}

// BudgetHolding counts the work an exhausted "everything" budget keeps from
// starting. Work already running is not in it: a budget never cuts that off.
type BudgetHolding struct {
	// QueuedMessages: chat messages waiting in a queue until the budget opens.
	QueuedMessages int `json:"queued_messages"`
	// Patrols: active patrols and timers with a run due before the budget
	// opens, which skips it or, for a timer, waits.
	Patrols int `json:"patrols"`
	// ScheduledTasks: scheduled tasks due before the budget opens, whose runs
	// are skipped or wait.
	ScheduledTasks int `json:"scheduled_tasks"`
}

// BudgetPrincipals names the principals one task-create carries, so the budget
// gate can look up every budget that applies. Empty fields = the create path
// has no such principal (e.g. an admin-key submission carries neither a user
// nor a scoped key and is therefore not budget-gated — the admin key is the
// box operator, not a meterable principal).
type BudgetPrincipals struct {
	User string
	Key  string
}
