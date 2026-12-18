package admincli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
)

// cmdSchedDLQ dispatches the dead-letter-queue operator verbs (#253):
//
//	fleet sched dlq list [--tag <tag>] [--limit N] [--offset N] [--json]
//	fleet sched dlq replay [--prompt-file <file>] <task_id>
//
// These build on the existing fleet sched plumbing (openSchedStorage) and
// the re-enqueue seam from #270 (TaskToCreate / EnqueueTask) is shared with the
// replay reset performed by storage.ReplayDeadLetteredTask. The DLQ surface is
// deliberately an admin CLI rather than an orchestrator HTTP route + openapi
// change: review/replay is an operator action on the box, matching the other
// `sched` verbs (user, apikey, task, trigger).
func cmdSchedDLQ(argv []string) int {
	if len(argv) < 1 {
		return errf(1, "usage: fleet sched dlq list|replay ...")
	}
	switch argv[0] {
	case "list", "ls":
		return schedDLQList(argv[1:])
	case "replay":
		return schedDLQReplay(argv[1:])
	default:
		return errf(1, "unknown sched dlq subcommand %q (want list|replay)", argv[0])
	}
}

// schedDLQList prints dead-lettered tasks, newest-quarantined first. Each row is
// task_id, dead_lettered_at, attempts, tags, and a one-line reason. --tag filters
// to tasks carrying that tag; --json emits the full task objects for scripting.
func schedDLQList(argv []string) int {
	fs := flag.NewFlagSet("sched dlq list", flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "sched Postgres DSN")
	tag := fs.String("tag", "", "only show dead-lettered tasks carrying this tag")
	limit := fs.Int("limit", 50, "max rows to return (>= 1; page with --offset)")
	offset := fs.Int("offset", 0, "rows to skip (pagination)")
	asJSON := fs.Bool("json", false, "emit the tasks as a JSON array")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	if fs.NArg() > 0 {
		return errf(1, "sched dlq list takes no arguments (got %q)", fs.Args())
	}
	// Same rule as `sched task list`: a positive page size, paged with
	// --offset. The old "<=0 = all" special case was the one list verb with a
	// different --limit contract.
	if *limit < 1 {
		return errf(1, "--limit must be positive")
	}
	if *offset < 0 {
		return errf(1, "--offset must be >= 0")
	}

	st, code := openSchedStorage(*dbURL)
	if st == nil {
		return code
	}
	defer st.Close()

	tasks, err := st.GetDeadLetteredTasks(context.Background(), *limit, *offset)
	if err != nil {
		return errf(5, "list dead-letter queue: %v", err)
	}
	if t := strings.TrimSpace(*tag); t != "" {
		tasks = filterTasksByTag(tasks, t)
	}

	if *asJSON {
		if tasks == nil {
			tasks = []*models.Task{}
		}
		return printJSON(tasks)
	}

	if len(tasks) == 0 {
		fmt.Fprintln(os.Stderr, "dead-letter queue is empty")
		return 0
	}
	if err := renderDLQTable(os.Stdout, tasks); err != nil {
		return errf(5, "render: %v", err)
	}
	fmt.Fprintf(os.Stderr, "%s\n", plural.Count(len(tasks), "dead-lettered task", "dead-lettered tasks"))
	return 0
}

// renderDLQTable is the text listing: one row per dead-lettered task through
// the shared renderTable. Split out so the columns are unit-testable.
func renderDLQTable(w io.Writer, tasks []*models.Task) error {
	rows := make([][]string, 0, len(tasks))
	for _, t := range tasks {
		when := "?"
		if t.DeadLetteredAt != nil {
			when = t.DeadLetteredAt.UTC().Format(time.RFC3339)
		}
		reason := ""
		if t.DeadLetterReason != nil {
			reason = oneLine(*t.DeadLetterReason)
		}
		tags := "-"
		if len(t.Tags) > 0 {
			tags = strings.Join(t.Tags, ",")
		}
		rows = append(rows, []string{t.ID.String(), when, fmt.Sprint(t.DeadLetterAttempts), tags, reason})
	}
	return renderTable(w, []string{"ID", "DEAD_LETTERED_AT", "ATTEMPTS", "TAGS", "REASON"}, rows)
}

// schedDLQReplay re-enqueues one dead-lettered task: it resets the row to a fresh
// pending slate (attempt_count=0, DLQ columns cleared) so the scheduler's normal
// claim path runs it again. Errors if the task is not currently dead-lettered.
//
// --prompt-file replaces the row's prompt first (ADR-0073): the way to resume a
// schedule parked by a malformed EXECUTION REQUIREMENTS line with its task
// memory. A replay whose prompt — the replacement or the row's own — is
// malformed is refused, because the run would dead-letter again.
func schedDLQReplay(argv []string) int {
	fs := flag.NewFlagSet("sched dlq replay", flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "sched Postgres DSN")
	promptFile := fs.String("prompt-file", "", "replace the task's prompt with this file's contents before replaying (\"-\" = stdin)")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	rest := fs.Args()
	if len(rest) != 1 {
		return errf(1, "usage: fleet sched dlq replay [--prompt-file <file>] <task_id>")
	}
	taskID, err := uuid.Parse(strings.TrimSpace(rest[0]))
	if err != nil {
		return errf(1, "invalid task id %q: %v", rest[0], err)
	}
	prompt := ""
	if *promptFile != "" {
		prompt, err = readReplayPrompt(*promptFile)
		if err != nil {
			return errf(1, "%v", err)
		}
	}

	st, code := openSchedStorage(*dbURL)
	if st == nil {
		return code
	}
	defer st.Close()

	updated, err := st.ReplayDeadLetteredTaskWithPrompt(context.Background(), taskID, prompt)
	if err != nil {
		if errors.Is(err, storage.ErrTaskNotDeadLettered) {
			return errf(4, "task %s is not dead-lettered (only dead-lettered tasks can be replayed)", taskID)
		}
		if errors.Is(err, storage.ErrReplayMalformedRequirements) {
			return errf(1, "task %s: %v; replay it with a corrected prompt: fleet sched dlq replay --prompt-file <file> %s", taskID, err, taskID)
		}
		return errf(5, "replay task: %v", err)
	}
	how := ""
	if prompt != "" {
		how = " with the replacement prompt"
	}
	fmt.Fprintf(os.Stderr, "replayed task %s%s — re-enqueued as %s (attempt_count reset to 0)\n", updated.ID, how, updated.Status)
	return 0
}

// maxReplayPromptBytes bounds a --prompt-file read; a task prompt is text an
// operator wrote, and an accidental binary or log file must not be loaded whole.
const maxReplayPromptBytes = 1 << 20

// replayPromptMaxLength is the prompt bound POST /tasks and task edits enforce
// (handlers.taskPromptMaxLength). A corrected prompt is copied verbatim onto
// every successor, so one the HTTP path would refuse must not enter here
// either: the task would become one that cannot be edited or cloned.
const replayPromptMaxLength = 250000

// replayPromptMinLength is the matching lower bound (handlers.taskPromptMinLength).
// It applies only to a replacement: a legacy task's own short prompt still
// replays unchanged.
const replayPromptMinLength = 3

// readReplayPrompt reads a --prompt-file replacement ("-" = stdin), refusing an
// empty or oversized one.
func readReplayPrompt(path string) (string, error) {
	var r io.Reader = os.Stdin
	if path != "-" {
		f, err := os.Open(path) //nolint:gosec // G304: an operator-named file on the operator's own box.
		if err != nil {
			return "", fmt.Errorf("read --prompt-file: %w", err)
		}
		defer func() { _ = f.Close() }()
		r = f
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxReplayPromptBytes+1))
	if err != nil {
		return "", fmt.Errorf("read --prompt-file: %w", err)
	}
	if len(raw) > maxReplayPromptBytes {
		return "", fmt.Errorf("--prompt-file is larger than %d bytes", maxReplayPromptBytes)
	}
	prompt := strings.TrimSpace(string(raw))
	if prompt == "" {
		return "", fmt.Errorf("--prompt-file is empty; omit it to replay with the task's own prompt")
	}
	if len(prompt) < replayPromptMinLength {
		return "", fmt.Errorf("--prompt-file prompt must be at least %d characters, the same limit as creating or editing a task", replayPromptMinLength)
	}
	if len(prompt) > replayPromptMaxLength {
		return "", fmt.Errorf("--prompt-file prompt cannot exceed %d bytes, the same limit as creating or editing a task", replayPromptMaxLength)
	}
	return prompt, nil
}

// filterTasksByTag returns the subset of tasks carrying tag (exact match against
// the task's normalized Tags).
func filterTasksByTag(tasks []*models.Task, tag string) []*models.Task {
	out := make([]*models.Task, 0, len(tasks))
	for _, t := range tasks {
		for _, tg := range t.Tags {
			if tg == tag {
				out = append(out, t)
				break
			}
		}
	}
	return out
}

// oneLine collapses a multi-line reason into a single space-joined line so the
// tabular listing stays one row per task.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
