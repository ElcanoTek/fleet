package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/plural"
)

// Sweep defaults and bounds.
const (
	DefaultSweepLookbackDays  = 14
	MaxSweepLookbackDays      = 90
	DefaultSweepHighSpendUSD  = 25.0
	DefaultSweepMinBadRuns    = 3
	DefaultSweepIdleHumanDays = 14
	MaxSweepPauseBatch        = 100
)

// Sweep candidate kinds and severities.
const (
	SweepKindPatrol = "patrol"
	SweepKindTask   = "task"

	SweepSeverityHigh   = "high"
	SweepSeverityMedium = "medium"
	SweepSeverityLow    = "low"
	SweepSeverityOK     = "ok"
)

// SweepOptions configures AdminSweepDeadWork. Zero values use safe defaults.
type SweepOptions struct {
	LookbackDays   int
	HighSpendUSD   float64
	MinBadRuns     int
	IdleHumanDays  int
	IncludeHealthy bool
	Kind           string // "", "patrol", or "task"
	Owner          string // optional exact email (case-insensitive)
}

func (o SweepOptions) normalized() SweepOptions {
	if o.LookbackDays <= 0 {
		o.LookbackDays = DefaultSweepLookbackDays
	}
	if o.LookbackDays > MaxSweepLookbackDays {
		o.LookbackDays = MaxSweepLookbackDays
	}
	if o.HighSpendUSD <= 0 {
		o.HighSpendUSD = DefaultSweepHighSpendUSD
	}
	if o.MinBadRuns <= 0 {
		o.MinBadRuns = DefaultSweepMinBadRuns
	}
	if o.IdleHumanDays <= 0 {
		o.IdleHumanDays = DefaultSweepIdleHumanDays
	}
	o.Kind = strings.ToLower(strings.TrimSpace(o.Kind))
	o.Owner = strings.TrimSpace(o.Owner)
	return o
}

// SweepSignal is one concrete piece of evidence explaining why a patrol or
// recurring task was flagged during a dead-task sweep.
type SweepSignal struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Detail   string `json:"detail"`
}

// SweepCandidate is one active chat patrol or recurring scheduled task
// evaluated by AdminSweepDeadWork.
type SweepCandidate struct {
	Kind             string        `json:"kind"`
	ID               string        `json:"id"`
	ConversationID   string        `json:"conversation_id,omitempty"`
	Title            string        `json:"title"`
	OwnerEmail       string        `json:"owner_email"`
	Schedule         string        `json:"schedule"`
	Status           string        `json:"status"`
	RunsWindow       int           `json:"runs_window"`
	BadRunsWindow    int           `json:"bad_runs_window"`
	PendingApprovals int           `json:"pending_approvals"`
	SpendUSD         float64       `json:"spend_usd"`
	LastRunAt        int64         `json:"last_run_at"`
	LastHumanAt      int64         `json:"last_human_at"`
	Severity         string        `json:"severity"`
	Signals          []SweepSignal `json:"signals"`
	SuggestedReason  string        `json:"suggested_reason,omitempty"`
	SuggestedNote    string        `json:"suggested_note,omitempty"`
}

// SweepReport is the result of AdminSweepDeadWork.
type SweepReport struct {
	GeneratedAt        int64            `json:"generated_at"`
	LookbackDays       int              `json:"lookback_days"`
	TotalActivePatrols int              `json:"total_active_patrols"`
	TotalActiveTasks   int              `json:"total_active_tasks"`
	FlaggedCount       int              `json:"flagged_count"`
	FlaggedSpendUSD    float64          `json:"flagged_spend_usd"`
	Candidates         []SweepCandidate `json:"candidates"`
}

// SweepPauseItem identifies one patrol or recurring task to pause.
type SweepPauseItem struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// AdminSweepPauseRequest pauses one or more patrols / recurring tasks politely
// and optionally pins a note on each paused patrol's chat.
type AdminSweepPauseRequest struct {
	Items               []SweepPauseItem `json:"items"`
	Reason              string           `json:"reason"`
	PinNote             bool             `json:"pin_note"`
	NoteText            string           `json:"note_text,omitempty"`
	ReplaceExistingNote bool             `json:"replace_existing_note,omitempty"`
}

// SweepPauseItemResult is the per-item outcome of AdminSweepPause.
type SweepPauseItemResult struct {
	Kind                string `json:"kind"`
	ID                  string `json:"id"`
	Title               string `json:"title,omitempty"`
	OwnerEmail          string `json:"owner_email,omitempty"`
	Paused              bool   `json:"paused"`
	AlreadyPaused       bool   `json:"already_paused,omitempty"`
	NotePinned          bool   `json:"note_pinned,omitempty"`
	NoteSkippedExisting bool   `json:"note_skipped_existing,omitempty"`
	CancelledRuns       int    `json:"cancelled_runs,omitempty"`
	Error               string `json:"error,omitempty"`
}

// AdminSweepPauseResult summarizes a batch pause.
type AdminSweepPauseResult struct {
	PausedCount int                    `json:"paused_count"`
	FailedCount int                    `json:"failed_count"`
	Results     []SweepPauseItemResult `json:"results"`
}

// AdminPauseTaskResult summarizes pausing a recurring task lineage.
type AdminPauseTaskResult struct {
	LineageID     string `json:"lineage_id"`
	Title         string `json:"title"`
	OwnerEmail    string `json:"owner_email,omitempty"`
	AlreadyPaused bool   `json:"already_paused"`
	CancelledRuns int    `json:"cancelled_runs"`
}

// DefaultSweepPauseNote builds a polite, client-facing pinned note explaining
// why a patrol was paused and warning about credits / usage limits and overages.
func DefaultSweepPauseNote(c SweepCandidate) string {
	title := strings.TrimSpace(c.Title)
	if title == "" {
		title = "this scheduled patrol"
	}
	var summary string
	if len(c.Signals) > 0 {
		parts := make([]string, 0, len(c.Signals))
		for _, sig := range c.Signals {
			if sig.Detail != "" {
				parts = append(parts, sig.Detail)
			}
		}
		summary = strings.Join(parts, "; ")
	}
	if summary != "" {
		return fmt.Sprintf(
			"We politely paused %q to protect your workspace usage (%s). "+
				"Inactive, duplicate, or repeatedly failing patrols still consume your credits and usage limits, and exceeding your limit may result in overage charges. "+
				"You can resume this patrol anytime from the Patrol bar if you still need it, or reach out if you would like help updating its instructions or schedule.",
			title, summary,
		)
	}
	return fmt.Sprintf(
		"We politely paused %q to protect your workspace usage. "+
			"Inactive, duplicate, or repeatedly failing patrols still consume your credits and usage limits, and exceeding your limit may result in overage charges. "+
			"You can resume this patrol anytime from the Patrol bar if you still need it, or reach out if you would like help updating its instructions or schedule.",
		title,
	)
}

// DefaultSweepPauseNoteGeneric returns a polite note when pausing a patrol
// without pre-computed sweep signals.
func DefaultSweepPauseNoteGeneric(title, reason string) string {
	t := strings.TrimSpace(title)
	if t == "" {
		t = "this scheduled patrol"
	}
	r := strings.TrimSpace(reason)
	if r != "" {
		return fmt.Sprintf(
			"We politely paused %q (%s). "+
				"Inactive, duplicate, or repeatedly failing patrols still consume your credits and usage limits, and exceeding your limit may result in overage charges. "+
				"You can resume this patrol anytime from the Patrol bar if you still need it, or reach out if you would like help updating it.",
			t, r,
		)
	}
	return DefaultSweepPauseNote(SweepCandidate{Title: t})
}

func sweepSeverityRank(sev string) int {
	switch sev {
	case SweepSeverityHigh:
		return 3
	case SweepSeverityMedium:
		return 2
	case SweepSeverityLow:
		return 1
	default:
		return 0
	}
}

func maxSeverity(a, b string) string {
	if sweepSeverityRank(b) > sweepSeverityRank(a) {
		return b
	}
	return a
}

func looksLikeSimulationOrTest(title, prompt string) bool {
	hay := strings.ToLower(title + "\n" + prompt)
	for _, needle := range []string{"[simulation]", "simulation mode", "dry run only", "test run"} {
		if strings.Contains(hay, needle) {
			return true
		}
	}
	return false
}

// AdminSweepDeadWork scans active chat patrols and recurring scheduled tasks
// for failing, stalled, duplicate, or high-burn unattended work. Read-only.
func (s *Store) AdminSweepDeadWork(ctx context.Context, opts SweepOptions) (SweepReport, error) {
	if s == nil || s.db == nil {
		return SweepReport{}, errors.New("store is not initialized")
	}
	opts = opts.normalized()
	now := time.Now().UTC()
	cutoffUnix := now.Add(-time.Duration(opts.LookbackDays) * 24 * time.Hour).Unix()
	cutoffTime := now.Add(-time.Duration(opts.LookbackDays) * 24 * time.Hour)
	idleHumanCutoff := now.Add(-time.Duration(opts.IdleHumanDays) * 24 * time.Hour).Unix()

	rep := SweepReport{
		GeneratedAt:  now.Unix(),
		LookbackDays: opts.LookbackDays,
		Candidates:   []SweepCandidate{},
	}

	var hasChatSchedules, hasSchedTasks, hasCoreUsers bool
	if err := s.db.QueryRowContext(ctx, `
		SELECT to_regclass('sched.chat_schedules') IS NOT NULL,
		       to_regclass('sched.tasks') IS NOT NULL,
		       to_regclass('core.users') IS NOT NULL
	`).Scan(&hasChatSchedules, &hasSchedTasks, &hasCoreUsers); err != nil {
		return SweepReport{}, fmt.Errorf("check sweep schema: %w", err)
	}

	if hasChatSchedules && (opts.Kind == "" || opts.Kind == SweepKindPatrol) {
		patrols, total, err := s.sweepActivePatrols(ctx, opts, cutoffUnix, cutoffTime, idleHumanCutoff)
		if err != nil {
			return SweepReport{}, err
		}
		rep.TotalActivePatrols = total
		rep.Candidates = append(rep.Candidates, patrols...)
	}

	if hasSchedTasks && (opts.Kind == "" || opts.Kind == SweepKindTask) {
		tasks, total, err := s.sweepRecurringTasks(ctx, opts, cutoffTime, hasCoreUsers)
		if err != nil {
			return SweepReport{}, err
		}
		rep.TotalActiveTasks = total
		rep.Candidates = append(rep.Candidates, tasks...)
	}

	sort.Slice(rep.Candidates, func(i, j int) bool {
		ri, rj := sweepSeverityRank(rep.Candidates[i].Severity), sweepSeverityRank(rep.Candidates[j].Severity)
		if ri != rj {
			return ri > rj
		}
		if rep.Candidates[i].SpendUSD != rep.Candidates[j].SpendUSD {
			return rep.Candidates[i].SpendUSD > rep.Candidates[j].SpendUSD
		}
		if rep.Candidates[i].BadRunsWindow != rep.Candidates[j].BadRunsWindow {
			return rep.Candidates[i].BadRunsWindow > rep.Candidates[j].BadRunsWindow
		}
		if rep.Candidates[i].RunsWindow != rep.Candidates[j].RunsWindow {
			return rep.Candidates[i].RunsWindow > rep.Candidates[j].RunsWindow
		}
		return rep.Candidates[i].ID < rep.Candidates[j].ID
	})

	seenSpendConv := make(map[string]bool)
	for _, c := range rep.Candidates {
		if len(c.Signals) > 0 {
			rep.FlaggedCount++
			if c.ConversationID != "" {
				if !seenSpendConv[c.ConversationID] {
					seenSpendConv[c.ConversationID] = true
					rep.FlaggedSpendUSD += c.SpendUSD
				}
			} else {
				rep.FlaggedSpendUSD += c.SpendUSD
			}
		}
	}
	rep.FlaggedSpendUSD = math.Round(rep.FlaggedSpendUSD*100) / 100
	return rep, nil
}

func (s *Store) sweepActivePatrols(ctx context.Context, opts SweepOptions, cutoffUnix int64, cutoffTime time.Time, idleHumanCutoff int64) ([]SweepCandidate, int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT cs.id,
		       cs.conversation_id,
		       COALESCE(NULLIF(BTRIM(cs.title), ''), NULLIF(BTRIM(c.title), ''), 'Untitled patrol') AS title,
		       cs.user_email,
		       cs.cron_expr,
		       cs.timezone,
		       cs.prompt,
		       cs.fire_failures,
		       COALESCE(cs.last_run_at, 0),
		       (SELECT COUNT(*) FROM sched.chat_schedule_runs r
		         WHERE r.schedule_id = cs.id AND r.fired_at >= $1 AND r.outcome = 'queued') AS queued_win,
		       (SELECT COUNT(*) FROM sched.chat_schedule_runs r
		         WHERE r.schedule_id = cs.id AND r.fired_at >= $1 AND r.outcome = 'busy') AS busy_win,
		       (SELECT COUNT(*) FROM sched.chat_schedule_runs r
		          JOIN chat_input_queue q ON q.id = r.input_id
		          JOIN turns t ON t.turn_id = q.turn_id
		         WHERE r.schedule_id = cs.id AND r.fired_at >= $1 AND r.input_id <> '' AND t.status = 'error') AS err_turns_win,
		       COALESCE((SELECT SUM(tm.cost_usd) FROM turn_metrics tm
		         WHERE tm.conversation_id = cs.conversation_id AND tm.completed_at >= $2), 0) AS spend_win,
		       (SELECT COUNT(*) FROM approvals a
		         WHERE a.conversation_id = cs.conversation_id AND a.status = 'pending' AND `+notDisplayOnlyCardSQL+`) AS pending_approvals,
		       COALESCE((SELECT MAX(q.created_at) FROM chat_input_queue q
		         WHERE q.conversation_id = cs.conversation_id
		           AND q.mode NOT IN ('patrol', 'resume', 'admin')), 0) AS last_human_at,
		       (SELECT COUNT(*) FROM sched.chat_schedules cs2
		         WHERE cs2.conversation_id = cs.conversation_id
		           AND cs2.status = 'active'
		           AND cs2.cron_expr <> '') AS same_conv_active
		  FROM sched.chat_schedules cs
		  LEFT JOIN conversations c ON c.id = cs.conversation_id
		 WHERE cs.status = 'active'
		   AND cs.cron_expr <> ''
		 ORDER BY cs.id
	`, cutoffTime, cutoffUnix)
	if err != nil {
		return nil, 0, fmt.Errorf("sweep active patrols: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []SweepCandidate
	total := 0
	for rows.Next() {
		var (
			id, convID, title, email, cronExpr, tz, prompt string
			fireFailures, queuedWin, busyWin, errTurnsWin  int
			pendingApprovals, sameConvActive               int
			lastRunAt, lastHumanAt                         int64
			spendWin                                       float64
		)
		if err := rows.Scan(
			&id, &convID, &title, &email, &cronExpr, &tz, &prompt,
			&fireFailures, &lastRunAt, &queuedWin, &busyWin, &errTurnsWin,
			&spendWin, &pendingApprovals, &lastHumanAt, &sameConvActive,
		); err != nil {
			return nil, 0, fmt.Errorf("scan patrol sweep row: %w", err)
		}
		if opts.Owner != "" && !pgtext.SameEmail(email, opts.Owner) {
			continue
		}
		total++
		spendWin = math.Round(spendWin*100) / 100
		badRuns := errTurnsWin + busyWin + fireFailures

		var signals []SweepSignal
		sev := SweepSeverityOK
		addSig := func(code, sLevel, detail string) {
			signals = append(signals, SweepSignal{Code: code, Severity: sLevel, Detail: detail})
			sev = maxSeverity(sev, sLevel)
		}

		if errTurnsWin >= opts.MinBadRuns || fireFailures >= opts.MinBadRuns {
			addSig("failing_runs", SweepSeverityHigh,
				fmt.Sprintf("%s and %s in %dd", plural.Count(errTurnsWin, "failed turn", "failed turns"), plural.Count(fireFailures, "dispatch failure", "dispatch failures"), opts.LookbackDays))
		}
		if pendingApprovals > 0 {
			pSev := SweepSeverityMedium
			if busyWin > 0 || spendWin >= opts.HighSpendUSD {
				pSev = SweepSeverityHigh
			}
			addSig("pending_approval", pSev,
				fmt.Sprintf("%s waiting in chat", plural.Count(pendingApprovals, "unresolved approval card", "unresolved approval cards")))
		}
		if busyWin >= opts.MinBadRuns || (busyWin > 0 && queuedWin == 0) {
			bSev := SweepSeverityMedium
			if busyWin >= opts.MinBadRuns {
				bSev = SweepSeverityHigh
			}
			addSig("busy_skips", bSev,
				fmt.Sprintf("%s skipped as busy in %dd", plural.Count(busyWin, "scheduled run", "scheduled runs"), opts.LookbackDays))
		}
		if sameConvActive > 1 {
			addSig("duplicate_schedule", SweepSeverityMedium,
				fmt.Sprintf("%d active patrols share this conversation", sameConvActive))
		}
		humanIdle := lastHumanAt == 0 || lastHumanAt < idleHumanCutoff
		if spendWin >= opts.HighSpendUSD && humanIdle {
			sSev := SweepSeverityMedium
			if spendWin >= opts.HighSpendUSD*2 || queuedWin >= 20 {
				sSev = SweepSeverityHigh
			}
			if lastHumanAt == 0 {
				addSig("high_burn_unattended", sSev,
					fmt.Sprintf("$%.2f across %s in %dd with no human follow-up", spendWin, plural.Count(queuedWin, "run", "runs"), opts.LookbackDays))
			} else {
				addSig("high_burn_unattended", sSev,
					fmt.Sprintf("$%.2f across %s in %dd with no human activity in %dd+", spendWin, plural.Count(queuedWin, "run", "runs"), opts.LookbackDays, opts.IdleHumanDays))
			}
		}
		if looksLikeSimulationOrTest(title, prompt) && queuedWin >= opts.MinBadRuns {
			addSig("simulation_or_test", SweepSeverityLow,
				fmt.Sprintf("simulation/test patrol ran %s in %dd", plural.Word(queuedWin, "once", fmt.Sprintf("%d times", queuedWin)), opts.LookbackDays))
		}

		if len(signals) == 0 && !opts.IncludeHealthy {
			continue
		}
		schedStr := cronExpr
		if tz != "" {
			schedStr = cronExpr + " " + tz
		}
		c := SweepCandidate{
			Kind:             SweepKindPatrol,
			ID:               id,
			ConversationID:   convID,
			Title:            title,
			OwnerEmail:       email,
			Schedule:         schedStr,
			Status:           ChatScheduleStatusActive,
			RunsWindow:       queuedWin + busyWin,
			BadRunsWindow:    badRuns,
			PendingApprovals: pendingApprovals,
			SpendUSD:         spendWin,
			LastRunAt:        lastRunAt,
			LastHumanAt:      lastHumanAt,
			Severity:         sev,
			Signals:          signals,
		}
		if len(signals) > 0 {
			c.SuggestedReason = fmt.Sprintf("Paused during dead-task sweep: %s", signals[0].Detail)
			c.SuggestedNote = DefaultSweepPauseNote(c)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate patrol sweep rows: %w", err)
	}
	return out, total, nil
}

// sweepPredWaiting and sweepPredCanSpawn are what makes a recurring
// occurrence still able to run or carry its chain on; a lineage is live when
// any occurrence is, on any branch (a clone joins its source's lineage, and
// the source keeps running). An occurrence waiting to run (scheduled,
// pending) will run. One whose spawn credit is unclaimed will spawn a
// successor when it finishes, or ReconcileRecurrences will for a finished
// one, unless it was cancelled: cancel ends a chain
// (models.RecurrenceSpawnTaskStatuses). A claimed credit means the row
// spawns nothing more, whatever its park stamp says, and a park stamp alone
// cannot say who stopped a chain (the breaker and an administrator's pause
// both write it), so neither the stamp nor the newest row decides.
//
// sweepRecurringTasks lists a lineage only while one of its occurrences
// matches, and AdminPauseRecurringTask stops exactly the matching rows
// (cancels the waiting ones, claims the open credits), so whatever the scan
// lists the pause can stop, and a pause of anything else changes nothing.
// Both queries alias sched.tasks as t.
const (
	sweepPredWaiting  = `t.status IN ('scheduled', 'pending')`
	sweepPredCanSpawn = `(NOT t.recurrence_spawned AND t.status <> 'cancelled')`
	sweepPredLive     = `(` + sweepPredWaiting + ` OR ` + sweepPredCanSpawn + `)`
)

func (s *Store) sweepRecurringTasks(ctx context.Context, opts SweepOptions, cutoffTime time.Time, hasCoreUsers bool) ([]SweepCandidate, int, error) {
	ownerJoin := ""
	ownerExpr := "''"
	if hasCoreUsers {
		ownerJoin = "LEFT JOIN core.users u ON u.id = t.created_by"
		ownerExpr = "COALESCE((ARRAY_AGG(LOWER(BTRIM(u.email)) ORDER BY t.created_at DESC) FILTER (WHERE u.email IS NOT NULL AND BTRIM(u.email) <> ''))[1], '')"
	}
	// The run-health counts read only the live branches: each live
	// occurrence and the occurrences its chain ran before it, walked back
	// through previous_occurrence_id (the pointer the spawn stamps, and the
	// one the dead-letter breaker reads as "in a row") until a run ended
	// before the window. A lineage can hold a stopped chain beside a live
	// one, so counting every row would charge a chain restarted by a clone
	// (a new chain: the clone has no predecessor) with the failures of the
	// chain that was paused or parked, and flag it again before its first
	// run. A replay continues its own chain, so that chain's failures count.
	//
	// Each step back is a primary-key lookup per row (LATERAL ... LIMIT 1;
	// the LIMIT keeps the planner from turning the step into a hash join
	// that scans the whole table once per step), so the walk costs the rows
	// it visits, not chain depth times table size.
	query := fmt.Sprintf(`
		WITH RECURSIVE branch (id, prev) AS (
		    SELECT t.id, t.previous_occurrence_id
		      FROM sched.tasks t
		     WHERE t.recurrence IS NOT NULL
		       AND BTRIM(t.recurrence) <> ''
		       AND `+sweepPredLive+`
		    UNION
		    SELECT p.id, p.previous_occurrence_id
		      FROM branch b
		     CROSS JOIN LATERAL (
		           SELECT p.id, p.previous_occurrence_id
		             FROM sched.tasks p
		            WHERE p.id = NULLIF(b.prev, '')::uuid
		              AND COALESCE(p.completed_at, p.started_at, p.created_at) >= $1
		            LIMIT 1) p
		)
		SELECT COALESCE(NULLIF(t.lineage_id, ''), NULLIF(t.name, ''), t.id::text) AS grp,
		       MAX(COALESCE(NULLIF(BTRIM(t.title), ''), NULLIF(BTRIM(t.name), ''), LEFT(t.prompt, 60))) AS label,
		       %s AS owner_email,
		       MAX(COALESCE(t.recurrence, '')) AS cron_expr,
		       MAX(COALESCE(t.timezone, 'UTC')) AS tz,
		       COUNT(*) FILTER (WHERE br.id IS NOT NULL
		                          AND t.status = 'success'
		                          AND COALESCE(t.run_outcome, 'ok') IN ('', 'ok')
		                          AND COALESCE(t.completed_at, t.created_at) >= $1) AS ok_win,
		       COUNT(*) FILTER (WHERE br.id IS NOT NULL
		                          AND t.status IN ('error', 'dead_lettered')
		                          AND COALESCE(t.completed_at, t.started_at, t.created_at) >= $1) AS err_win,
		       COUNT(*) FILTER (WHERE br.id IS NOT NULL
		                          AND t.status = 'success'
		                          AND t.run_outcome IS NOT NULL
		                          AND t.run_outcome NOT IN ('', 'ok')
		                          AND COALESCE(t.completed_at, t.created_at) >= $1) AS bad_outcome_win,
		       COALESCE(MAX(t.skip_count) FILTER (WHERE br.id IS NOT NULL AND t.last_skip_at >= $1), 0) AS max_skips,
		       COALESCE(FLOOR(EXTRACT(EPOCH FROM MAX(COALESCE(t.completed_at, t.started_at, t.created_at))))::bigint, 0) AS last_ts
		  FROM sched.tasks t
		  LEFT JOIN (SELECT DISTINCT id FROM branch) br ON br.id = t.id
		  %s
		 WHERE t.recurrence IS NOT NULL
		   AND BTRIM(t.recurrence) <> ''
		 GROUP BY 1
		HAVING COUNT(*) FILTER (WHERE `+sweepPredLive+`) > 0
	`, ownerExpr, ownerJoin)

	rows, err := s.db.QueryContext(ctx, query, cutoffTime)
	if err != nil {
		return nil, 0, fmt.Errorf("sweep recurring tasks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []SweepCandidate
	total := 0
	for rows.Next() {
		var (
			grp, label, ownerEmail, cronExpr, tz   string
			okWin, errWin, badOutcomeWin, maxSkips int
			lastTS                                 int64
		)
		if err := rows.Scan(
			&grp, &label, &ownerEmail, &cronExpr, &tz,
			&okWin, &errWin, &badOutcomeWin, &maxSkips, &lastTS,
		); err != nil {
			return nil, 0, fmt.Errorf("scan task sweep row: %w", err)
		}
		if opts.Owner != "" && !pgtext.SameEmail(ownerEmail, opts.Owner) {
			continue
		}
		// HAVING keeps live lineages only (sweepPredWaiting,
		// sweepPredCanSpawn): one that ended, was cancelled, or was stopped by
		// the breaker or an administrator has nothing left to pause, so it is
		// not a candidate, as a paused patrol is not.
		total++
		runsWin := okWin + errWin + badOutcomeWin
		badRuns := errWin + badOutcomeWin

		var signals []SweepSignal
		sev := SweepSeverityOK
		addSig := func(code, sLevel, detail string) {
			signals = append(signals, SweepSignal{Code: code, Severity: sLevel, Detail: detail})
			sev = maxSeverity(sev, sLevel)
		}

		if errWin >= opts.MinBadRuns || (errWin > 0 && okWin == 0) {
			addSig("failing_runs", SweepSeverityHigh,
				fmt.Sprintf("%s vs %d ok in %dd", plural.Count(errWin, "error/dead-letter run", "error/dead-letter runs"), okWin, opts.LookbackDays))
		}
		if badOutcomeWin >= opts.MinBadRuns || (badOutcomeWin > 0 && okWin == 0) {
			addSig("blocked_or_degraded", SweepSeverityHigh,
				fmt.Sprintf("%s vs %d ok in %dd", plural.Count(badOutcomeWin, "blocked/degraded run", "blocked/degraded runs"), okWin, opts.LookbackDays))
		}
		if maxSkips >= opts.MinBadRuns && okWin == 0 {
			addSig("repeated_skips", SweepSeverityMedium,
				fmt.Sprintf("%s with 0 healthy runs in %dd", plural.Count(maxSkips, "skipped run", "skipped runs"), opts.LookbackDays))
		}

		if len(signals) == 0 && !opts.IncludeHealthy {
			continue
		}
		schedStr := cronExpr
		if tz != "" {
			schedStr = cronExpr + " " + tz
		}
		c := SweepCandidate{
			Kind:          SweepKindTask,
			ID:            grp,
			Title:         label,
			OwnerEmail:    ownerEmail,
			Schedule:      schedStr,
			Status:        "scheduled",
			RunsWindow:    runsWin,
			BadRunsWindow: badRuns,
			LastRunAt:     lastTS,
			Severity:      sev,
			Signals:       signals,
		}
		if len(signals) > 0 {
			c.SuggestedReason = fmt.Sprintf("Paused during dead-task sweep: %s", signals[0].Detail)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate task sweep rows: %w", err)
	}
	return out, total, nil
}

// AdminPauseRecurringTask parks a recurring task lineage and cancels any
// future scheduled occurrences so it stops burning runs until resumed. It
// stops exactly what sweepPredWaiting and sweepPredCanSpawn match, on every
// branch of the lineage; when nothing matches (an earlier pause, the breaker,
// the schedule's own end, or its owner's cancel already stopped it) it
// changes and records nothing and reports AlreadyPaused.
func (s *Store) AdminPauseRecurringTask(ctx context.Context, a AdminActor, idOrLineage, reason string) (AdminPauseTaskResult, error) {
	if s == nil || s.db == nil {
		return AdminPauseTaskResult{}, errors.New("store is not initialized")
	}
	if err := a.validate(); err != nil {
		return AdminPauseTaskResult{}, err
	}
	why, err := cleanAdminReason(reason)
	if err != nil {
		return AdminPauseTaskResult{}, err
	}
	key := strings.TrimSpace(idOrLineage)
	if key == "" {
		return AdminPauseTaskResult{}, errors.New("task id or lineage is required")
	}

	var hasSchedTasks, hasCoreUsers bool
	if err := s.db.QueryRowContext(ctx, `
		SELECT to_regclass('sched.tasks') IS NOT NULL,
		       to_regclass('core.users') IS NOT NULL
	`).Scan(&hasSchedTasks, &hasCoreUsers); err != nil {
		return AdminPauseTaskResult{}, err
	}
	if !hasSchedTasks {
		return AdminPauseTaskResult{}, errors.New("sched.tasks table is not available")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AdminPauseTaskResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	// Resolve the matching lineage: exact match first, otherwise require an
	// unambiguous 8+ char prefix matching exactly one distinct lineage.
	ownerJoin := ""
	ownerExpr := "''"
	if hasCoreUsers {
		ownerJoin = "LEFT JOIN core.users u ON u.id = t.created_by"
		ownerExpr = "COALESCE(LOWER(BTRIM(u.email)), '')"
	}
	var lineage string
	err = tx.QueryRowContext(ctx, `
		SELECT COALESCE(NULLIF(lineage_id, ''), NULLIF(name, ''), id::text) AS grp
		  FROM sched.tasks
		 WHERE recurrence IS NOT NULL AND BTRIM(recurrence) <> ''
		   AND (lineage_id = $1 OR name = $1 OR id::text = $1)
		 LIMIT 1
	`, key).Scan(&lineage)
	if errors.Is(err, sql.ErrNoRows) {
		if len(key) < MinChatScheduleIDPrefix {
			return AdminPauseTaskResult{}, fmt.Errorf("recurring task %q not found", key)
		}
		pRows, qErr := tx.QueryContext(ctx, `
			SELECT DISTINCT COALESCE(NULLIF(lineage_id, ''), NULLIF(name, ''), id::text) AS grp
			  FROM sched.tasks
			 WHERE recurrence IS NOT NULL AND BTRIM(recurrence) <> ''
			   AND (lineage_id LIKE $1 || '%' OR id::text LIKE $1 || '%')
			 LIMIT 2
		`, key)
		if qErr != nil {
			return AdminPauseTaskResult{}, fmt.Errorf("resolve recurring task prefix %q: %w", key, qErr)
		}
		var matches []string
		for pRows.Next() {
			var g string
			if sErr := pRows.Scan(&g); sErr != nil {
				_ = pRows.Close()
				return AdminPauseTaskResult{}, sErr
			}
			matches = append(matches, g)
		}
		if rErr := pRows.Err(); rErr != nil {
			_ = pRows.Close()
			return AdminPauseTaskResult{}, rErr
		}
		_ = pRows.Close()
		switch len(matches) {
		case 0:
			return AdminPauseTaskResult{}, fmt.Errorf("recurring task %q not found", key)
		case 1:
			lineage = matches[0]
		default:
			return AdminPauseTaskResult{}, fmt.Errorf("recurring task prefix %q is ambiguous (matches multiple lineages); pass a longer ID", key)
		}
	} else if err != nil {
		return AdminPauseTaskResult{}, fmt.Errorf("resolve recurring task %q: %w", key, err)
	}

	// Lock every recurring row in this lineage first so a finishing occurrence
	// cannot spawn a successor between our cancellation and park updates.
	lockRows, err := tx.QueryContext(ctx, `
		SELECT id::text
		  FROM sched.tasks
		 WHERE COALESCE(NULLIF(lineage_id, ''), NULLIF(name, ''), id::text) = $1
		   AND recurrence IS NOT NULL AND BTRIM(recurrence) <> ''
		 ORDER BY id
		 FOR UPDATE
	`, lineage)
	if err != nil {
		return AdminPauseTaskResult{}, fmt.Errorf("lock recurring task lineage %q: %w", lineage, err)
	}
	for lockRows.Next() {
		var _id string
		if err := lockRows.Scan(&_id); err != nil {
			_ = lockRows.Close()
			return AdminPauseTaskResult{}, err
		}
	}
	if err := lockRows.Err(); err != nil {
		_ = lockRows.Close()
		return AdminPauseTaskResult{}, err
	}
	_ = lockRows.Close()

	// Title and owner come from the newest occurrence.
	var title, ownerEmail string
	metaQ := fmt.Sprintf(`
		SELECT COALESCE(NULLIF(BTRIM(t.title), ''), NULLIF(BTRIM(t.name), ''), LEFT(t.prompt, 60)),
		       %s
		  FROM sched.tasks t
		  %s
		 WHERE COALESCE(NULLIF(t.lineage_id, ''), NULLIF(t.name, ''), t.id::text) = $1
		   AND t.recurrence IS NOT NULL AND BTRIM(t.recurrence) <> ''
		 ORDER BY t.created_at DESC, t.id DESC
		 LIMIT 1
	`, ownerExpr, ownerJoin)
	if err := tx.QueryRowContext(ctx, metaQ, lineage).Scan(&title, &ownerEmail); err != nil {
		return AdminPauseTaskResult{}, fmt.Errorf("read recurring task metadata %q: %w", lineage, err)
	}

	// Cancel any future scheduled/pending recurring occurrences in this locked
	// lineage (excluding independent one-time reruns that cleared recurrence).
	res, err := tx.ExecContext(ctx, `
		UPDATE sched.tasks AS t
		   SET status = 'cancelled',
		       completed_at = COALESCE(completed_at, now()),
		       recurrence_spawned = TRUE,
		       recurrence_parked_reason = CASE WHEN recurrence_parked_at IS NULL THEN $2 ELSE recurrence_parked_reason END,
		       recurrence_parked_at = COALESCE(recurrence_parked_at, now())
		 WHERE COALESCE(NULLIF(lineage_id, ''), NULLIF(name, ''), id::text) = $1
		   AND recurrence IS NOT NULL AND BTRIM(recurrence) <> ''
		   AND `+sweepPredWaiting+`
	`, lineage, why)
	if err != nil {
		return AdminPauseTaskResult{}, fmt.Errorf("cancel scheduled occurrences: %w", err)
	}
	cancelled, _ := res.RowsAffected()

	// Claim every open spawn credit in this locked lineage (an occurrence in
	// flight, waiting on input or a wake, or finished with its successor not
	// spawned yet) and park the row, so neither a finishing run nor recurrence
	// reconciliation can spawn a successor. The row keeps running; the park
	// stamp is what the owner reads for why the schedule stopped. Cancelled
	// rows are left alone: cancel already ended their chain. A row parked
	// already keeps its stamp and its reason.
	parkRes, err := tx.ExecContext(ctx, `
		UPDATE sched.tasks AS t
		   SET recurrence_spawned = TRUE,
		       recurrence_parked_reason = CASE WHEN recurrence_parked_at IS NULL THEN $2 ELSE recurrence_parked_reason END,
		       recurrence_parked_at = COALESCE(recurrence_parked_at, now())
		 WHERE COALESCE(NULLIF(lineage_id, ''), NULLIF(name, ''), id::text) = $1
		   AND recurrence IS NOT NULL AND BTRIM(recurrence) <> ''
		   AND `+sweepPredCanSpawn+`
	`, lineage, why)
	if err != nil {
		return AdminPauseTaskResult{}, fmt.Errorf("park lineage occurrences: %w", err)
	}
	parked, _ := parkRes.RowsAffected()

	// Nothing to cancel and no credit to claim: the lineage was stopped
	// already (an earlier pause, the breaker, its end, or its owner's cancel).
	// Like re-pausing a paused patrol, that changes nothing, so it records
	// nothing either (the transaction rolls back): no task_pause row for every
	// repeat of a sweep.
	if cancelled == 0 && parked == 0 {
		return AdminPauseTaskResult{
			LineageID:     lineage,
			Title:         title,
			OwnerEmail:    ownerEmail,
			AlreadyPaused: true,
		}, nil
	}

	if err := recordAdminAction(ctx, tx, a, "task_pause", "", lineage, why, "cancelled "+plural.Count(cancelled, "scheduled run", "scheduled runs")); err != nil {
		return AdminPauseTaskResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return AdminPauseTaskResult{}, err
	}
	return AdminPauseTaskResult{
		LineageID:     lineage,
		Title:         title,
		OwnerEmail:    ownerEmail,
		CancelledRuns: int(cancelled),
	}, nil
}

// AdminSweepPause politely pauses a batch of patrols and/or recurring tasks,
// optionally pinning a credits/usage-limits note on each paused patrol's chat.
func (s *Store) AdminSweepPause(ctx context.Context, a AdminActor, req AdminSweepPauseRequest) (AdminSweepPauseResult, error) {
	if s == nil || s.db == nil {
		return AdminSweepPauseResult{}, errors.New("store is not initialized")
	}
	if err := a.validate(); err != nil {
		return AdminSweepPauseResult{}, err
	}
	why, err := cleanAdminReason(req.Reason)
	if err != nil {
		return AdminSweepPauseResult{}, err
	}
	if len(req.Items) == 0 {
		return AdminSweepPauseResult{}, errors.New("at least one item is required")
	}
	if len(req.Items) > MaxSweepPauseBatch {
		return AdminSweepPauseResult{}, fmt.Errorf("too many items (%d > %d)", len(req.Items), MaxSweepPauseBatch)
	}

	out := AdminSweepPauseResult{
		Results: make([]SweepPauseItemResult, 0, len(req.Items)),
	}
	for _, item := range req.Items {
		kind := strings.ToLower(strings.TrimSpace(item.Kind))
		id := strings.TrimSpace(item.ID)
		res := SweepPauseItemResult{Kind: kind, ID: id}
		switch kind {
		case SweepKindPatrol:
			before, err := s.AdminGetChatSchedule(ctx, id)
			if err != nil {
				res.Error = err.Error()
				out.FailedCount++
				out.Results = append(out.Results, res)
				continue
			}
			res.ID = before.ID
			res.Title = before.Title
			res.OwnerEmail = before.UserEmail
			if before.Status == ChatScheduleStatusPaused {
				res.AlreadyPaused = true
			} else {
				after, err := s.AdminSetChatScheduleStatus(ctx, a, before.ID, ChatScheduleStatusPaused, why)
				if err != nil {
					res.Error = err.Error()
					out.FailedCount++
					out.Results = append(out.Results, res)
					continue
				}
				res.Paused = true
				res.Title = after.Title
				out.PausedCount++
			}
			if req.PinNote && before.ConversationID != "" {
				noteText := strings.TrimSpace(req.NoteText)
				if noteText == "" {
					noteText = DefaultSweepPauseNoteGeneric(res.Title, why)
				}
				var expect *int64
				if !req.ReplaceExistingNote {
					zero := int64(0)
					expect = &zero
				}
				if _, err := s.AdminSetNoteIfUnchanged(ctx, a, before.ConversationID, noteText, expect); err != nil {
					if errors.Is(err, ErrAdminNoteChanged) {
						res.NoteSkippedExisting = true
					} else {
						res.Error = fmt.Sprintf("paused, but pinning note failed: %v", err)
						out.FailedCount++
					}
				} else {
					res.NotePinned = true
				}
			}
		case SweepKindTask:
			tRes, err := s.AdminPauseRecurringTask(ctx, a, id, why)
			if err != nil {
				res.Error = err.Error()
				out.FailedCount++
				out.Results = append(out.Results, res)
				continue
			}
			res.ID = tRes.LineageID
			res.Title = tRes.Title
			res.OwnerEmail = tRes.OwnerEmail
			res.AlreadyPaused = tRes.AlreadyPaused
			res.CancelledRuns = tRes.CancelledRuns
			if !tRes.AlreadyPaused {
				res.Paused = true
				out.PausedCount++
			}
		default:
			res.Error = fmt.Sprintf("unknown item kind %q (must be patrol or task)", item.Kind)
			out.FailedCount++
		}
		out.Results = append(out.Results, res)
	}
	return out, nil
}
