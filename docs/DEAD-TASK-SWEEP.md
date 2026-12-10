# Dead-Task & Patrol Sweep (Cost-Overrun Protector)

## Purpose

Active chat patrols (`sched.chat_schedules`) and recurring scheduled tasks
(`sched.tasks`) can keep running indefinitely after a campaign ends, an approval
card stalls, a duplicate schedule is left behind, or a recurring task begins
returning `error` or `blocked` on every run. Left unchecked, they waste credits
and usage limits.

This feature adds a unified, read-only detector and polite pause workflow across
the store, admin HTTP API, operator CLI, and Admin Settings UI.

## Shipped Scope

- **Store (`internal/store/admin_sweep.go`)**:
  - `AdminSweepDeadWork(ctx, SweepOptions)` — read-only scan across active chat
    patrols (`sched.chat_schedules` where `status = 'active'` and
    `cron_expr <> ''`) and recurring task lineages (`sched.tasks` where
    `recurrence <> ''`). Only **live** lineages are candidates and count in
    `TotalActiveTasks`: a lineage is live while any of its occurrences, on
    any branch (a clone joins its source's lineage), can still run or carry
    its chain on. That is an occurrence waiting to run
    (`scheduled`/`pending`), or one whose spawn credit is unclaimed
    (`recurrence_spawned = FALSE`) and that was not cancelled: one in flight,
    waiting on input or a wake, or finished with its successor not spawned
    yet. A lineage that ended, had its next run cancelled by its owner, or
    was stopped by the breaker or an administrator has nothing left to pause,
    so it is not listed, as a paused patrol is not. Neither the newest row
    nor a park stamp decides: the breaker and an administrator's pause both
    write `recurrence_parked_at`, and a claimed credit spawns nothing
    whatever the stamp says.
  - `AdminPauseRecurringTask(ctx, actor, idOrLineage, reason)` — resolves exact
    or unambiguous 8+ character prefix matches, locks every row in the resolved
    lineage (`FOR UPDATE`) to synchronize with `scheduleNextRecurrence`, and
    stops exactly what makes a lineage live: it cancels the
    `scheduled`/`pending` occurrences and claims every other open spawn
    credit on a row that was not cancelled (`recurrence_spawned = TRUE`),
    stamping each row it stops with `recurrence_parked_at` /
    `recurrence_parked_reason`, and records `task_pause` in
    `chat.admin_actions`. A run in flight keeps running and spawns nothing
    after it. A row parked already keeps its stamp and reason. When nothing
    is live (an earlier pause, the breaker, the schedule's own end or its
    owner's cancel already stopped it), the pause changes no row and records
    nothing: it returns `already_paused`, so repeating a sweep never adds
    audit rows.
  - `AdminSweepPause(ctx, actor, AdminSweepPauseRequest)` — batch polite pause
    for patrols (through `AdminSetChatScheduleStatus`, which revokes in-flight
    fires, cancels queued patrol turns, appends a chat notice, and records
    `patrol_pause`) and recurring tasks (through `AdminPauseRecurringTask`).
- **HTTP Admin API (`internal/httpapi/admin_sweep.go`, `internal/webui/routes.go`)**:
  - `GET /admin/sweep` (browser gateway: `GET /api/admin/sweep`) — admin-gated,
    read-only.
  - `POST /admin/sweep/pause` (browser gateway: `POST /api/admin/sweep/pause`) —
    admin-gated, CSRF-protected, bounded to `MaxSweepPauseBatch` (100) items per
    request.
- **Operator CLI (`internal/admincli/sweep.go`)**:
  - `fleet sweep [scan]` — read-only table or `--json` output.
  - `fleet sweep pause` — safe preview by default unless `--yes` is passed;
    automatically chunks selections larger than 100 items, preserves non-zero
    exit codes on partial failure (including under `--json`), and supports
    `--no-note` and `--replace-note`.
- **Admin Settings UI (`web/src/app/settings/admin/sweep/page.tsx`)**:
  - **Settings → Admin → Task sweep** (`/settings/admin/sweep`) — lookback
    (`7d` / `14d` / `30d`) and type (`All` / `Patrols` / `Recurring tasks`)
    filters, single-item and batched bulk pause (chunked at 100 items per
    request), direct link to inspect patrol chats in **Settings → Admin →
    Chats**, and customizable audit reason + polite credits/overages pinned note.

## Detection Heuristics

| Signal | Applies to | Default Trigger | Severity |
| --- | --- | --- | --- |
| `failing_runs` | Patrols, Tasks | `>= 3` error turns / dispatch failures, or `>= 3` `error`/`dead_lettered` task runs (or `> 0` with `0` healthy runs) | `high` |
| `blocked_or_degraded` | Tasks | `>= 3` runs with non-`ok` `run_outcome` (`blocked`, `source_unreachable`, `degraded`, `failed`), or `> 0` with `0` healthy runs | `high` |
| `pending_approval` | Patrols | `> 0` unresolved `chat.approvals` in the patrol's conversation | `high` if also skipping or high spend, else `medium` |
| `busy_skips` | Patrols | `>= 3` `busy` runs in lookback (or `> 0` with `0` queued runs) | `high` / `medium` |
| `duplicate_schedule` | Patrols | `> 1` active patrol sharing the same `conversation_id` | `medium` |
| `high_burn_unattended` | Patrols | Conversation spend `>= $25` in lookback with no non-patrol human input in `14d+` | `high` (`>= $50` or `>= 20` runs) / `medium` |
| `simulation_or_test` | Patrols | Title or prompt indicates `[SIMULATION]`, `simulation mode`, `dry run only`, or `test run` with `>= 3` runs | `low` |
| `repeated_skips` | Tasks | `skip_count >= 3` with `0` healthy runs | `medium` |

The task signals apply to live lineages only, since only those are scanned,
and count only the runs on the lineage's **live branches**: each live
occurrence and the occurrences its chain ran before it, walked back through
`previous_occurrence_id` (the pointer the spawn stamps, and the one the
breaker reads as "in a row") until a run ended before the lookback window.
A chain restarted by a clone into the lineage is a new chain (the clone has
no predecessor), so the failures of the chain that was paused or parked do
not count against it, and a sweep does not flag the restarted schedule
before it has failed itself. A `fleet sched dlq replay` continues its own
chain, so that chain's earlier failures still count until it succeeds. Each
step back is a primary-key lookup per row, so the walk costs the rows it
visits; on 100,000 task rows the whole `fleet sweep` took about 0.4 s
locally (0.2 s before branches were followed).

There is no `already_parked` signal any more: a chain the breaker parked
spends nothing and has nothing to pause, and its park stamp cannot be told
apart from an administrator's pause. The Operations Center shows it as
**⏹ Schedule stopped** with its reason, and `fleet sched dlq replay` resumes
it.

Report totals deduplicate `FlaggedSpendUSD` by `conversation_id` when multiple
flagged patrols share a conversation.

## Patrol vs. Recurring Task Pause Semantics

- **Patrols** are paused (not deleted) via `AdminSetChatScheduleStatus`. The
  owner can resume a patrol anytime from the Patrol bar. By default, a polite
  pinned note (`AdminSetNoteIfUnchanged` with `expect = 0`) is placed above the
  chat reminding the owner that inactive or failing patrols consume credits and
  usage limits (and may result in overage charges). Existing pinned notes are
  preserved unless `replace_existing_note` / `--replace-note` is explicitly set.
- **Recurring tasks** do not have a chat thread for pinned notes; pausing parks
  the lineage (`recurrence_parked_at` / `recurrence_parked_reason`), cancels
  future `scheduled`/`pending` occurrences, and logs `task_pause` to
  `chat.admin_actions`. The paused lineage leaves the next scan (it has
  nothing left to pause), and pausing it again is a no-op with no audit row.

## Deliberate Deferrals

- **Automatic unattended pausing (auto-sweep cron)**: intentionally not enabled.
  Sweeping is operator- or admin-initiated so live client work is never silently
  paused without human review.
- **Outbound email notifications on recurring-task pause**: deferred; operators
  notify task owners via Tech HQ or direct message as needed.
- **A resume control for a paused recurring task**: deferred. Neither this
  page nor `fleet sweep` offers one, and `fleet sched dlq replay` refuses the
  occurrence the pause cancelled (it is `cancelled`, not dead-lettered;
  replay still resumes a chain the breaker parked). The nearest substitute is
  the orchestrator API's `POST /tasks/{task_id}/clone`, called with the paused
  occurrence's own task ID (not the lineage ID the sweep shows, which names
  the lineage's first occurrence). It starts a new chain in the same lineage,
  so the same working directory, but without the old chain's task memory or
  its last run as the previous occurrence, so it is not a true resume. Being
  a new chain, it is not flagged for the paused chain's failures. The
  Operations Center's **Resubmit** makes a one-off run only.
- **Per-patrol token attribution inside shared conversations**: `turn_metrics`
  is recorded per conversation; shared-conversation patrol spend is deduplicated
  in `FlaggedSpendUSD` rather than split per schedule.
