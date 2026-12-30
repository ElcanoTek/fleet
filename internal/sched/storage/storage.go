// Package storage provides the storage layer for tasks (sched). Ported from
// moc's internal/storage. Concurrency is handled by PostgreSQL through
// transactions and row-level locking. There is no worker-node registry: on one
// box a single synthetic in-process worker claims work through
// db.ClaimNextPendingTask (FOR UPDATE SKIP LOCKED) under a lease keyed by a
// synthetic lease_owner, never a node table.
package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/identity"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/metrics"
	"github.com/ElcanoTek/fleet/internal/migrations"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/sched/db"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/secretbox"
	"github.com/ElcanoTek/fleet/internal/structuredoutput"
)

// ErrTaskNotEditable is returned by UpdateEditableTask when a task left the
// editable state (pending or scheduled) between the caller's read and the
// locked write.
var ErrTaskNotEditable = errors.New("task is no longer editable")

// ErrTaskNotDeadLettered is returned by ReplayDeadLetteredTask when the target
// task is not in the dead_lettered state (#253) — only quarantined tasks replay.
var ErrTaskNotDeadLettered = errors.New("task is not dead-lettered")

// ErrReplayMalformedRequirements is returned (wrapping the validator's message)
// when a replay would run a prompt whose EXECUTION REQUIREMENTS line is
// malformed (#1601): the run is certain to dead-letter again at dispatch, so
// the replay is refused and nothing changes. Replay with a corrected prompt
// (ReplayDeadLetteredTaskWithPrompt) instead.
var ErrReplayMalformedRequirements = errors.New("refusing to replay: the prompt's EXECUTION REQUIREMENTS line is malformed, so the run would dead-letter again")

// ErrStructuredOutputContract identifies a refused write that would create an
// impossible task state (success without schema-valid output_json, or output
// without a declared schema).
var ErrStructuredOutputContract = errors.New("structured output contract violation")

// ErrTaskLeaseNotHeld identifies a status write rejected before mutation
// because the supplied per-claim owner no longer owns the row.
//
// It is the shared refusal of ALL THREE lease-guarded transition writers —
// UpdateTaskStatusAtomicWithContext, RequeueTaskForRetryWithContext and
// DeadLetterTaskWithContext — and each returns it unwrapped, so
// errors.Is identifies a lost lease uniformly. The latter two used to rebuild
// this exact message with fmt.Errorf instead, which made errors.Is succeed on
// one guard and quietly fail on the other two while every message read the
// same; the runner branches on this identity to cancel a zombie run's external
// side effects (renewActiveLeases) and to suppress success side effects on a
// fenced commit, so an unidentifiable lease refusal is a trap, not a cosmetic
// inconsistency. Any new lease guard must return this sentinel, not its text.
var ErrTaskLeaseNotHeld = errors.New("worker does not hold the lease on this task")

// ErrTaskNotReportableStatus identifies a worker status report refused because
// the requested TARGET status is not one a worker may self-report
// (models.WorkerReportableTaskStatuses / TaskStatus.IsValidReportedStatus).
//
// The to-side of UpdateTaskStatusAtomicWithContext used to be caller discipline
// only (#1269): the function wrote whatever status it was handed, so a caller
// passing e.g. `cancelled` from a leased row produced a cancelled task still
// holding a live lease — applySuccessOrErrorTransition clears the lease only
// for success/error. The seam that was supposed to prevent that existed with no
// production caller; it is now enforced here.
var ErrTaskNotReportableStatus = errors.New("status is not worker-reportable")

// ErrTaskCommitOutcomeUnknown is returned only when one of the runner's
// lease-fenced transition transactions (UpdateTaskStatusAtomicWithContext,
// the retry requeues, the dead-letter) reached Commit and Commit returned an
// error. The caller may re-read to learn whether the transaction landed;
// earlier lease/validation/write errors are definite failures and must never
// borrow another worker's terminal result.
var ErrTaskCommitOutcomeUnknown = errors.New("task transaction commit outcome unknown")

// Storage provides persistent storage for scheduled tasks.
type Storage struct {
	db       *db.Database
	location *time.Location
	// defaultTaskTZ is the IANA name applied to a task created without an
	// explicit timezone (FLEET_DEFAULT_TIMEZONE). Distinct from location
	// (FLEET_TIMEZONE, the server clock): the HTTP create path resolves the
	// per-task zone from this default, and EnqueueTask must do the same so
	// agent/chat-created recurring tasks don't drift to UTC after occurrence #1.
	defaultTaskTZ string
	// leaseHolder reports the lease tokens runs in this process still hold
	// (SetLeaseHolder); lease recovery through this Storage never touches a
	// row leased by one of them. nil = none known.
	leaseHolder atomic.Pointer[func() []string]
	// runStopper interrupts a run executing in this process (SetRunStopper);
	// StopTask calls it once the cancel lands. nil = none in this process.
	runStopper atomic.Pointer[func(taskID uuid.UUID, who string) bool]
}

// New creates a new Storage instance.
func New() *Storage {
	return &Storage{
		db:       db.New(),
		location: time.UTC,
	}
}

// SetDatabase injects a Database (used by tests to share an initialized conn).
func (s *Storage) SetDatabase(database *db.Database) {
	s.db = database
}

// MigrationStatus reports applied vs pending migrations of the one sequence
// (#256, ADR-0107). Read-only. The context bounds the queries.
func (s *Storage) MigrationStatus(ctx context.Context) (migrations.Report, error) {
	return migrations.Status(ctx, s.db.Conn())
}

// SetTimezone sets the timezone for scheduling operations.
func (s *Storage) SetTimezone(timezone string) {
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		slog.Warn("Warning: Invalid timezone, using UTC", "timezone", timezone, "err", err)
		s.location = time.UTC
		return
	}
	s.location = loc
}

// SetDefaultTaskTimezone sets the IANA timezone applied to a task enqueued
// without an explicit one (FLEET_DEFAULT_TIMEZONE). Empty leaves the default as
// UTC. Mirrors the HTTP handler's defaultTaskTimezone so both create paths agree.
func (s *Storage) SetDefaultTaskTimezone(timezone string) {
	s.defaultTaskTZ = strings.TrimSpace(timezone)
}

// resolveTaskTimezone defaults an empty tc.Timezone to the configured
// default-task timezone (else UTC), writes the resolved name back so it persists
// with the task, and returns the loaded location for cron evaluation. Mirrors
// handlers.resolveTaskTimezone so the tool/chat/promote create paths localize
// recurrence exactly like the HTTP API. An unloadable name falls back to UTC
// rather than failing the enqueue (the HTTP path validates earlier; here the
// caller is an already-authorized run and we prefer a scheduled task in UTC over
// a dropped one).
func (s *Storage) resolveTaskTimezone(ctx context.Context, tc *models.TaskCreate) *time.Location {
	tzName := s.requestedTaskTimezone(tc.Timezone)
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		logging.From(ctx).Warn("EnqueueTask: invalid timezone, using UTC", "timezone", tzName, "err", err)
		tc.Timezone = "UTC"
		return time.UTC
	}
	tc.Timezone = tzName
	return loc
}

// requestedTaskTimezone is the zone name an enqueue naming requested asks
// for: requested itself, else the configured default, else UTC.
func (s *Storage) requestedTaskTimezone(requested string) string {
	if tzName := strings.TrimSpace(requested); tzName != "" {
		return tzName
	}
	if s.defaultTaskTZ != "" {
		return s.defaultTaskTZ
	}
	return "UTC"
}

// TaskTimezoneFor is the zone EnqueueTask saves a task with when its create
// names requested ("" for none): requested, else the configured default
// (FLEET_DEFAULT_TIMEZONE), else UTC, and UTC for a name that does not load.
// It is resolveTaskTimezone's answer without the enqueue, so a caller can say
// which zone a task's cron will be read in before the task exists (the chat
// schedule_task card) and after (its confirmation).
func (s *Storage) TaskTimezoneFor(requested string) string {
	tzName := s.requestedTaskTimezone(requested)
	if _, err := time.LoadLocation(tzName); err != nil {
		return "UTC"
	}
	return tzName
}

// Location returns the configured timezone location for scheduling.
func (s *Storage) Location() *time.Location { return s.location }

// Initialize opens the sched database at dsn with the given pool tuning (#276).
// The DSN is resolved by the caller (config.ResolveDSNs in production); an
// empty one is refused with db.ErrEmptyDSN.
func (s *Storage) Initialize(dsn string, pool db.PoolConfig) error {
	return s.db.Init(dsn, pool)
}

// DefaultPoolConfig re-exports db.DefaultPoolConfig so callers that only import
// the storage package (e.g. the admin CLI and handler tests) can pass the
// behavior-preserving baseline without importing internal/sched/db (#276).
func DefaultPoolConfig() db.PoolConfig { return db.DefaultPoolConfig() }

// Close closes the storage.
func (s *Storage) Close() error { return s.db.Close() }

// DB returns the underlying database for advanced operations.
func (s *Storage) DB() *db.Database { return s.db }

// LeaseDuration is the fixed lease window for a claimed task. Kept identical to
// moc's value so the lease/recovery tests carry over unchanged. Intentionally a
// hardcoded constant rather than an operator knob: on a single-box, vertically
// scaled deployment a configurable lease window earns nothing, and the runner's
// renew ticker already keeps the lease fresh well inside this window. Revisit
// only if long-running scheduled agents ever need a wider window.
const LeaseDuration = 5 * time.Minute

// Task operations

func validateStoredOutputContract(task *models.Task) error {
	if task == nil {
		return fmt.Errorf("task is required")
	}
	if len(task.OutputSchema) > 0 {
		if err := structuredoutput.ValidateSchema(task.OutputSchema); err != nil {
			return fmt.Errorf("output_schema: %w", err)
		}
	}
	if len(task.OutputJSON) > 0 {
		if len(task.OutputSchema) == 0 {
			return fmt.Errorf("%w: output_json requires output_schema", ErrStructuredOutputContract)
		}
		// Cleaned before validation (pgtext.JSON), so what is validated is
		// exactly what is stored: removing U+0000 afterwards could change the
		// object's meaning (a key "amount\u0000" would collapse onto "amount").
		validated, err := structuredoutput.ValidateOutput(pgtext.JSON(string(task.OutputJSON)), task.OutputSchema)
		if err != nil {
			return fmt.Errorf("%w: output_json: %w", ErrStructuredOutputContract, err)
		}
		task.OutputJSON = validated
	}
	if task.Status == models.TaskStatusSuccess && len(task.OutputSchema) > 0 && len(task.OutputJSON) == 0 {
		return fmt.Errorf("%w: a successful task with output_schema requires output_json", ErrStructuredOutputContract)
	}
	return nil
}

// AddTask adds a new task.
func (s *Storage) AddTask(task *models.Task) (*models.Task, error) {
	return s.AddTaskWithContext(context.Background(), task)
}

// AddTaskWithContext adds a new task with context. It is the import/upsert
// seam (`fleet sched task import --replace-status`, legacy `fleet import
// --overwrite`): INSERT ... ON CONFLICT (id) DO UPDATE. recurrence_spawned
// is excluded from that upsert (see task_columns.go) so a status write
// cannot clobber a claimed spawn credit — which also means overwriting an
// existing pending/scheduled recurring row with a spawn-bearing terminal
// status would leave the flag FALSE and let ReconcileRecurrences treat
// restored history as a lost spawn. When this write lands in
// RecurrenceSpawnTaskStatuses, db.AddTaskTx settles the credit in the same
// transaction only for a fresh insert or an upsert that replaces a
// NONTERMINAL status (a same-status re-import of an unclaimed terminal row
// must keep the flag FALSE so ReconcileRecurrences can still spawn). The
// mirror case is handled there too: an upsert that restores a terminal row
// (a parked dead-letter under --replace-status / --overwrite) to
// pending/scheduled re-arms the credit and clears recurrence_parked_at, as
// replay does, so the restored occurrence can continue its schedule.
// db.UpdateTask / db.AddTask stay unadorned so test seeds can still land
// an unclaimed terminal row.
func (s *Storage) AddTaskWithContext(ctx context.Context, task *models.Task) (*models.Task, error) {
	// Checked before the transaction too, so a bad contract is refused
	// without a database round trip; addTaskInTx checks it again.
	if err := validateStoredOutputContract(task); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.addTaskInTx(ctx, tx, task); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return task, nil
}

// addTaskInTx is the one task write AddTaskWithContext and the email-trigger
// spawn (SpawnEmailRun, which commits the run together with its trigger event)
// share: the stored-output contract check, then db.AddTaskTx inside the
// caller's transaction. A check added here applies to both.
func (s *Storage) addTaskInTx(ctx context.Context, tx *sql.Tx, task *models.Task) error {
	if err := validateStoredOutputContract(task); err != nil {
		return err
	}
	return s.db.AddTaskTx(ctx, tx, task)
}

// AddTaskBatch inserts a slice of validated tasks for the batch submission
// endpoint (#227). When atomic is true the whole insert runs inside a single
// transaction (BeginTx/Commit): a DB failure rolls every row back and the
// caller surfaces a 422. When atomic is false the multi-row INSERT is issued
// without an explicit tx — a single-statement INSERT is itself atomic per row,
// so the batch is best-effort (the caller already split valid from invalid at
// the validation layer). Returns the count actually inserted (== len(tasks) on
// success).
func (s *Storage) AddTaskBatch(ctx context.Context, tasks []*models.Task, atomic bool) (int, error) {
	if len(tasks) == 0 {
		return 0, nil
	}
	for i, task := range tasks {
		if err := validateStoredOutputContract(task); err != nil {
			return 0, fmt.Errorf("task[%d]: %w", i, err)
		}
	}
	if atomic {
		tx, err := s.db.BeginTx(ctx)
		if err != nil {
			return 0, err
		}
		defer func() { _ = tx.Rollback() }()
		if err := s.db.AddTaskBatchTx(ctx, tx, tasks); err != nil {
			return 0, err
		}
		if err := tx.Commit(); err != nil {
			return 0, err
		}
		return len(tasks), nil
	}
	if err := s.db.AddTaskBatch(ctx, tasks); err != nil {
		return 0, err
	}
	return len(tasks), nil
}

// EnqueueTask is the storage-layer task-create plumbing the in-process create_task
// tool calls (#277): it validates the optional cron recurrence, mints a task from
// tc via models.NewTask (the SAME constructor the public POST /tasks path uses),
// persists it, and returns the new task's id, status, and next-run instant.
//
// It deliberately reuses NewTask + AddTask rather than forking a parallel create
// path. The #277 capability gate (allow_task_creation, the per-run spawn cap,
// budget + recurrence checks) is enforced UPSTREAM in the create_task tool before
// this is ever called; this method is the persistence seam, not the authority
// gate. It does NOT perform the handler's user/key authentication — the caller is
// the already-authorized scheduled run itself, and lineage (CreatedByTaskID) is
// set by the tool, never by an external client.
func (s *Storage) EnqueueTask(ctx context.Context, tc models.TaskCreate) (uuid.UUID, string, time.Time, error) {
	return s.EnqueueTaskAs(ctx, tc, nil)
}

// EnqueueTaskAs is EnqueueTask with an explicit creator. createdBy is the sched
// user the new task is attributed to, or nil for an unattributed task (the
// create_task tool's lineage case: a task spawned BY a task, whose provenance is
// CreatedByTaskID, not a human).
//
// Attribution is load-bearing, not cosmetic: run-log reads are creator-scoped
// (#980, ADR-0043) and the per-user push audience resolves through CreatedBy, so
// a create path that drops the creator strands the human who asked for the task
// — they can no longer read its transcript unless they are an admin.
func (s *Storage) EnqueueTaskAs(ctx context.Context, tc models.TaskCreate, createdBy *uuid.UUID) (uuid.UUID, string, time.Time, error) {
	// Content loses U+0000 before any check (see validateTaskCreate).
	tc.Prompt = strings.TrimSpace(pgtext.Content(tc.Prompt))
	tc.Title, tc.Description = pgtext.Content(tc.Title), pgtext.Content(tc.Description)
	if tc.Prompt == "" {
		return uuid.Nil, "", time.Time{}, fmt.Errorf("prompt is required")
	}
	// The create paths that bypass the HTTP handler land here — an approved
	// chat schedule_task and the scheduled-run create_task tool — so the
	// malformed-requirements check (#1601) lives at this seam too: a chat path
	// must not report "saved" for a declaration that fails every dispatch.
	// POST /tasks does NOT come through here: it validates in the handler
	// (validateTaskCreate) and writes with AddTaskWithContext. That function,
	// AddTaskBatch and ReplaceTaskDefinition do not validate the declaration;
	// every caller of theirs validates first (the handlers, the CLI imports and
	// batch), except the webhook/email trigger run, whose prompt is rendered
	// from the event and can still fail the check at dispatch.
	if err := models.ValidateExecutionRequirements(tc.Prompt); err != nil {
		return uuid.Nil, "", time.Time{}, err
	}

	// Resolve + persist the per-task timezone (defaulting to the org default)
	// BEFORE evaluating the cron, so the first fire is computed in the task's own
	// zone AND models.NewTask persists that name — otherwise it defaulted to "UTC"
	// and every occurrence after the first fired in UTC regardless of
	// FLEET_DEFAULT_TIMEZONE (the recurrence path reads task.Timezone).
	loc := s.resolveTaskTimezone(ctx, &tc)

	if tc.Recurrence = strings.TrimSpace(tc.Recurrence); tc.Recurrence != "" {
		// With no explicit one-time run, wait for the next cron trigger (evaluated
		// in the task's timezone) rather than running immediately. Always stored
		// as an absolute UTC instant, matching the handler's create path.
		// The refusal names what is wrong, as the task API's does: a cron
		// edited on the chat approval card lands here.
		next, err := NextRun(tc.Recurrence, loc, time.Now())
		if err != nil {
			return uuid.Nil, "", time.Time{}, RecurrenceError(tc.Recurrence, err)
		}
		if tc.ScheduledFor == nil {
			tc.ScheduledFor = &next
		}
	}

	task := models.NewTask(tc)
	task.CreatedBy = createdBy
	if _, err := s.AddTaskWithContext(ctx, task); err != nil {
		return uuid.Nil, "", time.Time{}, err
	}
	var nextRunAt time.Time
	if task.ScheduledFor != nil {
		nextRunAt = *task.ScheduledFor
	}
	return task.ID, string(task.Status), nextRunAt, nil
}

// GetTask gets a task by ID.
func (s *Storage) GetTask(taskID uuid.UUID) (*models.Task, error) {
	return s.db.GetTask(context.Background(), taskID)
}

// GetTaskWithContext gets a task by ID under the caller's context, returning
// (nil, nil) when no such row exists. The import paths' target lookup (#1267):
// their collision policy must tell "no row here, this is a create" apart from
// a real query failure, and it needs the target's status + lease, which
// TaskExists cannot report.
func (s *Storage) GetTaskWithContext(ctx context.Context, taskID uuid.UUID) (*models.Task, error) {
	task, err := s.db.GetTask(ctx, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return task, nil
}

// TaskExists reports whether a task row with the given id exists (#713).
func (s *Storage) TaskExists(ctx context.Context, taskID uuid.UUID) (bool, error) {
	return s.db.TaskExists(ctx, taskID)
}

// AddTaskIteration upserts a per-iteration telemetry row for a looped task (#179).
func (s *Storage) AddTaskIteration(ctx context.Context, it *models.TaskIteration) error {
	return s.db.AddTaskIteration(ctx, it)
}

// ListTaskIterations returns a task's iterations in order.
func (s *Storage) ListTaskIterations(ctx context.Context, taskID uuid.UUID) ([]*models.TaskIteration, error) {
	return s.db.ListTaskIterations(ctx, taskID)
}

// GetTasksFiltered gets tasks with optional filters and pagination.
func (s *Storage) GetTasksFiltered(filter db.TaskFilter, limit, offset int) ([]*models.Task, int, error) {
	return s.db.GetTasksFiltered(context.Background(), filter, limit, offset)
}

// GetUsersByIDsWithContext gets users by a list of IDs with context.
func (s *Storage) GetUsersByIDsWithContext(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]string, error) {
	return s.db.GetUsersByIDs(ctx, userIDs)
}

// UpdateTask writes the whole task row back, unlocked and unconditionally —
// status, lease and result columns included. It is a fixture/replay seam (the
// test suites use it to place rows in arbitrary states), NOT an edit path: a
// production write that changes definition fields must go through
// UpdateEditableTask (or ReplaceTaskDefinition), which lock the row and refuse
// a task that has since been claimed or finished. Fed a stale read, this
// upsert rewinds a live run (#1104). No production code calls it.
func (s *Storage) UpdateTask(task *models.Task) (*models.Task, error) {
	if err := validateStoredOutputContract(task); err != nil {
		return nil, err
	}
	if err := s.db.UpdateTask(context.Background(), task); err != nil {
		return nil, err
	}
	return task, nil
}

// BulkUpdateScheduledTaskModel updates the pinned model on scheduled tasks.
// fallbackModel is optional: nil leaves existing fallback_model values
// untouched; a non-nil empty string clears them to NULL (#1120).
func (s *Storage) BulkUpdateScheduledTaskModel(ctx context.Context, model string, fallbackModel *string, fromModel string) (int, error) {
	return s.db.UpdateTasksModelBatch(ctx, model, fallbackModel, fromModel)
}

// RolloutTaskModels upgrades primary and/or fallback models across upcoming
// scheduled and pending tasks, and durably records pending overrides for any
// recurring tasks currently mid-run so their next spawned occurrence inherits
// the rollout across restarts without clobbering subsequent edits.
func (s *Storage) RolloutTaskModels(ctx context.Context, opts models.TaskModelRollout, dryRun bool) (models.TaskModelRolloutResult, error) {
	return s.db.RolloutTaskModels(ctx, opts, dryRun)
}

// ListTasksForModelStatus returns upcoming and active recurring tasks with
// effective post-rollout models overlaid for read-only CLI inspection.
func (s *Storage) ListTasksForModelStatus(ctx context.Context) ([]*models.Task, error) {
	return s.db.ListTasksForModelStatus(ctx)
}

// ListScheduledTasks returns all scheduled tasks.
func (s *Storage) ListScheduledTasks(ctx context.Context) ([]*models.Task, error) {
	return s.db.GetAllScheduledTasks(ctx)
}

// ListTasksForExport returns task definitions for GET /tasks/export (#238). See
// db.ListTasksForExport for filter semantics.
func (s *Storage) ListTasksForExport(ctx context.Context, ids []uuid.UUID, recurrenceOnly bool) ([]*models.Task, error) {
	return s.db.ListTasksForExport(ctx, ids, recurrenceOnly)
}

// FindTaskIDsByName resolves task IDs by non-empty name (#238). Import
// conflict-detection pre-flight.
func (s *Storage) FindTaskIDsByName(ctx context.Context, names []string) (map[string]uuid.UUID, error) {
	return s.db.FindTaskIDsByName(ctx, names)
}

// TaskWithFileCreatedBy reports whether a task created by the given user, or
// by the given API key, lists name among its files (db.TaskWithFileCreatedBy).
func (s *Storage) TaskWithFileCreatedBy(ctx context.Context, name string, userID *uuid.UUID, keyID *string) (bool, error) {
	return s.db.TaskWithFileCreatedBy(ctx, name, userID, keyID)
}

// GetTaskByName returns the task whose non-empty name matches, or (nil, nil)
// when no such task exists (#238).
func (s *Storage) GetTaskByName(ctx context.Context, name string) (*models.Task, error) {
	return s.db.GetTaskByName(ctx, name)
}

// UpdateTasksStatusBatch transitions multiple tasks from fromStatus to toStatus.
func (s *Storage) UpdateTasksStatusBatch(taskIDs []uuid.UUID, fromStatus, toStatus models.TaskStatus) (int, error) {
	return s.db.UpdateTasksStatusBatch(context.Background(), taskIDs, fromStatus, toStatus)
}

// UpdateTasksStatusBatchCtx is UpdateTasksStatusBatch under ctx: the
// scheduler's promotion passes its bounded, Stop-cancelled sweep context so a
// row lock held elsewhere cannot hang the tick.
func (s *Storage) UpdateTasksStatusBatchCtx(ctx context.Context, taskIDs []uuid.UUID, fromStatus, toStatus models.TaskStatus) (int, error) {
	return s.db.UpdateTasksStatusBatch(ctx, taskIDs, fromStatus, toStatus)
}

// SettleGatedTask transitions one gated task out of `scheduled` to toStatus,
// but only while the row still carries the scheduled_for the gate evaluation
// was dispatched against — a concurrent cancel, claim, edit, or reschedule
// wins over the stale verdict (see db.SettleGatedTask). Returns the number of
// rows transitioned (0 or 1).
func (s *Storage) SettleGatedTask(taskID uuid.UUID, observedScheduledFor *time.Time, toStatus models.TaskStatus) (int, error) {
	return s.db.SettleGatedTask(context.Background(), taskID, observedScheduledFor, "", toStatus)
}

// SettleGatedTaskCtx is SettleGatedTask under ctx (the scheduler's bounded
// context), recording the skip that led to it when skipReason is not empty.
func (s *Storage) SettleGatedTaskCtx(ctx context.Context, taskID uuid.UUID, observedScheduledFor *time.Time, skipReason string, toStatus models.TaskStatus) (int, error) {
	return s.db.SettleGatedTask(ctx, taskID, observedScheduledFor, skipReason, toStatus)
}

// GetPendingTasks gets all pending tasks, sorted by priority.
func (s *Storage) GetPendingTasks() ([]*models.Task, error) {
	return s.db.GetPendingTasks(context.Background())
}

// ClaimNextPendingTask atomically claims and leases the next pending task for
// the given synthetic lease owner (FOR UPDATE SKIP LOCKED).
func (s *Storage) ClaimNextPendingTask(ctx context.Context, leaseOwner string) (*models.Task, error) {
	return s.db.ClaimNextPendingTask(ctx, leaseOwner, LeaseDuration)
}

// ReleaseClaimedTask returns a freshly leased task back to pending when the
// runner's admission gate trips immediately after ClaimNextPendingTask commits.
func (s *Storage) ReleaseClaimedTask(ctx context.Context, taskID uuid.UUID, leaseOwner string) error {
	return s.db.ReleaseClaimedTask(ctx, taskID, leaseOwner)
}

// MarkRunFinished stamps the run's claim token on its task as the run ends,
// before the runner writes the outcome, so lease recovery never runs a
// finished run again (see db.MarkRunFinished). Reports whether it landed.
func (s *Storage) MarkRunFinished(ctx context.Context, taskID, leaseOwner uuid.UUID) (bool, error) {
	return s.db.MarkRunFinished(ctx, taskID, leaseOwner.String())
}

// ClearRunFinished removes this claim's own finished stamp before a write
// that asks for the task to run again (see db.ClearRunFinished).
func (s *Storage) ClearRunFinished(ctx context.Context, taskID, leaseOwner uuid.UUID) (bool, error) {
	return s.db.ClearRunFinished(ctx, taskID, leaseOwner.String())
}

// PromoteStarvedTasks raises the effective priority of pending tasks that have
// waited past the starvation window (#230). Returns the count promoted.
func (s *Storage) PromoteStarvedTasks(ctx context.Context, windowMinutes int) (int64, error) {
	return s.db.PromoteStarvedTasks(ctx, windowMinutes)
}

// ExpirePausedTasks fails tasks stuck in paused_awaiting_input past the window
// (#510) and preserves the recurrence chain: for each expired occurrence of a
// recurring task it spawns the next occurrence, so an unattended ask-pause on a
// daily task no longer silently kills the whole schedule. Returns the count
// expired.
//
// The recurrence spawn is post-commit, matching
// UpdateTaskStatusAtomicWithContext (the normal terminal-transition path also
// spawns scheduleNextRecurrence after its tx commits) — and since #1116 it is
// idempotent + repairable rather than best-effort: a failed or crashed spawn
// leaves the row's spawn credit unclaimed and ReconcileRecurrences re-drives
// it. scheduleNextRecurrence inserts a fresh pending row and needs no lease —
// a paused task holds none — so spawning from the sweep is safe.
//
// Known gap (unchanged by this fix): the expiry sweep does not fire the
// task-completion notification the runner sends on a normal terminal failure —
// the notifier lives in the runner, not the scheduler. The recurrence chain
// (the correctness invariant) is what this restores; wiring expiry notifications
// is a separate change.
func (s *Storage) ExpirePausedTasks(ctx context.Context, windowMinutes int) (int64, error) {
	expired, err := s.db.ExpirePausedTasks(ctx, windowMinutes)
	if err != nil {
		return 0, err
	}
	for _, task := range expired {
		if strings.TrimSpace(task.Recurrence) != "" {
			s.scheduleNextRecurrence(ctx, task)
		}
	}
	return int64(len(expired)), nil
}

// ExpireStrandedWakeTasks fails tasks parked in paused_awaiting_wake that no
// wake can ever reach (see db.ExpireStrandedWakeTasks for which rows qualify),
// preserving the recurrence chain exactly as ExpirePausedTasks does: a stranded
// occurrence of a recurring task must not silently end the whole schedule.
// Returns the count expired.
func (s *Storage) ExpireStrandedWakeTasks(ctx context.Context, grace time.Duration) (int64, error) {
	expired, err := s.db.ExpireStrandedWakeTasks(ctx, grace)
	if err != nil {
		return 0, err
	}
	for _, task := range expired {
		if strings.TrimSpace(task.Recurrence) != "" {
			s.scheduleNextRecurrence(ctx, task)
		}
	}
	return int64(len(expired)), nil
}

// PendingQueueStats returns the per-effective-priority rollup of the pending
// queue for GET /admin/queue (#230).
func (s *Storage) PendingQueueStats(ctx context.Context) ([]models.QueuePriorityBucket, error) {
	return s.db.PendingQueueStats(ctx)
}

// RecoverExpiredLeases resets tasks with expired leases back to pending.
func (s *Storage) RecoverExpiredLeases() (int, error) {
	return s.RecoverExpiredLeasesWithContext(context.Background())
}

// SetLeaseHolder registers the source of the lease tokens runs in this process
// still hold — the runner pool's HeldLeaseTokens, wired by cmd/fleet. Lease
// recovery through this Storage (the scheduler tick, startup) then leaves
// those rows alone however expired their leases: such a run is alive, and its
// renewal or outcome write lands once the database answers again (see
// db.RecoverExpiredLeases). Safe to call at any time; nil unregisters.
func (s *Storage) SetLeaseHolder(held func() []string) {
	if held == nil {
		s.leaseHolder.Store(nil)
		return
	}
	s.leaseHolder.Store(&held)
}

// RecoverExpiredLeasesWithContext resets tasks with expired leases with context.
// Returns the count re-queued to pending. Rows already past their retry budget
// are dead-lettered instead (#1116, the crash-loop bound — see
// db.RecoverExpiredLeases), and so are runs that ended without their outcome
// reaching the row (finished_run_id = lease_owner), which are never run
// again; both are logged and counted into the DLQ metric here rather than
// returned, so the "recovered N tasks" logs the callers emit stay honest about
// what was actually re-queued.
func (s *Storage) RecoverExpiredLeasesWithContext(ctx context.Context) (int, error) {
	// Read before the sweep's statements: a token is held from before its
	// claim commits until its run's outcome has landed or been abandoned, so
	// one added after this read has a fresh lease, and one released after it
	// no longer leases its row (or was given up at shutdown, when recovery is
	// exactly what should happen to it).
	var held []string
	if h := s.leaseHolder.Load(); h != nil {
		held = (*h)()
	}
	now := time.Now().UTC()
	// The three statements commit separately, so a later one failing leaves
	// the earlier ones' rows quarantined: log and count those before
	// returning the error.
	requeued, deadLettered, unrecorded, err := s.db.RecoverExpiredLeases(ctx, now, held)
	if unrecorded > 0 {
		logging.From(ctx).Warn("Lease recovery dead-lettered runs that finished without recording their outcome; they are not run again", "dead_lettered", unrecorded)
		for i := 0; i < unrecorded; i++ {
			metrics.RecordDeadLetterQueued("outcome_unrecorded")
		}
	}
	if deadLettered > 0 {
		logging.From(ctx).Warn("Lease recovery dead-lettered crash-looping tasks past their retry budget", "dead_lettered", deadLettered)
		for i := 0; i < deadLettered; i++ {
			metrics.RecordDeadLetterQueued("lease_recovery")
		}
	}
	return requeued, err
}

// GetTasksByStatus gets all tasks with a specific status.
func (s *Storage) GetTasksByStatus(status models.TaskStatus) ([]*models.Task, error) {
	return s.db.GetTasksByStatus(context.Background(), status)
}

// GetDashboardStats gets statistics for the dashboard.
func (s *Storage) GetDashboardStats() (*models.DashboardStats, error) {
	return s.db.GetDashboardStats(context.Background())
}

// Log operations

// AddLog stores a log session for a task.
func (s *Storage) AddLog(taskID uuid.UUID, session *models.LogSession) (*models.LogSession, error) {
	return s.AddLogWithContext(context.Background(), taskID, session)
}

// AddLogWithContext stores a log session for a task with context.
func (s *Storage) AddLogWithContext(ctx context.Context, taskID uuid.UUID, session *models.LogSession) (*models.LogSession, error) {
	if err := s.db.AddLog(ctx, taskID, session); err != nil {
		return nil, err
	}
	return session, nil
}

// ImportLogRaw upserts a pre-serialized log session verbatim (legacy import,
// docs/LEGACY-IMPORT.md). See db.AddLogRaw for why the payload is not
// round-tripped through models.LogSession. The importer decides skip-vs-write
// via LogExists BEFORE calling this (#713), so the upsert only ever replaces a
// row the operator explicitly asked to overwrite.
func (s *Storage) ImportLogRaw(ctx context.Context, taskID uuid.UUID, sessionJSON []byte) error {
	return s.db.AddLogRaw(ctx, taskID, sessionJSON)
}

// LogExists reports whether a run-log row exists for the task (#713).
func (s *Storage) LogExists(ctx context.Context, taskID uuid.UUID) (bool, error) {
	return s.db.LogExists(ctx, taskID)
}

// GetLog gets the log session for a task.
func (s *Storage) GetLog(taskID uuid.UUID) (*models.LogSession, error) {
	return s.db.GetLog(context.Background(), taskID)
}

// ListRunLogHistory lists a task's superseded transcripts (per-attempt run
// log history), newest first. See db.ListRunLogHistory.
func (s *Storage) ListRunLogHistory(ctx context.Context, taskID uuid.UUID) ([]models.RunLogMeta, error) {
	return s.db.ListRunLogHistory(ctx, taskID)
}

// GetRunLogEntry fetches one superseded transcript from a task's run log
// history. See db.GetRunLogEntry.
func (s *Storage) GetRunLogEntry(ctx context.Context, taskID uuid.UUID, entryID int64) (*models.LogSession, error) {
	return s.db.GetRunLogEntry(ctx, taskID, entryID)
}

// ForEachLog visits every stored log session in keyset pages so callers
// can stream without holding the full table in memory (#1122).
func (s *Storage) ForEachLog(ctx context.Context, fn func(uuid.UUID, *models.LogSession) error) error {
	return s.db.ForEachLog(ctx, fn)
}

// Cleanup operations

// CleanupHistory deletes tasks and logs older than days.
func (s *Storage) CleanupHistory(days int) (int, error) {
	return s.db.DeleteOldHistory(context.Background(), days)
}

// CleanupOldRuns prunes terminal task runs older than retentionDays while always
// keeping the most recent keepPerTask runs per task (#252). See db.CleanupOldRuns.
func (s *Storage) CleanupOldRuns(ctx context.Context, retentionDays, keepPerTask int) (int, error) {
	return s.db.CleanupOldRuns(ctx, retentionDays, keepPerTask)
}

// SetLogArchiveKey configures the optional host-side AES-256-GCM key used to
// encrypt archived log payloads (#272). See db.SetLogArchiveKey — the key is
// held in memory only and never logged.
func (s *Storage) SetLogArchiveKey(key []byte) { s.db.SetLogArchiveKey(key) }

// ArchiveOldLogs compresses (optionally encrypts) log payloads for terminal
// tasks older than days, in place. Returns (rows archived, bytes saved, error).
// See db.ArchiveOldLogs.
func (s *Storage) ArchiveOldLogs(ctx context.Context, days int) (int, int64, error) {
	return s.db.ArchiveOldLogs(ctx, days)
}

// User operations — Operations Center accounts are rows of the one identity
// table, core.users (#2049 M4, ADR-0105); see db/users.go. Writes go through
// internal/identity (Identity()); there is no scheduler-side user row to keep
// in step with chat any more.

// Identity returns the identity store over the scheduler's pool.
func (s *Storage) Identity() *identity.Store { return s.db.Identity() }

// GetUser gets an account with Operations Center access by UUID.
func (s *Storage) GetUser(userID uuid.UUID) (*models.User, error) {
	return s.db.GetUser(context.Background(), userID)
}

// ListUsers returns the accounts holding Operations Center access.
func (s *Storage) ListUsers(ctx context.Context) ([]models.User, error) {
	return s.db.ListUsers(ctx)
}

// CountUsers returns the number of accounts ListUsers lists.
func (s *Storage) CountUsers(ctx context.Context) (int, error) {
	return s.db.CountUsers(ctx)
}

// GetUserByUsername gets an account with Operations Center access by
// username (lowercased email).
func (s *Storage) GetUserByUsername(username string) (*models.User, error) {
	return s.db.GetUserByUsername(context.Background(), username)
}

// GetUserByUsernameWithContext is GetUserByUsername with a context.
func (s *Storage) GetUserByUsernameWithContext(ctx context.Context, username string) (*models.User, error) {
	return s.db.GetUserByUsername(ctx, username)
}

// GetIdentity returns the account's identity row whatever its access.
func (s *Storage) GetIdentity(ctx context.Context, email string) (*identity.User, error) {
	return s.db.GetIdentity(ctx, email)
}

// OpsRole is the account's effective Operations Center role in the legacy
// names, or "none" when it has no access (no row, disabled, or a non-admin
// with scope none). `fleet account-events export` reports this value.
func (s *Storage) OpsRole(ctx context.Context, username string) (string, error) {
	u, err := s.db.GetIdentity(ctx, username)
	if errors.Is(err, identity.ErrNotFound) {
		return identity.LegacyOpsNone, nil
	}
	if err != nil {
		return "", err
	}
	if role := u.LegacyOpsRole(); role != "" {
		return role, nil
	}
	return identity.LegacyOpsNone, nil
}

// GetScheduledTasks gets scheduled tasks ready to run up to a limit, strictly
// after the (afterScheduledFor, afterID) keyset cursor — zero values start from
// the beginning. See db.GetScheduledTasks for why keyset paging (#566).
func (s *Storage) GetScheduledTasks(cutoff time.Time, afterScheduledFor time.Time, afterID uuid.UUID, limit int) ([]*models.Task, error) {
	return s.db.GetScheduledTasks(context.Background(), cutoff, afterScheduledFor, afterID, limit)
}

// GetScheduledTasksCtx is GetScheduledTasks under ctx (the scheduler's
// bounded context).
func (s *Storage) GetScheduledTasksCtx(ctx context.Context, cutoff time.Time, afterScheduledFor time.Time, afterID uuid.UUID, limit int) ([]*models.Task, error) {
	return s.db.GetScheduledTasks(ctx, cutoff, afterScheduledFor, afterID, limit)
}

// DeleteTask permanently removes a task row and its transcripts.
//
// Distinct from CancelTaskAtomic, which only flips the status: the ROW survives
// a cancel, and with it the partial unique index on a non-empty name
// (idx_tasks_name_unique). So a job that failed and was cancelled kept its name
// forever, and creating a replacement under the same name was refused by the
// database — with no way out, because PUT /tasks/{id} only edits pending or
// scheduled tasks, so the dead one could not even be renamed. Deleting is the
// only thing that frees the name.
//
// logs and run_logs carry a plain task_id with no foreign key (see migrations
// 001 and 058), so they are removed explicitly and in the same transaction —
// exactly what CleanupOldRuns does for the retention sweep. The other content
// children (webhook triggers, A2A push configs, and the rows of features
// ADR-0111 removed: task memory, feedback, learned instructions) declare ON
// DELETE CASCADE and go with the row. The task's
// iterations stay: they are its spend record (migration 0210), so what the
// task spent keeps counting toward budgets and usage after it is deleted.
//
// Returns false when no row matched, so a double-click reports "already gone"
// rather than an error.
func (s *Storage) DeleteTask(ctx context.Context, taskID uuid.UUID) (bool, error) {
	return s.db.DeleteTask(ctx, taskID)
}

// CancelTaskAtomic cancels a task atomically. reason records WHO/why (#508 —
// e.g. "stopped by admin"); stored on the task's Result so the attribution
// survives as the terminal record. Empty keeps the legacy unattributed cancel.
//
// The from-side guard is the shared terminal set (models.TerminalTaskStatuses
// via IsTerminal, #1269), so cancel means exactly "stop something that could
// still run". It used to list only success/error/cancelled, which left
// dead_lettered→cancelled a live edge: an operator sweeping old rows out of the
// UI could move a quarantined occurrence to `cancelled`, from which there is no
// replay path at all — the DLQ row exists to await ReplayDeadLetteredTask, and
// the cancel silently destroyed that (#1268). A quarantined row that should
// simply go away is removed with DeleteTask, which says so; the error below
// names both options rather than leaving the operator with a bare refusal.
//
// It is the database half of StopTask, and only StopTask calls it outside
// tests: cancelling the row alone leaves a run in this process going until its
// next lease renewal (TestEveryStopGoesThroughStopTask pins this).
func (s *Storage) CancelTaskAtomic(taskID uuid.UUID, reason string) (*models.Task, error) {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	// Rollback is a no-op after a successful Commit (returns sql.ErrTxDone); on
	// the error paths the function already returns the underlying error, and a
	// rollback failure in a defer can't be surfaced — so the result is
	// intentionally ignored.
	defer func() { _ = tx.Rollback() }()

	task, err := s.db.GetTaskForUpdate(ctx, tx, taskID)
	if err != nil {
		return nil, err
	}

	if task.Status.IsTerminal() {
		if task.Status == models.TaskStatusDeadLettered {
			// Keep the "cannot cancel" prefix: the HTTP handler maps it to 400.
			return nil, fmt.Errorf("cannot cancel task with status: %s — a quarantined run is kept for review, so replay it to run it again, or delete it to remove the record", task.Status)
		}
		return nil, fmt.Errorf("cannot cancel task with status: %s", task.Status)
	}

	now := time.Now().UTC()
	task.Status = models.TaskStatusCancelled
	task.CompletedAt = &now
	task.OutputJSON = nil
	task.LeaseOwner = nil
	task.LeaseExpiresAt = nil
	if reason != "" {
		task.Result = &reason
	}

	if err := s.db.UpdateTaskTx(ctx, tx, task); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return task, nil
}

// SetRunStopper registers the interrupt for a run executing in this process:
// the runner pool's InterruptRun, wired by cmd/fleet like SetLeaseHolder.
// StopTask calls it once the cancel has landed; nothing else may, because an
// interrupt without the cancel leaves the row running with its lease held, and
// lease recovery would run the task again. Safe to call at any time; nil
// unregisters.
func (s *Storage) SetRunStopper(stop func(taskID uuid.UUID, who string) bool) {
	if stop == nil {
		s.runStopper.Store(nil)
		return
	}
	s.runStopper.Store(&stop)
}

// StopTask stops a task (#508): it cancels the row, recording who stopped it
// (and through what, via: "" for the task surfaces, "chat" for chat), then
// interrupts the run executing it in this process, if there is one, on behalf
// of who (SetRunStopper). It reports whether a live run was interrupted.
//
// It is the one way to stop a task, whoever asks: DELETE /tasks/{id}, A2A
// CancelTask and chat's manage_tasks stop all come here. Cancelling the row
// alone, as chat's stop once did, left the run going, its tool calls, MCP
// calls and emails included, until its next lease renewal found the lease gone
// (90 s by default). The run then ended as a lost lease: its transcript said
// recovery had re-queued the task and its live view said "failed", while the
// row read cancelled. Interrupted, the run halts at its next checkpoint and
// ends "stopped by <who>".
//
// The cancel is written first, so a refused cancel (the task has already
// finished) interrupts nothing, and a run claimed in the instant before the
// pool tracks it, which the interrupt cannot reach yet, finds its row cancelled
// when it starts and ends stopped without running (the runner reads who from
// the record, StoppedBy). A run this process does not hold (no stopper is
// registered, or another process holds the lease) is fenced by the lease the
// cancel cleared, at its next renewal.
func (s *Storage) StopTask(taskID uuid.UUID, who, via string) (*models.Task, bool, error) {
	if strings.TrimSpace(who) == "" {
		who = "operator"
	}
	task, err := s.CancelTaskAtomic(taskID, stopAttribution(who, via))
	if err != nil {
		return nil, false, err
	}
	stop := s.runStopper.Load()
	if stop == nil {
		return task, false, nil
	}
	return task, (*stop)(taskID, who), nil
}

// stopAttribution is the record StopTask writes on a stopped task's Result:
// "stopped by <who>", or "stopped from <via> by <who>" for a stop made
// somewhere other than the task surfaces. StoppedBy reads it back.
func stopAttribution(who, via string) string {
	if via == "" {
		return "stopped by " + who
	}
	return "stopped from " + via + " by " + who
}

// StoppedBy returns who stopped a task, read from the record StopTask wrote on
// its Result; ok is false for a Result no stop wrote.
func StoppedBy(result string) (who string, ok bool) {
	rest, ok := strings.CutPrefix(result, "stopped ")
	if !ok {
		return "", false
	}
	if who, ok := strings.CutPrefix(rest, "by "); ok && who != "" {
		return who, true
	}
	if from, ok := strings.CutPrefix(rest, "from "); ok {
		if _, who, ok := strings.Cut(from, " by "); ok && who != "" {
			return who, true
		}
	}
	return "", false
}

// TaskEdit carries the user-editable fields of a task.
type TaskEdit struct {
	Prompt         string
	Model          *string
	FallbackModel  *string
	MaxIterations  *int
	MaxCostUSD     *float64
	MaxTotalTokens *int
	// SetMaxTotalTokens distinguishes "leave max_total_tokens unchanged" from
	// "replace" — the orchestrator edit form does not expose a token-limit
	// input, so an omitted field on PUT /tasks/{id} must not clear a limit set
	// via the API.
	SetMaxTotalTokens bool
	MCPSelection      models.MCPSelection
	Priority          int
	// SetPriority distinguishes "leave priority unchanged" from "replace" — 0 is
	// the unset sentinel on TaskCreate, so an omitted field on PUT /tasks/{id}
	// must keep the task's stored priority instead of dropping it to 0.
	SetPriority            bool
	InstructionSelfImprove bool
	AllowNetwork           bool
	CarryContext           bool
	PrivateEmails          bool
	// ThinkingBudgetTokens is the per-task extended-thinking override (#220);
	// nil = inherit the global default.
	ThinkingBudgetTokens *int
	// Persona replaces the task's per-task persona override (#221), assigned
	// unconditionally from the full edit payload (empty = use the global persona).
	Persona string
	// Title replaces the task's operator-facing display label. Like Prompt it is
	// assigned unconditionally from the full edit payload (empty = untitled), so
	// clearing the field in the edit form clears the title.
	Title string
	// Description replaces the task's operator documentation (#281). Like Prompt,
	// it is assigned unconditionally from the full edit payload (empty = clear).
	Description  string
	ScheduledFor *time.Time
	Recurrence   string
	// Timezone is the IANA timezone the cron Recurrence is evaluated in. The edit
	// handler pre-fills it from the existing task when the caller omits it, so it
	// is always a valid name here.
	Timezone string
	// RecurrenceUntil / RecurrenceRemaining are the recurrence end conditions,
	// assigned unconditionally from the full edit payload like
	// ThinkingBudgetTokens (nil = clear → repeat forever).
	RecurrenceUntil     *time.Time
	RecurrenceRemaining *int
	Files               []string
	FileNames           []string
	// SetFiles distinguishes "leave files unchanged" from "replace with Files".
	SetFiles bool
	// Tags + SetTags mirror Files/SetFiles: the flag distinguishes "leave tags
	// unchanged" from "replace with Tags" (#212). Tags here are already
	// normalized/validated by the handler.
	Tags    []string
	SetTags bool
	// SetMCPSelection distinguishes "leave mcp_selection unchanged" from "replace".
	SetMCPSelection bool
	// CredentialAllowlist + SetCredentialAllowlist mirror the MCPSelection pair:
	// the flag distinguishes "leave unchanged" from "replace" (including replacing
	// with nil to revert to global inherit).
	CredentialAllowlist    models.CredentialAllowlist
	SetCredentialAllowlist bool
	// LoopConfig + SetLoopConfig mirror the same pattern: the flag distinguishes
	// "leave unchanged" from "replace" (including replacing with nil to disable
	// the loop).
	LoopConfig    *models.LoopConfig
	SetLoopConfig bool
	// WorktreeConfig + SetWorktreeConfig mirror the same pattern: the flag
	// distinguishes "leave unchanged" from "replace" (including replacing with
	// nil to disable worktree isolation).
	WorktreeConfig    *models.WorktreeConfig
	SetWorktreeConfig bool
	// RetryPolicy + SetRetryPolicy mirror the same pattern (#201): the flag
	// distinguishes "leave unchanged" from "replace" (including nil to revert to
	// the legacy retry policy).
	RetryPolicy    *models.RetryPolicy
	SetRetryPolicy bool
	// RunIf + SetRunIf mirror the same pattern (#269): the flag distinguishes
	// "leave unchanged" from "replace" (including replacing with nil to remove
	// the gate). The handler sets the flag only for an admin-permission
	// principal — run_if executes on the host, so a non-admin edit must never
	// rewrite it.
	RunIf    *models.RunIf
	SetRunIf bool
	// SandboxLimits replaces the per-task cgroup override (#205). Assigned
	// unconditionally from the full edit payload (nil = use global defaults).
	SandboxLimits *models.TaskSandboxLimits
	// ExpectedDurationMinutes replaces the task's SLA expectation (#274),
	// assigned unconditionally from the full edit payload like
	// ThinkingBudgetTokens (nil = no SLA; the monitor skips the task).
	ExpectedDurationMinutes *int
	// SLAWarnMultiplier / SLAFailMultiplier replace the SLA thresholds.
	// Non-positive values resolve to the defaults — the same rule NewTask
	// applies — so the NOT NULL columns always hold usable thresholds.
	SLAWarnMultiplier float64
	SLAFailMultiplier float64
}

// TaskEditFromTask projects a task's current definition onto a TaskEdit, so a
// caller that changes a FEW fields (the chat manage_tasks adapter: prompt,
// cron, model, max_iterations) can overlay them and go through
// UpdateEditableTask — the row-locked, editability-checked, dispatch-state-
// recomputing write — instead of UpdateTask's unlocked full-row upsert. That
// upsert, fed a task read moments earlier, wrote the stale status, lease and
// result columns back over whatever the scheduler and runner had done since:
// the #1104 double-execution shape ReplaceTaskDefinition was written to close.
//
// Every Set* flag is true: the edit carries the task's own current value for
// each optional block, so "unchanged" is expressed as "replaced with itself"
// rather than left to the flag's default.
func TaskEditFromTask(t *models.Task) TaskEdit {
	return TaskEdit{
		Prompt:                  t.Prompt,
		Title:                   t.Title,
		Description:             t.Description,
		Model:                   t.Model,
		FallbackModel:           t.FallbackModel,
		MaxIterations:           t.MaxIterations,
		MaxCostUSD:              t.MaxCostUSD,
		MaxTotalTokens:          t.MaxTotalTokens,
		SetMaxTotalTokens:       true,
		MCPSelection:            t.MCPSelection,
		SetMCPSelection:         true,
		CredentialAllowlist:     t.CredentialAllowlist,
		SetCredentialAllowlist:  true,
		LoopConfig:              t.LoopConfig,
		SetLoopConfig:           true,
		WorktreeConfig:          t.WorktreeConfig,
		SetWorktreeConfig:       true,
		RetryPolicy:             t.RetryPolicy,
		SetRetryPolicy:          true,
		RunIf:                   t.RunIf,
		SetRunIf:                true,
		Priority:                t.Priority,
		SetPriority:             true,
		InstructionSelfImprove:  t.InstructionSelfImprove,
		AllowNetwork:            t.AllowNetwork,
		CarryContext:            t.CarryContext,
		PrivateEmails:           t.PrivateEmails,
		ThinkingBudgetTokens:    t.ThinkingBudgetTokens,
		Persona:                 t.Persona,
		ScheduledFor:            t.ScheduledFor,
		Recurrence:              t.Recurrence,
		Timezone:                t.Timezone,
		RecurrenceUntil:         t.RecurrenceUntil,
		RecurrenceRemaining:     t.RecurrenceRemaining,
		Files:                   t.Files,
		FileNames:               t.FileNames,
		SetFiles:                true,
		Tags:                    t.Tags,
		SetTags:                 true,
		SandboxLimits:           t.SandboxLimits,
		ExpectedDurationMinutes: t.ExpectedDurationMinutes,
		SLAWarnMultiplier:       t.SLAWarnMultiplier,
		SLAFailMultiplier:       t.SLAFailMultiplier,
	}
}

// UpdateEditableTask applies an edit to a task inside a transaction, re-locking
// the row and re-checking it is still editable. Status and ScheduledFor are
// recomputed with models.DeriveDispatchState — the same rule NewTask applies —
// so an edit can never move a gated task (or a webhook template) off the
// scheduler path. Returns ErrTaskNotEditable if no longer editable.
func (s *Storage) UpdateEditableTask(ctx context.Context, taskID uuid.UUID, edit TaskEdit) (*models.Task, error) {
	// Content loses U+0000 before any check (see validateTaskCreate).
	edit.Prompt = pgtext.Content(edit.Prompt)
	edit.Title, edit.Description = pgtext.Content(edit.Title), pgtext.Content(edit.Description)
	// The same malformed-requirements check as create (#1601): an approved
	// manage_tasks prompt edit reaches this seam without the HTTP handler.
	if err := models.ValidateExecutionRequirements(edit.Prompt); err != nil {
		return nil, err
	}
	return s.editTaskLocked(ctx, taskID, func(task *models.Task) error {
		if !task.IsEditable() {
			return ErrTaskNotEditable
		}
		applyTaskEdit(task, edit)
		return nil
	})
}

// applyTaskEdit writes edit onto the locked row and recomputes its dispatch
// state; UpdateEditableTask's mutation, under editTaskLocked.
func applyTaskEdit(task *models.Task, edit TaskEdit) {
	task.Prompt = edit.Prompt
	task.Title = edit.Title
	task.Description = edit.Description
	task.Model = edit.Model
	task.FallbackModel = edit.FallbackModel
	task.MaxIterations = edit.MaxIterations
	task.MaxCostUSD = edit.MaxCostUSD
	if edit.SetMaxTotalTokens || edit.MaxTotalTokens != nil {
		task.MaxTotalTokens = edit.MaxTotalTokens
	}
	if edit.SetMCPSelection {
		task.MCPSelection = edit.MCPSelection
	}
	if edit.SetCredentialAllowlist {
		task.CredentialAllowlist = edit.CredentialAllowlist
	}
	if edit.SetLoopConfig {
		task.LoopConfig = edit.LoopConfig
	}
	if edit.SetWorktreeConfig {
		task.WorktreeConfig = edit.WorktreeConfig
	}
	if edit.SetRetryPolicy {
		task.RetryPolicy = edit.RetryPolicy
	}
	if edit.SetRunIf {
		task.RunIf = edit.RunIf
	}
	if edit.SetPriority || edit.Priority > 0 {
		task.Priority = models.NormalizePriority(edit.Priority)
	}
	task.InstructionSelfImprove = edit.InstructionSelfImprove
	task.AllowNetwork = edit.AllowNetwork
	task.CarryContext = edit.CarryContext
	task.PrivateEmails = edit.PrivateEmails
	task.ThinkingBudgetTokens = edit.ThinkingBudgetTokens
	task.Persona = edit.Persona
	task.ScheduledFor = edit.ScheduledFor
	task.Recurrence = edit.Recurrence
	task.RecurrenceUntil = edit.RecurrenceUntil
	task.RecurrenceRemaining = edit.RecurrenceRemaining
	if edit.Timezone != "" {
		task.Timezone = edit.Timezone
	}
	if edit.SetFiles {
		task.Files = edit.Files
		task.FileNames = edit.FileNames
	}
	if edit.SetTags {
		task.Tags = edit.Tags
	}
	task.SandboxLimits = edit.SandboxLimits
	task.ExpectedDurationMinutes = edit.ExpectedDurationMinutes
	task.SLAWarnMultiplier, task.SLAFailMultiplier = models.ResolveSLAMultipliers(edit.SLAWarnMultiplier, edit.SLAFailMultiplier)

	// Recompute the dispatch state with the SAME rule used at creation. The
	// previous ScheduledFor-only recompute here let an edit move a task off
	// the scheduler path: echoing a run_if gate unchanged (allowed for any
	// create_task principal) while omitting scheduled_for flipped a gated
	// task to pending — dispatching it without the gate ever being evaluated
	// — and flipped an inert webhook template into a one-shot pending run.
	task.Status, task.ScheduledFor = models.DeriveDispatchState(task.TriggerType, task.RunIf, task.ScheduledFor)
}

// ReplaceTaskDefinition overlays a full imported definition (import
// conflict=replace, #238) onto an existing task inside one transaction,
// re-locking the row and re-checking it is still editable — the same contract
// as UpdateEditableTask. It exists because the previous replace paths did an
// unlocked read → full-row upsert (issue #1104): between the read and the
// write the scheduler could promote the task and a runner claim it, and the
// stale write-back then reverted status/lease (double execution) or flipped a
// completed row back to non-terminal, erasing its result. Here the row lock
// plus the in-transaction status check make a concurrent claim and a replace
// strictly ordered: whichever commits second sees the other's state, and a
// replace that lost the race is refused with ErrTaskNotEditable (wrapped)
// instead of silently rewinding execution state.
//
// Only definition fields are written (models.OverlayTaskDefinition — the one
// overlay both the HTTP and CLI import paths share), and status/scheduled_for
// are recomputed with models.DeriveDispatchState — the same rule NewTask and
// UpdateEditableTask apply — so a record with no schedule can never leave a
// row wedged as `scheduled` with a NULL scheduled_for (which
// GetScheduledTasks can never promote), nor flip a gated or webhook task off
// the scheduler path.
func (s *Storage) ReplaceTaskDefinition(ctx context.Context, taskID uuid.UUID, tc models.TaskCreate) (*models.Task, error) {
	return s.editTaskLocked(ctx, taskID, func(task *models.Task) error {
		if !task.IsEditable() {
			return fmt.Errorf("%w: conflict=replace only rewrites a pending or scheduled task (status is %q) — a leased, running, or finished row keeps its execution state", ErrTaskNotEditable, task.Status)
		}
		if err := models.OverlayTaskDefinition(task, tc); err != nil {
			return err
		}
		// Same schema check UpdateTask applies: the overlay can replace
		// output_schema, and the CLI import path has no handler-side
		// validateTaskCreate in front of it.
		if err := validateStoredOutputContract(task); err != nil {
			return err
		}

		// Recompute the dispatch state with the SAME rule used at creation (see
		// UpdateEditableTask): preserving the pre-replace status verbatim let a
		// schedule-less record strand a one-shot as scheduled+NULL, and a scheduled
		// record land as pending — dispatching immediately instead of waiting.
		task.Status, task.ScheduledFor = models.DeriveDispatchState(task.TriggerType, task.RunIf, task.ScheduledFor)
		return nil
	})
}

// UpdateTaskCredentialAllowlist replaces a task's credential allowlist (#184),
// re-locking the row and re-checking it is still editable (pending/scheduled).
// A nil allowlist reverts the task to global inherit; a non-nil (possibly empty)
// list enforces least-privilege scoping. Returns ErrTaskNotEditable if the task
// has left the editable state. Only this field is touched.
func (s *Storage) UpdateTaskCredentialAllowlist(ctx context.Context, taskID uuid.UUID, allowlist models.CredentialAllowlist) (*models.Task, error) {
	return s.editTaskLocked(ctx, taskID, func(task *models.Task) error {
		if !task.IsEditable() {
			return ErrTaskNotEditable
		}
		task.CredentialAllowlist = allowlist
		return nil
	})
}

// UpdateTaskDescription sets a task's operator-documentation field (#281),
// leaving all other fields untouched. Editable tasks only (pending/scheduled),
// mirroring the other targeted task edits.
func (s *Storage) UpdateTaskDescription(ctx context.Context, taskID uuid.UUID, description string) (*models.Task, error) {
	return s.editTaskLocked(ctx, taskID, func(task *models.Task) error {
		if !task.IsEditable() {
			return ErrTaskNotEditable
		}
		task.Description = description
		return nil
	})
}

// UpdateTaskSandboxLimits sets a task's per-task sandbox cgroup override
// (#205), leaving all other fields untouched. Editable tasks only
// (pending/scheduled). A nil / all-zero value clears the override so the
// global FLEET_SANDBOX_* defaults apply.
func (s *Storage) UpdateTaskSandboxLimits(ctx context.Context, taskID uuid.UUID, limits *models.TaskSandboxLimits) (*models.Task, error) {
	return s.editTaskLocked(ctx, taskID, func(task *models.Task) error {
		if !task.IsEditable() {
			return ErrTaskNotEditable
		}
		if limits.IsZero() {
			task.SandboxLimits = nil
		} else {
			task.SandboxLimits = limits
		}
		return nil
	})
}

// UpdateTaskTags atomically adds and removes tags on a task (#212), leaving all
// other fields untouched. It runs under a row lock (GetTaskForUpdate) so
// concurrent tag edits don't lose updates. `add` and `remove` are already
// normalized by the caller; removal wins over add for any tag in both. The
// resulting set is re-validated (count/format) before persisting. Unlike the
// other targeted edits this is allowed in ANY status — tags are organizational
// metadata, useful on running/completed tasks too.
func (s *Storage) UpdateTaskTags(ctx context.Context, taskID uuid.UUID, add, remove []string) (*models.Task, error) {
	// No IsEditable check: tags are allowed in any status (see above).
	return s.editTaskLocked(ctx, taskID, func(task *models.Task) error {
		removeSet := make(map[string]struct{}, len(remove))
		for _, r := range remove {
			removeSet[r] = struct{}{}
		}
		merged := make([]string, 0, len(task.Tags)+len(add))
		for _, t := range task.Tags {
			if _, drop := removeSet[t]; !drop {
				merged = append(merged, t)
			}
		}
		for _, a := range add {
			if _, drop := removeSet[a]; !drop {
				merged = append(merged, a)
			}
		}
		normalized, err := models.NormalizeAndValidateTags(merged)
		if err != nil {
			return err
		}
		task.Tags = normalized
		return nil
	})
}

// editTaskLocked is the one transaction body behind the targeted task edits:
// begin, lock the row (GetTaskForUpdate), run mutate on it, write it back
// (UpdateTaskTx), sync effective_priority, and commit. The row lock is what
// makes an edit and a concurrent claim strictly ordered (#1104): whichever
// commits second sees the other's state. mutate owns the status check — each
// caller words its refusal differently, and UpdateTaskTags allows any status
// — and a mutate error aborts the edit with nothing written.
// SyncEffectivePriorityTx is a no-op when mutate left the priority unchanged,
// so calling it unconditionally is safe for edits that never touch it.
func (s *Storage) editTaskLocked(ctx context.Context, taskID uuid.UUID, mutate func(*models.Task) error) (*models.Task, error) {
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	// Rollback is a no-op after a successful Commit (returns sql.ErrTxDone); on
	// the error paths the function already returns the underlying error, and a
	// rollback failure in a defer can't be surfaced — so the result is
	// intentionally ignored.
	defer func() { _ = tx.Rollback() }()

	task, err := s.db.GetTaskForUpdate(ctx, tx, taskID)
	if err != nil {
		return nil, err
	}
	priorPriority := task.Priority
	priorModel := cloneOptModelPtr(task.Model)
	priorFallback := cloneOptModelPtr(task.FallbackModel)
	priorRecurrence := strings.TrimSpace(task.Recurrence)
	if err := mutate(task); err != nil {
		return nil, err
	}
	if err := s.db.UpdateTaskTx(ctx, tx, task); err != nil {
		return nil, err
	}
	modelChanged := !sameOptModelPtr(priorModel, task.Model)
	fallbackChanged := !sameOptModelPtr(priorFallback, task.FallbackModel)
	recurrenceRemoved := priorRecurrence != "" && strings.TrimSpace(task.Recurrence) == ""
	if recurrenceRemoved {
		modelChanged, fallbackChanged = true, true
	}
	if (modelChanged || fallbackChanged) && (task.Status == models.TaskStatusPending || task.Status == models.TaskStatusScheduled || recurrenceRemoved) {
		if err := s.db.ClearRecurrenceModelOverrideFieldsTx(ctx, tx, task.ID, modelChanged, fallbackChanged); err != nil {
			return nil, err
		}
	}
	if err := s.db.SyncEffectivePriorityTx(ctx, tx, task, priorPriority); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return task, nil
}

func cloneOptModelPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func sameOptModelPtr(a, b *string) bool {
	var av, bv string
	if a != nil {
		av = strings.TrimSpace(*a)
	}
	if b != nil {
		bv = strings.TrimSpace(*b)
	}
	return av == bv
}

// TaskOwnerCheckError is SetTaskOwner's refusal: the caller's check rejected
// one of the rows the reassignment would have rewritten, and nothing was
// written.
type TaskOwnerCheckError struct {
	TaskID uuid.UUID
	Err    error
}

func (e *TaskOwnerCheckError) Error() string {
	return fmt.Sprintf("task %s: %v", e.TaskID, e.Err)
}

func (e *TaskOwnerCheckError) Unwrap() error { return e.Err }

// setTaskOwnerMaxPasses bounds SetTaskOwner's lock-and-recompute loop. Each
// extra pass means a spawn committed between the chain read and the row
// locks; two in a row on one chain is already unusual.
const setTaskOwnerMaxPasses = 5

// SetTaskOwner makes ownerID the owner (created_by) of a task and of the rows
// its recurrence chain continues from, and returns the ids it rewrote (the
// task's own id first). It is the admin reassignment behind
// PUT /tasks/{id}/owner and `fleet sched task set-owner`; a missing task is
// sql.ErrNoRows.
//
// Which rows: the task itself, every unfinished later occurrence, and the
// chain's last occurrence even when it has finished. A recurrence spawn builds
// the successor from the completing row (scheduleNextRecurrence copies
// CreatedBy), and the chain continues only from its last row — a pending
// spawn, a reconciliation of a lost one, or a replay of a parked dead-letter —
// so that row must carry the new owner for every later occurrence to inherit
// it. Finished occurrences in between keep their owner; they are history. The
// chain is followed forward through previous_occurrence_id — the one-step
// pointer each spawn stamps — rather than lineage_id, which re-runs and clones
// share with the job they were copied from: reassigning one copied chain must
// not reassign another.
//
// check, when non-nil, sees each of those rows as it would read after the
// reassignment (CreatedBy = ownerID) while the row is locked, so no edit can
// change it in between; one refusal aborts the whole reassignment with a
// *TaskOwnerCheckError and writes nothing.
//
// Concurrency: every row in the set is locked (FOR UPDATE) before the write,
// and the set is recomputed after locking until it is stable. A spawn claims
// its credit with an UPDATE on the completing row, so a spawn that has not
// committed waits for this transaction and then copies the new owner, and one
// that committed first shows up in the recomputed set as the new last row.
//
// previous_occurrence_id carries no index, so each step of the walk scans the
// table; a walk from the chain's live occurrence — the usual target — is one
// or two steps.
func (s *Storage) SetTaskOwner(ctx context.Context, taskID, ownerID uuid.UUID, check func(*models.Task) error) ([]uuid.UUID, error) {
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	locked := map[uuid.UUID]*models.Task{}
	target, err := s.db.GetTaskForUpdate(ctx, tx, taskID)
	if err != nil {
		return nil, err
	}
	locked[taskID] = target

	var rows []uuid.UUID
	for pass := 0; ; pass++ {
		if pass == setTaskOwnerMaxPasses {
			return nil, fmt.Errorf("task %s: its recurrence chain kept changing while it was being reassigned; retry", taskID)
		}
		rows, err = taskOwnerChainRows(ctx, tx, taskID)
		if err != nil {
			return nil, err
		}
		fresh := false
		for _, id := range rows {
			if _, ok := locked[id]; ok {
				continue
			}
			t, lerr := s.db.GetTaskForUpdate(ctx, tx, id)
			if lerr != nil {
				return nil, lerr
			}
			locked[id] = t
			fresh = true
		}
		if !fresh {
			break
		}
	}

	if check != nil {
		for _, id := range rows {
			view := *locked[id]
			owner := ownerID
			view.CreatedBy = &owner
			if cerr := check(&view); cerr != nil {
				return nil, &TaskOwnerCheckError{TaskID: id, Err: cerr}
			}
		}
	}
	ids := make([]string, len(rows))
	for i, id := range rows {
		ids[i] = id.String()
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET created_by = $2 WHERE id = ANY($1::uuid[])`, ids, ownerID); err != nil {
		return nil, err
	}
	// The rows' recorded spend follows the new owner in the usage report and
	// the budgets, as it did when those read the owner off the task row: each
	// iteration carries its own copy of created_by (migration 0210) so that it
	// keeps counting after the task is deleted. The task rows have been locked
	// since the top of this transaction, so this statement's snapshot holds
	// every iteration first written before then, and one written from now on
	// waits for the commit (db.AddTaskIteration reads the task FOR SHARE).
	if err := reattributeIterations(ctx, tx, ids, ownerID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return rows, nil
}

// reattributeIterations sets created_by on the recorded iterations of the
// given tasks — the attribution copy the spend readers group by (see
// db.AddTaskIteration) — so an owner reassignment moves their spend with
// them.
func reattributeIterations(ctx context.Context, tx *sql.Tx, taskIDs []string, ownerID uuid.UUID) error {
	_, err := tx.ExecContext(ctx, `UPDATE task_iterations SET created_by = $2 WHERE task_id = ANY($1::uuid[])`, taskIDs, ownerID)
	return err
}

// SetTaskLineageOwner reassigns taskID and its forward recurrence chain via
// SetTaskOwner, and additionally attributes any unowned (created_by IS NULL)
// historical occurrences in the same lineage or backward previous_occurrence_id
// chain — their recorded iterations included, in the same transaction, so the
// usage report and the budgets count that spend for the owner.
func (s *Storage) SetTaskLineageOwner(ctx context.Context, taskID, ownerID uuid.UUID) ([]uuid.UUID, error) {
	updated, err := s.SetTaskOwner(ctx, taskID, ownerID, nil)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return updated, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `
		WITH RECURSIVE target AS (
			SELECT id, COALESCE(NULLIF(lineage_id::text, ''), id::text) AS lin, previous_occurrence_id
			FROM tasks WHERE id = $1
		),
		ancestors(id, prev_id, depth) AS (
			SELECT t.id, t.previous_occurrence_id, 1
			FROM tasks t JOIN target tg ON t.id::text = tg.previous_occurrence_id
			UNION ALL
			SELECT t.id, t.previous_occurrence_id, a.depth + 1
			FROM tasks t JOIN ancestors a ON t.id::text = a.prev_id
			WHERE a.depth < 1000
		)
		UPDATE tasks
		SET created_by = $2
		WHERE created_by IS NULL
		  AND (
		    COALESCE(NULLIF(lineage_id::text, ''), id::text) = (SELECT lin FROM target)
		    OR id IN (SELECT id FROM ancestors)
		  )
		RETURNING id::text
	`, taskID, ownerID)
	if err != nil {
		return updated, err
	}
	var owned []string
	for rows.Next() {
		var idStr string
		if err := rows.Scan(&idStr); err != nil {
			_ = rows.Close()
			return updated, err
		}
		owned = append(owned, idStr)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return updated, err
	}
	_ = rows.Close()
	// A statement of its own, after the UPDATE above locked the rows, for the
	// reason SetTaskOwner gives: its snapshot holds every iteration written
	// before the lock, and later first writes wait for the commit.
	if len(owned) > 0 {
		if err := reattributeIterations(ctx, tx, owned, ownerID); err != nil {
			return updated, err
		}
	}
	if err := tx.Commit(); err != nil {
		return updated, err
	}
	seen := make(map[uuid.UUID]bool, len(updated))
	for _, id := range updated {
		seen[id] = true
	}
	for _, idStr := range owned {
		if id, perr := uuid.Parse(idStr); perr == nil && !seen[id] {
			seen[id] = true
			updated = append(updated, id)
		}
	}
	return updated, nil
}

// taskOwnerChainRows returns the rows SetTaskOwner rewrites for taskID — the
// task, its unfinished later occurrences, and its chain's last occurrence —
// with the task first. Read inside the caller's transaction; each call is a
// new statement, so under READ COMMITTED it sees spawns committed since the
// previous call.
func taskOwnerChainRows(ctx context.Context, tx *sql.Tx, taskID uuid.UUID) ([]uuid.UUID, error) {
	terminal := make([]string, 0, len(models.TerminalTaskStatuses))
	for _, st := range models.TerminalTaskStatuses {
		terminal = append(terminal, string(st))
	}
	// A linked list, so UNION ALL plus a depth guard (a corrupt pointer cycle
	// must not recurse forever) rather than UNION's de-duplication.
	rows, err := tx.QueryContext(ctx, `
		WITH RECURSIVE chain(id, depth) AS (
			SELECT id::text, 0 FROM tasks WHERE id = $1
			UNION ALL
			SELECT t.id::text, c.depth + 1
			FROM tasks t JOIN chain c ON t.previous_occurrence_id = c.id
			WHERE c.depth < 100000
		)
		SELECT t.id FROM tasks t JOIN chain c ON t.id::text = c.id
		WHERE c.depth = 0
		   OR NOT (t.status = ANY($2::text[]))
		   OR c.depth = (SELECT max(depth) FROM chain)
		ORDER BY c.depth`, taskID, terminal)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []uuid.UUID
	seen := map[uuid.UUID]bool{}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

// ListTagCatalogue returns every distinct tag in use with its task count (#212),
// scoped to the principal's visible rows (#1082).
func (s *Storage) ListTagCatalogue(ctx context.Context, scope db.TagCatalogueScope) ([]db.TagCount, error) {
	return s.db.GetTagCatalogue(ctx, scope)
}

// ListRecipientHistory returns the email recipients visible tasks already
// deliver to, for the task form's suggestions (GET /tasks/recipients).
func (s *Storage) ListRecipientHistory(ctx context.Context, scope db.RecipientHistoryScope, since time.Time, limit int) ([]db.RecipientUse, error) {
	return s.db.GetRecipientHistory(ctx, scope, since, limit)
}

// UpdateTaskStatusAtomic updates a task's status atomically, verifying lease
// ownership/assignment and handling completion + recurrence. Preserved verbatim
// from moc; the in-process worker reports status through this same path.
func (s *Storage) UpdateTaskStatusAtomic(taskID uuid.UUID, nodeID uuid.UUID, update *models.StatusUpdate) (*models.Task, error) {
	return s.UpdateTaskStatusAtomicWithContext(context.Background(), taskID, nodeID, update)
}

// UpdateTaskStatusAtomicWithContext is UpdateTaskStatusAtomic with context. The
// "nodeID" is the lease owner: a node UUID for the test substrate or the
// synthetic in-box worker's identity in production.
//
// Both sides of the transition are guarded. The TO-side is checked first and
// outside the transaction (#1269): a target the worker may not self-report is a
// programming error in the caller, not a race with the row, so there is nothing
// to lock and nothing to learn from the row — refusing before BeginTx also
// makes the refusal uniform instead of depending on whether the caller happened
// to hold the lease. The FROM-side refusal is the shared terminal set
// (models.TerminalTaskStatuses via IsTerminal), matching every other transition
// writer; a late report onto an already-settled row returns the row unchanged
// rather than erroring, because the runner logs-and-proceeds on report failures
// and a lost race must not fail a run that already landed.
func (s *Storage) UpdateTaskStatusAtomicWithContext(ctx context.Context, taskID uuid.UUID, nodeID uuid.UUID, update *models.StatusUpdate) (*models.Task, error) {
	if !update.Status.IsValidReportedStatus() {
		return nil, fmt.Errorf("%w: %q", ErrTaskNotReportableStatus, update.Status)
	}

	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	// Rollback is a no-op after a successful Commit (returns sql.ErrTxDone); on
	// the error paths the function already returns the underlying error, and a
	// rollback failure in a defer can't be surfaced — so the result is
	// intentionally ignored.
	defer func() { _ = tx.Rollback() }()

	task, err := s.db.GetTaskForUpdate(ctx, tx, taskID)
	if err != nil {
		return nil, err
	}

	hasValidLease := task.LeaseOwner != nil && *task.LeaseOwner == nodeID.String()
	if !hasValidLease {
		return nil, ErrTaskLeaseNotHeld
	}

	if task.Status.IsTerminal() {
		return task, nil
	}

	// Validate the effective output BEFORE mutating lifecycle state. In
	// particular, a structured success must carry output_json on THIS update:
	// a candidate left by a legacy two-step writer or crashed prior lease cannot
	// authorize a later worker's success transition.
	if update.Status == models.TaskStatusSuccess && len(task.OutputSchema) > 0 && len(update.OutputJSON) == 0 {
		return nil, fmt.Errorf("%w: a structured success update requires output_json from the current lease", ErrStructuredOutputContract)
	}
	// Validate only output THIS update supplies. Re-validating the row's
	// EXISTING output_json here would make a stale schema-invalid candidate
	// (a legacy two-step writer or crashed prior lease) hard-fail every
	// lease-checked write — including lease renewals and error/interrupt
	// transitions — stranding the task `running` until lease expiry requeues
	// it (a duplicate side-effect window). The success gate above already
	// refuses to let such a candidate authorize a success transition.
	if len(update.OutputJSON) > 0 {
		if len(task.OutputSchema) == 0 {
			return nil, fmt.Errorf("%w: output_json requires output_schema", ErrStructuredOutputContract)
		}
		// Cleaned before validation, as in validateStoredOutputContract.
		validated, validationErr := structuredoutput.ValidateOutput(pgtext.JSON(string(update.OutputJSON)), task.OutputSchema)
		if validationErr != nil {
			return nil, fmt.Errorf("%w: output_json: %w", ErrStructuredOutputContract, validationErr)
		}
		update.OutputJSON = validated
	}

	now := time.Now().UTC()
	if update.Status == models.TaskStatusRunning || update.Status == models.TaskStatusLeased {
		task.Status = update.Status
		expiresAt := now.Add(LeaseDuration)
		task.LeaseExpiresAt = &expiresAt
		if task.Status == models.TaskStatusRunning && task.StartedAt == nil {
			task.StartedAt = &now
		}
	} else {
		task.Status = update.Status
	}

	if update.AgentSessionID != nil {
		task.AgentSessionID = update.AgentSessionID
	}

	// Record the per-run workspace path (#287) when the runner supplies it. A nil
	// WorkspacePath leaves any previously-recorded value untouched, so a later
	// terminal status update doesn't wipe the path the running update set.
	if update.WorkspacePath != nil {
		task.WorkspacePath = update.WorkspacePath
	}

	// Record the validated structured output (#244) when the runner supplies it.
	// The fail-closed path supplies it on the success update itself, so this write
	// shares the lifecycle transaction. Empty leaves an existing value untouched
	// for compatibility with older targeted status updates.
	if len(update.OutputJSON) > 0 {
		task.OutputJSON = update.OutputJSON
	}

	// Record the published-artifact manifest (#204) when the runner supplies it,
	// on the running-status update it sends just before terminal success. Empty
	// leaves the existing value untouched, mirroring OutputJSON.
	if len(update.Artifacts) > 0 {
		task.Artifacts = update.Artifacts
	}

	// A terminal transition records which run reached it (migration 0213), in
	// the same transaction: a runner whose COMMIT result was lost reads the
	// row back and recognises its own outcome by this token.
	if update.Status == models.TaskStatusSuccess || update.Status == models.TaskStatusError {
		finishedBy := nodeID.String()
		task.FinishedRunID = &finishedBy
	}
	applySuccessOrErrorTransition(task, update)

	if err := s.db.UpdateTaskTx(ctx, tx, task); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrTaskCommitOutcomeUnknown, err)
	}

	// Post-commit on purpose: folding the spawn into the terminal tx above would
	// make a transient successor-insert failure abort the terminal write and
	// re-run the whole occurrence's external side effects. A failure or crash
	// here leaves the row's spawn credit unclaimed and the scheduler tick's
	// ReconcileRecurrences repairs the chain (#1116).
	if (update.Status == models.TaskStatusSuccess || update.Status == models.TaskStatusError) && task.Recurrence != "" {
		s.scheduleNextRecurrence(context.WithoutCancel(ctx), task)
	}

	return task, nil
}

func applySuccessOrErrorTransition(task *models.Task, update *models.StatusUpdate) {
	if update.Status != models.TaskStatusSuccess && update.Status != models.TaskStatusError {
		return
	}
	completedAt := time.Now().UTC()
	task.CompletedAt = &completedAt
	if update.Status == models.TaskStatusError {
		task.OutputJSON = nil
	}
	// The run outcome (migration 074) belongs to THIS terminal transition: a
	// success without one clears a value an earlier run of the row left.
	task.RunOutcome, task.RunOutcomeDetail = update.RunOutcome, update.RunOutcomeDetail
	if update.Status != models.TaskStatusSuccess {
		task.RunOutcome, task.RunOutcomeDetail = nil, nil
	}
	// A terminal transition consumes any resumed ask/answer state. Doing this in
	// the same transaction is important for structured persistence retries: a
	// refused success must leave the answer intact for the next whole-task attempt.
	task.PendingQuestion = ""
	task.PendingAnswer = ""
	task.LeaseOwner = nil
	task.LeaseExpiresAt = nil
	if update.Status == models.TaskStatusSuccess {
		// A retry that succeeds must not keep the failed attempt's message:
		// RequeueTaskForRetry records the failure reason in error_message, and
		// a success row still carrying it read as a failure in every consumer
		// that renders the field.
		task.ErrorMessage = nil
	}
	if update.Message == nil {
		return
	}
	if update.Status == models.TaskStatusError {
		task.ErrorMessage = update.Message
	} else {
		task.Result = update.Message
	}
}

// RequeueTaskForRetryWithContext re-queues a cleanly-failed task for another
// whole-task attempt: it increments AttemptCount, sets Status=Scheduled with a
// future ScheduledFor (the backoff), clears the lease + StartedAt, leaves
// CompletedAt nil (the task is NOT terminal), and records the failure reason —
// all in one tx, gated on the caller still owning the lease (a stale runner's
// requeue is rejected with ErrTaskLeaseNotHeld, like
// UpdateTaskStatusAtomicWithContext). It deliberately does NOT call
// scheduleNextRecurrence — a retry is the SAME occurrence, not the next cron
// tick (contrast DeadLetterTaskWithContext, which is a terminal transition and
// does spawn for a recurring occurrence). Returns the updated task.
func (s *Storage) RequeueTaskForRetryWithContext(ctx context.Context, taskID, nodeID uuid.UUID, scheduledFor time.Time, msg string) (*models.Task, error) {
	return s.requeueTaskForRetry(ctx, taskID, nodeID, scheduledFor, msg, false)
}

// RequeueTaskForInfraRetryWithContext is RequeueTaskForRetryWithContext for a
// run that failed on infrastructure weather the task cannot be blamed for — a
// declared connector that failed to connect (models.FailureConnectorUnavailable):
// it increments InfraRetryCount instead of AttemptCount, so the re-run never
// spends the task's own max_retries. The runner bounds the count. Same lease
// gate, same fresh-attempt reset, same occurrence (no recurrence spawn).
func (s *Storage) RequeueTaskForInfraRetryWithContext(ctx context.Context, taskID, nodeID uuid.UUID, scheduledFor time.Time, msg string) (*models.Task, error) {
	return s.requeueTaskForRetry(ctx, taskID, nodeID, scheduledFor, msg, true)
}

func (s *Storage) requeueTaskForRetry(ctx context.Context, taskID, nodeID uuid.UUID, scheduledFor time.Time, msg string, infra bool) (*models.Task, error) {
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	task, err := s.db.GetTaskForUpdate(ctx, tx, taskID)
	if err != nil {
		return nil, err
	}

	hasValidLease := task.LeaseOwner != nil && *task.LeaseOwner == nodeID.String()
	if !hasValidLease {
		return nil, ErrTaskLeaseNotHeld
	}
	// Already-terminal tasks are never resurrected by a retry. The refusal set
	// is the shared terminal set (#1269) — it used to omit dead_lettered, which
	// was unreachable only because a quarantined row holds no lease.
	if task.Status.IsTerminal() {
		return task, nil
	}

	if infra {
		task.InfraRetryCount++
	} else {
		task.AttemptCount++
	}
	task.Status = models.TaskStatusScheduled
	task.ScheduledFor = &scheduledFor
	task.StartedAt = nil
	task.CompletedAt = nil
	// Reset the per-run SLA artifacts (#274): the prior attempt's actual
	// duration is now stale (no completion) and a fresh attempt should not
	// inherit the prior attempt's breach latch.
	task.ActualDurationSeconds = nil
	task.SLABreached = false
	// A retry is a fresh attempt. Never let a legacy/pre-contract candidate from
	// an earlier attempt become the next attempt's effective success output.
	task.OutputJSON = nil
	// The run that asked for the retry (migration 0213): the runner's
	// read-back after a lost result recognises its requeue by it.
	finishedBy := nodeID.String()
	task.FinishedRunID = &finishedBy
	task.LeaseOwner = nil
	task.LeaseExpiresAt = nil
	if msg != "" {
		task.ErrorMessage = &msg
	}

	if err := s.db.UpdateTaskTx(ctx, tx, task); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrTaskCommitOutcomeUnknown, err)
	}
	return task, nil
}

// DeadLetterTaskWithContext routes a terminally-failed task to the dead-letter
// queue (#253): it sets Status=dead_lettered, records dead_lettered_at /
// dead_letter_reason / dead_letter_attempts, stamps CompletedAt + ErrorMessage
// (so the row reads as terminal everywhere a completed/errored task does), and
// clears the lease — all in one tx, gated on the caller still owning the lease
// (a stale runner's quarantine is rejected with ErrTaskLeaseNotHeld, like
// RequeueTaskForRetryWithContext).
//
// It is the terminal sibling of RequeueTaskForRetryWithContext: the runner calls
// requeue while retries remain and a transient class allows it, and calls this
// once retries are exhausted or the failure is non-retryable. Unlike the requeue
// path (a retry is the SAME occurrence), a dead-lettered recurring occurrence
// DOES spawn the next cron tick after this tx commits — a one-off bad day must
// not silently end a daily job (ADR-0070, the same argument ExpirePausedTasks
// and ExpireStrandedWakeTasks already accepted). Two consecutive dead-lettered
// occurrences park the chain instead; that breaker lives in
// scheduleNextRecurrence so the post-commit path and ReconcileRecurrences
// agree. attempts is the total number of attempts made (AttemptCount+1 at the
// call site).
func (s *Storage) DeadLetterTaskWithContext(ctx context.Context, taskID, nodeID uuid.UUID, reason string, attempts int) (*models.Task, error) {
	return s.DeadLetterTaskWithOutcomeWithContext(ctx, taskID, nodeID, reason, attempts, "", "")
}

// DeadLetterTaskWithOutcomeWithContext is DeadLetterTaskWithContext that also
// records how the run ended (Task.RunOutcome, migration 074) and its detail
// in the same transaction — models.RunOutcomeConnectorUnavailable, with the
// failed connectors, for a dead-letter caused by a connector outage, which
// the park breaker below exempts up to its bound. "" records no outcome.
func (s *Storage) DeadLetterTaskWithOutcomeWithContext(ctx context.Context, taskID, nodeID uuid.UUID, reason string, attempts int, outcome, detail string) (*models.Task, error) {
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	task, err := s.db.GetTaskForUpdate(ctx, tx, taskID)
	if err != nil {
		return nil, err
	}

	hasValidLease := task.LeaseOwner != nil && *task.LeaseOwner == nodeID.String()
	if !hasValidLease {
		return nil, ErrTaskLeaseNotHeld
	}
	// Already-terminal tasks are never re-quarantined (the shared terminal set,
	// #1269 — this writer already listed all four by hand).
	if task.Status.IsTerminal() {
		return task, nil
	}

	now := time.Now().UTC()
	task.Status = models.TaskStatusDeadLettered
	task.CompletedAt = &now
	task.DeadLetteredAt = &now
	task.DeadLetterAttempts = attempts
	task.RunOutcome, task.RunOutcomeDetail = nil, nil
	if outcome != "" {
		task.RunOutcome = &outcome
		if detail != "" {
			task.RunOutcomeDetail = &detail
		}
	}
	task.OutputJSON = nil
	// The run that quarantined the row (migration 0213), as in the requeue.
	finishedBy := nodeID.String()
	task.FinishedRunID = &finishedBy
	task.LeaseOwner = nil
	task.LeaseExpiresAt = nil
	if reason != "" {
		task.ErrorMessage = &reason
		task.DeadLetterReason = &reason
	}

	if err := s.db.UpdateTaskTx(ctx, tx, task); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrTaskCommitOutcomeUnknown, err)
	}
	// Post-commit on purpose, matching UpdateTaskStatusAtomicWithContext: folding
	// the spawn into the quarantine tx would make a transient successor-insert
	// failure abort the terminal write. A failed or crashed spawn leaves the
	// row's spawn credit unclaimed and ReconcileRecurrences re-drives it.
	if task.Recurrence != "" {
		s.scheduleNextRecurrence(context.WithoutCancel(ctx), task)
	}
	return task, nil
}

// GetDeadLetteredTasks returns dead-lettered tasks (#253), newest-quarantined
// first, for the DLQ review listing (`fleet sched dlq list`). limit/offset
// paginate; a non-positive limit returns all matching rows.
func (s *Storage) GetDeadLetteredTasks(ctx context.Context, limit, offset int) ([]*models.Task, error) {
	return s.db.GetDeadLetteredTasks(ctx, limit, offset)
}

// GetRunningTasksWithSLA returns the in-flight tasks that carry an SLA (#274),
// for the SLA monitor goroutine. See db.GetRunningTasksWithSLA.
func (s *Storage) GetRunningTasksWithSLA(ctx context.Context) ([]*models.Task, error) {
	return s.db.GetRunningTasksWithSLA(ctx)
}

// MarkSLABreached latches sla_breached=true on a task the SLA monitor flagged
// as having crossed its fail threshold (#274). See db.MarkSLABreached.
func (s *Storage) MarkSLABreached(ctx context.Context, taskID uuid.UUID) error {
	return s.db.MarkSLABreached(ctx, taskID)
}

// SetTaskErrorAnalysis persists the async post-failure error diagnosis (#317) on
// a task. Lease-free (the diagnosis runs after the terminal transition). See
// db.SetErrorAnalysis.
func (s *Storage) SetTaskErrorAnalysis(ctx context.Context, taskID uuid.UUID, raw json.RawMessage) error {
	return s.db.SetErrorAnalysis(ctx, taskID, raw)
}

// GetSLAReport aggregates the per-prompt SLA actuals over windowDays (#274).
// See db.GetSLAReport.
func (s *Storage) GetSLAReport(ctx context.Context, windowDays int) (*models.SLAReport, error) {
	return s.db.GetSLAReport(ctx, windowDays)
}

// TaskUsage aggregates the persisted per-iteration cost/token metering over
// [from, to) grouped by user|key|project|model|day|week (#601 part 1). See
// db.TaskUsage.
func (s *Storage) TaskUsage(ctx context.Context, from, to time.Time, groupBy string) ([]models.UsageBucket, error) {
	return s.db.TaskUsage(ctx, from, to, groupBy)
}

// TaskUsageSplit aggregates the per-iteration metering over [from, to) by
// time bucket (groupBy: day|week) and model (split) for GET /admin/usage
// split=model. See db.TaskUsageSplit.
func (s *Storage) TaskUsageSplit(ctx context.Context, from, to time.Time, groupBy, split string) ([]models.UsageSplitRow, error) {
	return s.db.TaskUsageSplit(ctx, from, to, groupBy, split)
}

// TaskUsageByUserDay aggregates the per-iteration metering over [from, to) by
// (user, UTC day) for the adoption report. See db.TaskUsageByUserDay.
func (s *Storage) TaskUsageByUserDay(ctx context.Context, from, to time.Time) ([]models.UserDayUsage, error) {
	return s.db.TaskUsageByUserDay(ctx, from, to)
}

// TopTaskOutliers returns top background tasks ranked across cost, token
// volume, iteration count, and failure states over the last 30 days.
func (s *Storage) TopTaskOutliers(ctx context.Context, limit int) ([]db.TaskOutlierRow, error) {
	return s.db.TopTaskOutliers(ctx, limit)
}

// UpsertBudget inserts or replaces a per-principal rolling budget (#601 part 2).
// See db.UpsertBudget.
func (s *Storage) UpsertBudget(ctx context.Context, bc models.BudgetCreate) (*models.Budget, error) {
	return s.db.UpsertBudget(ctx, bc)
}

// ListBudgets returns every configured budget (#601 part 2). See db.ListBudgets.
func (s *Storage) ListBudgets(ctx context.Context) ([]models.Budget, error) {
	return s.db.ListBudgets(ctx)
}

// MeteredKeyIDs reports which of keyIDs a task or task iteration names as its
// creating key. See db.MeteredKeyIDs.
func (s *Storage) MeteredKeyIDs(ctx context.Context, keyIDs []string) (map[string]bool, error) {
	return s.db.MeteredKeyIDs(ctx, keyIDs)
}

// BudgetsFor returns the budgets matching a create's principals (#601 part 2).
// See db.BudgetsFor.
func (s *Storage) BudgetsFor(ctx context.Context, user, key string) ([]models.Budget, error) {
	return s.db.BudgetsFor(ctx, user, key)
}

// DeleteBudget removes a budget by id (#601 part 2). See db.DeleteBudget.
func (s *Storage) DeleteBudget(ctx context.Context, id uuid.UUID) (bool, error) {
	return s.db.DeleteBudget(ctx, id)
}

// MarkBudgetSoftAlert claims the once-per-window soft alert (#601 part 2). See
// db.MarkBudgetSoftAlert.
func (s *Storage) MarkBudgetSoftAlert(ctx context.Context, id uuid.UUID, windowStart time.Time) (bool, error) {
	return s.db.MarkBudgetSoftAlert(ctx, id, windowStart)
}

// MarkBudgetStopAlert claims the once-per-window limit-reached message. See
// db.MarkBudgetStopAlert.
func (s *Storage) MarkBudgetStopAlert(ctx context.Context, id uuid.UUID, windowStart time.Time) (bool, error) {
	return s.db.MarkBudgetStopAlert(ctx, id, windowStart)
}

// PrincipalTaskSpend is one principal's bucket of TaskUsage. See
// db.PrincipalTaskSpend.
func (s *Storage) PrincipalTaskSpend(ctx context.Context, from, to time.Time, groupBy, principal string) (float64, int64, error) {
	return s.db.PrincipalTaskSpend(ctx, from, to, groupBy, principal)
}

// maxBudgetLineage bounds the walk of TaskBudgetPrincipals.
const maxBudgetLineage = 16

// TaskBudgetPrincipals names who a run of task is on the budget of: the
// account and the API key that created it. A follow-up task another run
// created carries neither, only the task it came from (CreatedByTaskID), so
// that task's are used, up the chain: a run cannot leave its person's budget
// by handing its work to a task of its own. Empty when nothing in the chain
// names anyone.
func (s *Storage) TaskBudgetPrincipals(ctx context.Context, task *models.Task) (models.BudgetPrincipals, error) {
	var p models.BudgetPrincipals
	for range maxBudgetLineage {
		if task.CreatedBy != nil || task.CreatedByKeyID != nil || task.CreatedByTaskID == nil {
			break
		}
		parent, err := s.GetTaskWithContext(ctx, *task.CreatedByTaskID)
		if err != nil {
			return p, fmt.Errorf("read the task this one came from: %w", err)
		}
		if parent == nil {
			break // deleted or pruned
		}
		task = parent
	}
	if task.CreatedByKeyID != nil {
		p.Key = *task.CreatedByKeyID
	}
	if task.CreatedBy != nil {
		names, err := s.GetUsersByIDsWithContext(ctx, []uuid.UUID{*task.CreatedBy})
		if err != nil {
			return p, fmt.Errorf("read the task's creator: %w", err)
		}
		p.User = names[*task.CreatedBy]
	}
	return p, nil
}

// BudgetHeldTasks counts the scheduled tasks a budget holds that are due
// before it opens. See db.BudgetHeldTasks.
func (s *Storage) BudgetHeldTasks(ctx context.Context, scope, principalID string, opens time.Time) (int, error) {
	return s.db.BudgetHeldTasks(ctx, scope, principalID, opens)
}

// ReplayDeadLetteredTask re-enqueues a dead-lettered task (#253) with its own
// prompt. See ReplayDeadLetteredTaskWithPrompt.
func (s *Storage) ReplayDeadLetteredTask(ctx context.Context, taskID uuid.UUID) (*models.Task, error) {
	return s.ReplayDeadLetteredTaskWithPrompt(ctx, taskID, "")
}

// ReplayDeadLetteredTaskWithPrompt re-enqueues a dead-lettered task (#253): it
// resets the SAME row to a fresh pending slate — AttemptCount=0, the DLQ
// columns cleared, status=pending, scheduled_for/started_at/completed_at/error
// cleared — so the scheduler's normal claim path picks it up again. It is gated
// on the task being in the dead_lettered state (ErrTaskNotDeadLettered
// otherwise), mirroring the editability guards on the other operator mutations.
//
// A non-empty prompt replaces the row's prompt in the same transaction. That is
// the correct-and-resume path for a chain parked by a malformed EXECUTION
// REQUIREMENTS line (ADR-0073): the same row keeps its schedule, its task
// memory and its lineage, and the successor it spawns carries the corrected
// prompt. Recreating or cloning the task loses the memory. The prompt that
// would run — the replacement, or the row's own — must pass
// models.ValidateExecutionRequirements: a malformed one is certain to
// dead-letter again, so the replay is refused with
// ErrReplayMalformedRequirements and nothing changes.
//
// Recurrence spawn credit (ADR-0070): re-armed to FALSE iff the chain is
// parked (recurrence_parked_at set) or the spawn credit is still unclaimed.
// Otherwise the DLQ path already spawned (or the row is settled history)
// and replay must not fork a second chain. recurrence_parked_at and its
// reason are cleared either way. Returns the updated task.
func (s *Storage) ReplayDeadLetteredTaskWithPrompt(ctx context.Context, taskID uuid.UUID, prompt string) (*models.Task, error) {
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	task, err := s.db.GetTaskForUpdate(ctx, tx, taskID)
	if err != nil {
		return nil, err
	}
	if task.Status != models.TaskStatusDeadLettered {
		return nil, ErrTaskNotDeadLettered
	}
	// Judged as it will be stored, without U+0000: a replacement of nothing
	// but 0x00 bytes keeps the task's prompt.
	if replacement := strings.TrimSpace(pgtext.Content(prompt)); replacement != "" {
		task.Prompt = replacement
	}
	if verr := models.ValidateExecutionRequirements(task.Prompt); verr != nil {
		return nil, fmt.Errorf("%w (%w)", ErrReplayMalformedRequirements, verr)
	}

	task.Status = models.TaskStatusPending
	task.AttemptCount = 0
	// A replay is a fresh slate for the connector-outage re-runs and the
	// previous run's outcome too (migration 074).
	task.InfraRetryCount = 0
	task.RunOutcome, task.RunOutcomeDetail = nil, nil
	task.ScheduledFor = nil
	task.StartedAt = nil
	task.CompletedAt = nil
	task.ErrorMessage = nil
	// Reset the SLA artifacts (#274): a replayed task is a fresh slate, so
	// neither the prior attempt's actual duration nor its breach latch carries.
	task.ActualDurationSeconds = nil
	task.SLABreached = false
	task.DeadLetteredAt = nil
	task.DeadLetterReason = nil
	task.DeadLetterAttempts = 0
	task.OutputJSON = nil
	task.LeaseOwner = nil
	task.LeaseExpiresAt = nil

	if err := s.db.UpdateTaskTx(ctx, tx, task); err != nil {
		return nil, err
	}
	// A replayed task is a fresh slate: clear the prior attempt's error_analysis
	// (#317) so the re-run doesn't carry a stale diagnosis. UpdateTaskTx omits
	// error_analysis (it's write-once against status updates), so clear it
	// explicitly in the same tx rather than through the task struct.
	//
	// Recurrence spawn credit (ADR-0070): re-arm iff parked OR still unclaimed.
	// The parked stamp is the chain-specific durable signal — no successor
	// pointer or lineage walk. Always clear recurrence_parked_at (and its
	// reason, migration 073) on replay.
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks SET error_analysis = NULL,
		    recurrence_spawned = CASE
		        WHEN recurrence_parked_at IS NOT NULL OR NOT recurrence_spawned THEN FALSE
		        ELSE recurrence_spawned
		    END,
		    recurrence_parked_at = NULL,
		    recurrence_parked_reason = NULL
		WHERE id = $1`, taskID); err != nil {
		return nil, err
	}
	task.ErrorAnalysis = nil
	task.RecurrenceParkedAt = nil
	task.RecurrenceParkedReason = nil
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return task, nil
}

// scheduleNextRecurrence creates the next occurrence of a recurring task.
//
// The spawn is IDEMPOTENT and REPAIRABLE (#1116). It runs in its own
// transaction that (a) claims the completing occurrence's one spawn credit —
// `SET recurrence_spawned = TRUE ... AND NOT recurrence_spawned` (migration
// 065) — and (b) inserts the successor + copies its task_memories rows
// (inert since ADR-0111 removed the remember/recall task memory), so exactly
// one spawner can ever win and a duplicate successor is structurally
// impossible. On ANY failure the credit stays unclaimed and the scheduler
// tick's reconciliation sweep (ReconcileRecurrences) re-drives the spawn — so
// a transient AddTask error, or a crash in the terminal-commit→spawn window,
// no longer silently ends the schedule forever (it previously only logged).
//
// The spawn stays OUTSIDE the caller's terminal transaction on purpose: folding
// it in would make a transient successor-insert failure abort the terminal
// write itself, stranding the run `running` until lease expiry re-queues it —
// re-executing the whole task's EXTERNAL side effects to repair a bookkeeping
// insert. Settle-flag + sweep repairs the spawn without ever re-running the
// occurrence.
//
// Chain-end conditions (recurrence_until passed / run budget exhausted) and an
// unparseable recurrence (permanent: the expression is validated at creation,
// so a parse failure here means a corrupted definition that no retry can fix)
// SETTLE the credit without spawning, so the sweep never spins on a chain that
// must not continue. A dead-lettered occurrence whose immediate predecessor is
// also dead_lettered parks the same way (ADR-0070): one bad day must not end a
// daily job, but two in a row is treated as systemic — settle the credit,
// spawn nothing, log that replay continues the chain. That breaker lives HERE
// so DeadLetterTaskWithContext and ReconcileRecurrences cannot disagree.
//
// The credit claim requires the observed terminal status: a sweep may hold a
// row read before the batch, and an operator replay (status now pending)
// must not have its re-armed credit consumed by that stale spawn. After a
// successful claim the successor is built from a re-read of the CURRENT
// definition, and end-condition / breaker evaluation runs on that row.
//
// Returns whether a successor was actually spawned (the reconciliation sweep
// counts repairs by it; the post-terminal callers ignore it).
func (s *Storage) scheduleNextRecurrence(ctx context.Context, task *models.Task) bool {
	observed := task.Status
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		logging.From(ctx).Warn("Error creating next recurring task (the reconciliation sweep will retry)", "task_id", task.ID, "err", err)
		return false
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		`UPDATE tasks SET recurrence_spawned = TRUE WHERE id = $1 AND NOT recurrence_spawned AND status = $2`,
		task.ID, string(observed))
	if err != nil {
		logging.From(ctx).Warn("Error creating next recurring task (the reconciliation sweep will retry)", "task_id", task.ID, "err", err)
		return false
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false
	}
	current, err := s.db.GetTaskForUpdate(ctx, tx, task.ID)
	if err != nil {
		logging.From(ctx).Warn("Error creating next recurring task (the reconciliation sweep will retry)", "task_id", task.ID, "err", err)
		return false
	}
	if current.Status != observed {
		return false
	}

	// Evaluate the cron expression in the task's own timezone so a "9am" task
	// fires at 9am local, not 9am UTC, falling back to the server-global
	// location if the stored name is somehow unloadable. The resulting instant
	// is stored in UTC — scheduled_for is always an absolute UTC instant.
	loc, ok := TaskLocation(current.Timezone, s.location)
	if !ok {
		logging.From(ctx).Warn("Task has invalid timezone; using server timezone", "task_id", current.ID, "timezone", safe.LogSafe(current.Timezone))
	}
	nextTime, err := NextRun(current.Recurrence, loc, time.Now())
	if err != nil {
		logging.From(ctx).Error("Error computing the next run for task; settling the chain — a parse error or a recurrence that never fires is permanent, so retrying the spawn cannot fix it", "task_id", current.ID, "err", safe.LogSafe(err.Error()))
		if cerr := tx.Commit(); cerr != nil {
			logging.From(ctx).Warn("Error creating next recurring task (the reconciliation sweep will retry)", "task_id", current.ID, "err", cerr)
			return false
		}
		return false
	}

	// Recurrence end conditions: an end date means no occurrence may fire past
	// it, and a remaining-runs counter of 1 means the completing occurrence was
	// the last allowed run. Either way the chain simply stops — the completing
	// task keeps its own terminal status. The credit is already claimed.
	if current.RecurrenceUntil != nil && nextTime.After(*current.RecurrenceUntil) {
		logging.From(ctx).Info("Recurrence for task ended: next occurrence is past recurrence_until", "task_id", current.ID, "next_occurrence", nextTime.Format(time.RFC3339), "recurrence_until", current.RecurrenceUntil.Format(time.RFC3339))
		if cerr := tx.Commit(); cerr != nil {
			logging.From(ctx).Warn("Error creating next recurring task (the reconciliation sweep will retry)", "task_id", current.ID, "err", cerr)
			return false
		}
		return false
	}
	if current.RecurrenceRemaining != nil && *current.RecurrenceRemaining <= 1 {
		logging.From(ctx).Info("Recurrence for task ended: run budget exhausted", "task_id", current.ID)
		if cerr := tx.Commit(); cerr != nil {
			logging.From(ctx).Warn("Error creating next recurring task (the reconciliation sweep will retry)", "task_id", current.ID, "err", cerr)
			return false
		}
		return false
	}

	// Consecutive-dead-letter breaker (ADR-0070): two dead-lettered occurrences
	// in a row parks the chain. Lookup errors roll back so the sweep retries
	// rather than parking on a transient read failure.
	//
	// A malformed EXECUTION REQUIREMENTS declaration parks on the FIRST
	// dead-letter (#1601, ADR-0073). It is a property of the prompt text, which
	// every successor copies verbatim, so the next occurrence is certain to
	// dead-letter the same way at dispatch: the two-strike rule exists for
	// causes that might not recur, and this one always does. A plain replay is
	// refused for the same reason (ReplayDeadLetteredTaskWithPrompt); a replay
	// with a corrected prompt resumes the chain.
	//
	// The reason is persisted with the stamp (recurrence_parked_reason,
	// migration 073) and copied onto the caller's task, so the dead-letter
	// notification and the Operations Center can say the schedule stopped and
	// why, instead of only the log.
	if current.Status == models.TaskStatusDeadLettered {
		parkReason, ok := deadLetterParkReason(ctx, tx, current)
		if !ok {
			return false
		}
		if parkReason != "" {
			logging.From(ctx).Info("Recurrence for task parked", "task_id", current.ID, "reason", parkReason)
			if _, err := tx.ExecContext(ctx,
				`UPDATE tasks SET recurrence_parked_at = now(), recurrence_parked_reason = $3 WHERE id = $1 AND status = $2`,
				current.ID, string(models.TaskStatusDeadLettered), parkReason); err != nil {
				logging.From(ctx).Warn("Error parking recurrence for task (the reconciliation sweep will retry)", "task_id", current.ID, "err", err)
				return false
			}
			if cerr := tx.Commit(); cerr != nil {
				logging.From(ctx).Warn("Error creating next recurring task (the reconciliation sweep will retry)", "task_id", current.ID, "err", cerr)
				return false
			}
			parkedAt := time.Now().UTC()
			task.RecurrenceParkedAt = &parkedAt
			task.RecurrenceParkedReason = &parkReason
			return false
		}
	}

	// Consume any pending model rollout override only after parking checks pass,
	// so a parked occurrence retains its upgrade if replayed later.
	rolloutOv, hasRolloutOv, err := s.db.ConsumeRecurrenceModelOverrideTx(ctx, tx, current.ID)
	if err != nil {
		logging.From(ctx).Warn("Error reading recurrence model override (the reconciliation sweep will retry)", "task_id", current.ID, "err", err)
		return false
	}

	// Build the next occurrence from the CURRENT definition (re-read under the
	// claim lock), via TaskToCreate — the single canonical Task→TaskCreate clone.
	tc := models.TaskToCreate(current)
	if hasRolloutOv {
		tc.Model, tc.FallbackModel = rolloutOv.ApplyToPointers(tc.Model, tc.FallbackModel)
	}
	if current.RecurrenceRemaining != nil {
		remaining := *current.RecurrenceRemaining - 1
		tc.RecurrenceRemaining = &remaining
	}
	tc.Name = ""
	tc.ScheduledFor = &nextTime
	newTask := models.NewTask(tc)
	newTask.CreatedBy = current.CreatedBy
	newTask.CreatedByKeyID = current.CreatedByKeyID
	prev := current.ID
	newTask.PreviousOccurrenceID = &prev
	if err := validateStoredOutputContract(newTask); err != nil {
		logging.From(ctx).Error("Error creating next recurring task; settling the chain — the carried definition is invalid, so retrying the spawn cannot fix it", "task_id", current.ID, "err", err)
		if cerr := tx.Commit(); cerr != nil {
			logging.From(ctx).Warn("Error creating next recurring task (the reconciliation sweep will retry)", "task_id", current.ID, "err", cerr)
			return false
		}
		return false
	}
	if err := s.db.AddTaskTx(ctx, tx, newTask); err != nil {
		logging.From(ctx).Warn("Error creating next recurring task (the reconciliation sweep will retry)", "task_id", current.ID, "err", err)
		return false
	}
	if _, cerr := tx.ExecContext(ctx, `
		INSERT INTO task_memories (id, task_id, key, value, created_at, updated_at)
		SELECT gen_random_uuid(), $1, key, value, created_at, updated_at
		FROM task_memories WHERE task_id = $2`,
		newTask.ID, current.ID); cerr != nil {
		logging.From(ctx).Warn("recurring task: failed to carry persistent memory forward (the reconciliation sweep will retry)", "task_id", current.ID, "next_task_id", newTask.ID, "err", cerr)
		return false
	}
	if err := tx.Commit(); err != nil {
		logging.From(ctx).Warn("Error creating next recurring task (the reconciliation sweep will retry)", "task_id", current.ID, "err", err)
		return false
	}
	logging.From(ctx).Info("Scheduled next recurrence for task", "task_id", current.ID, "next_run", nextTime)
	return true
}

// settleDeadLetteredRecurrenceSpawn is the DLQ-breaker settle (ADR-0070). It
// requires the row still be dead_lettered so an operator replay that already
// committed (status=pending, credit re-armed) cannot be clobbered back to
// TRUE — that would make the replayed run's completion a no-op spawn and
// leave the parked chain dead. End-of-chain settles for success/error now
// ride scheduleNextRecurrence's status-gated credit claim inside the spawn
// tx, so there is no unguarded settle left.
func (s *Storage) settleDeadLetteredRecurrenceSpawn(ctx context.Context, taskID uuid.UUID) {
	if _, err := s.db.Conn().ExecContext(ctx,
		`UPDATE tasks SET recurrence_spawned = TRUE, recurrence_parked_at = now() WHERE id = $1 AND status = $2`,
		taskID, string(models.TaskStatusDeadLettered)); err != nil {
		logging.From(ctx).Error("Failed to settle recurrence spawn for task", "task_id", taskID, "err", err)
	}
}

// deadLetterParkReason is the dead-letter breaker's verdict for a
// dead-lettered occurrence (ADR-0070, ADR-0073): the owner-facing reason its
// chain parks for, or "" to spawn the successor. ok=false means the breaker
// lookup failed; the caller rolls back so the sweep retries rather than
// parking on a transient read failure.
func deadLetterParkReason(ctx context.Context, tx *sql.Tx, current *models.Task) (reason string, ok bool) {
	// A dead-letter caused by a connector outage (migration 074) is weather,
	// not the job: one vendor blip used to stop a daily schedule until a human
	// replayed it, so it does not park the chain, and predecessorIsDeadLettered
	// does not count it either. Weather clears, though; a typo'd or
	// decommissioned host fails the same way forever. So the exemption is
	// bounded (ADR-0077): the connectorOutageParkStreak-th consecutive outage
	// dead-letter parks, with a reason that names the connector.
	if current.IsRunOutcome(models.RunOutcomeConnectorUnavailable) {
		streak, err := connectorOutageStreak(ctx, tx, current, connectorOutageParkStreak)
		if err != nil {
			logging.From(ctx).Warn("Error checking connector-outage recurrence breaker for task (the reconciliation sweep will retry)", "task_id", current.ID, "err", err)
			return "", false
		}
		if streak < connectorOutageParkStreak {
			return "", true
		}
		// The connectors' names are the only value in the reason (parkReason):
		// a run that recorded none has its own sentence.
		connectors := ""
		if current.RunOutcomeDetail != nil {
			connectors = strings.TrimSpace(*current.RunOutcomeDetail)
		}
		if connectors == "" {
			return parkReason("A required connector has been unreachable for %d consecutive occurrences. "+
				"Each one dead-lettered before it could start, so the schedule stopped. "+
				"Fix the connector (its host, URL or credentials), then replay this occurrence to resume the schedule.", streak), true
		}
		return parkReason("A required connector has been unreachable for %d consecutive occurrences: %s. "+
			"Each one dead-lettered before it could start, so the schedule stopped. "+
			"Fix the connector (its host, URL or credentials), then replay this occurrence to resume the schedule.", streak, connectors), true
	}
	if rerr := models.ValidateExecutionRequirements(current.Prompt); rerr != nil {
		return parkReason("%v. Every occurrence would dead-letter the same way, so the schedule stopped on the first one. "+
			"Replay this occurrence with a corrected prompt (fleet sched dlq replay --prompt-file) to resume the schedule.", rerr), true
	}
	parked, perr := predecessorIsDeadLettered(ctx, tx, current)
	if perr != nil {
		logging.From(ctx).Warn("Error checking dead-letter recurrence breaker for task (the reconciliation sweep will retry)", "task_id", current.ID, "err", perr)
		return "", false
	}
	if parked {
		return parkReason("2 consecutive occurrences were dead-lettered. Replay this occurrence to resume the schedule."), true
	}
	return "", true
}

// parkReason is a recurring task's recurrence_parked_reason when the
// scheduler parks it. The Operations Center shows it translated: each format
// is in the browser's message inventory (scripts/check_localizations_test.go
// reads parkReason's calls, and lists the EXECUTION REQUIREMENTS errors one
// quotes), with values (a count, connector names, a prompt's own error) only
// where its format says. An administrator who pauses a task's schedule
// (store.AdminPauseRecurringTask, the dead-task sweep) parks it with
// the reason they typed instead, which shows as typed.
func parkReason(format string, args ...any) string {
	return fmt.Sprintf(format, args...)
}

// predecessorIsDeadLettered reports whether this occurrence's immediate
// predecessor is currently dead_lettered — the consecutive-DLQ breaker
// (ADR-0070). Queried through the caller's tx so it cannot deadlock against
// BeginTx's reserved connection when FLEET_SCHED_DB_MAX_CONNS=1. A missing
// predecessor (first occurrence, or the prior row was pruned) is not
// consecutive failure; the chain continues. A predecessor dead-lettered by a
// connector outage (run_outcome connector_unavailable, migration 074) does not
// count either.
func predecessorIsDeadLettered(ctx context.Context, tx *sql.Tx, task *models.Task) (bool, error) {
	if task.PreviousOccurrenceID == nil {
		return false, nil
	}
	var status models.TaskStatus
	var outcome sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT status, run_outcome FROM tasks WHERE id = $1`, *task.PreviousOccurrenceID).Scan(&status, &outcome)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return status == models.TaskStatusDeadLettered && outcome.String != models.RunOutcomeConnectorUnavailable, nil
}

// connectorOutageParkStreak is how many consecutive occurrences of a
// recurring chain may dead-letter on a connector outage before the breaker
// parks it (ADR-0077). Each such occurrence has already been re-run twice by
// the runner, so three occurrences mean nine failed attempts across three
// schedule ticks — not a blip.
const connectorOutageParkStreak = 3

// connectorOutageStreak counts current (itself a connector-outage dead-letter)
// and the immediately preceding occurrences that also dead-lettered on a
// connector outage, walking previous_occurrence_id, at most limit. Queried
// through the caller's tx, like predecessorIsDeadLettered.
func connectorOutageStreak(ctx context.Context, tx *sql.Tx, current *models.Task, limit int) (int, error) {
	streak := 1
	prev := current.PreviousOccurrenceID
	for streak < limit && prev != nil {
		var status models.TaskStatus
		var outcome, next sql.NullString
		err := tx.QueryRowContext(ctx,
			`SELECT status, run_outcome, previous_occurrence_id FROM tasks WHERE id = $1`, *prev).Scan(&status, &outcome, &next)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return streak, err
		}
		if status != models.TaskStatusDeadLettered || outcome.String != models.RunOutcomeConnectorUnavailable {
			break
		}
		streak++
		prev = nil
		if next.Valid && next.String != "" {
			if id, perr := uuid.Parse(next.String); perr == nil {
				prev = &id
			}
		}
	}
	return streak, nil
}

// BlockedStreak counts the consecutive occurrences, ending at taskID and
// walking back through previous_occurrence_id, that succeeded with run
// outcome "blocked" (migration 074) — at most limit of them. 0 when taskID
// itself is not a blocked success. The runner alerts the owner when a
// recurring lineage reaches a streak (the dashboard it maintains has stopped
// updating while every run reads green); nothing parks.
func (s *Storage) BlockedStreak(ctx context.Context, taskID uuid.UUID, limit int) (int, error) {
	streak := 0
	id := taskID.String()
	for streak < limit && id != "" {
		var status models.TaskStatus
		var outcome, prev sql.NullString
		err := s.db.Conn().QueryRowContext(ctx,
			`SELECT status, run_outcome, previous_occurrence_id FROM tasks WHERE id = $1`, id).Scan(&status, &outcome, &prev)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return streak, err
		}
		if status != models.TaskStatusSuccess || outcome.String != models.RunOutcomeBlocked {
			break
		}
		streak++
		id = prev.String
	}
	return streak, nil
}

// ReconcileRecurrences is the recurrence-chain repair sweep (#1116), run every
// scheduler tick. It re-drives scheduleNextRecurrence for terminal recurring
// occurrences whose spawn credit is still unclaimed — a transient DB error at
// spawn time, or a crash in the terminal-commit→spawn window, previously ended
// the schedule forever with nothing but a log line. Selection includes
// dead_lettered rows (ADR-0070); the consecutive-dead-letter breaker inside
// scheduleNextRecurrence parks those chains rather than this sweep growing a
// second opinion. The guarded credit flip inside scheduleNextRecurrence makes
// re-driving safe: a chain is repaired at most once, and chains that
// legitimately ended (or parked) are settled (not counted). Returns how many
// chains were actually repaired with a fresh successor.
func (s *Storage) ReconcileRecurrences(ctx context.Context) (int, error) {
	cutoff := time.Now().UTC().Add(-recurrenceReconcileGrace)
	tasks, err := s.db.GetUnspawnedRecurringTasks(ctx, cutoff, recurrenceReconcileBatch)
	if err != nil {
		return 0, err
	}
	repaired := 0
	for _, task := range tasks {
		if s.scheduleNextRecurrence(ctx, task) {
			logging.From(ctx).Info("Reconciled recurrence for task: its post-completion spawn never landed; a successor has been scheduled", "task_id", task.ID)
			repaired++
		}
	}
	return repaired, nil
}

// recurrenceReconcileGrace is how old a terminal recurring row must be before
// the reconciliation sweep re-drives its spawn. The normal post-terminal spawn
// follows its commit within milliseconds; the grace keeps the 30s-tick sweep
// from ever contending with it (correctness never depends on this — the spawn
// credit is claim-guarded — it only avoids pointless lock traffic).
const recurrenceReconcileGrace = 2 * time.Minute

// recurrenceReconcileBatch bounds one reconciliation sweep so a pathological
// backlog can never balloon a scheduler tick; the remainder heals on
// subsequent ticks.
const recurrenceReconcileBatch = 50

// ComputeNextRun evaluates a task's cron recurrence in its own timezone and
// returns the next occurrence as an absolute UTC instant. Used by the
// scheduler's skip path (#269) to advance a skipped task's scheduled_for to
// the next cron tick. It mirrors scheduleNextRecurrence's tz math but does NOT
// spawn a new task row (the skip path reuses the SAME occurrence row).
func (s *Storage) ComputeNextRun(task *models.Task) (time.Time, error) {
	loc, _ := TaskLocation(task.Timezone, s.location)
	return NextRun(task.Recurrence, loc, time.Now())
}

// RecordSkip records a pre-run-gate skip on a still-scheduled task (#269): it
// re-locks the row inside a transaction, re-checks the task is still scheduled
// AND still carries the scheduled_for the gate was dispatched against (a
// concurrent cancel/claim/edit/reschedule wins and the skip becomes a no-op),
// advances scheduled_for to nextRun, increments skip_count, and stamps
// last_skip_at + last_skip_reason. Returns the task and whether the skip was
// actually recorded. nextRun is computed by the caller via ComputeNextRun (so
// the scheduler owns the cron math); observedScheduledFor is the fetched row's
// value at dispatch (nil skips the reschedule guard).
func (s *Storage) RecordSkip(ctx context.Context, taskID uuid.UUID, reason string, nextRun time.Time, observedScheduledFor *time.Time) (*models.Task, bool, error) {
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	task, recorded, err := s.db.RecordSkip(ctx, tx, taskID, reason, nextRun, observedScheduledFor)
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return task, recorded, nil
}

// ask pause (#510). ADR-0111 removed the `ask` tool, so nothing reaches the
// runner's park path that calls PauseTaskForQuestion any more; an A2A
// follow-up message can still answer a task paused before then (ResumeTask).

// PauseTaskForQuestion parks a running task awaiting a human answer.
func (s *Storage) PauseTaskForQuestion(ctx context.Context, taskID, leaseOwner uuid.UUID, question string) (bool, error) {
	return s.db.PauseTaskForQuestion(ctx, taskID, leaseOwner, question)
}

// ResumeTask answers a paused task and re-queues it.
func (s *Storage) ResumeTask(ctx context.Context, taskID uuid.UUID, answer string) (bool, error) {
	return s.db.ResumeTask(ctx, taskID, answer)
}

// ClearPendingQA clears a resumed task's Q&A once the run consumed them.
func (s *Storage) ClearPendingQA(ctx context.Context, taskID, leaseOwner uuid.UUID) error {
	return s.db.ClearPendingQA(ctx, taskID, leaseOwner)
}

// ListPausedTasks returns tasks awaiting a human answer.
func (s *Storage) ListPausedTasks(ctx context.Context, limit int) ([]*models.Task, error) {
	return s.db.ListPausedTasks(ctx, limit)
}

// self-wake (docs/SELF-WAKE.md)

// PauseTaskForWake parks a running task awaiting a timer/event wake.
func (s *Storage) PauseTaskForWake(ctx context.Context, taskID, leaseOwner uuid.UUID, wakeAt time.Time, eventKey, note string) (bool, error) {
	return s.db.PauseTaskForWake(ctx, taskID, leaseOwner, wakeAt, eventKey, note)
}

// WakeDueTasks re-queues every parked task whose wake deadline has passed.
func (s *Storage) WakeDueTasks(ctx context.Context) (int, error) {
	return s.db.WakeDueTasks(ctx)
}

// WakeTaskByEvent wakes one parked task early on its named event.
func (s *Storage) WakeTaskByEvent(ctx context.Context, taskID uuid.UUID, eventKey, note string) (bool, error) {
	return s.db.WakeTaskByEvent(ctx, taskID, eventKey, note)
}

// ClearWakeState clears a woken task's wake columns once the run consumed them.
func (s *Storage) ClearWakeState(ctx context.Context, taskID, leaseOwner uuid.UUID) error {
	return s.db.ClearWakeState(ctx, taskID, leaseOwner)
}

// ── A2A push-notification configs (#1279 Phase 2) ──

// SetA2APushCipher wires the secretbox cipher that seals push-config secrets
// at rest. See db.SetA2APushCipher.
func (s *Storage) SetA2APushCipher(c *secretbox.Cipher) { s.db.SetA2APushCipher(c) }

// UpsertA2APushConfig stores an external caller's per-task webhook
// registration. See db.UpsertA2APushConfig.
func (s *Storage) UpsertA2APushConfig(ctx context.Context, cfg models.A2APushConfig) (*models.A2APushConfig, error) {
	return s.db.UpsertA2APushConfig(ctx, cfg)
}

// GetA2APushConfig loads one push config. See db.GetA2APushConfig.
func (s *Storage) GetA2APushConfig(ctx context.Context, taskID uuid.UUID, configID string) (*models.A2APushConfig, error) {
	return s.db.GetA2APushConfig(ctx, taskID, configID)
}

// ListA2APushConfigs returns a task's push configs. See db.ListA2APushConfigs.
func (s *Storage) ListA2APushConfigs(ctx context.Context, taskID uuid.UUID) ([]*models.A2APushConfig, error) {
	return s.db.ListA2APushConfigs(ctx, taskID)
}

// DeleteA2APushConfig removes one push config (idempotent). See db.DeleteA2APushConfig.
func (s *Storage) DeleteA2APushConfig(ctx context.Context, taskID uuid.UUID, configID string) error {
	return s.db.DeleteA2APushConfig(ctx, taskID, configID)
}

// ListA2APushWork returns the due push deliveries. See db.ListA2APushWork.
func (s *Storage) ListA2APushWork(ctx context.Context, limit int) ([]models.A2APushWork, error) {
	return s.db.ListA2APushWork(ctx, limit)
}

// MarkA2APushAttempted records a delivery attempt. See db.MarkA2APushAttempted.
func (s *Storage) MarkA2APushAttempted(ctx context.Context, taskID uuid.UUID, configID string, status models.TaskStatus) (bool, error) {
	return s.db.MarkA2APushAttempted(ctx, taskID, configID, status)
}
