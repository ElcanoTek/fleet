// Package scheduler provides the task scheduler: it promotes scheduled tasks to
// pending when due and runs RecoverExpiredLeases as the crash-safe backstop.
// Ported from moc's internal/scheduler. Task execution itself is handled by the
// in-process worker pool (internal/runner), which leases pending tasks.
package scheduler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/metrics"
	"github.com/ElcanoTek/fleet/internal/procgroup"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/sched/db"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
)

// Scheduler manages scheduled and recurring tasks. Scheduling is intentionally
// POLL-based (the 30s runLoop ticker over a DB-backed queue, single-host), not an
// in-memory cron engine; recurrence timezone/DST math lives in storage/handlers
// via cron.ParseStandard(...).Next(now.In(location)) — internal/cron's
// DST-safe walk, which fixes robfig's day-skip across fractional-hour DST
// changes.
type Scheduler struct {
	storage  *storage.Storage
	location *time.Location
	stop     chan struct{}

	// ctx is the scheduler's lifetime context: every storage sweep runs under
	// a child of it (bounded by sweepTimeout), and Stop cancels it so a sweep
	// stuck on the database is released at shutdown instead of holding the
	// loop — and with it Stop's loop-exit wait — hostage (#2021).
	ctx    context.Context
	cancel context.CancelFunc

	// loopDone is closed by runLoop on return; loopStarted records whether
	// Start actually launched it. Stop must wait for the loop to exit before
	// draining gateWG: a tick already inside the loop body when stop closes
	// can still dispatch gate evaluations (gateWG.Add), and sync.WaitGroup
	// forbids an Add that races a Wait — that misuse panics, and a panic in
	// Stop's drain goroutine has no recover and would kill the process
	// mid-shutdown. Only after runLoop returns is the dispatch side quiescent.
	loopDone    chan struct{}
	loopStarted bool

	// Automatic run-history retention (#252). retentionDays<=0 disables the daily
	// pruning sweep entirely; otherwise terminal runs older than retentionDays are
	// pruned daily at cleanupHour:00 UTC, always keeping keepPerTask runs per task.
	retentionDays int
	keepPerTask   int
	cleanupHour   int

	// Automatic log archival (#272). archiveAfterDays<=0 disables the daily
	// archival sweep (the conservative default); otherwise log payloads for
	// terminal tasks older than archiveAfterDays are compressed (optionally
	// encrypted) in place daily at cleanupHour:00 UTC. Reads stay transparent.
	archiveAfterDays int

	// Anti-starvation promotion (#230). starvationWindowMin<=0 disables it;
	// otherwise every runLoop tick promotes pending tasks that have waited longer
	// than this many minutes (and are still less urgent than the starvation
	// floor) up to that floor, so a sustained stream of higher-priority work can
	// never queue a low-priority task forever.
	starvationWindowMin int

	// Paused-task expiry (#510). pausedExpiryMin<=0 disables it (the default —
	// an ask-pause then waits forever); otherwise every runLoop tick fails
	// tasks that have sat in paused_awaiting_input longer than this, so an
	// unattended question can't strand a task indefinitely.
	pausedExpiryMin int

	// startGate refuses the run of a due task whose budget is holding new
	// work (docs/BUDGETS.md). nil = no gate. See gateDueTask.
	startGate func(ctx context.Context, task *models.Task) error

	// scheduledBatchSize is the page size ProcessScheduledTasks fetches due tasks
	// in. Defaults to defaultScheduledBatchSize; a field only so tests can inject
	// a small value and exercise the multi-batch / soft-hold paths cheaply.
	scheduledBatchSize int

	// tickInterval is the runLoop ticker period. Defaults to
	// defaultTickInterval; a field only so tests can shrink it and drive real
	// Start/Stop lifecycles without waiting out the production cadence.
	tickInterval time.Duration

	// Bounded, asynchronous run_if evaluation (#269 hardening). A gate is a
	// host-side shell command with a timeout of up to 300s; evaluating it
	// inline used to serialize the whole tick — one hung gate delayed ALL
	// scheduling and lease recovery by its full timeout, and the 30s ticker
	// drops ticks while the body blocks. Gates are instead dispatched to
	// goroutines: gateSlots caps how many run concurrently (a full pool defers
	// the task to a later tick — it stays scheduled and due), gateInFlight
	// (under gateMu) prevents the next tick from double-dispatching a task
	// whose gate is still running, and gateWG lets Stop (bounded by
	// gateDrainTimeout) and tests wait for outstanding evaluations to settle.
	gateSlots    chan struct{}
	gateMu       sync.Mutex
	gateInFlight map[uuid.UUID]struct{}
	gateWG       sync.WaitGroup

	// Chat schedules (#2049 M5, ADR-0104): the chat server that delivers
	// their fires (nil leaves them unfired), and the wake-up requests that
	// let a schedule due before the next tick fire on time. See
	// chat_schedules.go.
	chatDeliverer   ChatScheduleDeliverer
	chatWakeMu      sync.Mutex
	chatWakeAt      time.Time     // earliest pending wake request; zero = none
	chatWakeSig     chan struct{} // capacity 1: "chatWakeAt has a request"
	chatLoopDone    chan struct{}
	chatLoopStarted bool

	// The daily maintenance (retention prune, chat run prune, log archival)
	// runs off the loop, in its own goroutine, so its up-to-30-minute sweeps
	// never hold up ticks or chat schedule wake-ups. maintRunning makes it
	// single-flight (a day's run still going skips the next); maintWG lets
	// Stop wait for it (its sweeps run under s.ctx, which Stop cancels).
	// maintenance and firstCleanupIn are overridable only by tests.
	maintRunning   atomic.Bool
	maintWG        sync.WaitGroup
	maintenance    func()
	firstCleanupIn time.Duration

	// storeTimeout bounds one task-path storage statement (storeCtx);
	// 0 means sweepTimeout. A field only so tests can shorten it.
	storeTimeout time.Duration
	// chatPassTimeoutOverride shortens a chat schedule pass's deadline
	// (tests only; 0 = sweepTimeout).
	chatPassTimeoutOverride time.Duration
	// chatFireTimeoutOverride shortens a fire's delivery bound (tests only;
	// 0 = chatScheduleFireTimeout).
	chatFireTimeoutOverride time.Duration

	// The chat schedule delivery workers (chat_schedules.go): chatSlots is
	// the pool (capacity chatScheduleWorkers), chatWorkers lets Stop wait for
	// fires in flight. chatPasses counts passes (tests). nextChatDueAt
	// replaces the next-due lookup (tests inject failures; nil = storage).
	chatSlots     chan struct{}
	chatWorkers   sync.WaitGroup
	chatPasses    atomic.Int64
	nextChatDueAt func(ctx context.Context, after int64) (int64, bool, error)
	// clock replaces time.Now for chat-schedule claims, settles and next-due
	// lookups (tests; nil = time.Now).
	clock func() time.Time

	// promoteRetryArmed marks a pending promotion retry: a pass that passed
	// over due rows another transaction held locked (SKIP LOCKED) asks for one
	// more pass after promoteSkipRetry (0 = 5s; tests shorten it), at most
	// one pending at a time.
	promoteRetryArmed atomic.Bool
	promoteSkipRetry  time.Duration

	// promoteAgain asks the task loop for another promotion pass right away:
	// ProcessScheduledTasks stopped at its per-tick row cap with due tasks
	// left. Capacity 1, so requests coalesce. maxScheduledRows is that cap
	// (0 = maxScheduledRowsPerTick; tests shorten it).
	promoteAgain     chan struct{}
	maxScheduledRows int
}

// maxConcurrentGateEvals bounds how many run_if gate commands may execute at
// once. Small on purpose: gates are meant to be lightweight checks, and the
// bound is what keeps N hung gates from consuming unbounded host processes —
// the tick itself never waits on any of them.
const maxConcurrentGateEvals = 4

// defaultScheduledBatchSize is the number of due tasks ProcessScheduledTasks
// promotes per DB round-trip.
const defaultScheduledBatchSize = 1000

// defaultTickInterval is how often runLoop wakes to promote due tasks and run
// the cheap DB sweeps.
const defaultTickInterval = 30 * time.Second

// maxRunIfStderrBytes bounds diagnostics retained from an admin-authored
// pre-run gate. The command itself is time-bounded, but without a byte bound a
// noisy gate could still grow the scheduler process's heap until the timeout.
const maxRunIfStderrBytes = 8 << 10

const runIfStderrTruncated = "\n…[stderr truncated]"

// runIfWaitDelay bounds how long cmd.Run may keep waiting on the stderr pipe
// after the gate's process exits or its timeout fires. Without it a grandchild
// that inherited the pipe and escaped the process-group kill (setsid) would
// block the sequential scheduler tick indefinitely.
//
// A var rather than a const only so the test that proves the backstop fires
// can shorten it instead of sitting through it.
var runIfWaitDelay = 10 * time.Second

type cappedRunIfStderr struct {
	buf       bytes.Buffer
	truncated bool
}

func (w *cappedRunIfStderr) Write(p []byte) (int, error) {
	written := len(p)
	remaining := maxRunIfStderrBytes - w.buf.Len()
	if remaining < len(p) {
		w.truncated = true
	}
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = w.buf.Write(p)
	}
	// Report the whole input consumed so os/exec keeps draining the pipe after
	// the retained prefix reaches its cap.
	return written, nil
}

func (w *cappedRunIfStderr) String() string {
	if w.truncated {
		return w.buf.String() + runIfStderrTruncated
	}
	return w.buf.String()
}

// SetRetention configures the automatic daily run-history pruning sweep (#252).
// Call before Start. retentionDays<=0 leaves pruning OFF (the default). hour is
// clamped to 0–23.
func (s *Scheduler) SetRetention(retentionDays, keepPerTask, hour int) {
	s.retentionDays = retentionDays
	s.keepPerTask = keepPerTask
	if hour < 0 || hour > 23 {
		hour = 4
	}
	s.cleanupHour = hour
}

// SetLogArchival configures the automatic daily log-archival sweep (#272). Call
// before Start. archiveAfterDays<=0 leaves archival OFF (the conservative
// default). The sweep runs on the same daily timer as the retention sweep
// (cleanupHour). Archival is purely a storage optimization: reads inflate
// archived payloads transparently, so it never changes what a caller sees.
func (s *Scheduler) SetLogArchival(archiveAfterDays int) {
	s.archiveAfterDays = archiveAfterDays
}

// SetStarvationWindow configures the anti-starvation promotion sweep (#230).
// Call before Start. windowMinutes<=0 leaves promotion OFF; otherwise a pending
// task that has waited longer than this is promoted to the starvation floor so
// it can't be starved indefinitely by a stream of higher-priority work.
func (s *Scheduler) SetStarvationWindow(windowMinutes int) {
	s.starvationWindowMin = windowMinutes
}

// SetPausedExpiry configures the paused-task expiry sweep (#510). Call before
// Start. windowMinutes<=0 leaves expiry OFF (a paused task waits forever);
// otherwise a task awaiting input longer than this is failed with a terminal
// error so it doesn't strand.
func (s *Scheduler) SetPausedExpiry(windowMinutes int) {
	s.pausedExpiryMin = windowMinutes
}

// SetTickInterval configures the runLoop cadence (FLEET_SCHED_TICK_SECONDS).
// Call before Start. seconds<=0 keeps the 30s default. The tick bounds the
// worst-case latency between a task becoming due and a worker claiming it, so
// dev boxes and conformance rigs driving synchronous callers (the A2A blocking
// unary wait, the official TCK) shrink it; production deployments should not —
// every tick is a full due-task scan plus lease-recovery pass against the DB.
func (s *Scheduler) SetTickInterval(seconds int) {
	if seconds > 0 {
		s.tickInterval = time.Duration(seconds) * time.Second
	}
}

// New creates a new Scheduler.
func New(store *storage.Storage, timezone string) *Scheduler {
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		slog.Warn("Warning: Invalid timezone, defaulting to UTC", "timezone", timezone, "err", err)
		loc = time.UTC
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Scheduler{
		storage:            store,
		location:           loc,
		stop:               make(chan struct{}),
		ctx:                ctx,
		cancel:             cancel,
		loopDone:           make(chan struct{}),
		chatLoopDone:       make(chan struct{}),
		scheduledBatchSize: defaultScheduledBatchSize,
		tickInterval:       defaultTickInterval,
		gateSlots:          make(chan struct{}, maxConcurrentGateEvals),
		gateInFlight:       make(map[uuid.UUID]struct{}),
		chatWakeSig:        make(chan struct{}, 1),
		promoteAgain:       make(chan struct{}, 1),
		chatSlots:          make(chan struct{}, chatScheduleWorkers),
	}
}

// Start starts the scheduler: the task loop and, when a chat server is wired
// in, the chat schedule loop (chat_schedules.go) — separate goroutines, so no
// task-path work (promotion, claims, maintenance) can delay a chat fire.
func (s *Scheduler) Start() {
	logging.From(s.ctx).Info("Starting scheduler...")
	s.loopStarted = true
	if s.chatDeliverer != nil {
		s.chatLoopStarted = true
		go s.runChatLoop()
	}
	go s.runLoop()
}

// gateDrainTimeout bounds how long Stop waits for in-flight run_if gate
// evaluations to settle. Gates are meant to be lightweight checks, so the
// common case drains in well under this; a slower gate (they may legitimately
// run up to 300s) must never hold shutdown for its full runtime, so the wait
// is a bound, not a guarantee.
const gateDrainTimeout = 5 * time.Second

// Stop stops the scheduler, waiting up to gateDrainTimeout for runLoop to
// exit and for in-flight run_if gate evaluations to settle their promote/skip
// writes. The loop-exit wait comes FIRST, and not just for tidiness: a tick
// already inside the loop body when stop closes can still dispatch gates
// (gateWG.Add), and calling gateWG.Wait concurrently with those Adds is a
// sync.WaitGroup misuse panic — in a goroutine with no recover, so it would
// kill the process mid-shutdown and skip main's remaining deferred cleanup.
// A gate still running at the deadline is abandoned to finish on its own: its
// settle write is conditional (fromStatus=scheduled), so it either lands as
// it would have or fails harmlessly, and a task left `scheduled` is simply
// re-evaluated after restart. The bounded wait exists only to close that
// shutdown race in the common case, never to let a slow gate extend shutdown.
func (s *Scheduler) Stop() {
	close(s.stop)
	// Release any sweep blocked on the database so runLoop can observe stop.
	s.cancel()
	settled := make(chan struct{})
	go func() {
		// Tests may drive ticks directly without Start; only a started loop
		// has a runLoop to wait out (and only runLoop dispatches concurrently
		// with Stop — direct ProcessScheduledTasks callers are sequential).
		if s.loopStarted {
			<-s.loopDone
		}
		if s.chatLoopStarted {
			<-s.chatLoopDone
		}
		s.chatWorkers.Wait() // fires in flight (their contexts end with s.ctx)
		s.gateWG.Wait()
		s.maintWG.Wait()
		close(settled)
	}()
	select {
	case <-settled:
	case <-time.After(gateDrainTimeout):
		logging.From(s.ctx).Info("scheduler: stopped with run_if gate evaluations still in flight; their tasks stay scheduled and are re-evaluated after restart")
	}
}

// armPromoteRetry asks for one more promotion pass after promoteSkipRetry,
// unless one is already pending.
func (s *Scheduler) armPromoteRetry() {
	if !s.promoteRetryArmed.CompareAndSwap(false, true) {
		return
	}
	d := s.promoteSkipRetry
	if d <= 0 {
		d = 5 * time.Second
	}
	time.AfterFunc(d, func() {
		s.promoteRetryArmed.Store(false)
		select {
		case s.promoteAgain <- struct{}{}:
		default:
		}
	})
}

// storeCtx is a context for one storage call or pass off the sweep helper:
// a child of the scheduler's lifetime context (cancelled by Stop), bounded by
// sweepTimeout.
func (s *Scheduler) storeCtx() (context.Context, context.CancelFunc) {
	timeout := s.storeTimeout
	if timeout <= 0 {
		timeout = sweepTimeout
	}
	return context.WithTimeout(s.ctx, timeout)
}

// settleCtx bounds a run_if gate's verdict write (promote, skip, end of
// recurrence). Bounded by sweepTimeout but NOT cancelled by Stop: Stop drains
// in-flight gate evaluations (gateDrainTimeout) precisely so a passing
// gate's write lands before it returns.
func (s *Scheduler) settleCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), sweepTimeout)
}

// startMaintenance runs the daily maintenance in its own goroutine, unless the
// previous run is still going.
func (s *Scheduler) startMaintenance() {
	if !s.maintRunning.CompareAndSwap(false, true) {
		logging.From(s.ctx).Info("scheduler: daily maintenance still running from the last run; skipping this one")
		return
	}
	run := s.maintenance
	if run == nil {
		run = func() {
			s.runCleanup()
			s.runChatScheduleCleanup()
			s.runLogArchival()
		}
	}
	s.maintWG.Add(1)
	go func() {
		defer s.maintWG.Done()
		defer s.maintRunning.Store(false)
		defer safe.Recover("scheduler.cleanup", nil)
		run()
	}()
}

func (s *Scheduler) runLoop() {
	defer close(s.loopDone)
	defer safe.RecoverContext(s.ctx, "scheduler.runLoop", nil)
	ticker := time.NewTicker(s.tickInterval)
	defer ticker.Stop()

	// Daily maintenance sweep: a timer that fires at the next cleanupHour:00 UTC,
	// then re-arms every 24h. Runs the retention prune (#252) and the log-archival
	// pass (#272). Disabled (nil channel — never selected) when BOTH are off.
	var cleanupC <-chan time.Time
	var cleanupTimer *time.Timer
	if s.retentionDays > 0 || s.archiveAfterDays > 0 {
		first := durationUntilHour(time.Now().UTC(), s.cleanupHour)
		if s.firstCleanupIn > 0 {
			first = s.firstCleanupIn
		}
		cleanupTimer = time.NewTimer(first)
		defer cleanupTimer.Stop()
		cleanupC = cleanupTimer.C
	}
	if s.retentionDays > 0 {
		logging.From(s.ctx).Info("scheduler: run-history retention ON (daily sweep)", "retention_days", s.retentionDays, "keep_per_task", s.keepPerTask, "cleanup_hour_utc", fmt.Sprintf("%02d", s.cleanupHour))
	}
	if s.archiveAfterDays > 0 {
		logging.From(s.ctx).Info("scheduler: log archival ON (daily sweep)", "archive_after_days", s.archiveAfterDays, "cleanup_hour_utc", fmt.Sprintf("%02d", s.cleanupHour))
	}
	if s.starvationWindowMin > 0 {
		logging.From(s.ctx).Info("scheduler: anti-starvation promotion ON (long-waiting pending tasks are promoted)", "window_min", s.starvationWindowMin, "floor_priority", models.StarvationFloorPriority)
	}
	if s.pausedExpiryMin > 0 {
		logging.From(s.ctx).Info("scheduler: paused-task expiry ON (tasks awaiting input too long are failed)", "expiry_min", s.pausedExpiryMin)
	}

	for {
		select {
		case <-ticker.C:
			// Recover per tick so a panic in task promotion or lease recovery
			// fails only that tick — it must never kill the loop or the process.
			//
			// Order matters: the five cheap DB sweeps run BEFORE task promotion,
			// with lease recovery first — it is the crash-recovery backstop, and
			// promotion is the one tick phase whose cost scales with operator
			// config (run_if gates; bounded + async, but defense in depth says a
			// regression there must not be able to starve recovery of crashed
			// workers' tasks).
			func() {
				defer safe.Recover("scheduler.tick", nil)
				s.RecoverExpiredLeases()
				s.runStarvationPromotion()
				s.runPausedExpiry()
				s.runWakeSweep()
				// AFTER the wake sweep, deliberately: a row that is merely due
				// gets woken on this same tick and is therefore never a
				// candidate here. Only rows the wake sweep could not reach
				// survive to be expired.
				s.runStrandedWakeExpiry()
				s.runRecurrenceReconciliation()
				s.ProcessScheduledTasks()
			}()
		case <-s.promoteAgain:
			func() {
				defer safe.Recover("scheduler.promote", nil)
				s.ProcessScheduledTasks()
			}()
		case <-cleanupC:
			s.startMaintenance()
			cleanupTimer.Reset(24 * time.Hour)
		case <-s.stop:
			return
		}
	}
}

// sweepTimeout bounds one per-tick storage sweep (lease recovery, starvation,
// paused/stranded expiry, wake and recurrence). Generous on purpose — each is
// an indexed UPDATE that normally finishes in milliseconds, and a timed-out
// sweep simply retries on the next tick — but bounded, so a wedged connection
// or a lock queue can no longer stall the tick (and with it lease recovery)
// forever (#2021).
const sweepTimeout = 60 * time.Second

// dailySweepTimeout bounds each daily maintenance pass (retention prune, log
// archival). Longer than sweepTimeout because those walk the whole history in
// chunks — a first archival pass over a large backlog legitimately runs for
// minutes — and every chunk commits, so a pass cut off here keeps its
// progress and the next day's pass resumes where it stopped.
const dailySweepTimeout = 30 * time.Minute

// sweep runs one per-tick storage sweep; see sweepWithin.
func (s *Scheduler) sweep(name string, fn func(ctx context.Context) (int, error), onCount func(n int)) {
	s.sweepWithin(sweepTimeout, name, fn, onCount)
}

// sweepWithin runs one storage sweep under the scheduler's lifetime context
// (cancelled by Stop) bounded by timeout. A failure is logged as "scheduler: <name> failed: …" and
// never fatal — the next tick (or daily timer) retries. onCount is called only
// when the sweep touched at least one row, so a quiet queue stays quiet in the
// logs; it owns the success log line and metrics.
func (s *Scheduler) sweepWithin(timeout time.Duration, name string, fn func(ctx context.Context) (int, error), onCount func(n int)) {
	ctx, cancel := context.WithTimeout(s.ctx, timeout)
	defer cancel()
	n, err := fn(ctx)
	if err != nil {
		logging.From(ctx).Error("scheduler: job failed", "job", name, "err", err)
		return
	}
	if n > 0 && onCount != nil {
		onCount(n)
	}
}

// runStarvationPromotion performs one anti-starvation sweep (#230): it promotes
// pending tasks that have waited past the window up to the starvation floor.
// No-op when disabled.
func (s *Scheduler) runStarvationPromotion() {
	if s.starvationWindowMin <= 0 {
		return
	}
	s.sweep("starvation promotion", func(ctx context.Context) (int, error) {
		n, err := s.storage.PromoteStarvedTasks(ctx, s.starvationWindowMin)
		return int(n), err
	}, func(n int) {
		logging.From(s.ctx).Info("scheduler: promoted starving tasks", "promoted", n, "priority", models.StarvationFloorPriority, "waited_min", s.starvationWindowMin)
	})
}

// runPausedExpiry performs one paused-task expiry sweep (#510): it fails tasks
// that have awaited input past the window. No-op when disabled.
func (s *Scheduler) runPausedExpiry() {
	if s.pausedExpiryMin <= 0 {
		return
	}
	s.sweep("paused-task expiry", func(ctx context.Context) (int, error) {
		n, err := s.storage.ExpirePausedTasks(ctx, s.pausedExpiryMin)
		return int(n), err
	}, func(n int) {
		logging.From(s.ctx).Info("scheduler: expired paused tasks awaiting input", "expired", n, "expiry_min", s.pausedExpiryMin)
	})
}

// runStrandedWakeExpiry fails tasks parked in paused_awaiting_wake that no wake
// can ever reach. Unlike runPausedExpiry this has NO disable knob and is always
// on: an unreachable parked row is a broken row, not an operator policy choice,
// and the alternative is a task that waits forever with no terminal record.
func (s *Scheduler) runStrandedWakeExpiry() {
	s.sweep("stranded-wake expiry", func(ctx context.Context) (int, error) {
		n, err := s.storage.ExpireStrandedWakeTasks(ctx, db.StrandedWakeGrace)
		return int(n), err
	}, func(n int) {
		logging.From(s.ctx).Info("scheduler: expired tasks parked awaiting a wake that can no longer arrive", "expired", n, "grace_past_deadline", db.StrandedWakeGrace)
	})
}

// runWakeSweep performs one self-wake sweep (docs/SELF-WAKE.md): it re-queues
// parked tasks whose wake deadline has passed. Always on — a wake is core
// task lifecycle, not a tunable policy — and data-driven: with no parked
// tasks the sweep is one cheap indexed query.
func (s *Scheduler) runWakeSweep() {
	s.sweep("wake sweep", s.storage.WakeDueTasks, func(n int) {
		logging.From(s.ctx).Info("scheduler: woke tasks whose wake deadline passed", "woke", n)
	})
}

// runRecurrenceReconciliation performs one recurrence-chain repair sweep
// (#1116): it re-spawns the successor of any terminal recurring occurrence
// whose post-completion spawn failed or was lost to a crash — the failure mode
// that used to end a schedule forever with nothing but a log line. Always on —
// like the wake sweep, chain continuity is core task lifecycle, not a tunable
// policy — and data-driven: with no orphaned chains it is one cheap indexed
// probe (idx_tasks_recurrence_unspawned).
func (s *Scheduler) runRecurrenceReconciliation() {
	s.sweep("recurrence reconciliation", s.storage.ReconcileRecurrences, func(n int) {
		logging.From(s.ctx).Info("scheduler: reconciled recurring schedules whose post-completion spawn never landed", "reconciled", n)
		metrics.RecordRecurrencesReconciled(n)
	})
}

// runCleanup performs one retention sweep, logging + counting what it pruned.
func (s *Scheduler) runCleanup() {
	s.sweepWithin(dailySweepTimeout, "run-history cleanup", func(ctx context.Context) (int, error) {
		return s.storage.CleanupOldRuns(ctx, s.retentionDays, s.keepPerTask)
	}, func(n int) {
		logging.From(s.ctx).Info("scheduler: pruned old task runs", "pruned", n, "retention_days", s.retentionDays, "keep_per_task", s.keepPerTask)
		metrics.RecordRunsPruned(n)
	})
}

// runLogArchival performs one log-archival pass (#272), compressing (optionally
// encrypting) terminal-task log payloads older than archiveAfterDays in place.
// No-op when archival is off. Failures are logged and counted but never fatal —
// the next daily sweep retries any rows it could not archive.
func (s *Scheduler) runLogArchival() {
	if s.archiveAfterDays <= 0 {
		return
	}
	var bytesSaved int64
	s.sweepWithin(dailySweepTimeout, "log archival", func(ctx context.Context) (int, error) {
		n, saved, err := s.storage.ArchiveOldLogs(ctx, s.archiveAfterDays)
		if err != nil {
			metrics.RecordLogsArchived("error", 0, 0)
		}
		bytesSaved = saved
		return n, err
	}, func(n int) {
		logging.From(s.ctx).Info("scheduler: archived task logs", "archived", n, "bytes_saved", bytesSaved, "archive_after_days", s.archiveAfterDays)
		metrics.RecordLogsArchived("ok", n, bytesSaved)
	})
}

// durationUntilHour returns the time from `now` until the next occurrence of
// hour:00 (in now's location). If now is exactly at the top of that hour it
// returns ~24h (next day) rather than 0, so the first sweep doesn't fire instantly.
func durationUntilHour(now time.Time, hour int) time.Duration {
	next := time.Date(now.Year(), now.Month(), now.Day(), hour, 0, 0, 0, now.Location())
	if !next.After(now) {
		next = next.Add(24 * time.Hour)
	}
	return next.Sub(now)
}

// RecoverExpiredLeases re-queues tasks whose lease expired (crash recovery).
// Tasks already past their retry budget are dead-lettered by the storage layer
// instead (#1116, the crash-loop bound) and are not in the count logged here.
//
// Bounded like every other sweep (sweepTimeout, cancelled by Stop), but it
// keeps its historical log lines rather than sweep's, so existing alerting on
// "Error recovering expired leases" still matches.
func (s *Scheduler) RecoverExpiredLeases() {
	ctx, cancel := context.WithTimeout(s.ctx, sweepTimeout)
	defer cancel()
	count, err := s.storage.RecoverExpiredLeasesWithContext(ctx)
	if err != nil {
		logging.From(ctx).Error("Error recovering expired leases", "err", err)
		return
	}
	if count > 0 {
		logging.From(ctx).Info("Recovered tasks with expired leases", "count", count)
	}
}

// ProcessScheduledTasks promotes due scheduled tasks to pending. Ungated tasks
// are promoted in batch, synchronously. Tasks that carry a pre-run shell gate
// (#269) are handed to the bounded async evaluation pool and settled there —
// promoted when the check passes (or when it errors under on_error:"run"),
// skipped via handleSkip otherwise — so this tick never blocks on a gate.
func (s *Scheduler) ProcessScheduledTasks() {
	// Bounded and cancelled by Stop, like every other sweep: a row lock held
	// by another transaction must not hang the tick (or Stop) forever.
	// Each page fetch and each promotion statement gets a context of its own
	// (storeCtx: bounded, cancelled by Stop), so one slow statement cannot
	// spend the budget of the pages and fallbacks after it.
	now := time.Now().In(s.location)
	batchSize := s.scheduledBatchSize
	if batchSize <= 0 {
		batchSize = defaultScheduledBatchSize
	}

	// A task leaves the "scheduled + due" set only when it is promoted or its
	// scheduled_for is advanced. Tasks that DON'T leave it — a soft-held one-shot
	// whose run_if declined, a recurring task whose ComputeNextRun errored, a row
	// whose promote UPDATE failed — are re-returned by every plain-LIMIT re-fetch
	// (same `now`, same ordering), so a full batch of them used to loop forever,
	// hanging the scheduler goroutine and with it lease recovery and starvation
	// promotion (#566). Walk the due set with a KEYSET cursor over the total
	// order (scheduled_for, id) instead: the cursor advances past every fetched
	// row — held or not — so each row is handled at most once per tick, each pass
	// fetches strictly-later rows, and termination is structural (the due set is
	// finite and `now` is fixed). A held prefix can't mask due work behind it,
	// and the per-tick cost stays linear in the due-set size.
	// One answer per budget principal for the whole tick: a due set is often
	// many tasks of a few people.
	gate := s.newTickGate()
	var (
		cursorScheduledFor time.Time
		cursorID           uuid.UUID
		rowsThisTick       int
		promotedThisPass   int
	)

	for {
		// Defensive valve: bounds the per-tick work if an operator somehow
		// accumulates an enormous due set. The next tick (30s) starts over and —
		// promotions having emptied the front of the due set — reaches the rest.
		maxRows := s.maxScheduledRows
		if maxRows <= 0 {
			maxRows = maxScheduledRowsPerTick
		}
		if rowsThisTick >= maxRows {
			// Another pass right away only if this one moved something: a
			// capped prefix of rows that all stay put (gated tasks with every
			// gate slot busy, say) would otherwise be rescanned in a hot loop.
			// Without progress the rest waits for the next tick.
			if promotedThisPass > 0 {
				logging.From(s.ctx).Info("ProcessScheduledTasks: due rows handled this pass; another pass follows right away", "rows", rowsThisTick, "promoted", promotedThisPass)
				select {
				case s.promoteAgain <- struct{}{}:
				default: // one is already requested
				}
			} else {
				logging.From(s.ctx).Info("ProcessScheduledTasks: due rows handled this pass, none promoted; the rest wait for the next tick", "rows", rowsThisTick)
			}
			return
		}

		if s.ctx.Err() != nil {
			return // stopping
		}
		pageCtx, pageCancel := s.storeCtx()
		tasks, err := s.storage.GetScheduledTasksCtx(pageCtx, now, cursorScheduledFor, cursorID, batchSize)
		pageCancel()
		if err != nil {
			logging.From(s.ctx).Error("Error getting scheduled tasks", "err", err)
			return
		}
		if len(tasks) == 0 {
			return
		}
		rowsThisTick += len(tasks)
		// Every fetched row satisfies scheduled_for IS NOT NULL (the query requires
		// it), so the cursor always advances to the last row of the page.
		last := tasks[len(tasks)-1]
		if last.ScheduledFor != nil {
			cursorScheduledFor = *last.ScheduledFor
		}
		cursorID = last.ID

		recurringCount, gatedCount, deferredGates, heldCount := 0, 0, 0, 0
		promoteIDs := make([]uuid.UUID, 0, len(tasks))
		for _, task := range tasks {
			if task.Recurrence != "" {
				recurringCount++
			}
			// The budget first: a run_if gate of a run that will not start has
			// nothing to decide.
			if !gate.admit(task) {
				heldCount++
				continue
			}
			if task.RunIf == nil {
				promoteIDs = append(promoteIDs, task.ID)
				continue
			}
			// Gated tasks are settled ASYNCHRONOUSLY (promote or skip happens in
			// the eval goroutine) so a slow or hung gate can never stall this
			// tick. A task that can't be dispatched — its gate is still running
			// from an earlier tick, or the pool is full — is simply left in the
			// due set: the cursor has already advanced past it for THIS tick
			// (the #566 termination argument is unchanged), and the next tick
			// re-fetches it.
			gatedCount++
			if !s.tryDispatchGateEval(task) {
				deferredGates++
			}
		}
		logging.From(s.ctx).Info("Processing scheduled tasks", "tasks", len(tasks), "recurring", recurringCount, "gated_dispatched", gatedCount-deferredGates, "gated_deferred", deferredGates, "budget_held", heldCount)

		batchCtx, batchCancel := s.storeCtx()
		promoted, err := s.storage.UpdateTasksStatusBatchCtx(batchCtx, promoteIDs, models.TaskStatusScheduled, models.TaskStatusPending)
		batchCancel()
		if err == nil && promoted < len(promoteIDs) {
			// Some rows were passed over: held locked by another transaction
			// (SKIP LOCKED) or changed since the fetch. Try them again soon,
			// not a whole tick later — bounded, so a row held locked for
			// long cannot spin the loop.
			s.armPromoteRetry()
		}
		if err != nil {
			logging.From(s.ctx).Error("Error updating scheduled tasks batch", "err", err)
			// Fall back to per-task promotion so one bad row can't strand the batch.
			// A row that still fails is already behind the cursor, so a persistent
			// DB error can't re-loop it this tick.
			for _, taskID := range promoteIDs {
				if s.ctx.Err() != nil {
					return // stopping
				}
				oneCtx, oneCancel := s.storeCtx()
				n, perr := s.storage.UpdateTasksStatusBatchCtx(oneCtx, []uuid.UUID{taskID}, models.TaskStatusScheduled, models.TaskStatusPending)
				oneCancel()
				if perr != nil {
					logging.From(s.ctx).Error("Error updating task", "task_id", taskID, "err", perr)
					continue
				}
				if n > 0 {
					promotedThisPass += n
					logging.From(s.ctx).Info("Task is now pending", "task_id", taskID)
				}
			}
		} else {
			promotedThisPass += promoted
			logging.From(s.ctx).Info("Successfully promoted scheduled tasks to pending", "promoted", promoted, "total", len(promoteIDs))
		}

		// A short page means the cursor walked off the end of the due set.
		if len(tasks) < batchSize {
			return
		}
	}
}

// maxScheduledRowsPerTick bounds how many due rows one ProcessScheduledTasks
// tick will handle. Far above any plausible simultaneous due set; purely a
// defensive valve for the #566 cursor walk.
const maxScheduledRowsPerTick = 100_000

// tryDispatchGateEval hands a gated task to the async evaluation pool. It
// returns false — leaving the task scheduled and due, to be retried next tick —
// when the task's gate is already in flight from an earlier tick or the pool
// is at maxConcurrentGateEvals. The in-flight mark is taken under gateMu
// BEFORE the goroutine starts so two ticks can never race one task into two
// evaluations.
func (s *Scheduler) tryDispatchGateEval(task *models.Task) bool {
	s.gateMu.Lock()
	if _, busy := s.gateInFlight[task.ID]; busy {
		s.gateMu.Unlock()
		return false
	}
	select {
	case s.gateSlots <- struct{}{}:
	default:
		s.gateMu.Unlock()
		return false
	}
	s.gateInFlight[task.ID] = struct{}{}
	s.gateMu.Unlock()

	s.gateWG.Add(1)
	go s.evalAndSettleGate(task)
	return true
}

// evalAndSettleGate runs one gated task's run_if check and settles the task:
// promote to pending on pass (or on a check error under on_error:"run"), skip
// via handleSkip otherwise. Runs on its own goroutine; both settle paths
// re-check inside the DB write that the row is still `scheduled` AND still
// carries the scheduled_for this evaluation was dispatched against, so a task
// cancelled, edited, or rescheduled while its gate ran is never resurrected
// and never has an operator's fresh scheduled_for clobbered by the stale
// verdict.
func (s *Scheduler) evalAndSettleGate(task *models.Task) {
	defer s.gateWG.Done()
	defer func() {
		<-s.gateSlots
		s.gateMu.Lock()
		delete(s.gateInFlight, task.ID)
		s.gateMu.Unlock()
	}()
	defer safe.Recover("scheduler.gateEval", nil)

	ok, reason, err := s.evalRunIf(task)
	switch {
	case err != nil && task.RunIf.EffectiveOnError() == models.RunIfOnErrorSkip:
		s.handleSkip(task, "check_error: "+err.Error())
	case err != nil || ok:
		// Pass, or a check error under the default on_error:"run" policy.
		s.promoteGatedTask(task)
	default:
		s.handleSkip(task, reason)
	}
}

// promoteGatedTask promotes one gate-passing task from scheduled to pending.
// The conditional UPDATE (still `scheduled`, scheduled_for unchanged since
// dispatch) makes a concurrent cancel win exactly like the batch promotion
// path for ungated tasks — and, because gates settle asynchronously, also
// makes a concurrent edit/reschedule win: a task postponed while its gate ran
// must not run on the stale verdict (the next due tick re-evaluates it).
func (s *Scheduler) promoteGatedTask(task *models.Task) {
	ctx, cancel := s.settleCtx()
	defer cancel()
	n, err := s.storage.SettleGatedTaskCtx(ctx, task.ID, task.ScheduledFor, "", models.TaskStatusPending)
	if err != nil {
		logging.From(s.ctx).Error("Error promoting gated task", "task_id", task.ID, "err", err)
		return
	}
	if n > 0 {
		logging.From(s.ctx).Info("Task passed its run_if gate and is now pending", "task_id", task.ID)
	} else {
		logging.From(s.ctx).Info("Task changed while its run_if gate ran — stale pass verdict discarded", "task_id", task.ID)
	}
}

// evalRunIf evaluates a task's pre-run shell gate on the host (#269). The check
// runs via `sh -c` as the fleet process user with a restricted PATH (no sudo,
// no package managers). The task should run iff the command exits with
// ExitCodeIs. shouldRun=true means promote; shouldRun=false means skip (the
// returned reason is recorded on the task). A non-nil err means the check
// ITSELF errored (timeout/crash/signal) — the caller applies the task's
// on_error policy (run anyway vs. skip).
//
// SECURITY: the check is a host-side shell invocation, NOT a sandboxed agent
// tool call. By design (it is a lightweight gate, not an agent capability), so
// a misconfigured check cannot burn a model budget or touch MCP credentials —
// but it DOES carry the host-user privileges of the fleet process. Operators
// must treat run_if commands as trusted, exactly like the fleet binary itself.
// stdout/stderr are captured only for the skip-reason log; they do not enter
// the task result or the model context.
func (s *Scheduler) evalRunIf(task *models.Task) (shouldRun bool, reason string, err error) {
	timeout := time.Duration(task.RunIf.EffectiveTimeoutSeconds()) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.Command("sh", "-c", task.RunIf.Command) //nolint:gosec,noctx // G204: run_if is an operator-trusted host-side gate by design (#269); see RunIf doc. noctx: procgroup.Run below owns cancellation (whole-group kill, also after sh exits).
	// Restricted PATH: no sudo, no package managers. HOME=/tmp so a command
	// that reads $HOME (e.g. git -C) doesn't fail on a missing home dir, and so
	// a stray write doesn't pollute the fleet process's real home.
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/tmp"}
	var stderr cappedRunIfStderr
	cmd.Stderr = &stderr
	// The gate runs as its own process-group leader and the WHOLE group is
	// SIGKILLed at the timeout — procgroup does that even after sh itself has
	// exited, which exec.CommandContext's Cancel does not (it stops watching
	// the context once the direct child is reaped). Otherwise a backgrounded
	// grandchild would survive the timeout while holding the stderr pipe open,
	// and the pipe copier would block this scheduler tick (lease recovery, the
	// wake sweep) until WaitDelay. A gate is a check, not a launcher, so
	// whatever it leaves behind is killed the moment it has been waited for
	// (RunAndKillSurvivors): a recurring gate that backgrounds a helper with
	// its output redirected would otherwise leak one host process per tick.
	//
	// WaitDelay is the backstop for a grandchild that escaped the group (e.g.
	// setsid): it force-closes the stderr pipe after the gate exits so the run
	// honors the documented [1,300]s ceiling instead of blocking on the pipe.
	cmd.WaitDelay = runIfWaitDelay

	runErr := procgroup.RunAndKillSurvivors(ctx, cmd)
	if ctx.Err() == context.DeadlineExceeded {
		return false, "check timed out", ctx.Err()
	}
	// ErrWaitDelay means the gate itself exited 0 and only the force-closed
	// pipe was abnormal (a lingering grandchild held it) — the recorded exit
	// status is authoritative, so treat it as a clean exit 0.
	if errors.Is(runErr, exec.ErrWaitDelay) {
		runErr = nil
	}
	want := task.RunIf.ExitCodeIs
	if runErr != nil {
		// Only a check that actually ran to an exit status yields a verdict. A
		// check that never started (sh missing, fork failure) or that was
		// killed by a signal (OOM, an operator's kill) has no exit code — it
		// errored, exactly like a timeout — so it goes back as err for the
		// task's on_error policy. Before this, both fell through to the
		// exit-code comparison as -1 and were recorded as a clean skip, which
		// defeated on_error=run for the very failures it exists for.
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			return false, "check failed to run", fmt.Errorf("run_if: check failed to run: %w", runErr)
		}
		if exitErr.ProcessState == nil || exitErr.ExitCode() == -1 {
			return false, "check killed by signal", fmt.Errorf("run_if: check killed by signal: %w", runErr)
		}
		exitCode := exitErr.ExitCode()
		if exitCode == want {
			return true, "", nil
		}
		return false, fmt.Sprintf("exit %d (want %d): %s", exitCode, want, stderr.String()), nil
	}
	// exit 0
	if want == 0 {
		return true, "", nil
	}
	return false, fmt.Sprintf("exit 0 (want %d)", want), nil
}

// handleSkip records a pre-run-gate skip on a task (#269) and advances its
// scheduled_for to the next cron tick. A non-recurring task has no next tick:
// the skip is recorded (skip_count++, last_skip_at/reason stamped) and
// scheduled_for advances by an exponential backoff on skip_count instead (a
// one-shot skip is a soft hold that keeps retrying, not a cancel — see the
// issue's non-goals — but without backoff a declined gate re-ran its host
// command every 30s tick forever). The same backoff covers a recurring task
// whose ComputeNextRun errored. Failures are logged; they never abort the tick.
func (s *Scheduler) handleSkip(task *models.Task, reason string) {
	// Distinguish a check_error (the gate timed out / crashed) from a clean
	// check_failed (the command exited with an unexpected code) for the metric
	// label, so dashboards can separate "gate is misconfigured" from "gate is
	// declining work".
	class := "check_failed"
	if strings.HasPrefix(reason, "check_error:") {
		class = "check_error"
	}
	s.skipOccurrence(task, reason, reason, class)
}

// skipOccurrence is handleSkip for any reason a due run is skipped. The task
// records reason, or endReason when the skipped run was the last one before the
// recurrence's end date, which ends the task. class is the metric's label.
func (s *Scheduler) skipOccurrence(task *models.Task, reason, endReason, class string) {
	var nextRun time.Time
	if task.Recurrence != "" {
		computed, err := s.storage.ComputeNextRun(task)
		switch {
		case err != nil:
			logging.From(s.ctx).Error("Error computing next run for skipped task", "task_id", task.ID, "err", safe.LogSafe(err.Error()))
		case task.RecurrenceUntil != nil && computed.After(*task.RecurrenceUntil):
			// The recurrence's end date falls before the next cron tick: there is
			// no future occurrence to advance to, so cancel the row instead of
			// leaving it due (it would otherwise re-skip on every tick forever).
			// Settled conditionally like the other verdict writes: an edit or
			// reschedule that landed while the gate ran (it may have changed the
			// recurrence or its end date) invalidates this cancel too.
			sctx, scancel := s.settleCtx()
			n, cerr := s.storage.SettleGatedTaskCtx(sctx, task.ID, task.ScheduledFor, endReason, models.TaskStatusCancelled)
			scancel()
			switch {
			case cerr != nil:
				logging.From(s.ctx).Error("Error ending recurrence for skipped task", "task_id", task.ID, "err", cerr)
			case n > 0:
				metrics.RecordTaskSkipped(class)
				logging.From(s.ctx).Info("Recurrence for task ended at skip: next tick is past recurrence_until", "task_id", task.ID, "next_tick", computed.Format(time.RFC3339), "recurrence_until", task.RecurrenceUntil.Format(time.RFC3339))
			default:
				logging.From(s.ctx).Info("Task changed while its run_if gate ran — stale end-of-recurrence verdict discarded", "task_id", task.ID)
			}
			return
		default:
			nextRun = computed
		}
	}
	// No future cron tick to advance to (one-shot, or ComputeNextRun errored):
	// back the retry off exponentially on the skips already recorded, so a
	// persistently-declining gate settles at one host command per
	// gateSkipBackoffCap instead of one per tick.
	if nextRun.IsZero() {
		nextRun = time.Now().UTC().Add(gateSkipBackoff(task.SkipCount))
	}
	ctx, cancel := s.settleCtx()
	defer cancel()
	_, recorded, err := s.storage.RecordSkip(ctx, task.ID, reason, nextRun, task.ScheduledFor)
	if err != nil {
		logging.From(ctx).Error("Error recording skip for task", "task_id", task.ID, "err", err)
		return
	}
	if !recorded {
		// The task was cancelled, claimed, edited, or rescheduled while the
		// gate ran; nothing was written, so don't count or log a skip that
		// never happened — the next due tick re-evaluates the current row.
		logging.From(ctx).Info("Task changed while its run_if gate ran — stale skip verdict discarded", "task_id", task.ID)
		return
	}
	metrics.RecordTaskSkipped(class)
	nextStr := nextRun.Format(time.RFC3339)
	// The reason carries raw gate stderr, so it is an attribute, never
	// interpolated into the message: the slog handler escapes it, so a newline
	// or quote in it cannot split or forge a log record. The log line clamps
	// the reason to a short prefix; the full capped text is already persisted
	// to last_skip_reason by RecordSkip above.
	logging.From(ctx).Info("scheduler: task skipped",
		"event", "task_skipped",
		"task_id", task.ID.String(),
		"reason", clampSkipReason(reason),
		"next_run_at", nextStr)
}

// gateSkipBackoffBase / gateSkipBackoffCap bound the retry cadence of a
// declined gate with no future cron tick to advance to (a one-shot's soft
// hold, or a recurring task whose ComputeNextRun failed): 30s, 1m, 2m, …,
// doubling per recorded skip up to the cap. The base matches the tick period
// (first retry is next tick, preserving the historical behavior for a
// transient decline); the cap keeps a permanently-declining gate visible in
// the skip telemetry without hammering its host command.
const (
	gateSkipBackoffBase = 30 * time.Second
	gateSkipBackoffCap  = 30 * time.Minute
)

// gateSkipBackoff returns the delay before a declined gate is re-evaluated,
// given how many skips the task has already recorded.
func gateSkipBackoff(skipCount int) time.Duration {
	d := gateSkipBackoffBase
	for i := 0; i < skipCount && d < gateSkipBackoffCap; i++ {
		d *= 2
	}
	if d > gateSkipBackoffCap {
		d = gateSkipBackoffCap
	}
	return d
}

// maxSkipReasonLogBytes bounds the gate stderr echoed into the task_skipped
// LOG line; the full (8 KiB-capped) reason persists to last_skip_reason, so
// diagnosis is unaffected.
const maxSkipReasonLogBytes = 256

func clampSkipReason(reason string) string {
	if len(reason) <= maxSkipReasonLogBytes {
		return reason
	}
	// json.Marshal replaces a rune split by the byte clamp with U+FFFD, so the
	// cut is safe even mid-UTF-8.
	return reason[:maxSkipReasonLogBytes] + "…[truncated]"
}
