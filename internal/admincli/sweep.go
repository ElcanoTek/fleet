package admincli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/store"
)

// cmdSweep implements `fleet sweep` — dead-task and patrol sweep / cost-overrun
// protector:
//
//	fleet sweep [scan] [--days N] [--kind patrol|task] [--owner EMAIL]
//	                   [--min-bad-runs N] [--high-spend-usd F] [--idle-human-days N]
//	                   [--all] [--json]
//	fleet sweep pause  (--patrol ID[,ID...] | --task ID[,ID...] | --all-flagged)
//	                   [--severity high|medium|low] [--days N] [--kind patrol|task] [--owner EMAIL]
//	                   --reason TEXT [--note TEXT | --no-note] [--as WHO]
//	                   [--dry-run] [--yes] [--json]
func cmdSweep(argv []string) int {
	if len(argv) == 0 {
		return sweepScan(nil, os.Stdout)
	}
	switch argv[0] {
	case "scan", "list", "ls":
		return sweepScan(argv[1:], os.Stdout)
	case "pause":
		return sweepPause(argv[1:], os.Stdout, os.Stderr)
	case "-h", "--help", "help":
		fmt.Fprint(os.Stderr, sweepUsage)
		return 0
	default:
		if strings.HasPrefix(argv[0], "-") {
			return sweepScan(argv, os.Stdout)
		}
		return errf(1, "unknown sweep subcommand %q\n\n%s", argv[0], sweepUsage)
	}
}

const sweepUsage = `fleet sweep — detect and politely pause dead or high-burn patrols and recurring tasks

  fleet sweep [scan] [--days N] [--kind patrol|task] [--owner EMAIL]
                     [--min-bad-runs N] [--high-spend-usd F] [--idle-human-days N]
                     [--all] [--json]
  fleet sweep pause  (--patrol ID[,ID...] | --task ID[,ID...] | --all-flagged)
                     [--severity high|medium|low] [--days N] [--kind patrol|task] [--owner EMAIL]
                     --reason TEXT [--note TEXT | --no-note] [--as WHO]
                     [--dry-run] [--yes] [--json]

By default, 'fleet sweep' is strictly read-only. 'fleet sweep pause' previews
what would be paused unless --yes is passed, records every pause in
chat.admin_actions, and pins a polite credits/usage-limits note on paused
patrol chats (disable with --no-note).
`

type sweepAdminStore interface {
	AdminSweepDeadWork(ctx context.Context, opts store.SweepOptions) (store.SweepReport, error)
	AdminSweepPause(ctx context.Context, a store.AdminActor, req store.AdminSweepPauseRequest) (store.AdminSweepPauseResult, error)
}

var openSweepStore = func(dbURL string) (sweepAdminStore, func(), int) {
	st, code := openChatStore(dbURL)
	if st == nil {
		return nil, func() {}, code
	}
	return st, func() { _ = st.Close() }, 0
}

func sweepScan(argv []string, out io.Writer) int {
	fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "Fleet Postgres DSN")
	days := fs.Int("days", store.DefaultSweepLookbackDays, "lookback window in days (1..90)")
	kind := fs.String("kind", "", "filter to 'patrol' or 'task'")
	owner := fs.String("owner", "", "filter to one owner email")
	minBad := fs.Int("min-bad-runs", store.DefaultSweepMinBadRuns, "minimum bad/skipped runs to flag")
	highSpend := fs.Float64("high-spend-usd", store.DefaultSweepHighSpendUSD, "spend/credits threshold for unattended patrols")
	idleHuman := fs.Int("idle-human-days", store.DefaultSweepIdleHumanDays, "days without human follow-up for unattended patrols")
	includeAll := fs.Bool("all", false, "include healthy active patrols and recurring tasks")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	if fs.NArg() > 0 {
		return errf(1, "unexpected argument %q", fs.Arg(0))
	}
	k := strings.ToLower(strings.TrimSpace(*kind))
	if k != "" && k != store.SweepKindPatrol && k != store.SweepKindTask {
		return errf(1, "--kind must be 'patrol' or 'task'")
	}

	st, closeFn, code := openSweepStore(*dbURL)
	if st == nil {
		return code
	}
	defer closeFn()

	rep, err := st.AdminSweepDeadWork(context.Background(), store.SweepOptions{
		LookbackDays:   *days,
		HighSpendUSD:   *highSpend,
		MinBadRuns:     *minBad,
		IdleHumanDays:  *idleHuman,
		IncludeHealthy: *includeAll,
		Kind:           k,
		Owner:          *owner,
	})
	if err != nil {
		return errf(1, "sweep: %v", err)
	}
	if *asJSON {
		return writeJSONOut(out, rep)
	}

	fmt.Fprintf(out, "Dead-task sweep (%dd lookback): %d flagged of %s + %s (flagged spend: $%.2f)\n\n",
		rep.LookbackDays, rep.FlaggedCount, plural.Count(rep.TotalActivePatrols, "active patrol", "active patrols"),
		plural.Count(rep.TotalActiveTasks, "active recurring task", "active recurring tasks"), rep.FlaggedSpendUSD)
	if len(rep.Candidates) == 0 {
		fmt.Fprintln(out, "No dead, failing, or high-burn patrols or recurring tasks found.")
		return 0
	}

	rows := make([][]string, 0, len(rep.Candidates))
	for _, c := range rep.Candidates {
		sigParts := make([]string, 0, len(c.Signals))
		for _, sig := range c.Signals {
			sigParts = append(sigParts, sig.Code+": "+sig.Detail)
		}
		sigText := strings.Join(sigParts, "; ")
		if sigText == "" {
			sigText = "healthy"
		}
		spendStr := "-"
		if c.Kind == store.SweepKindPatrol {
			spendStr = fmt.Sprintf("$%.2f", c.SpendUSD)
		}
		rows = append(rows, []string{
			strings.ToUpper(c.Severity),
			c.Kind,
			shortScheduleID(c.ID),
			truncateRunes(c.Title, 34),
			c.OwnerEmail,
			fmt.Sprintf("%d/%d", c.BadRunsWindow, c.RunsWindow),
			spendStr,
			truncateRunes(sigText, 72),
		})
	}
	if err := renderTable(out, []string{"SEV", "KIND", "ID", "TITLE", "OWNER", "BAD/RUNS", "SPEND", "SIGNALS"}, rows); err != nil {
		return errf(1, "%v", err)
	}
	return 0
}

func sweepPause(argv []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("sweep pause", flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "Fleet Postgres DSN")
	patrolIDs := fs.String("patrol", "", "comma-separated patrol schedule IDs (or 8+ char prefixes) to pause")
	taskIDs := fs.String("task", "", "comma-separated recurring task lineage/task IDs to pause")
	allFlagged := fs.Bool("all-flagged", false, "pause all flagged items from the sweep")
	severity := fs.String("severity", store.SweepSeverityHigh, "minimum severity for --all-flagged (high, medium, low)")
	days := fs.Int("days", store.DefaultSweepLookbackDays, "lookback window in days (for --all-flagged)")
	kind := fs.String("kind", "", "filter --all-flagged to 'patrol' or 'task'")
	owner := fs.String("owner", "", "filter --all-flagged to one owner email")
	reason := fs.String("reason", "", "operator reason (required; recorded in audit log and chat notice)")
	note := fs.String("note", "", "custom pinned note for paused patrol chats (default: polite credits/usage-limits note)")
	noNote := fs.Bool("no-note", false, "do not pin a chat note on paused patrols")
	replaceNote := fs.Bool("replace-note", false, "replace an existing pinned note on paused patrol chats (default preserves existing notes)")
	as := fs.String("as", "", "operator name/email recorded in chat.admin_actions")
	dryRun := fs.Bool("dry-run", false, "preview without making changes")
	yes := fs.Bool("yes", false, "execute the pause (without --yes, prints a preview)")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	if fs.NArg() > 0 {
		return errf(1, "unexpected argument %q", fs.Arg(0))
	}
	if strings.TrimSpace(*reason) == "" {
		return errf(1, "--reason is required")
	}

	st, closeFn, code := openSweepStore(*dbURL)
	if st == nil {
		return code
	}
	defer closeFn()

	items, earlyExit, ok := collectSweepPauseItems(st, *patrolIDs, *taskIDs, *allFlagged, *severity, *days, *kind, *owner, out)
	if !ok {
		return earlyExit
	}

	pinNote := !*noNote
	notePreview := strings.TrimSpace(*note)
	if pinNote && notePreview == "" {
		notePreview = store.DefaultSweepPauseNoteGeneric("this patrol", *reason)
	}

	if *dryRun || !*yes {
		return printSweepPausePreview(out, items, *reason, pinNote, notePreview, *asJSON)
	}

	res, err := executeSweepPauseBatches(st, cliAdminActor(*as), items, *reason, pinNote, strings.TrimSpace(*note), *replaceNote)
	if err != nil {
		return errf(1, "sweep pause: %v", err)
	}
	return printSweepPauseResult(out, errOut, res, *asJSON)
}

func collectSweepPauseItems(st sweepAdminStore, patrolCSV, taskCSV string, allFlagged bool, severity string, days int, kind, owner string, out io.Writer) ([]store.SweepPauseItem, int, bool) {
	var items []store.SweepPauseItem
	for _, raw := range strings.Split(patrolCSV, ",") {
		if id := strings.TrimSpace(raw); id != "" {
			items = append(items, store.SweepPauseItem{Kind: store.SweepKindPatrol, ID: id})
		}
	}
	for _, raw := range strings.Split(taskCSV, ",") {
		if id := strings.TrimSpace(raw); id != "" {
			items = append(items, store.SweepPauseItem{Kind: store.SweepKindTask, ID: id})
		}
	}
	if allFlagged {
		minRank := severityRankCLI(strings.ToLower(strings.TrimSpace(severity)))
		if minRank == 0 {
			return nil, errf(1, "--severity must be high, medium, or low"), false
		}
		rep, err := st.AdminSweepDeadWork(context.Background(), store.SweepOptions{
			LookbackDays: days,
			Kind:         kind,
			Owner:        owner,
		})
		if err != nil {
			return nil, errf(1, "sweep scan: %v", err), false
		}
		for _, c := range rep.Candidates {
			if len(c.Signals) > 0 && severityRankCLI(c.Severity) >= minRank {
				items = append(items, store.SweepPauseItem{Kind: c.Kind, ID: c.ID})
			}
		}
	}
	if len(items) == 0 {
		if allFlagged {
			fmt.Fprintln(out, "No matching flagged items to pause.")
			return nil, 0, false
		}
		return nil, errf(1, "specify --patrol ID, --task ID, or --all-flagged"), false
	}
	return items, 0, true
}

func printSweepPausePreview(out io.Writer, items []store.SweepPauseItem, reason string, pinNote bool, notePreview string, asJSON bool) int {
	if asJSON {
		return writeJSONOut(out, map[string]any{
			"dry_run":  true,
			"items":    items,
			"reason":   reason,
			"pin_note": pinNote,
			"note":     notePreview,
		})
	}
	fmt.Fprintf(out, "Preview (no changes made; pass --yes to execute): would pause %s:\n", plural.Count(len(items), "item", "items"))
	for _, it := range items {
		fmt.Fprintf(out, "  - [%s] %s\n", it.Kind, it.ID)
	}
	fmt.Fprintf(out, "Reason: %s\n", reason)
	if pinNote {
		fmt.Fprintf(out, "Pinned patrol note: %s\n", notePreview)
	} else {
		fmt.Fprintln(out, "Pinned patrol note: disabled (--no-note)")
	}
	return 0
}

func executeSweepPauseBatches(st sweepAdminStore, actor store.AdminActor, items []store.SweepPauseItem, reason string, pinNote bool, noteText string, replaceNote bool) (store.AdminSweepPauseResult, error) {
	var res store.AdminSweepPauseResult
	for i := 0; i < len(items); i += store.MaxSweepPauseBatch {
		end := i + store.MaxSweepPauseBatch
		if end > len(items) {
			end = len(items)
		}
		batchRes, err := st.AdminSweepPause(context.Background(), actor, store.AdminSweepPauseRequest{
			Items:               items[i:end],
			Reason:              reason,
			PinNote:             pinNote,
			NoteText:            noteText,
			ReplaceExistingNote: replaceNote,
		})
		if err != nil {
			return res, err
		}
		res.PausedCount += batchRes.PausedCount
		res.FailedCount += batchRes.FailedCount
		res.Results = append(res.Results, batchRes.Results...)
	}
	return res, nil
}

func printSweepPauseResult(out, errOut io.Writer, res store.AdminSweepPauseResult, asJSON bool) int {
	if asJSON {
		if code := writeJSONOut(out, res); code != 0 {
			return code
		}
		if res.FailedCount > 0 {
			return 1
		}
		return 0
	}
	fmt.Fprintf(out, "Paused %s (%d failed):\n", plural.Count(res.PausedCount, "item", "items"), res.FailedCount)
	for _, r := range res.Results {
		state := "paused"
		if r.Error != "" {
			state = "ERROR: " + r.Error
		} else if r.AlreadyPaused {
			state = "already paused"
		}
		extra := ""
		if r.NotePinned {
			extra += " · note pinned"
		} else if r.NoteSkippedExisting {
			extra += " · existing note preserved"
		}
		if r.CancelledRuns > 0 {
			extra += fmt.Sprintf(" · %s cancelled", plural.Count(r.CancelledRuns, "scheduled run", "scheduled runs"))
		}
		fmt.Fprintf(out, "  - [%s] %s (%s) — %s%s\n", r.Kind, shortScheduleID(r.ID), r.Title, state, extra)
	}
	if res.FailedCount > 0 {
		fmt.Fprintln(errOut, "One or more items failed to pause.")
		return 1
	}
	return 0
}

func severityRankCLI(s string) int {
	switch s {
	case store.SweepSeverityHigh:
		return 3
	case store.SweepSeverityMedium:
		return 2
	case store.SweepSeverityLow:
		return 1
	default:
		return 0
	}
}
