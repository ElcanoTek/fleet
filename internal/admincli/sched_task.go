package admincli

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/cron"
	"github.com/ElcanoTek/fleet/internal/cronzone"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/sched/db"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
)

// taskExportVersion is the envelope schema version. Bump only on an incompatible
// shape change; import rejects an unknown version rather than guessing.
const taskExportVersion = 1

// taskExportEnvelope is the versioned JSON wrapper for `sched task export|import`.
// It carries full Task definitions so a round-trip preserves every field
// (including ID/CreatedAt/Status) — the basis for backup / version-control /
// cross-box migration.
type taskExportEnvelope struct {
	Version int            `json:"version"`
	Tasks   []*models.Task `json:"tasks"`
}

// cmdSchedTask dispatches `fleet sched task list|export|import|set-model|set-credentials|set-description|set-limits|set-owner|tag|estimate|batch-create`.
func cmdSchedTask(argv []string) int {
	if len(argv) < 1 {
		return errf(1, "usage: fleet sched task list|export|import|set-model|set-credentials|set-description|set-limits|set-owner|tag|estimate|batch-create")
	}
	switch argv[0] {
	case "list", "ls":
		return schedTaskList(argv[1:])
	case "export":
		return schedTaskExport(argv[1:])
	case "import":
		return schedTaskImport(argv[1:])
	case "set-model":
		return schedTaskSetModel(argv[1:])
	case "set-credentials":
		return schedTaskSetCredentials(argv[1:])
	case "set-description":
		return schedTaskSetDescription(argv[1:])
	case "set-limits":
		return schedTaskSetLimits(argv[1:])
	case "set-owner", "assign-owner":
		return schedTaskSetOwner(argv[1:])
	case "tag":
		return schedTaskTag(argv[1:])
	case "estimate":
		return schedTaskEstimate(argv[1:])
	case "batch-create":
		return schedTaskBatchCreate(argv[1:])
	default:
		return errf(1, "unknown sched task subcommand %q (want list|export|import|set-model|set-credentials|set-description|set-limits|set-owner|tag|estimate|batch-create)", argv[0])
	}
}

// taskListStore is the storage subset `sched task list` needs — narrow so the
// rendering is testable without a live DB. *storage.Storage satisfies it.
type taskListStore interface {
	GetTasksFiltered(filter db.TaskFilter, limit, offset int) ([]*models.Task, int, error)
}

var _ taskListStore = (*storage.Storage)(nil)

// renderTable writes one header row plus rows through a tabwriter — the ONE
// renderer for the list family (sched task/dlq/user list, notes list, chat user
// list, admin list), so every listing has the same shape: a header naming the
// columns, aligned cells, no trailing summary on stdout. The headerless
// tab-joined lines the smaller lists used to print were greppable but
// unlabeled — a `notes list` row read "slug v3 published Title" with nothing
// saying which field was which.
func renderTable(w io.Writer, header []string, rows [][]string) error {
	tw := tabwriter.NewWriter(w, 2, 8, 2, ' ', 0)
	fmt.Fprintln(tw, strings.Join(header, "\t"))
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	return tw.Flush()
}

// schedTaskList implements `fleet sched task list` (#722) — the daily-driver
// read the v1 operator tooling had and fleet lacked (the workaround was
// `task export | jq` or the web UI):
//
//	fleet sched task list [--status scheduled] [--limit 50] [--json]
//
// Tasks print most-recent-first (created_at DESC, matching the dashboard).
func schedTaskList(argv []string) int {
	fs := flag.NewFlagSet("sched task list", flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "sched Postgres DSN")
	status := fs.String("status", "", "filter by status: scheduled|pending|leased|running|success|error|cancelled|dead_lettered|paused_awaiting_input|paused_awaiting_wake")
	limit := fs.Int("limit", 50, "maximum tasks to print (most recent first)")
	asJSON := fs.Bool("json", false, "emit the tasks as a JSON array")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	if *limit < 1 {
		return errf(1, "--limit must be positive")
	}
	if s := strings.TrimSpace(*status); s != "" && !validTaskStatusFilter(s) {
		return errf(1, "unknown --status %q (want scheduled|pending|leased|running|success|error|cancelled|dead_lettered|paused_awaiting_input|paused_awaiting_wake)", s)
	}

	st, code := openSchedStorage(*dbURL)
	if st == nil {
		return code
	}
	defer st.Close()

	if err := listTasks(st, os.Stdout, os.Stderr, strings.TrimSpace(*status), *limit, *asJSON); err != nil {
		return errf(5, "list tasks: %v", err)
	}
	return 0
}

// listTasks fetches + renders the task list. Split from schedTaskList so the
// output shape is unit-testable against a fake store: the table goes to w, the
// "no tasks match" / "showing N of M" notes to errW (stderr in production, so a
// piped `task list | wc -l` counts rows only) — injected rather than os.Stderr
// so the tests can assert the notes land on the right stream.
func listTasks(st taskListStore, w, errW io.Writer, status string, limit int, asJSON bool) error {
	filter := db.TaskFilter{}
	if status != "" {
		filter.Status = &status
	}
	tasks, total, err := st.GetTasksFiltered(filter, limit, 0)
	if err != nil {
		return err
	}

	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(tasks)
	}

	if len(tasks) == 0 {
		fmt.Fprintln(errW, "no tasks match")
		return nil
	}
	rows := make([][]string, 0, len(tasks))
	for _, t := range tasks {
		rows = append(rows, []string{shortID(t.ID), taskLabel(t), taskStatus(t), fmt.Sprint(t.Priority), taskSchedule(t), taskModel(t)})
	}
	if err := renderTable(w, []string{"ID", "LABEL", "STATUS", "PRI", "SCHEDULE", "MODEL"}, rows); err != nil {
		return err
	}
	if total > len(tasks) {
		fmt.Fprintf(errW, "showing %d of %s; raise --limit or add --status to narrow\n", len(tasks), plural.Count(total, "task", "tasks"))
	}
	return nil
}

// taskStatus renders the status column: the lifecycle status, qualified by
// the run outcome when there is one (migration 074) — "success (blocked)" for
// a run whose declared completion clause recorded a blocked outcome, so a
// dashboard that stopped updating does not list as a plain success, and
// "dead_lettered (connector_unavailable)" for a connector-outage dead-letter.
func taskStatus(t *models.Task) string {
	if t.RunOutcome != nil && *t.RunOutcome != "" {
		return string(t.Status) + " (" + *t.RunOutcome + ")"
	}
	return string(t.Status)
}

// validTaskStatusFilter guards --status against typos so a misspelled filter
// errors instead of silently printing nothing. Mirrors the models.TaskStatus
// constants (which have no all-statuses validator to reuse).
func validTaskStatusFilter(s string) bool {
	switch models.TaskStatus(s) {
	case models.TaskStatusScheduled, models.TaskStatusPending, models.TaskStatusLeased,
		models.TaskStatusRunning, models.TaskStatusSuccess,
		models.TaskStatusError, models.TaskStatusCancelled, models.TaskStatusDeadLettered,
		models.TaskStatusPausedAwaitingInput, models.TaskStatusPausedAwaitingWake:
		return true
	default:
		return false
	}
}

// shortID is the first UUID group — unambiguous enough for a terminal listing
// and paste-completable via the web UI / export when the full ID is needed.
func shortID(id uuid.UUID) string { return id.String()[:8] }

// taskLabel is the task's operator-facing label: the operator-assigned Name,
// then the chat-supplied Title — Name is deliberately cleared on every
// recurrence occurrence, re-run and clone while Title is carried, so without
// the Title rung every occurrence of a named recurring job would list as a
// raw prompt blob — then a one-line prompt excerpt so unnamed tasks are
// still recognizable.
func taskLabel(t *models.Task) string {
	if t.Name != "" {
		return excerpt(t.Name)
	}
	if t.Title != "" {
		return excerpt(t.Title)
	}
	return excerpt(t.Prompt)
}

// excerptLimit is the rune budget for a one-line task label in the listing.
const excerptLimit = 40

// excerpt collapses whitespace/newlines and truncates to excerptLimit runes
// with an ellipsis, so multi-line prompts can't break the table.
func excerpt(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= excerptLimit {
		return s
	}
	return string(r[:excerptLimit-1]) + "…"
}

// taskSchedule renders the cadence column: the cron recurrence when set,
// followed by the zone it fires in, otherwise the one-shot scheduled_for
// instant (in UTC, marked Z), otherwise "-". The zone is the task's own, as
// `fleet patrol list` prints a patrol's ("0 9 * * 1-5 Europe/Prague"): the
// same cron is a different time of day in every zone. A cron with an inline
// CRON_TZ=/TZ= prefix already names the zone it fires in, which wins over
// the task's, so it prints as written.
func taskSchedule(t *models.Task) string {
	if t.Recurrence != "" {
		if _, _, fromPrefix := cronzone.FiresIn(t.Recurrence, t.Timezone); fromPrefix || t.Timezone == "" {
			return t.Recurrence
		}
		return t.Recurrence + " " + t.Timezone
	}
	if t.ScheduledFor != nil {
		return t.ScheduledFor.UTC().Format("2006-01-02 15:04Z")
	}
	return "-"
}

func taskModel(t *models.Task) string {
	if t.Model != nil && *t.Model != "" {
		return *t.Model
	}
	return "-"
}

// schedTaskEstimate prints a pre-submission cost forecast for a would-be task
// without creating it (#233):
//
//	fleet sched task estimate --model anthropic/claude-sonnet-4-5 \
//	    --max-iter 20 --prompt "Summarize all issues opened in the last 7 days"
//
// It is pure local computation over the same agentcore forecast the
// POST /tasks/estimate endpoint uses — no server call and no model call — so it
// needs neither a database nor network access. It exits non-zero on a usage
// error and 0 once it prints the forecast. Because it runs outside the server it
// cannot load the client-config bundle's system prompt; pass --system-prompt
// (or --mcp-tools for the tool-schema budget) to make the estimate reflect that
// input. The endpoint, which has the bundle, includes the system prompt
// automatically.
func schedTaskEstimate(argv []string) int {
	fs := flag.NewFlagSet("sched task estimate", flag.ContinueOnError)
	model := fs.String("model", "", "OpenRouter model slug (required)")
	prompt := fs.String("prompt", "", "task prompt (required)")
	maxIter := fs.Int("max-iter", 1, "loop iteration cap")
	maxCost := fs.Float64("max-cost", 0, "per-task cost ceiling in USD (0 disables the would-hit-ceiling check)")
	mcpTools := fs.Int("mcp-tools", 0, "number of MCP tool definitions in scope")
	systemPrompt := fs.String("system-prompt", "", "system prompt text to include in the token estimate")
	asJSON := fs.Bool("json", false, "emit the forecast as JSON")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	if strings.TrimSpace(*model) == "" {
		return errf(1, "--model is required")
	}
	if strings.TrimSpace(*prompt) == "" {
		return errf(1, "--prompt is required")
	}
	if *mcpTools < 0 {
		return errf(1, "--mcp-tools cannot be negative")
	}

	systemToks, toolToks, promptToks := agentcore.EstimateTokens(*systemPrompt, *prompt, *mcpTools)
	fc := agentcore.ForecastCost(*model, systemToks, toolToks, promptToks, *maxIter, *maxCost)

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(fc); err != nil {
			return errf(1, "encode forecast: %v", err)
		}
		return 0
	}

	printForecast(fc)
	return 0
}

// printForecast renders a CostForecast as a human-readable block. Cost lines are
// shown only when the model's pricing is known; otherwise the unknown-pricing
// note is printed so the operator isn't handed a fabricated number.
func printForecast(fc agentcore.CostForecast) {
	fmt.Printf("Model:                %s\n", fc.Model)
	fmt.Printf("Estimated prompt:     %d tokens (system %d + tools %d + task)\n",
		fc.EstimatedPromptTokens, fc.SystemPromptTokens, fc.ToolDefinitionsTokens)
	fmt.Printf("Avg output / iter:    %d tokens\n", fc.AvgOutputTokens)
	fmt.Printf("Max iterations:       %d\n", fc.MaxIterations)
	if fc.PricingKnown && fc.PerIterationCostUSD != nil && fc.EstimatedTotalCostUSD != nil && fc.EstimatedTotalRange != nil {
		fmt.Printf("Per-iteration cost:   $%.4f\n", *fc.PerIterationCostUSD)
		fmt.Printf("Estimated total:      $%.4f (range $%.4f - $%.4f)\n",
			*fc.EstimatedTotalCostUSD, fc.EstimatedTotalRange.MinUSD, fc.EstimatedTotalRange.MaxUSD)
		if fc.MaxCostCeilingUSD > 0 {
			fmt.Printf("Cost ceiling:         $%.2f\n", fc.MaxCostCeilingUSD)
			if fc.WouldHitCeiling {
				fmt.Printf("WARNING:              estimated total exceeds the cost ceiling\n")
			}
		}
	}
	fmt.Printf("Note:                 %s\n", fc.Note)
}

// schedTaskTag adds and/or removes tags on a task (#212):
//
//	fleet sched task tag <task_id> --add nightly --add prod --remove staging
func schedTaskTag(argv []string) int {
	fs := flag.NewFlagSet("sched task tag", flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "sched Postgres DSN")
	var add, remove allowFlag
	fs.Var(&add, "add", "tag to add (repeatable)")
	fs.Var(&remove, "remove", "tag to remove (repeatable)")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	rest := fs.Args()
	if len(rest) != 1 {
		return errf(1, "usage: fleet sched task tag <task_id> --add <tag> ... --remove <tag> ...")
	}
	taskID, err := uuid.Parse(strings.TrimSpace(rest[0]))
	if err != nil {
		return errf(1, "invalid task id %q: %v", rest[0], err)
	}
	if len(add) == 0 && len(remove) == 0 {
		return errf(1, "provide at least one --add or --remove tag")
	}
	addTags, err := models.NormalizeAndValidateTags(add)
	if err != nil {
		return errf(1, "--add: %v", err)
	}
	removeTags, err := models.NormalizeAndValidateTags(remove)
	if err != nil {
		return errf(1, "--remove: %v", err)
	}

	st, code := openSchedStorage(*dbURL)
	if st == nil {
		return code
	}
	defer st.Close()

	updated, err := st.UpdateTaskTags(context.Background(), taskID, addTags, removeTags)
	if err != nil {
		return errf(5, "update tags: %v", err)
	}
	fmt.Fprintf(os.Stderr, "task %s now has %s: %s\n", updated.ID, plural.Count(len(updated.Tags), "tag", "tags"), strings.Join(updated.Tags, ", "))
	return 0
}

// schedTaskSetDescription sets a task's operator-documentation field (#281).
// The text is the second positional arg, or "-" to read the full text from stdin
// (so `set-description <id> - < TASK_README.md` works). An empty string clears it.
func schedTaskSetDescription(argv []string) int {
	fs := flag.NewFlagSet("sched task set-description", flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "sched Postgres DSN")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	rest := fs.Args()
	if len(rest) != 2 {
		return errf(1, "usage: fleet sched task set-description <task_id> <text>|-   (- reads from stdin)")
	}
	taskID, err := uuid.Parse(strings.TrimSpace(rest[0]))
	if err != nil {
		return errf(1, "invalid task id %q: %v", rest[0], err)
	}
	description := rest[1]
	if description == "-" {
		b, rerr := io.ReadAll(os.Stdin)
		if rerr != nil {
			return errf(5, "read description from stdin: %v", rerr)
		}
		description = string(b)
	}

	st, code := openSchedStorage(*dbURL)
	if st == nil {
		return code
	}
	defer st.Close()

	updated, err := st.UpdateTaskDescription(context.Background(), taskID, description)
	if err != nil {
		if errors.Is(err, storage.ErrTaskNotEditable) {
			return errf(4, "task %s is no longer editable (must be pending or scheduled)", taskID)
		}
		return errf(5, "set description: %v", err)
	}
	if updated.Description == "" {
		fmt.Fprintf(os.Stderr, "cleared description on task %s\n", updated.ID)
	} else {
		fmt.Fprintf(os.Stderr, "set description on task %s (%d chars)\n", updated.ID, len([]rune(updated.Description)))
	}
	return 0
}

// taskOwnerStore is the storage subset `sched task set-owner` needs — narrow
// so the command is testable without a live DB. *storage.Storage satisfies it.
type taskOwnerStore interface {
	GetUserByUsernameWithContext(ctx context.Context, username string) (*models.User, error)
	SetTaskOwner(ctx context.Context, taskID, ownerID uuid.UUID, check func(*models.Task) error) ([]uuid.UUID, error)
	SetTaskLineageOwner(ctx context.Context, taskID, ownerID uuid.UUID) ([]uuid.UUID, error)
}

var _ taskOwnerStore = (*storage.Storage)(nil)

// reorderOwnerArgs moves flags (--lineage, --include-lineage, --database-url)
// ahead of positional arguments so `set-owner <id> <email> --lineage` works
// just like `set-owner --lineage <id> <email>`.
func reorderOwnerArgs(argv []string) []string {
	var flags, pos []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if (a == "--database-url" || a == "-database-url") && i+1 < len(argv) {
				i++
				flags = append(flags, argv[i])
			}
		} else {
			pos = append(pos, a)
		}
	}
	return append(flags, pos...)
}

// schedTaskSetOwner makes an existing user the owner (created_by) of a task
// and of the rest of its recurrence chain that later runs continue from — the CLI
// twin of PUT /tasks/{id}/owner (docs/TASK-OWNERSHIP.md). When --lineage /
// --include-lineage is passed, it also attributes any unowned (created_by IS NULL)
// historical occurrences in the same lineage.
func schedTaskSetOwner(argv []string) int {
	fs := flag.NewFlagSet("sched task set-owner", flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "sched Postgres DSN")
	lineage := fs.Bool("lineage", false, "also attribute unowned historical tasks in the same lineage")
	includeLineage := fs.Bool("include-lineage", false, "alias for --lineage")
	if err := fs.Parse(reorderOwnerArgs(argv)); err != nil {
		return 1
	}
	rest := fs.Args()
	if len(rest) != 2 || strings.TrimSpace(rest[1]) == "" {
		return errf(1, "usage: fleet sched task set-owner [--lineage] <task_id> <username>")
	}
	taskID, err := uuid.Parse(strings.TrimSpace(rest[0]))
	if err != nil {
		return errf(1, "invalid task id %q: %v", rest[0], err)
	}

	st, code := openSchedStorage(*dbURL)
	if st == nil {
		return code
	}
	defer st.Close()
	return setTaskOwnerWithOptions(context.Background(), st, os.Stderr, taskID, strings.TrimSpace(rest[1]), *lineage || *includeLineage)
}

// setTaskOwner is schedTaskSetOwner past flag parsing: resolve the user (as
// given, then lowercased — provisioned usernames are lowercased emails),
// reassign, report on w. Exit codes follow the sched verbs: 2 not found, 5 a
// storage failure.
func setTaskOwner(ctx context.Context, st taskOwnerStore, w io.Writer, taskID uuid.UUID, username string) int {
	return setTaskOwnerWithOptions(ctx, st, w, taskID, username, false)
}

func setTaskOwnerWithOptions(ctx context.Context, st taskOwnerStore, w io.Writer, taskID uuid.UUID, username string, includeLineage bool) int {
	var owner *models.User
	// A name pgtext.CheckedEmail refuses is looked up as given only: its
	// lowercased form could be another, ASCII account.
	names := []string{username}
	if _, ok := pgtext.CheckedEmail(username); ok {
		names = append(names, pgtext.EmailKey(username))
	}
	for _, name := range names {
		user, err := st.GetUserByUsernameWithContext(ctx, name)
		if err == nil && user != nil {
			owner = user
			break
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return errf(5, "look up user: %v", err)
		}
	}
	if owner == nil {
		return errf(2, "user %q not found", username)
	}
	var (
		updated []uuid.UUID
		err     error
	)
	if includeLineage {
		updated, err = st.SetTaskLineageOwner(ctx, taskID, owner.ID)
	} else {
		updated, err = st.SetTaskOwner(ctx, taskID, owner.ID, nil)
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errf(2, "task %s not found", taskID)
		}
		return errf(5, "set owner: %v", err)
	}
	fmt.Fprintf(w, "task %s is now owned by %s (%s of its chain updated)\n", taskID, owner.Username, plural.Count(len(updated), "row", "rows"))
	return 0
}

// schedTaskSetLimits sets (or clears) a task's per-task sandbox cgroup
// override (#205). At least one of --memory-mb/--cpus/--pids is required,
// unless --clear reverts to the global FLEET_SANDBOX_* defaults. The task
// must still be editable (pending/scheduled). Floors match the HTTP path:
// memory_mb >= 128, pids >= 16, cpus > 0.
func schedTaskSetLimits(argv []string) int {
	fs := flag.NewFlagSet("sched task set-limits", flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "sched Postgres DSN")
	memoryMB := fs.Int("memory-mb", 0, "container memory ceiling in MiB (0 = leave / global)")
	cpus := fs.Float64("cpus", 0, "fractional CPU ceiling (0 = leave / global)")
	pids := fs.Int("pids", 0, "max process IDs (0 = leave / global)")
	doClear := fs.Bool("clear", false, "clear the override (revert to global FLEET_SANDBOX_* defaults)")
	idStr, flagArgs := splitPositional(argv)
	if err := fs.Parse(flagArgs); err != nil {
		return 1
	}
	taskID, err := uuid.Parse(strings.TrimSpace(idStr))
	if err != nil {
		return errf(1, "usage: fleet sched task set-limits <task_id> --memory-mb N --cpus N --pids N | --clear")
	}
	if *doClear && (*memoryMB != 0 || *cpus != 0 || *pids != 0) {
		return errf(1, "--clear cannot be combined with --memory-mb/--cpus/--pids")
	}
	if !*doClear && *memoryMB == 0 && *cpus == 0 && *pids == 0 {
		return errf(1, "set at least one of --memory-mb/--cpus/--pids, or pass --clear")
	}
	if *memoryMB != 0 && *memoryMB < 128 {
		return errf(1, "--memory-mb must be >= 128 (or 0 to leave unset)")
	}
	if *cpus < 0 {
		return errf(1, "--cpus must be > 0 (or 0 to leave unset)")
	}
	if *pids != 0 && *pids < 16 {
		return errf(1, "--pids must be >= 16 (or 0 to leave unset)")
	}

	var limits *models.TaskSandboxLimits
	if !*doClear {
		limits = &models.TaskSandboxLimits{MemoryMB: *memoryMB, CPUs: *cpus, Pids: *pids}
	}

	st, code := openSchedStorage(*dbURL)
	if st == nil {
		return code
	}
	defer st.Close()

	updated, err := st.UpdateTaskSandboxLimits(context.Background(), taskID, limits)
	if err != nil {
		if errors.Is(err, storage.ErrTaskNotEditable) {
			return errf(4, "task %s is no longer editable (must be pending or scheduled)", taskID)
		}
		return errf(5, "set limits: %v", err)
	}
	if updated.SandboxLimits.IsZero() {
		fmt.Fprintf(os.Stderr, "cleared sandbox_limits on task %s (global defaults)\n", updated.ID)
	} else {
		fmt.Fprintf(os.Stderr, "set sandbox_limits on task %s: memory_mb=%d cpus=%.2f pids=%d\n",
			updated.ID, updated.SandboxLimits.MemoryMB, updated.SandboxLimits.CPUs, updated.SandboxLimits.Pids)
	}
	return 0
}

// allowFlag collects repeatable --allow values (server or server:account).
type allowFlag []string

func (a *allowFlag) String() string { return strings.Join(*a, ",") }
func (a *allowFlag) Set(v string) error {
	*a = append(*a, v)
	return nil
}

// schedTaskSetCredentials sets (or clears) a task's per-task credential allowlist
// (#184): which (server[:account]) MCP pairs the task may call. Each --allow is
// `server` (default seat only) or `server:account`. --clear reverts the task to
// global inherit (NULL). The task must still be editable (pending/scheduled).
func schedTaskSetCredentials(argv []string) int {
	fs := flag.NewFlagSet("sched task set-credentials", flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "sched Postgres DSN")
	doClear := fs.Bool("clear", false, "clear the allowlist (revert to global inherit)")
	var allows allowFlag
	fs.Var(&allows, "allow", "permit a server[:account] pair (repeatable)")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	rest := fs.Args()
	if len(rest) != 1 {
		return errf(1, "usage: fleet sched task set-credentials <task_id> --allow server[:account] ... | --clear")
	}
	taskID, err := uuid.Parse(strings.TrimSpace(rest[0]))
	if err != nil {
		return errf(1, "invalid task id %q: %v", rest[0], err)
	}
	if *doClear && len(allows) > 0 {
		return errf(1, "--clear and --allow are mutually exclusive")
	}
	if !*doClear && len(allows) == 0 {
		return errf(1, "provide at least one --allow server[:account], or --clear")
	}

	// --clear → nil (inherit global); otherwise a non-nil list of parsed entries.
	var allowlist models.CredentialAllowlist
	if !*doClear {
		allowlist = models.CredentialAllowlist{}
		for _, a := range allows {
			server, account, _ := strings.Cut(a, ":")
			server = strings.TrimSpace(server)
			account = strings.TrimSpace(account)
			if server == "" {
				return errf(1, "--allow %q has no server", a)
			}
			allowlist = append(allowlist, models.CredentialAllowlistEntry{Server: server, Account: account})
		}
	}

	st, code := openSchedStorage(*dbURL)
	if st == nil {
		return code
	}
	defer st.Close()

	updated, err := st.UpdateTaskCredentialAllowlist(context.Background(), taskID, allowlist)
	if err != nil {
		if errors.Is(err, storage.ErrTaskNotEditable) {
			return errf(4, "task %s is no longer editable (must be pending or scheduled)", taskID)
		}
		return errf(5, "set credentials: %v", err)
	}
	if *doClear {
		fmt.Fprintf(os.Stderr, "cleared credential allowlist on task %s (now inherits global)\n", updated.ID)
	} else {
		fmt.Fprintf(os.Stderr, "set credential allowlist on task %s (%s)\n", updated.ID, plural.Count(len(updated.CredentialAllowlist), "permitted pair", "permitted pairs"))
	}
	return 0
}

// schedTaskSetModel bulk re-assigns the pinned model (and optional fallback)
// across SCHEDULED tasks, optionally limited to those pinned to --from-model.
// --dry-run prints the matched tasks without writing. Fleet-wide, operator-only.
//
// --fallback-model is optional: omit it to leave existing fallback_model
// values untouched; pass --fallback-model="" to clear them. A fleet-wide
// write requires a TTY confirmation (or --no-confirm), matching restore (#1120).
func schedTaskSetModel(argv []string) int {
	fs := flag.NewFlagSet("sched task set-model", flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "sched Postgres DSN")
	model := fs.String("model", "", "the model slug to set (required)")
	fallback := fs.String("fallback-model", "", "optional fallback model slug (omit to keep existing; '' clears it to NULL)")
	fromModel := fs.String("from-model", "", "only re-assign tasks currently pinned to this slug")
	dryRun := fs.Bool("dry-run", false, "print the tasks that would change without writing")
	noConfirm := noConfirmFlag(fs, "for scripted bulk updates")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	if strings.TrimSpace(*model) == "" {
		return errf(1, "--model is required")
	}
	fallbackArg := optionalFlag(fs, "fallback-model", fallback)
	st, code := openSchedStorage(*dbURL)
	if st == nil {
		return code
	}
	defer st.Close()
	ctx := context.Background()

	if *dryRun {
		tasks, err := st.ListScheduledTasks(ctx)
		if err != nil {
			return errf(5, "list scheduled tasks: %v", err)
		}
		n := 0
		for _, t := range tasks {
			if *fromModel != "" && (t.Model == nil || *t.Model != *fromModel) {
				continue
			}
			fmt.Print(formatSetModelDryRun(t, *model, fallbackArg))
			n++
		}
		fmt.Fprintf(os.Stderr, "dry-run: %s would be re-assigned\n", plural.Count(n, "scheduled task", "scheduled tasks"))
		return 0
	}

	if code := confirmBulkMutation(noConfirm(), setModelConfirmPrompt(*model, fallbackArg, *fromModel)); code != 0 {
		return code
	}

	updated, err := st.BulkUpdateScheduledTaskModel(ctx, *model, fallbackArg, *fromModel)
	if err != nil {
		return errf(5, "re-assign model: %v", err)
	}
	fmt.Fprintf(os.Stderr, "re-assigned model on %s\n", plural.Count(updated, "scheduled task", "scheduled tasks"))
	return 0
}

// optionalFlag returns nil when name was not provided on the command line,
// otherwise a pointer to the parsed value. Distinguishes "flag omitted"
// from `--flag=""` (#1120).
func optionalFlag(fs *flag.FlagSet, name string, value *string) *string {
	if !flagWasSet(fs, name) {
		return nil
	}
	return value
}

func flagWasSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

func formatSetModelDryRun(t *models.Task, newModel string, fallback *string) string {
	cur := "<none>"
	if t.Model != nil {
		cur = *t.Model
	}
	return fmt.Sprintf("%s\tmodel %s → %s\tfallback %s\n", t.ID, cur, newModel, formatFallbackChange(t.FallbackModel, fallback))
}

func formatFallbackChange(current *string, next *string) string {
	cur := "<none>"
	if current != nil && *current != "" {
		cur = *current
	}
	if next == nil {
		return cur + " (unchanged)"
	}
	if *next == "" {
		return cur + " → <cleared>"
	}
	return cur + " → " + *next
}

func setModelConfirmPrompt(model string, fallback *string, fromModel string) string {
	scope := "all scheduled tasks"
	if fromModel != "" {
		scope = "scheduled tasks currently pinned to " + fromModel
	}
	extra := "existing fallback_model values will be kept"
	if fallback != nil {
		if *fallback == "" {
			extra = "fallback_model will be cleared"
		} else {
			extra = "fallback_model will be set to " + *fallback
		}
	}
	return fmt.Sprintf("this will re-assign model=%s on %s (%s).", model, scope, extra)
}

func schedTaskExport(argv []string) int {
	fs := flag.NewFlagSet("sched task export", flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "sched Postgres DSN")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	st, code := openSchedStorage(*dbURL)
	if st == nil {
		return code
	}
	defer st.Close()

	n, err := exportTasks(context.Background(), st, os.Stdout)
	if err != nil {
		return errf(5, "export: %v", err)
	}
	fmt.Fprintf(os.Stderr, "exported %s\n", plural.Count(n, "scheduled task", "scheduled tasks"))
	return 0
}

func schedTaskImport(argv []string) int {
	fs := flag.NewFlagSet("sched task import", flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "sched Postgres DSN")
	replaceStatus := fs.Bool("replace-status", false,
		"restore mode: also rewrite the runtime status of tasks whose id already exists here (default is to refuse; re-queueing a finished task re-runs its side effects). Never writes a lease, and never touches a task that is running.")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	st, code := openSchedStorage(*dbURL)
	if st == nil {
		return code
	}
	defer st.Close()

	n, err := importTasks(context.Background(), st, os.Stdin, taskImportOpts{replaceStatus: *replaceStatus})
	if err != nil {
		return errf(5, "import: %v", err)
	}
	fmt.Fprintf(os.Stderr, "imported %s\n", plural.Count(n, "scheduled task", "scheduled tasks"))
	return 0
}

// taskImportOpts carries the operator switches for `sched task import`.
type taskImportOpts struct {
	// replaceStatus is the explicit opt-in to rewrite an EXISTING row's runtime
	// status from the envelope (#1267). Default false: the import refuses the
	// collision rather than silently moving a finished task back to a
	// schedulable status (the scheduler would re-queue it and its external side
	// effects — emails, MCP writes — would run again). It never licenses
	// writing a lease: see import_policy.go.
	replaceStatus bool
}

// taskStore is the storage subset export/import needs — narrow so the seam is
// testable and the verbs stay thin. *storage.Storage satisfies it.
type taskStore interface {
	ListScheduledTasks(ctx context.Context) ([]*models.Task, error)
	AddTaskWithContext(ctx context.Context, task *models.Task) (*models.Task, error)
	GetUsersByIDsWithContext(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
	// GetTaskWithContext returns the import target, or (nil, nil) when this box
	// holds no row with that id — the collision-policy lookup (#1267).
	GetTaskWithContext(ctx context.Context, id uuid.UUID) (*models.Task, error)
}

// exportTasks writes a versioned JSON envelope of all SCHEDULED tasks to w. Scope
// is status='scheduled' (ListScheduledTasks) — momentarily pending/running rows
// are excluded, matching the "scheduled tasks" wording. Returns the task count.
func exportTasks(ctx context.Context, st taskStore, w io.Writer) (int, error) {
	tasks, err := st.ListScheduledTasks(ctx)
	if err != nil {
		return 0, fmt.Errorf("list scheduled tasks: %w", err)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(taskExportEnvelope{Version: taskExportVersion, Tasks: tasks}); err != nil {
		return 0, err
	}
	return len(tasks), nil
}

// importTasks reads a versioned JSON envelope from r and recreates every task via
// AddTask (a full-column upsert on id, so re-import is idempotent / preserves IDs
// and all fields — NOT NewTask, which would mint new IDs and recompute Status).
//
// It is validate-all-THEN-insert: the entire batch is validated up-front, so a
// bad payload inserts nothing. CreatedBy is a FK to the sched users table; on a
// fresh target box the referencing user may be absent, which would fail the FK
// and abort the whole import — so a CreatedBy that names a user NOT present on the
// target is nulled (with a stderr notice) rather than failing the migration.
//
// A task whose id ALREADY exists here is a write over live state, not a create,
// so the collision policy in import_policy.go (#1267) runs in the same
// up-front pass: the import refuses a status rewrite without
// opts.replaceStatus, refuses any write over a running/leased row, and drops
// the envelope's lease columns in favour of the target's. Rows that do not
// exist here are still inserted verbatim — that is what makes this path (not
// the definition-only `fleet task import`) the cross-box migration tool.
func importTasks(ctx context.Context, st taskStore, r io.Reader, opts taskImportOpts) (int, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return 0, fmt.Errorf("read import: %w", err)
	}
	var env taskExportEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return 0, fmt.Errorf("parse import JSON: %w", err)
	}
	if env.Version != taskExportVersion {
		return 0, fmt.Errorf("unsupported export version %d (this build imports version %d)", env.Version, taskExportVersion)
	}

	// Validate the ENTIRE batch before inserting anything, so a bad payload leaves
	// the DB untouched.
	for i, t := range env.Tasks {
		if t == nil {
			return 0, fmt.Errorf("task[%d] is null", i)
		}
		if err := validateImportedTask(t); err != nil {
			return 0, fmt.Errorf("task[%d] (id=%s): %w", i, t.ID, err)
		}
	}

	// Collision policy for the rows that already exist here (#1267), in the
	// same before-anything-is-written pass: a refusal can never leave a
	// half-applied import behind.
	for i, t := range env.Tasks {
		existing, err := st.GetTaskWithContext(ctx, t.ID)
		if err != nil {
			return 0, fmt.Errorf("task[%d] (id=%s): look up import target: %w", i, t.ID, err)
		}
		if existing == nil {
			continue
		}
		if err := importCollisionError(t, existing, opts.replaceStatus); err != nil {
			return 0, fmt.Errorf("task[%d] (id=%s): %w", i, t.ID, err)
		}
		preserveTargetLease(t, existing)
	}

	// Null out CreatedBy for any user absent on the target box (cross-box migration
	// FK safety). Resolve all referenced users in one query.
	if err := nullMissingCreatedBy(ctx, st, env.Tasks); err != nil {
		return 0, err
	}

	for _, t := range env.Tasks {
		if _, err := st.AddTaskWithContext(ctx, t); err != nil {
			return 0, fmt.Errorf("add task %s: %w", t.ID, err)
		}
	}
	return len(env.Tasks), nil
}

// validateImportedTask enforces the load-bearing, PORTABLE create-time checks:
// a non-empty prompt, an importable status, every MCP selection naming a
// server, and a parseable cron recurrence. It deliberately does NOT re-run the
// host/runtime-specific checks (file existence, scheduled-in-the-past) —
// import accepts historical definitions verbatim, and those are runtime
// concerns the scheduler re-evaluates at dispatch.
//
// The status gate is importableTaskStatus (import.go), the SAME predicate that
// gates the legacy importer's births (#1267): a transient status (leased,
// running, either paused state) names lease or pause state that no import can
// honor, so an envelope carrying one is a live-system snapshot or corrupt, not
// something to write. The status the envelope carries still lands verbatim on
// a row this box does not have — importableTaskStatus bounds WHICH statuses,
// the collision policy bounds WHEN an existing row's status may change.
func validateImportedTask(t *models.Task) error {
	if strings.TrimSpace(pgtext.Content(t.Prompt)) == "" { // as it will be stored
		return fmt.Errorf("prompt is required")
	}
	// Portable too (#1601): the declaration's shape is decided by the prompt
	// text alone, and a malformed one fails every run at dispatch. Only a LIVE
	// row (pending/scheduled) can dispatch; terminal history is preserved
	// verbatim, and one legacy malformed history row must not make a whole
	// cross-box export unrestorable (importTasks validates the envelope first).
	if liveImportedStatus(t.Status) {
		if err := models.ValidateExecutionRequirements(t.Prompt); err != nil {
			return err
		}
	}
	if strings.TrimSpace(string(t.Status)) == "" {
		return fmt.Errorf("status is required")
	}
	if !importableTaskStatus(t.Status) {
		return fmt.Errorf("status %q is not importable (transient lease/pause states and unknown statuses are rejected; export normalizes them)", t.Status)
	}
	for i, c := range t.MCPSelection {
		if strings.TrimSpace(c.Server) == "" {
			return fmt.Errorf("mcp_selection[%d] has no server", i)
		}
	}
	if strings.TrimSpace(t.Recurrence) != "" {
		if _, err := cron.ParseStandard(t.Recurrence); err != nil {
			return fmt.Errorf("invalid recurrence %q: %w", t.Recurrence, err)
		}
	}
	return nil
}

// nullMissingCreatedBy clears CreatedBy on any task whose referenced user is not
// present on the target box, so the FK insert can't abort a cross-box migration.
func nullMissingCreatedBy(ctx context.Context, st taskStore, tasks []*models.Task) error {
	var ids []uuid.UUID
	for _, t := range tasks {
		if t.CreatedBy != nil {
			ids = append(ids, *t.CreatedBy)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	present, err := st.GetUsersByIDsWithContext(ctx, ids)
	if err != nil {
		return fmt.Errorf("resolve created_by users: %w", err)
	}
	for _, t := range tasks {
		if t.CreatedBy != nil {
			if _, ok := present[*t.CreatedBy]; !ok {
				fmt.Fprintf(os.Stderr, "note: task %s created_by user %s not present on this box; importing with created_by unset\n", t.ID, *t.CreatedBy)
				t.CreatedBy = nil
			}
		}
	}
	return nil
}

var _ taskStore = (*storage.Storage)(nil)
