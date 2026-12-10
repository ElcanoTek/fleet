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
    `recurrence <> ''`). A lineage's state is its newest occurrence (by
    `created_at`, then `id`), not a park stamp anywhere in its history: a
    chain resumed after a park keeps the old stamp on the row that parked.
    A lineage is **live** when it has a `scheduled`/`pending`/`running`/`leased`
    occurrence and its newest occurrence is not parked; only live lineages
    count in `TotalActiveTasks` and get the run-health signals. A stopped
    lineage is listed only when its newest occurrence is a dead-letter the
    breaker parked (`already_parked`, which an operator replay resumes); one
    that ended, was cancelled, or was already paused by an administrator is
    not a candidate, as a paused patrol is not.
  - `AdminPauseRecurringTask(ctx, actor, idOrLineage, reason)` — resolves exact
    or unambiguous 8+ character prefix matches, locks every row in the resolved
    lineage (`FOR UPDATE`) to synchronize with `scheduleNextRecurrence`, cancels
    future `scheduled`/`pending` occurrences, marks unspawned and latest rows as
    `recurrence_spawned = TRUE` with `recurrence_parked_at` /
    `recurrence_parked_reason`, and records `task_pause` in
    `chat.admin_actions`. A row parked already keeps its stamp and reason. A
    pause with nothing to cancel or park (the lineage was paused already, or
    the breaker parked it) changes nothing and records nothing: it returns
    `already_paused`, so repeating a sweep never adds audit rows.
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
| `failing_runs` | Patrols, Tasks | `>= 3` error turns / dispatch failures, or, on a live task lineage, `>= 3` `error`/`dead_lettered` task runs (or `> 0` with `0` healthy runs) | `high` |
| `blocked_or_degraded` | Tasks | On a live lineage: `>= 3` runs with non-`ok` `run_outcome` (`blocked`, `source_unreachable`, `degraded`, `failed`), or `> 0` with `0` healthy runs | `high` |
| `pending_approval` | Patrols | `> 0` unresolved `chat.approvals` in the patrol's conversation | `high` if also skipping or high spend, else `medium` |
| `busy_skips` | Patrols | `>= 3` `busy` runs in lookback (or `> 0` with `0` queued runs) | `high` / `medium` |
| `duplicate_schedule` | Patrols | `> 1` active patrol sharing the same `conversation_id` | `medium` |
| `high_burn_unattended` | Patrols | Conversation spend `>= $25` in lookback with no non-patrol human input in `14d+` | `high` (`>= $50` or `>= 20` runs) / `medium` |
| `simulation_or_test` | Patrols | Title or prompt indicates `[SIMULATION]`, `simulation mode`, `dry run only`, or `test run` with `>= 3` runs | `low` |
| `repeated_skips` | Tasks | On a live lineage: `skip_count >= 3` with `0` healthy runs | `medium` |
| `already_parked` | Tasks | The newest occurrence is a dead-letter the breaker parked; the only signal such a lineage gets | `low` |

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
  page nor `fleet sweep` offers one, and `fleet sched dlq replay` does not
  apply (the paused occurrence is `cancelled`, not dead-lettered; replay
  still resumes a lineage the breaker parked). The orchestrator API's
  `POST /tasks/{task_id}/clone` on the paused occurrence starts the schedule
  again in the same lineage; the Operations Center's **Resubmit** makes a
  one-off run only.
- **Per-patrol token attribution inside shared conversations**: `turn_metrics`
  is recorded per conversation; shared-conversation patrol spend is deduplicated
  in `FlaggedSpendUSD` rather than split per schedule.
