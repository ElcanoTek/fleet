# Self-wake: sleep / wake_on_event

## The gap

A scheduled run that needed to continue *later* had no good shape. "Check
the results in an hour" meant either staying alive (holding a sandbox and a
worker slot for an hour) or ending and losing the thread — cron recurrence
fires on a calendar, not on "when the thing I started finishes", and
`schedule_task` creates a *different* task behind an approval card. A
standing watch ("act when the deploy webhook fires") couldn't be expressed
at all except as blind cron polling.

## What shipped

Two SCHEDULED-only tools, the timer/event counterpart of `ask` (#510, since
removed by ADR-0111), with the exact same park-and-requeue lifecycle — the run **ends** (sandbox and
lease released, partial transcript persisted first), the task parks in the
new non-terminal status `paused_awaiting_wake`, and the scheduler re-queues
it as a **fresh run**. Nothing suspends in memory; ADR-0024's "the loop is
not serializable" stands.

- **`sleep`** `{seconds | until, note}` — park until a deadline. Minimum 1
  minute (the sweep ticks every ~30s; sleeping is not polling), maximum 30
  days.
- **`wake_on_event`** `{event, timeout_seconds?, note}` — park until
  `POST /tasks/{id}/wake` fires the matching event key, or the timeout
  passes (default 7 days, max 30). **Every wake has a deadline**: an event
  wait that times out is woken and told the event never arrived — nothing
  waits forever, and no separate expiry sweep exists.

**The note is required.** A woken run is a fresh run; the note — the agent's
message to its future self — plus the wake reason is what crosses the gap.
Both are injected into the resumed run's prompt ("## Woken — Continue") the
same way a human answer was after `ask` (removed by ADR-0111), and cleared only at a terminal
transition (#582 semantics: a retryable failure of a woken run still injects
them).

### Mechanics

- The wake transition is one indexed sweep in the existing 30s scheduler
  tick (`WakeDueTasks`): due parked tasks flip to `pending` with
  `scheduled_for = now()`, `wake_reason` recording why ("the sleep timer
  fired" / "timed out waiting for event …" / "event … fired: <note>").
- `POST /tasks/{task_id}/wake {event, note?}` wakes an event-parked task
  early. The key must match the one the task waits for — a caller can never
  wake an arbitrary sleeping task — and the endpoint requires operator
  (cancel) permission on a task the caller created (an admin: any task), or
  being the user who created the task. The note reaches the resumed run, so
  `view_all_logs`, which reads every task, wakes none
  ([TASK-OWNERSHIP.md](TASK-OWNERSHIP.md#5-reading-is-not-acting)). The Operations
  Center log viewer offers **Fire event** on a `paused_awaiting_wake` task
  that is waiting for a named event (timer-only sleeps have no key to
  fire). A thin **Sleeping** list on the tasks tab surfaces parked work
  without a status-filter click.
- **Cycle cap:** `wake_cycles` counts every park over the task's lifetime
  (incremented inside the lease-guarded park write); past 100 the runner
  refuses the park and the tool tells the model to finish normally. A
  recurring task never accumulates cycles across occurrences — each
  occurrence is a new task row.
- **A park belongs to the run that asked for it.** The wake handler is
  bound to the run's claim (its lease token), not to the task. Once a
  run's context is cancelled, the step's tool calls that have not started
  are not run (agentcore answers each with a fixed "Not run" result; see
  AGENT-RUNTIME.md, "A stopped run starts no more tool calls"). A park is
  such a cancel too: the handler cancels its claim's context, so a call
  after `sleep` or `wake_on_event` in the same step is not run, and the
  run parks once. A `sleep` or `wake_on_event` that had already started
  when the context ended still records its park in process without
  consulting it, so a run whose lease was lost, and whose task this
  process has already claimed again, can still make that call. It parks
  nothing and cancels nothing, and the tool tells the model it could not
  park. A park the old run recorded in the instant before the new claim
  took over is the old run's alone, and the old run can no longer park the
  task. Only another process's lease recovery can hand a task to a new
  claim while its old run still runs here, and one control-plane process
  is the only supported shape (ADR-0122): this process's own recovery
  never takes a row a run here still holds. The per-claim handler keeps
  that from depending on the deployment shape. Before, such a call
  cancelled the new run, and the task parked on the old run's note.
- **A stop beats a park.** When a run is stopped and also asked to park (a
  `sleep` in the same step as a **Stop**, in either order), it ends
  `stopped`: the stop has already cancelled the task, so no park is
  attempted. A `sleep` that had not started when the stop came is not run
  at all, so it records no park either. Before, the runner tried the park
  anyway, logged a failed park write as an error and the task as sleeping,
  and a run that returned no session stored "Sleeping …" as its transcript
  instead of who stopped it.
- **Cost accumulates:** each wake cycle re-runs the same task id; transcript
  cost adds up on the same task exactly as ask-resume cycles do, and
  per-attempt transcripts are preserved by run-log history
  (`docs/RUN-LOG-HISTORY.md`).
- Registration follows the ask contract: the tools exist only when the
  runner installed a wake handler on the run context — interactive chat
  never sees them.
- A parked task holds no lease, is not "active" for serialization keys, can
  be cancelled by an operator like any non-terminal task, and is excluded
  from retention (non-terminal rows are never pruned; the deadline
  guarantees it leaves the parked state).

## Deliberately deferred / honest scope

- No webhook-to-wake wiring: inbound webhook triggers (ADR-0016/0027) still
  only SPAWN runs; wiring a trigger to `POST /tasks/{id}/wake` (event-driven
  standing watches without an operator in the loop) is a natural follow-on.
- `wake_cycles` cap is a constant (100), not configurable.
- The stream's terminal frame for a parking run is `sleeping` once its park
  is recorded (a park the database refuses ends `failed`), and a replay
  of a sleeping task's stored log ends with `sleeping` too (an ask-paused one
  with `paused`). The Operations Center's live view shows it in the calm colour
  of the task's `PAUSED_AWAITING_WAKE` badge; clients that don't know the
  status render it like any other terminal frame.
