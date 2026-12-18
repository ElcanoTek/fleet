# Live run visibility & take-over

Watch what an agent run is doing, tool by tool, as it happens — and stop it —
for both interactive chat and scheduled tasks (#508).

## Interactive chat (pre-existing, for reference)

- **Live activity**: tool-call pills stream into the transcript as each call
  starts/finishes ("Show details" toggle); the thinking indicator names the
  in-flight tool, and stands in for the model's narration between tool calls
  in the default view ([CHAT-WORKING-STATUS.md](CHAT-WORKING-STATUS.md)).
- **Stop**: the composer's Stop button cancels the turn at the governed loop's
  next checkpoint; the partial transcript persists and the turn records
  `Cancelled`.
- **Take-over**: Stop, then send — a new message on the same conversation
  cancels and replaces the in-flight turn server-side.
- **One terminal frame per turn**: a turn that panics ends with `turn.error`,
  unless it had already emitted its own terminal frame (the panic came in the
  post-turn work: the tool ledger, the title, memory indexing, escalation).
  That frame then stays the turn's last, and the turn is recorded with it.
  Before, a second `turn.error` followed `turn.completed`: the client marked
  the finished reply failed, and the turn was recorded as an error although
  its history had committed complete.

## Scheduled tasks (what #508 added)

- **Live activity view**: opening a *running* task in the Operations Center
  attaches to `GET /tasks/{id}/stream` (SSE — `tool_call` / `tool_result` /
  `agent_message` / `status` frames from the run's observer stream) and renders
  the activity chronologically, auto-following. The browser reconnects a
  dropped fetch stream with `Last-Event-ID`, so mobile/proxy blips resume at the
  next event instead of freezing the view. Long tool output is collapsible and
  capped at 20,000 characters per entry; the most recent 1,000 entries stay in
  the DOM. Finished tasks keep the
  existing persisted-log view; the stream replay's terminal frame now reports
  the task's REAL outcome (previously hardcoded `succeeded`). The header chip
  and the summary's Status row both show the run's state as the stream last
  reported it (`leased` for a task opened before its run started, until the
  run's opening `running` frame, then how it ended: `succeeded`, `failed`,
  `stopped`, `sleeping` or `paused`), through the one run-state mapping
  (`runStateTone`): `succeeded`, `stopped`, `sleeping` and `paused` take the
  colour of the task status they end in (`SUCCESS`, `CANCELLED`,
  `PAUSED_AWAITING_WAKE`, `PAUSED_AWAITING_INPUT`); `failed` is the error
  colour whatever the task becomes (`ERROR`, `DEAD_LETTERED`, or `SCHEDULED`
  for a retry waiting out its backoff). That holds until the finished record
  replaces the live view. A call still open when the run ended loses its
  "Running…" pill.
- **No run in flight**: the stream replays a stored log only for a task whose
  run has ended (it finished, or parked). A task with no run in flight that
  has not ended (pending, scheduled, a retry waiting out its backoff, a woken
  task, a leased run that has not opened its stream yet, or a running row
  after a restart, until its lease is recovered) answers `404`, as a run about
  to start does; a sealed buffer still kept for such a task is an earlier
  attempt's and is not served either. Before, the stored log of the earlier
  attempt was replayed with a closing `succeeded`, so a watcher of a retry was
  told it had succeeded. The handler reads the row again before that 404, so a
  run that ends between the row's read and the stream lookup is served its
  sealed stream. The live view rides out a few 404s (about 12 seconds), then
  has the task fetched again. When the task fetched after a run ended is
  running again (a new run under the same id, or a row still reading running
  with no run in flight), the live view clears what it showed and attaches
  again, in the same dialog: focus and the screen reader's place stay put
  (remounting the dialog handed focus to Stop run). For a row stuck in
  running that cycle repeats about every 12 seconds until its lease is
  recovered; it rests while the tab is hidden and resumes when it is shown,
  as the board's poll does (#2004).
- **Event ids across runs**: each run's stream numbers its events from the
  wall clock in microseconds at registration (or past the previous run's last
  id, if that is later), so ids of two runs of the same task never overlap. A
  client that reconnects with the last id it saw of an ended run gets the next
  run's first events instead of skipping as many as it had seen.
- **Every run ends its stream once**: however a run ends (it succeeds, fails,
  is retried, parks, is stopped, times out, is interrupted by a shutdown, loses
  its lease, or panics), the runner records its outcome first, then emits
  exactly one closing `status` frame, then seals the stream. The worker that
  claimed the run does this after the run and after its panic recovery, so no
  exit path skips it. The word comes from the outcome the run recorded, the
  same word a replay of the stored log ends with: `succeeded`, `sleeping` or
  `paused` only once that write landed, and `stopped` for an operator stop.
  Anything else is `failed`: a retry, and a run whose outcome is not its own
  to report (its lease was lost, or its write never landed, and lease
  recovery then dead-letters it, or re-queues it when the write asked for
  another run). Every stop made through fleet ends the run `stopped` (see
  **Stop with attribution** below), and so does any cancel that lands before
  the run starts. Only a cancel the running process did not make (the row
  changed by another process, or by hand in the database) on a run already
  under way leaves the run going until its next lease renewal notices (90 s
  by default), and its stream then ends `failed` while the task reads
  `CANCELLED`. Before, a run that panicked sealed its stream with no
  closing frame, so the live view attached again every 500 ms until the buffer
  was evicted two minutes later, and a park the database refused still said
  `sleeping`.
- **Live progress checklist (#518)**: when the agent maintains a plan via the
  `task_tracker` tool, the live view renders it as a todo→done checklist — a
  sticky top "Progress" panel showing the latest snapshot plus readable inline
  history entries — updating each time the plan changes. It reuses the existing
  `tool_result` frames (no new event): `parseTaskTrackerOutput`
  (`web/src/app/orchestrator/Checklist.tsx`) parses the STRUCTURED task_tracker
  JSON (never scrapes prose), mirroring the chat client, which already rendered
  the same checklist live. The plan is persisted in the run log by virtue of
  being a normal tool result.
- **Stop with attribution**: `DELETE /tasks/{id}` now (1) flips the row to
  `cancelled` with `"stopped by <principal>"` recorded on the terminal result,
  and (2) interrupts the live run in-process: the governed loop halts at its
  next checkpoint, an in-flight sandbox exec is killed via its context, the
  sandbox/MCP client are released by the run's existing defers, and the
  partial transcript persists (the log write is lease-free). A stopped task is
  **not** retried, dead-lettered, notified, or error-analyzed — a deliberate
  stop is not a failure. The live stream emits a terminal
  `{"status":"stopped","stopped_by":…}` frame. A2A `CancelTask` and chat's
  `manage_tasks` stop (approved on a **Change a task** card) stop a task the
  same way: all three go through one call, `storage.StopTask`, which cancels
  the row and then interrupts the run if this process is executing it. A run
  the pool claimed but had not started tracking when the stop landed finds its
  row cancelled as it starts, and ends `stopped` without running, attributed
  from the record. The interrupt reaches the run that holds the task in this
  process when the stop lands, and that run alone: a later claim of the same
  task is neither cancelled by the interrupt nor ended `stopped` by it. A
  chat stop is attributed to the person who approved it (`"stopped from chat
  by <email>"` on the record, their email as `stopped_by`). Before (found in
  the #2102 QA round), the chat stop only cancelled the row: the run kept
  going, tool calls and emails included, until its next lease renewal, then
  ended as a lost lease (`failed`, "recovery re-queued the task") on a
  `CANCELLED` row; and a run claimed in the instant
  before any stop could reach it ran on until its next lease renewal or its
  end. The Stop button appears on the live
  view for admins and for the task's creator (the server enforces ownership
  and never lets a member stop a teammate's task). Stop means only "stop
  something that could still run": a row already in ANY terminal status —
  `dead_lettered` included since #1268, because cancelling a quarantined run
  would silently destroy the replay it is being kept for — is refused with a
  400 rather than re-settled, and the error for a DLQ row names the two things
  that do work (`fleet sched dlq replay <task_id>`, or deleting the row).
- **Classification fix**: a force-cancelled run returns a nil error with a
  partial session; the runner previously mislabeled that as `success`.
  Interruption is now keyed on the task context, so shutdown-grace kills
  record as interrupted errors.

## Honest scope (deferred)

- **Redirect/steer a running scheduled task** — per the issue triage,
  redirect/resume comes only after stop is proven. The mapped injection seams
  (enforcement rounds / PrepareStep) are documented in the issue.
- Chat's send-while-running take-over stays disabled in the UI (Stop → send
  covers it); `reasoning.*` frames remain deliberately absent from the task
  stream.
