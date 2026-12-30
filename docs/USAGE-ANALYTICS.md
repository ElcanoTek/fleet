# Usage analytics & budgets (#601)

Spend/usage analytics over the metering fleet already persists — who (user /
API key), what (project / model), and when (day / week) drove cost and tokens
— plus, in part 2, per-principal rolling budgets enforced at task-create over
that same metering. This page records what shipped, what deviated from the
issue, and what was deliberately deferred.

- **Part 1 — the read model**: `GET /admin/usage` + the **Spend & Budgets**
  tab of the admin Analytics page (`/analytics?tab=usage`). Strictly
  read-only.
- **Part 2 — rolling budgets**: `{scope: user|key, window:
  day|week|month, soft/hard bounds in dollars AND tokens}`, enforced by one
  shared gate at every task-create path, with a once-per-window soft alert
  through the existing notifier. See "Part 2" below.

## What shipped

### The read model (no new accounting path, no new tables)

Aggregation happens strictly over rows the governed core already writes:

| Source | Table | Meters | Dimensions |
|---|---|---|---|
| Scheduled tasks (sched DB) | `task_iterations` (⟕ `users`) | `cost_usd`, `prompt_tokens`, `completion_tokens` per iteration | creator (`created_by` → username, UUID fallback for deleted users), API key (`created_by_key_id`), model — all three carried on the iteration row (below) — and iteration `started_at` |
| Interactive chat (chat store DB) | `turn_metrics` (⟕ `conversations` ⟕ `projects`) | `cost_usd`, `prompt_tokens`, `completion_tokens`, `cached_tokens` per turn | user email, project (id + name), model (the conversation's model when the turn ran, on the row since migration 0221), turn `completed_at` |

- `internal/sched/db/usage.go` — `Database.TaskUsage(ctx, from, to, groupBy)`.
- `internal/store/usage.go` — `Store.UsageSummary(ctx, from, to, groupBy)`.
- Both key their SQL grouping expressions off a fixed map validated against a
  closed `group_by` set, so caller input never reaches SQL.
- **What counts: every completion the provider billed, once, whichever way
  the turn or run ended.** The cost was spent either way. In detail (see
  "What a turn or run records" below):
  - A chat turn writes exactly one `turn_metrics` row when it completes, when
    it is cancelled (Stop, the turn time limit, a per-turn cost/token ceiling;
    `cancelled = true`), and when it ends in an error after the provider
    billed it — a provider failure after paid steps, a guardrail block, a
    contained internal error, or a terminal history save that failed
    (`cancelled = false`). A turn stopped before its first completion
    still writes its (zero-usage) cancelled row, as before; a turn that
    failed before any billed completion (preflight, or a provider that
    refused the first call) writes no row.
  - A scheduled run's iteration row carries its session-log spend whether it
    passed, failed, was stopped or was aborted.
  - A completion whose step fantasy abandons is still metered: a Stop or
    timeout that lands while a step's tools run counts that step's
    completion (usually the largest prompt of the turn).
- **Every scheduled run writes an iteration row**, not just looped tasks: a
  plain single-pass task is recorded as iteration 1 of 1 (`singlePassIteration`
  in `internal/scheduledrun`). Before that, only `loop_config` tasks wrote to
  `task_iterations`, so ordinary tasks accrued $0 against every per-principal
  budget and were missing from this report.
- Chat usage survives conversation deletion. `turn_metrics` intentionally has
  no cascading conversation foreign key (chat migration 038): deleting or
  expiring transcript content must not erase already-incurred accounting.
  Project attribution falls into the documented empty bucket once the
  joined conversation is gone; the model stays on the row (below), and user,
  cost, token, and time meters remain.
- **A chat turn keeps the model it ran on** (migration 0221,
  `turn_metrics.model`, F-81). `store.RecordTurn` writes the conversation's
  model as the turn launched (`''` for the deployment default), or the model
  that answered when the turn fell back to another one (`TurnResult.FellBack`:
  a patrol's fallback model, a model failover; not the same model on another
  provider), so paid fallback spend in a chat on a zero-rated model is filed
  under the paid model. `group_by=model` and `split=model` read it, so
  switching a chat's model, or migrating conversations in bulk, no longer
  moves its earlier turns' spend.
  Before 0221 the report joined the conversation's current model: $50 of
  turns on a paid model in a chat later switched to a `:free` one were filed
  under the free model, and /analytics, which treats that model as included,
  dropped them from billed spend and the soft spend limit. 0221 copies each
  existing row's conversation model as it is at the upgrade (the model the
  report already showed for it); a row whose conversation was already gone
  keeps `NULL` and falls back to the join, i.e. the empty key.
- **A task iteration keeps the model that billed it** (F-209). Its row names
  the task's model, or, when another model served the run, that model:
  the task's fallback model named as the task saved it (provider prefix and
  all, so its runs share a bucket with tasks pinned to it), or for a
  provider-chain failover the form that routes back to the provider that
  billed it (`ModelResolver.RouteSlug`). "Served" means the route (provider
  and model) that produced the run's last step with any usage reported
  (`agentcore.Result.ServedModel`), not the model the engine was last
  driving: a fallback that is promoted and then fails before answering
  billed nothing and is never named, and the same model slug on another
  provider is a different route whose spend is that provider's. The runner
  labels it (`scheduledrun.fallbackSpendModel`) onto the session
  (`LogSession.FallbackModel`) and the iteration
  (`TaskIteration.FallbackModel`), and `db.AddTaskIteration` writes it in
  place of the task's model. A looped iteration is first written at its
  start, before the run could fall back, so the write that finalizes the row
  sets the model when it names a fallback; one that names none leaves it.
  So a zero-rated task's paid fallback spend is filed under the paid model.
- **Costs are summed as recorded, in every grouping.** A step on a zero-rated
  model records $0 when it runs (the pin's `$0` pricing override, or the
  provider's $0 for a `:free` slug, docs/PINNED-MODELS.md). An override
  matches its `openrouter/` counterpart too (`PricingConfig.lookup`, exact slug
  first): the OpenRouter route strips that prefix before the model runs, so a
  `$0` override written as `openrouter/x` used to miss steps priced as `x`
  and record OpenRouter's list price. `IsZeroRatedModel` reads the same
  lookup, so a model is zero-rated exactly when its steps record $0. So the handler
  never rewrites a bucket's cost afterwards: every `group_by` of a window
  totals the same, as do the budgets and the adoption report. It used to
  zero a zero-rated model's `group_by=model` bucket, which made that
  report's totals disagree with the user, day and project ones whenever the
  bucket held a cost. /analytics counts recorded credits the same way: the
  billed-spend card and the soft spend limit read the month's total, and an
  included model's row, card and chart segment show the credits it recorded
  (0 for runs priced as included; any other amount was charged before it was
  marked free). It used to subtract an included model's credits, which hid
  that spend from the soft limit while the budgets counted it.
- Task usage survives task deletion and retention the same way (migration
  0210). Spend recorded for a task counts toward budgets and usage after the
  task is deleted — by whoever may delete it
  (`DELETE /tasks/{id}/permanent`), by `POST /tasks/cleanup`, or by the daily
  retention sweep (`FLEET_RUN_LOG_RETENTION_DAYS`, which can be shorter than a
  monthly budget window). `task_iterations` has no foreign key to `tasks`; `task_id`
  stays as provenance, and the row carries the attribution the readers group
  by — the task's `created_by`, `created_by_key_id` and `model` — copied from
  the task row by the insert that first writes the iteration
  (`db.AddTaskIteration`), so while the task row exists no caller of
  `AddTaskIteration` can leave it out; for a task already deleted, both
  production callers (the single-pass and the looped run in
  `internal/scheduledrun`) pass the runner's copy of it (below). The readers
  (`TaskUsage`, `TaskUsageByUserDay`, and through them the budgets, the CSV
  exports and the adoption report) read the iteration row alone and never join
  `tasks`. Unlike chat, nothing degrades to the empty bucket: user, key and
  model stay. The task's logs, transcripts and other content still go; the
  iteration row holds only meters, timestamps, a session id and an
  exit-condition label (`regex:matched`, `shell:exit_1`, …).
  `TestSpendRecordsOutliveTheirParents` and `TestNoCodeDeletesSpendRecords`
  (`internal/migrations`) fail if a foreign key on `task_iterations` or
  `turn_metrics` cascades (or sets NULL) on delete, if a database function
  deletes from either, or if Go code, a new migration, a script or a deploy
  manifest does (`DELETE FROM` one, or a `TRUNCATE` naming one; SQL assembled
  at run time from pieces is not caught by the source scan).
  `TestSpendRecordDeletePattern` pins what counts. Two kinds of work go
  through the guard as follows. Erasing personal data from these records
  rewrites the identifying column (`turn_metrics.user_email`,
  `task_iterations.created_by`) with an `UPDATE`, which the guard allows, and
  keeps the meters. Pruning spend old enough that no budget window or report
  range reaches it is a reviewed exception: an entry with its written reason
  in the test's allowlist (`spendRecordDeleteAllowedFiles` /
  `spendRecordDeleteAllowedFunctions`) and a line here saying what is pruned
  and when.

The two sources live in **separate stores** (schemas `chat` and `sched`, ADR-0098), so the merge happens in the
handler (`internal/sched/handlers/usage.go`), keyed on the bucket key, with
per-source subtotals (`task_cost_usd`/`chat_cost_usd`, `task_iterations`/
`chat_turns`) preserved so the report is honest about where each number came
from. The chat store reaches the orchestrator handler through a
`SetChatUsageProvider` seam wired in `cmd/fleet/main.go` (the two backends run
in one process); when the seam is nil the report covers tasks only and its
`sources` field says so.

### What a turn or run records

Both ledgers are fed from the run's one accounting state
(`agentcore.orchestrationState`): `Result.Usage` for a chat turn, the session
log's counters for a scheduled run.

- **Metering point.** The main loop (`roundState.stream`,
  `internal/agentcore/engine.go`) records each completion's usage from its
  finish part (`OnStreamFinish`) and meters it when the step closes
  (`OnStepFinish`), as before: the completion's own tool calls are checked
  against the cost/token ceilings as they stood before it, and the next
  step's budget guard sees it. What changed is the step fantasy abandons:
  when the run's context is cancelled while the step's tools run, fantasy
  returns `ctx.Err()` and discards the step without `OnStepFinish`. That
  completion used to be dropped from the cancelled turn's summary, cost chip
  and `turn_metrics` row, and from a stopped scheduled run's iteration; it is
  now metered when the round's stream returns. (In fantasy v0.45.5 the finish
  part is the stream's last part, so a step that fails after it fails only by
  cancellation and is never retried.) The forced final-summary recovery call
  (`internal/agent/interactive.go`), which runs no tools, meters at the
  finish part directly. Each finish part is metered exactly once.
- **Reasoning tokens** (migration 0226). Both ledgers have a nullable
  `reasoning_tokens` column: the hidden-thinking part of the row's
  `completion_tokens`, as the provider reported it. It is a subset, never add
  the two. NULL is a row from before 0226 (not measured); 0 is a provider that
  reported none, which includes the native Anthropic API. It is also on
  `turn.completed` / `turn.cancelled`, the `turn_summary` entry, the run log and
  `GET /admin/stats` (`total_reasoning_tokens`). The usage report and the
  Analytics page do not show it yet; to compare models, query it:

  ```sql
  SELECT model, count(*) AS turns, sum(reasoning_tokens) AS reasoning,
         round(100.0 * sum(reasoning_tokens) / nullif(sum(completion_tokens), 0), 1) AS pct_of_completion
    FROM chat.turn_metrics
   WHERE reasoning_tokens IS NOT NULL
   GROUP BY model ORDER BY reasoning DESC;
  ```

  `sched.task_iterations` answers the same query for scheduled runs.
- **Every `agentcore.Run` exit carries the usage and the serving model.**
  `Run` stamps `Result.Usage` on every return — completed, cancelled,
  failed, round-cap, and a panic its backstop contains (`stampRunUsage`,
  deferred so it runs after the backstop clears the result). Error returns
  used to come back as an empty `Result` when no tool had run. It stamps
  `Result.ModelSlug` from the model the engine was last driving, so a run
  that failed after a fallback swap inside the failing round names the
  fallback that served it, not the configured model.
  It also stamps `Result.ServedModel`, the route that produced the last
  step with usage reported, which moves to a fallback only once the
  fallback has answered (the task side files spend by it, above).
- **Chat: one row per turn.** `Manager.RunTurn`
  (`internal/agent/manager.go`) returns a usage-only `TurnResult`
  (`spentTurnResult`) alongside the error on every failure after the run
  started: a stream failure (`turn.model_required`), a guardrail block, and a
  completed or cancelled turn whose terminal history commit failed.
  `runTurnAsync` (`internal/httpapi/chat.go`) then records the turn
  exactly once (`recordTurnSpend`, behind a recorded flag): every completed
  or cancelled turn — a turn stopped before its first completion writes a
  zero-usage row, as it always did — and a failed turn with any billed
  usage. A failed turn with none writes no row. A finished (completed or
  cancelled) turn records inline where `RecordTurn` always ran, before the
  post-turn work (auto-title, memory indexing, escalation), so a crash
  there cannot lose the row and budget checks see it at once. A failed turn
  records from a defer registered right after `RunTurn` returns: after its
  terminal frame is emitted (a slow store never holds the error back) and
  before the buffer is sealed; the defer also covers a later panic. Before
  this, a failed turn returned
  `(nil, err)` and `runTurnAsync` returned before `RecordTurn` and
  `metrics.RecordTurnUsage`: a provider error at step 30 dropped the 29 paid
  steps from budgets and analytics, while the partial `turn_summary` in the
  transcript showed them. Webhook, patrol and approval-resume turns run
  through the same `runTurnAsync`.
- **No double counting.** One `recordTurnSpend` per turn; a retried turn is a
  new turn with its own run and its own accounting state, so it records only
  its own completions.
- **Not in these ledgers** (unchanged, documented in
  [AUX-MODEL-CALL-METERING.md](AUX-MODEL-CALL-METERING.md)): host-side calls
  around a turn or run — title suggestion, memory extraction, the escalation
  classifier, summarize-and-continue (its cost is stored on the summary
  entry), the end-of-run verifier and the loop exit verifier (those two in
  the run's `aux_usage` ledger), and the log-line-only aux calls.
- **Known gaps.** A turn or run cut off by a process crash or restart records
  nothing for its in-flight work (the usage lived in memory). A panic in the
  chat or scheduled driver code outside `agentcore.Run`'s backstop skips the
  row. A provider that bills a stream that fails before its finish part is
  not metered: no usage was reported.
- **Tests.** `internal/agentcore/spend_metering_test.go` (Stop mid-tool, in
  both modes, keeps the step's usage; a provider error after a paid round and
  a contained panic return the usage; a completed run meters each completion
  once; the completion that crosses a token ceiling still runs its tool call
  and the next step stops the run; a run that failed after a fallback swap
  names the fallback) and `internal/httpapi/turn_spend_test.go` (the real
  agent loop on the fake LLM: a failed turn, a turn whose history save failed
  and a Stop mid-tool each record one row with the billed usage; a completed
  turn records once, before its post-turn work finishes; a failed turn and
  its retry each record their own).

### The endpoint

`GET /admin/usage?group_by=&from=&to=` on the orchestrator API, documented in
`docs/openapi.yaml` (schemas `UsageReport` + `UsageBucket`, both bound in the
`cmd/fleet` route/schema parity tests).

- `group_by`: `user | key | project | model | day | week` (default `user`).
- `split`: `model`, with `group_by=day` or `week` and the JSON form only
  (anything else is a 400, as an unknown `group_by` is). Each time bucket then
  carries `models`: that day's or week's cost and prompt/completion tokens per
  model, task and chat spend together, and `totals.models` the same over the
  window; see "The Models & Cost model mix" below. Without it the report is
  unchanged.
- `from`/`to`: RFC 3339 or `YYYY-MM-DD`; default trailing 30 days; `to`
  exclusive; window clamped to 366 days (the SLA report's clamp-don't-error
  convention).
- Admin-only, but registered behind `AdminOrUserAuthMiddleware` with the gate
  enforced in-handler on `PermissionAdmin` — the `/sla-report` pattern (#458),
  because the browser tier can never send the admin `X-API-Key`, and the report
  is global across principals so a non-admin member gets 403.
- `chat_completion_tokens` (#2105 QA) is a bucket's chat completion tokens,
  beside the existing `chat_prompt_tokens`, so a bucket's tokens split
  between tasks and chat the way its cost does (`task_cost_usd` /
  `chat_cost_usd`): chat is `chat_prompt_tokens + chat_completion_tokens`,
  tasks the rest of `prompt_tokens + completion_tokens`. It is summed from the
  chat rows the report already reads (no new query, and history has it), is
  omitted when zero like `chat_prompt_tokens`, and is in `totals` too. The CSV
  carries neither chat token column, as before.
- The empty bucket key is meaningful, not an error: tasks have no project
  dimension, chat turns have no API-key dimension, some rows have no creator.
- `label` names a bucket whose key does not say who it is (#2105): the
  project's name (`group_by=project`) and the API key's name
  (`group_by=key`). A principal nothing has now is marked one of two ways,
  and "deleted" only where the data shows it existed
  (`internal/sched/handlers/principal_labels.go`):
  - `(deleted key)` with `principal_deleted: true` (`group_by=key`): the key
    store has no such `key_id` (deleting a key removes it from the store
    outright), and a metered `key_id` was a key, since it authenticated the
    task.
  - `(deleted account)` with `principal_deleted: true` (`group_by=user`): the
    account id a deleted account's task spend falls back to (a live
    account's bucket is its email, never an id, and a task's creator is
    an account), or an email the key store recorded an account
    deletion under (`deleted_emails` in `api_keys.json`, written by every
    account deletion before the database step, since #2230). Chat meters by
    email and keeps no account id, so that record is the only evidence that
    an address had an account.
  - `(no account)` with `principal_missing: true` (`group_by=user`): an email
    no account has, with no deletion recorded under it. It may never have
    had an account — a webhook trigger's `notify_user` can name any address,
    and its chats are metered under it — or have lost one before deletions
    were recorded. The mark says only what is known: no account has it.

  If the account list cannot be read, only the account-id fallback is
  marked. Two exceptions to "a task's creator is an account" read
  `(deleted account)` under an id no account has on this box although no
  account was deleted, and their tasks show a `(deleted account)` owner on
  Problem Chats & Friction: `fleet import` (docs/LEGACY-IMPORT.md) keeps a
  task's source owner id when that owner's account record was not imported
  (each record is imported on its own), so that owner never had an account
  here; and the identity merge leaves a losing duplicate username's tasks
  under its old id, a scheduler account the merge set aside rather than
  deleted (docs/IDENTITY.md, "their tasks no longer resolve"). The tab shows
  its own translation of the mark from the flags, never the English label. `key` stays the raw id: the tab shows
  `name · id`, and the CSV's `label` column carries the same label (the
  marks in English; no new column, since the label already tells the two
  apart). An account deleted with both task and chat spend in the window
  shows as two marked rows, its id and its email.

### The Spend & Budgets tab

The admin-only **Spend & Budgets** tab of the Analytics page
(`/analytics?tab=usage`, reached from **Analytics** in the account menu;
`web/src/app/orchestrator/UsagePanel.tsx`, rendered by
`web/src/app/analytics/page.tsx`). It calls `/api/orchestrator/admin/usage`,
the orchestrator router mounted behind the browser gateway (ADR-0109 §2,
ADR-0110). It
was first an Operations Center tab; `/orchestrator?tab=usage` still
redirects an admin here. Range
presets (7/30/90 days) + group-by + measure (cost / tokens / cache hit %)
controls, KPI tiles (total cost with the task/chat split, prompt/completion/
cached tokens, cache efficiency, work units), a bar chart for entity groupings (tail folded into “Other (n)”
past 11 bars; see "The entity bars" below) or a column time series for day/week, and a full table twin so
no value is gated behind the chart or hover. Built per the dataviz skill: one
validated hue per theme (`--usage-bar`; lightness band, chroma floor, ≥3:1
contrast checked with the palette validator for light AND dark) for the
columns and the Cache hit % bars, and two tones of that hue for the tasks and
chat parts of the entity bars (below), text in text tokens, hairline solid gridlines, refetches hold the previous render at
reduced opacity.

The time series is laid out on a continuous axis (`usageTimeAxis.ts`, which
the Models & Cost model mix shares): one slot per UTC day, or per Monday-started week as the
server's `date_trunc('week')` buckets it, from the slot holding `from` to the
one holding the last instant before the exclusive `to`. The API returns only
buckets with usage, so a day or week without any is an empty slot; drawn side
by side, six days spread over a month read as six days in a row (#2105).

The day/week charts here and the two Team Adoption trends are one component,
`TimeColumns.tsx`. It measures its own width (a `ResizeObserver`) and draws at
one viewBox unit per CSS pixel, so axis text is 11px at every width rather
than scaling with the chart (it was about 7px on a phone, inside a chart that
scrolled sideways, and over 20px on a wide screen). Gridline values sit in a
gutter left of the columns (`chartAxis.ts`; the adoption trends share one
gutter so their days line up), so none covers a column or is clipped at the
top. The x axis carries as many date labels as fit (#2105 QA: it had only the
first and last dates, so a column's day could not be read): `dateTicks` tries
spacings densest first (every day, every other day, then whole weeks on
Mondays up to a year; for weeks 1, 2, 3, 4, 6, 8 weeks, a quarter, half a year
and a year) and keeps the first whose labels, centered under their slots and
moved inward only to stay inside the chart, leave 8px between their width
budgets. Labels are the slot's date in the interface language (`Intl`, UTC), a
week by its Monday. Label widths are budgeted, not measured: a per-glyph table
of Nebula Sans advances at 11px, each class rounded up past both the font's
own advances and Chromium's whole-pixel ones (`estimateLabelWidth`), so a
label never draws wider than its budget; `chartAxis.test.ts` pins the widest
labels each language draws. The mocked e2e specs `usage-chart-axis.spec.ts`
and `date-chart-ticks.spec.ts` check the rendered labels in en, es and pt; the
second at 390, 768, 1280 and 1920px, for 30 and 90 days by day and by week,
and both Adoption trends; `model-mix-chart.spec.ts` checks the model mix's
labels at 390, 768 and 1280px.

Each slot shows its details in a Flag tooltip (`@flag/tooltip`, Radix,
collision-padded so it stays in the viewport): the date in full (a week as its
range, clipped to the report window), then cost with its task/chat split,
tokens with the prompt/completion split, cache hit % (**—** where the slot had
no chat prompt tokens, as in the table), task iterations and chat turns; on
Adoption the day's tokens and active users (people only, as the totals count);
a slot with nothing recorded says **No usage**. The pointer is mapped to the
slot under it across the slot's whole band and the chart's height, however
thin its column. The latest of a mouse moving onto or clicking a slot, a tap
and keyboard focus decides which slot shows. Mouse hover shows it, and the
pointer can move onto the tooltip without closing it. A tap keeps it until a
tap elsewhere or a scroll; a sideways drag moves along the slots, and
`touch-action: pan-y pinch-zoom` keeps vertical scrolling and pinch zoom.
`Esc` or another chart's tooltip closes the details; a scroll closes hover
or tap details but not those of a focused slot (focusing a slot can scroll
the page). Closed details stay closed until the mouse moves to another slot
or clicks a slot, a slot is tapped, or a key moves the focus. For the
keyboard and screen readers the chart is a horizontal listbox (the APG
pattern with a roving `tabindex`): one transparent option per slot, its
accessible name the same details; one tab stop, the left and right arrow
keys, `Home` and `End` move, `Esc` hides the tooltip, and `Tab` leaves the
chart, so 90 slots never mean 90 tab stops. Picking a slot only shows its
details. Only one chart shows details at a time. The tooltip only repeats
what the table (Spend & Budgets) or the slot's accessible name already
carries; the Adoption trends have no table, so there the slots' names are the
text alternative.

#### The entity bars

Grouped by user, API key, project or model, the chart is `UsageBars.tsx`
(#2105 QA), with its arithmetic in `usageBars.ts`. Bars are sorted largest
first; past 11 the tail folds into one **Other (n)** bar, n the rows it
holds. The rows are HTML in one CSS grid whose rows share its columns
(`subgrid`), so every bar starts at the same x and its length is on one
scale (each row was its own grid before, so the value's width moved the
bar's start and end). Under 480px a row's name and value share a line and
the bar takes the chart's whole width beneath them.

- **Tasks and chat.** On cost and tokens each bar is two stacked parts,
  tasks then chat: `task_cost_usd` / `chat_cost_usd`, or the chat tokens
  (`chat_prompt_tokens + chat_completion_tokens`) against the rest. The two
  parts are two tones of the bar's hue, `--usage-split-task` and
  `--usage-split-chat` in `globals.css`, with a 2px surface gap between them
  and a 4px rounded data end. Tasks take the tone farther from the surface
  in both themes. The hue is the deployment's (the mix of `--color-primary`
  and `--color-accent` that `--usage-bar` starts from), but the lightness is
  fixed: each tone is an OKLCH relative colour, `oklch(from <hue> L
  min(c, cap) h / 1)`, with its own lightness and chroma cap per theme, and
  opaque even when a bundle's colour is translucent, because a mix toward
  white or black cannot promise 3:1 for every brand (a yellow brand's chat
  tone measured about 1.4:1 that way). `usageSplitContrast.test.ts`
  measures each tone against both ends of the panel's gradient and against
  the other, in both themes, for fleet's palette and for every hue in a sweep
  (every 3°, at several chromas and lightnesses, plus yellow, translucent
  yellow, teal, navy, orange, green, grey, black and white brands), and
  checks that each tone is opaque and stays inside sRGB, where browsers agree
  on the colour. Fleet's own palette measures at least 3.31:1 dark and
  3.39:1 light; the worst hue in the sweep 3.15:1 dark and 3.32:1 light.
  The relative tones sit in an `@supports` block whose test is that exact
  form with a `color-mix()` origin, as theirs is; a browser without it keeps
  hex fallbacks equal to fleet's own tones (the test pins that they match),
  so its bars are fleet's colours rather than the brand's.
  The mocked e2e checks that Chromium paints the tones the test computes,
  for fleet's palette and a yellow brand. They stay in `--usage-bar`'s hue
  rather than taking two of the model mix's categorical `--chart-series-*`:
  those name series such as models, and tasks and chat are parts of one
  row's total. The bar whose details are showing is marked with a 1px ring
  in the muted text colour (at least 3:1 on the panel; the border tokens are
  about 2:1), not a tint, so its tones and its muted share keep their
  contrast (the test pins that the active row sets no background). A text legend above the bars
  shows the tones' keys (**Tasks**, **Chat**), and the listbox is described
  by a whole sentence beside them ("Each bar is split into tasks and
  chat"), so the split is never colour alone. In forced colours the parts
  are drawn in system colours, tasks solid (`CanvasText`) and chat outlined
  (`Canvas` with a `CanvasText` edge), and the active row is a `Highlight`
  ring. Cache hit % is a rate: one tone, no legend.
- **Share.** The value at a bar's end is the row's total, followed by its
  share of the range's total for the measure (`12.40 credits · 38%`), rounded
  to a whole percent, `<1%` for a sliver that is not nothing and `>99%` for
  one short of everything. A rate has no share, and neither does a measure
  whose total is nothing.
- **Details.** Only what the table does not show, in the same Flag tooltip
  as the columns, and in each bar's accessible name: the bar's tasks and
  chat parts as shares of it; its **Change** against the period of the
  same length just before the report's window (in percent, in percentage
  points on cache hit %, **▲ from zero** on cost and tokens when the same
  rows had nothing then, and `—` on cache hit %, where a rate with no usage
  behind it was not 0%);
  its **Rank** among the groups with something on the measure (on cache hit
  %, among the groups with cache figures) and, from the second bar on, the
  share of the total the bars up to it make together; and its efficiency
  beside the same figure across the rows that have one: **Cost per work
  unit** (task iterations plus chat turns) for a user, key or project,
  **Cost per 1M tokens** for a model. Usage with no price (no cost, or no
  units or tokens to divide by) has no figure and does not count in the
  comparison, which would otherwise pull it down. A figure with no basis is
  left out rather than shown as 0: no change for a row with nothing on the
  measure now and nothing then (one that had something then and nothing now
  is down 100%), no rank for a row with nothing (they would tie), and no
  efficiency without priced spend. Other's details say how many groups it
  holds (**Groups**) and their ranks, and compare them together; its
  efficiency, too, is over the folded groups that have one.
- **The previous period** is a second `GET /admin/usage` the panel makes
  once a report with bars is in: the same `group_by`, `from` set back by the
  window's length and `to` at the report's `from`, both taken from the
  report the server returned. Rows are matched on the bucket key; spend
  under a key that has none now changes no bar. Each answer is tagged with
  the window it was asked for, so an answer or a failure for an earlier
  range never shows for the current one, and a report for another window
  than the one asked for is not compared. While that report is in flight
  the change reads `…`, and if it fails, or recorded nothing at all, the
  details say so instead of a figure. The days named ("the previous 30
  days") are the window's whole days: **Last 30 days** asks from midnight
  UTC thirty days ago until now. Day and week reports make no second
  request.
- **Interaction.** The bars are a vertical listbox and use the columns'
  interaction unchanged: `chartTips.tsx` is the state machine
  `TimeColumns.tsx` had (hover, a tap kept until a tap elsewhere or a
  scroll, `Esc`, one chart's details at a time, closed details staying
  closed until the pointer moves to another slot), moved out of it so both
  charts use one copy; `TimeColumns.test.tsx` passes unchanged against it.
  The two differ only in how a pointer maps to a slot (a column's band
  across, a bar's row and half the gap to each neighbour down) and in which
  arrow keys move (left/right, up/down). The details point at the bar's end
  from above its whole row, so they never cover the bar, its name or its
  value, and they start at the row's top edge (`sideOffset` 0; the columns
  keep Flag's 6px), so the mouse can go from a bar onto its details
  without crossing another bar. Only the bars count as the chart: a tap on
  the legend is a tap outside and closes the details. The mocked e2e spec `usage-bars.spec.ts` checks the layout in en,
  es and pt at 390, 768 and 1280px with a long name and large values, hover,
  tap (the legend included), the mouse moving onto the details, the
  keyboard, and axe in both themes with the details open.

### The Models & Cost model mix

Requested during the #2105 QA round: Models & Cost said which models the
range's spend went to, but not when, so "the spike on Dec 3 was all Opus" or
"the included-model share fell after the default model changed" could not be
read off it. **Model mix over time** sits above the table
(`web/src/app/analytics/ModelMixChart.tsx`, the stacking rules in
`modelMix.ts`): one stacked column per day of the tab's range, per week (a
Monday, the range clipped to the window, as on Spend & Budgets) over 90 days.

**Server.** `GET /admin/usage?group_by=day|week&split=model` reads the same
two sources as every other grouping, task iterations and chat turns, grouped
by time bucket and model in one query each
(`TaskUsageSplit` in `internal/sched/db/usage.go`, `UsageSummarySplit` in
`internal/store/usage.go`). Both take their bucket and model SQL from the
fixed expression maps `group_by` already uses, so the day/week boundaries
(UTC `date_trunc`) and the model attribution (a run's model, the chat's model
when the turn ran, `""` for model-less task iterations, default-model turns
and turns of chats deleted before 0221) are those of `group_by=day|week` and `group_by=model`;
the request's values only pick a map entry and never reach the SQL. The
handler builds the time buckets from the split rows themselves
(`writeUsageSplit`), so a bucket's tokens, iterations and turns are the sum of
its models' by construction, and the window's per-model totals match
`group_by=model`. Cost follows the two reports it comes from: a bucket's cost
is the recorded cost, as on `group_by=day|week`, and so is each model's part,
as on `group_by=model`, so the parts' costs add up to the bucket's. A part's `unpriced` flag is the
server's view: tokens with no recorded cost on a model the server's pricing
does not rate at $0 (`agentcore.IsZeroRatedModel`). The table's tiers are
decided in the browser (`modelTiers.ts`: pinned free models, the `:free`
suffix, a cost over the window, and, when any pinned model is free, an
`openrouter/` model with no cost counted as included) and can differ from it
either way (a $0 `openrouter/` model is often included in the table and
`unpriced` on the server), so the
chart takes each model's tier from the table and reads the flag only to say
that a billed model's tokens on one day recorded no price.
`cmd/fleet/usage_model_split_test.go` checks, on real Postgres with both
stores, that the split's buckets and totals equal the plain `day`, `week` and
`model` reports, across a Sunday-to-Monday boundary and with a deleted chat.

**What a column stacks.** Tokens: the window's five models with the most
tokens among those with a price (included or billed), then **Other** for the
rest of them, then **No price data** (hatched) for the models the table marks
so. Cost (credits): the five billed models that cost the most, then
**Other**; included models count 0 credits, as in the table, and models with
no price data are left out, with the report's pricing note under the chart.
A model's tier and its name (a pinned model's label, the deleted-chats row)
are the table's (`modelTiers.ts`, moved out of `page.tsx`), read off the
window's totals. The **Measure** choice is kept with the tab's other choices
while the page is open (`usePageMemory`). The details of a column list its
segments in stack order, each with its value, share of the column and the
other measure, then the total; an empty column says **No usage**, and a
column with usage but nothing to stack in the measure (on Cost, a day of
included models only) says so under its total: **No billed model spent
credits** (on Tokens, **No tokens were recorded**).

**A report without the split.** The browser reaches the report through the
gateway, which forwards only the query parameters it lists for the route
(`orchQueryPolicy` in `internal/webui/orchestrator_mount.go`). The list once
left out `split`, so the browser got the plain day report and the chart said
no tokens were recorded over a range the table showed millions for. The
gateway forwards it now, and tests in `cmd/fleet` hold the list to the route's
contract (docs/HTTP-CONTRACTS.md). A report whose days have usage but no split
(`split` is not `model`) shows **Could not load model usage: the report is
not split by model.** rather than an empty chart.

**Colour.** A model keeps its colour on every day and across the measure
switch ("colour follows the entity"): one plan per window gives every model
with a segment in either measure a position, and the position is its colour
slot. The positions run: the tokens top five not in the cost top five, the
models in both, then the cost top five not in the tokens top five, so each
measure's models are consecutive slots and a full stack's neighbouring fills
are neighbouring palette slots, the pairs the palette is validated on. Past
eight positions (the two top fives sharing at most one model) the slots wrap,
and five consecutive slots still never repeat. **Other** is a neutral grey,
lighter than every series in the dark theme and darker in the light one, so
it stays apart from whichever model it sits on (normal vision ΔE ≥ 17.5, CVD
≥ 8.8 against all eight); **No price data** is a 45° hatch, so it differs
from Other by texture, not by tone alone. A legend above the chart names
every colour in stack order; each tooltip row has its key beside the name.

A day without one of the top five models stacks the models below and above
it side by side, and those are two or more palette slots apart. Some such
pairs are hard to tell apart by colour alone (orange next to yellow is a ΔE
of about 10 for normal vision and under 4 under colour-vision deficiency).
No eight-hue palette passes the checks on every pair, so identity there does
not rest on colour: the 2px gap parts the two segments, and a column's
details and accessible name list its segments by name in stack order.

**The palette.** Flag ships `--chart-1..5`, but they are brand hues that fail
the dataviz checks (chroma floor, lightness band), and Flag has no
categorical palette. So `globals.css` declares `--chart-series-1..8`: the
dataviz skill's validated eight hues in its fixed order, with five stepped a
shade deeper in the light theme to keep 3:1 on white. Both themes were run
through the skill's `validate_palette.js` against both ends of the panel
surface, adjacent pairs and slot 8 back to slot 1 included (CVD delta E
>= 9.4, normal vision >= 17.6); `chartPalette.test.ts` pins the 3:1
contrast of every slot, **Other** and the hatch against the panel in both
themes. Under `forced-colors` the segments and keys keep
their colours, and the 2px gaps still part the segments.

**The chart.** `TimeColumns` gained an optional `segments` prop: a slot with
segments draws them bottom first, scaled to its column, with a 2px surface
gap between fills and only the top one rounded; a slot without draws the
single column as before, so Spend & Budgets' and Team Adoption's columns are
unchanged. Their tooltips share one change: a row's value keeps its width and
a long name wraps (`.chart-tip-figure`), which a model slug needed on a phone
and their short labels never show.
The date labels, hover/tap/keyboard details (one tooltip at a time), phone
layout and `touch-action` are therefore the same as theirs. Screen readers
get the listbox's name (measure, unit, first and last day, how many have
usage) and a description of what a column stacks (`aria-describedby`), and
each column's name lists its segments in the tooltip's order.

## Honest scope

- **Dollar coverage depends on pricing configuration (#289).** Native-provider
  runs accrue `$0` cost unless a pricing override is configured. The endpoint
  therefore always returns token totals alongside dollars, every response
  carries a `note` saying exactly this, and the panel renders it verbatim and
  keeps token KPIs beside the cost KPI.
- **Cross-source principal identity is the account's email key.** Task
  usage is keyed by the creator account's email (`core.users`, stored
  trimmed and lower-cased); chat usage by the email the chat's turns were
  recorded under. A `group_by=user` row is summed under the account's key
  (`models.UsageBucketKey`, the same key `core.users` is stored under), so
  one person whose email a meter holds in other capitals is one row. fleet
  stores the chat side in that form too: a webhook trigger's `notify_user`
  is keyed on the way in, and the store keys the owner of every new chat and
  every spend row whatever form a caller passes. Before that, a trigger
  whose bundle wrote `Alice@Example.com` started a chat of a second owner no
  account reached — missing from alice@example.com's chat list, a second row
  here, outside her user budgets. Migration 0218 rewrote what was stored:
  every spend row whose email is printable ASCII, and every such chat whose
  account already existed when the chat was created, with the rows in it
  that name its owner (schedules, queued messages, approval cards,
  auto-submit countdowns, memories, tool-call log, struggle events). A chat
  older than every account with its email keeps its form, so a later account
  under a deleted one's email does not receive the deleted account's chats
  (#563). The cost: a trigger's chats from before the person's account
  existed (before an administrator added them or Auth granted them Fleet,
  say) stay out of their chat list when the bundle wrote the address in
  other capitals, while a lower-case trigger's are in it. (An imported
  account keeps the creation time it was imported with.) A value holding a
  character other than printable ASCII keeps its form too, because
  Postgres's `lower()` and Go's do not agree on every letter. Spend left in
  another form is summed under the account's key by this report, by user
  budgets and by Team Adoption; the per-user admin stats (`/admin/stats`)
  and `fleet cache-stats` show it under the form it was stored in. A chat
  left in its form records its new turns under the account's key, so
  `/admin/stats` shows that chat's count and its new spend on two rows.
  User budgets are not rewritten (see Part 2).
- **Dimensional coverage is asymmetric and shown as such**: `group_by=project`
  puts all task spend under the empty key (tasks have no project);
  `group_by=key` puts all chat spend under the empty key (chat has no API-key
  dimension); `cached_tokens` is chat-only (`task_iterations` does not persist
  a cached-token count; a run's own session log does). A row, a day/week
  bucket or a window with no chat prompt tokens therefore has no cache data
  in this report, so the panel shows `—` in its cache cells, its Cache hit %
  bar and the **Cache efficiency** tile instead of a `0` / `0.0%` that reads
  as a measured miss (#2105 QA), with a tooltip and a note under the table
  saying why. A day/week column chart draws no column for such a bucket, the
  same as for a measured 0% or a day without usage; the table row below it
  shows the `—`. **Models & Cost**
  does the same for a model's **Cache Hit %** and the month's **Prompt Cache
  Hit Rate**. `web/src/app/orchestrator/usageCache.tsx` holds the one check,
  `bucketHasCacheData` (an absent `chat_prompt_tokens` is 0: the server omits
  it when zero). The JSON report and the CSV keep the numeric zeros.
- **The bars' two tones are measured on fleet's own surfaces.** The tones
  follow a bundle's primary and accent, and the test sweeps every hue, but
  the panel they are measured against is fleet's: a bundle that also
  repaints the background or surfaces is not re-measured. A browser without
  relative colours shows fleet's tones whatever the brand. The legend and the
  details carry the split in words either way.
- **The previous period is the same length to the second, not the same
  days.** A range runs from midnight UTC until now, so the period before it
  starts part-way through a day: on Dec 15 at 14:00, **Last 7 days** is
  Dec 8 00:00 to now and is compared with Nov 30 10:00 to Dec 8
  00:00. The details name it by whole days ("the previous 7 days").
- **Attribution is the task's at the time the iteration was first written.**
  An admin owner reassignment (`PUT /tasks/{id}/owner`, `fleet sched task
  set-owner`, with `--lineage` for unowned history) moves the reassigned
  rows' recorded spend with them, as it did when the readers joined `tasks`;
  occurrences it leaves alone keep their owner's spend. An iteration first
  written while a reassignment is in flight waits for it and records the new
  owner (the insert reads the task row `FOR SHARE`). Other edits — a model
  change on a task that has already run, `fleet import --overwrite` restoring
  a different creator onto a row — leave spend already recorded where it is,
  with the model and creator it ran under. A reassignment counts by when the
  spend was incurred, not when it moved: reassigning a task that ran inside
  the current window puts that spend in the new owner's current budget
  window. The top tasks list labels each task with the same attribution (the
  latest iteration's owner and model).
- **Account deletion is keyed differently on the two sides.** Chat spend is
  keyed by email, so an account deleted and re-created under the same email
  counts the deleted account's chat spend in its window (and the email's row
  is no longer marked). Task spend is keyed by account id (shown under
  that id, marked `(deleted account)`, once the account is gone), so a
  re-created account, with its new id, does not count the deleted one's task
  spend.
- **A task deleted while its last run is still finishing** keeps that run's
  attribution. Stop marks a task `cancelled` at once while the run tears
  down, and deleting refuses only a leased or running task, so a task can be
  stopped and deleted before its last run has recorded its iteration. The
  iteration then finds no task row and takes the runner's copy of the task's
  creator, key and model (carried on `models.TaskIteration`; a task row that
  is still there always wins), so the spend counts for them. The same holds
  for a run whose task is deleted as it is claimed.
- **The legacy importer keeps task ids** (`fleet import`, docs/LEGACY-IMPORT.md).
  Re-importing a task that was deleted brings back the same id, and its old
  iterations — never deleted — attach to it again: they show in its iteration
  list and in the top tasks list, under the attribution they were recorded
  with.
- **Rolling 0210 back** restores the cascading key as `NOT VALID`: the
  iterations of tasks deleted in between stay in the table, but the previous
  release joins `tasks` and does not count them, and their attribution is not
  recovered if 0210 is applied again.
- **The top tasks list on the Analytics page lists tasks that still exist**
  (each row links to the task), like its top conversations list; a deleted
  task's spend is in the usage report and the budgets, not in that list. A
  task whose owner's account was deleted has no owner email to show: the
  row carries `owner_deleted` and reads **(deleted account)**, not
  **(unattributed)**, which is a task with no account at all (created with
  an API key) (#2105). The top conversations list needs no such mark: a
  deleted account's chats are deleted with it, and an address with no
  account (a webhook trigger's chat) is shown as its email. The user signals
  table on the same tab (and **Settings → Admin**, which reads the same
  `/api/admin/stats` users) is not marked either: it groups `turn_metrics`
  by email, which outlives an account's deletion, so a deleted account's or
  a webhook address's chats show there under the plain email.
- **Iteration rows are never pruned**, like `turn_metrics`: both tables grow
  with all history (a few small rows per run or turn).
- **Indexes for the window scans.** Migration 0210 adds
  `idx_task_iterations_started_at`: every report and every budget check on
  task create aggregates a `started_at` window of a table that now keeps all
  history, and the index keeps that a range scan (on 200,000 seeded rows, a
  day window read 216 rows in 0.1 ms and a month 8,927 rows in under 2 ms,
  both by index). The attribution columns are grouped by, not filtered on, so
  they carry no index. No index was added for `turn_metrics.completed_at`:
  `turn_metrics` has `(user_email, completed_at)`, and at the platform's
  stated scale (10–20 users on one box) its aggregations return in
  milliseconds. Revisit if it grows past that envelope.

## Deviations from the issue

- The issue sketched the endpoint under the bare admin-API-key middleware
  family (`/admin/stats`-style). It ships behind `AdminOrUserAuthMiddleware` +
  in-handler `PermissionAdmin` instead, because the issue also requires the
  dashboard to render it (today the Analytics page) and the browser tier cannot present
  an admin API key (#458 precedent). Both the admin key and an admin-role
  session are accepted; the gate is not weaker, just reachable.

## CSV export

`GET /admin/usage?format=csv` returns the current report as a `text/csv`
attachment named for its window, `fleet-usage-<group_by>-<first>-<last>.csv`
(the first and last UTC day the report covers, `YYYYMMDD`; `to` is
exclusive, so a midnight `to` ends on the day before): one row per bucket with
the group key and its `label`, cost columns, and token/iteration/turn counts,
plus a trailing `TOTAL` row. Same admin gate + `group_by`/`from`/`to` params as the JSON form
(`?format=json` is the default). The Spend & Budgets tab has a
**Download CSV** button that hits it with the panel's current filters.

## Deferred (deliberately, part 1)

- Chat-side per-model attribution finer than one model per turn: since 0221
  a turn records the model its chat was set to when it ran, or the model it
  finished on when it fell back to another one; a turn that fell back part
  way is filed whole under the model it finished on. Default-model turns
  stay under the empty key (the deployment default's real slug is not
  recorded, so its rows match the chat's stored form). Rows from before 0221
  carry the chat's model at the upgrade, so a chat switched before then
  still has its older turns under its later model; nothing records which
  model those turns really ran on.
- Task-side per-model attribution finer than one model per run: a run whose
  billed steps were split between models is filed whole under the model of
  its last billed step. Iterations recorded before F-209 keep the task's
  model even when their run fell back; nothing recorded which model served
  them.
- The chat side still decides a fallback from `Result.ModelSlug` and records
  the bare slug: a patrol fallback promoted but failed before answering
  takes the turn's spend, and a same-slug failover to another provider stays
  under the chat's model. Moving it onto `ServedModel` and
  `RouteSlug`, as the task side does, is left for a follow-up.
- `split=model` for the CSV export, and splits by anything but model or of
  anything but day and week: the model mix needs only this one, and a CSV
  with one row per bucket and model is a different file shape.
- More than five models of their own per measure: the rest fold into
  **Other**, whose figures each column's details give; the table below lists
  every model.
- The categorical palette belongs in Flag: `--chart-series-1..8` and the
  Other grey are declared in fleet's `globals.css` until Flag ships a
  validated chart palette, and should be upstreamed there.

---

# Part 2 — per-principal rolling budgets with alerts

> A budget now also says what its hard limit stops: new tasks only, as this
> part describes, or everything the person starts, chats, patrols and recurring
> runs included. [BUDGETS.md](BUDGETS.md) is about that choice.

## What shipped

### The budget model (one table, all scopes)

A budget is `{scope: user|key, principal_id, window: day|week|month,
soft_usd?, hard_usd?, soft_tokens?, hard_tokens?}` — persisted in a single new
sched-DB table `budgets` (migration 052), unique on `(scope, principal_id,
window)`. All bounds are optional individually; at least one is required, and
soft may not exceed hard per measure.

**Persistence choice, recorded honestly:** the issue offered "a small table
(sched migration) or fields on the scoped API key (like `MaxPriority`, #190) —
pick per scope". One table covers **user and key** (and could hold a future
project scope), including `key`, because a budget must be computed from the
part-1 usage read model (the persisted `task_iterations` + `turn_metrics`
metering) and must support week windows, token bounds, and soft alerts
uniformly across scopes.

The API key's own per-key caps (`max_cost_per_day_usd` /
`max_cost_per_month_usd`) were the predecessor and are **removed**. They were
a second accounting path — a counter on the key's JSON row — and nothing in
the unified runtime ever incremented it: the moc-era task-completion callback
that fed it did not survive the in-process runner, so the cap could never
fire and `GET /keys/{id}/spending` reported `$0.00` forever. A budget with
`scope: key` is the replacement, and it is strictly better: it reads real
metering, adds week windows, token bounds, and soft alerts, and covers chat
turns as well as tasks.

```sh
# was: POST /keys {"name":"ci","max_cost_per_day_usd":50}   → now 400
curl -X POST "$FLEET/admin/budgets" -H "X-API-Key: $ADMIN_KEY" \
  -d '{"scope":"key","principal_id":"<key_id>","window":"day","hard_usd":50}'
```

- Window boundaries are UTC calendar windows (day = UTC day; week = Monday
  00:00 UTC, matching `date_trunc('week')` in the part-1 queries; month = UTC
  calendar month), so enforcement and the usage report agree.
- Spend is **never accumulated on the budget row**. Every check recomputes the
  principal's current-window spend from the part-1 aggregations
  (`Storage.TaskUsage` + the chat `turn_metrics` seam, read for one principal
  by index: `PrincipalTaskSpend`, `PrincipalChatSpend`) — no second accounting
  path exists to drift. Both meters outlive what they describe, so deleting a
  task or a chat, or a retention sweep, never lowers a principal's window
  spend (part 1, "Task usage survives task deletion"). Budget principals are
  the part-1 bucket keys: the account's email (user) and the API key id
  (key); there is no project scope (see the honest scope below).

### Enforcement — one gate, every create path

`internal/sched/budget.Enforcer.CheckCreate` is the single shared gate for
creating tasks (work that starts otherwise asks the same Enforcer,
[BUDGETS.md](BUDGETS.md)), mirroring the `priorityCapError` shared-helper discipline:

| Create path | Where the gate runs | Principals |
|---|---|---|
| `POST /tasks` | `handlers.budgetCapError` | user (session cookie) or key |
| `POST /tasks/batch` | same helper, once per request (the budget bounds the principal, not a task) | user or key |
| chat `schedule_task` (approval seam) | `taskSchedulerProvider` in `cmd/fleet`, before `EnqueueTaskAs` | user = the approving chat user's email (`TaskScheduleRequest.RequestedBy`) |
| `POST /tasks/{id}/rerun` and `/clone` (added after part 2) | `createTaskGovernedFrom`, the same helper | user or key |
| A2A `POST /a2a` (added after part 2) | `createTaskGoverned`, the same helper | user or key |
| `POST /tasks/import` (added after part 2) | same helper, once per import, only when the import creates at least one task: skipped on `dry_run` and on an import that only replaces or skips | user or key |

- **Hard bound reached** → the create is refused with **402 Payment Required**
  plus `Retry-After` at the window rollover (the chat path surfaces the same
  error as the schedule_task failure text). Distinct from the 429 the per-key
  rate limiter uses.
- **Soft bound reached** → **exactly one** notify alert fires per window
  crossing; it is checked before the hard bound, so it also fires on a create
  the hard bound then refuses, and a create under the hard bound is admitted, through the SAME `internal/notify` pipeline
  task-completion notifications use (email/webhook, plus Web Push routed to
  the user for user-scope budgets). The crossing marker
  (`budgets.soft_alert_window_start`) is claimed with a conditional UPDATE
  **before** delivery, so concurrent creates race to one alert and a restart
  cannot re-alert. Editing a budget resets the marker (re-arms the alert).
- **Tokens as well as dollars** (#289 honest scope): native-provider runs
  accrue $0 without a pricing override, so budgets bound prompt+completion
  tokens too — a token hard bound refuses even at $0 spend.
- **Fail-safe composition with the live global ceilings (#286)**: at every
  check the effective hard bounds are `min(budget, FLEET_MAX_COST_USD /
  FLEET_MAX_TOTAL_TOKENS)` read through the live hot-reload accessors, so a
  budget row can never be more permissive than the box-wide ceiling and a
  reload is honored on the very next create. Soft bounds are not clamped (they
  only time an alert). The per-run enforcement inside `agentcore` is untouched
  — this gate is purely additive; nil/absent budget is byte-for-byte today's
  behavior (one indexed SELECT, no aggregation, nothing refused).
- An unverifiable budget (aggregation/DB error) **fails closed**: the create
  path returns 500 rather than admitting work unchecked.

### Admin surface

- `GET /admin/budgets` — every budget with its live evaluation (current window
  `[start, end)`, spend in both measures, the effective clamped hard bounds,
  whether this window's soft alert fired), and `principal_label`: a key
  budget's key name (a revoked key keeps its name) or, when the key store
  has no such key or no account has a user budget's email, a mark (#2105). A budget's principal was typed in, not metered, so it is
  `(deleted key)` / `(deleted account)` with `principal_deleted: true` only
  on evidence that it existed: the key store recorded the deletion
  (`deleted_keys`, written by every key deletion since the #2105 QA round;
  `deleted_emails`, since #2230), or, for a key, a task or task iteration
  names the `key_id` as its creating key (the usage report's evidence, so a
  key deleted before `deleted_keys` was kept reads the same in both tables
  once it has run a task). Otherwise it is `(no such key)` / `(no account)`
  with `principal_missing: true`: a budget saved before principals were
  checked on save may name one that never existed, and a key deleted before
  `deleted_keys` was kept, that never created a task, reads `(no such key)`
  too (the key store's `audit_log.jsonl` lists such deletions, but the
  report does not read it). A user budget is matched as saved (#2357), so
  one saved under a live account's email in other capitals (saved before
  principals were checked on save, or a duplicate the identity merge left
  under its old form) binds to no account and reads `(no account)` as well, not as that account's. A
  live account's budget has none (its email is the principal); the tab
  shows `name · id` like the usage table.
- `POST /admin/budgets` — upsert on `(scope, principal_id, window)`. The
  principal must be one a budget can bind to: a user budget names an
  existing account by email (matched case-insensitively and saved as the
  account's own email; a disabled account is accepted, since it can be
  re-enabled), a key budget an existing `key_id` that can create tasks — not
  revoked or expired (revocation is final) and holding `create_task`
  (readonly, webhook and chat-only `user` keys never reach a create path).
  Anything else is a 400 that names the principal and the reason, and
  nothing is saved — such a budget can never match a create, so it used to
  list as `ok` while bounding nothing (#2105). `fleet sched budget create`
  runs the same check, against the key store `fleet sched apikey` uses: an
  unknown principal exits 2, an unusable key 1, and an empty key store (the
  CLI run off the box, or with `FLEET_DATA_DIR` unset away from the unit) is
  reported as such rather than as an unknown key. Budgets saved before the
  check are not re-validated: one whose account or key no longer exists, or
  a user budget saved with a mixed-case email, still lists and can be
  deleted. One whose `principal_id` never named a key or an account email,
  or names a live account's email in another form, gets the missing mark,
  `(no such key)` or `(no account)`, not the deleted one (see
  `principal_label` above).
- `DELETE /admin/budgets/{budget_id}`.
- All documented in `docs/openapi.yaml` (schemas `Budget`, `BudgetCreate`,
  `BudgetStatus`; bound in the route/schema parity tests), registered like
  `/admin/usage` behind `AdminOrUserAuthMiddleware` with the admin gate
  enforced in-handler (#458).
- The Spend & Budgets tab lists budgets under the usage report
  (spend, bounds with the clamp made visible, and an ok/alerted/exhausted
  status) and now creates / deletes them in place. `fleet sched budget
  list|create|delete` is the CLI twin.

## Honest scope (part 2)

- **There is no `scope=project`.** Tasks carry no project dimension and no
  task-create path resolves one, so a project budget could only ever be
  recorded and never enforced — the reserved scope was removed rather than
  left implying a feature that cannot work (#1078). Leftover `project` rows
  still list but get no special reporting path (their spend reads as zero). A
  project budget waits until tasks actually have a project dimension.
- **Admin-key submissions are not budget-gated.** The admin API key carries
  neither a user nor a scoped key — it is the box operator, whose bound is the
  global ceiling. The in-process spawn paths (`create_task` from a running
  task, webhook/email trigger spawns, a recurring task's next occurrence) are
  gated only by a budget that stops everything ([BUDGETS.md](BUDGETS.md)).
- **A key budget counts task spend only.** Chat turns have no API-key
  dimension (they all fall in the empty `key` bucket), so a key budget's
  spend is the tasks created with that key; a user budget counts both chat
  and task spend.
- **User identity is the account's email key, as the part-1 buckets are
  summed**: the task meter groups by the creator's account email, the chat
  meter by the chat email, and a user row of either is summed under the
  account's key (`models.UsageBucketKey`), so one budget bounds both meters
  whatever capitals a meter holds the email in. The create's user is keyed
  the same way before its budgets are looked up — a `schedule_task` from a
  chat a webhook trigger started names the trigger's `notify_user` — and the
  budget's principal is matched exactly as saved (the account's email, since
  `POST /admin/budgets` resolves it). Budgets saved in another form are not
  rewritten: one from before that check, or a losing duplicate the identity
  merge left under its old username on purpose (`docs/IDENTITY.md`, "The
  merge"). Such a budget bounds nothing, shows no spend and is marked on
  the tab (`(no account)`, or `(deleted account)` when no account has its
  address now and a deletion is recorded under it; `principal_label`
  above): before the
  meters were summed under the account's key it counted the chat spend
  stored under its exact form (a webhook trigger's, written as the bundle
  wrote it), which is now the account's. Tasks scheduled *from chat* are created as
  the approving user's account (`created_by`: since #980 when that person also
  had an Operations Center user, and since #2049 M4 for every enabled
  account) and carry the `source-chat` tag, so their run cost accrues to that
  user's bucket and budget like any other task; a requester with no enabled
  account falls through to the unattributed bucket. (Before #980 every
  chat-scheduled task was unattributed.)
- **A budget for new tasks only is enforced at task-create, not run-start.** A
  task admitted under the window's remaining budget may still run (and cost) after the window rolls
  over or the budget is exhausted by concurrent work; the per-run global
  ceilings bound each run as before. A budget that stops everything is also
  asked when a scheduled run is due.
- **The global-ceiling clamp compares a per-run ceiling to a per-window
  bound.** `FLEET_MAX_COST_USD` / `FLEET_MAX_TOTAL_TOKENS` cap a single run in
  the runtime; the budget gate additionally treats them as an upper bound on
  any per-window hard budget (min-composition), per the issue's "never a way
  to exceed the global one". A hard budget set above the global ceiling is
  therefore effectively the ceiling value per window; `GET /admin/budgets` and
  the UI surface the clamped value so the narrowing is visible, not silent.

## Deferred (deliberately, part 2)

- Project-scope enforcement (above).
- Slack (or other) alert channels — the alert rides the existing notify
  pipeline; new channels belong to that seam.
- Per-budget alert recipients: alerts go to the deployment-wide
  email/webhook channels (plus Web Push to the user for user-scope budgets).
  The limit-reached message of a budget that stops everything also goes to the
  person by email.

# Part 3 — the adoption view (exec per-user audit)

## What shipped

`GET /admin/usage/adoption` + the Analytics page's **Team Adoption** tab: the
executive answer to "who is actually using the agents, how often, and is that
growing" — a different question from part 1's "where did the spend go", which
is why it is a separate read model rather than a seventh `group_by`.

### The read model (still no new accounting path, no new tables)

The same two meters as part 1, aggregated on **(user, UTC day)** at once:

- `internal/sched/db/usage.go` — `Database.TaskUsageByUserDay(ctx, from, to)`
  over `task_iterations ⟕ users` (same provenance rules as
  `TaskUsage`: deleted creators degrade to their UUID, orphan rows land under
  the empty user, every iteration counts).
- `internal/store/usage.go` — `Store.UsageByUserDay(ctx, from, to)` over
  `turn_metrics` alone (user + day live on the metric row, so chat-side
  attribution here never degrades on conversation deletion).
- `SetChatUserDayUsageProvider` (per-user-per-day chat metering) mirrors
  `SetChatUsageProvider`, wired in `cmd/fleet/main.go`; when nil the report
  covers tasks only, and `sources` says so. The seat roster is every account
  of the one identity table (`core.users`; emails and created-at only, never
  credentials).

The handler (`internal/sched/handlers/adoption.go`) queries **both windows** —
[from, to) and the equal-length window immediately before — and merges into
`models.AdoptionReport`:

- `days`: the full UTC day axis, so every per-user `daily_tokens` series and
  the `daily` trend are index-aligned with no client-side date math.
- `users`: per-user merged totals (cost split task/chat, tokens, cached,
  iterations/turns), `active_days`, `last_active`, previous-window
  comparators, and the per-day token sparkline series. Sorted **token-volume
  first** (deliberately unlike part 1's cost-first sort): tokens are the
  coverage-independent meter (#289), so the leaderboard doesn't reshuffle
  when pricing config changes.
- `daily`: per-day cost/tokens/actions/active-user counts (the two trend
  charts).
- `inactive_users`: provisioned seats with no metered activity in the window
  — churned **and** never-started, listed explicitly so "who hasn't adopted"
  is a first-class answer.
- `totals`: active/prev-active/new-active headcounts, the seat denominator,
  and current-vs-previous cost/token totals.

A user that is not among the seats (every account) is not a live account. It
is a deleted account — its task spend under the account id, its chat spend
under an email the key store recorded the deletion under — whose row carries
`label` `(deleted account)` and `principal_deleted: true`, or an address no
account is known to have had (a webhook trigger's `notify_user` that never
signed up), whose row carries `(no account)` and `principal_missing: true`
(see the usage report's `label` above for the evidence each needs). Both are
shown translated in the tab and as the CSV's last column, `label` (#2105).

Three kinds of row are listed and totaled — spend never disappears — but are
not people on the team, so they never count toward the adoption headcounts:
the unattributed (empty) user (spend with no account, such as a task created
with an API key), a deleted account's rows, and an address with no account.
The headcounts are the active, previous and new users in `totals`, each day's `active_users` in `daily` (the
"Active users per day" chart), and through `totals.active_users` the
adoption rate; the rows' cost, tokens and actions still count in every day's
figures and every total. One predicate, `adoptionPerson`, answers "is this a
person" for all of them, so a day cannot count someone the totals leave out: a
day whose only activity is tasks created with an API key has tokens and cost
but no active user. With the seat roster, which the handler always reads (a
roster failure is a 500), a person is exactly a key among the seats. Rows are
merged on the account's normalized email (`identity.NormalizeEmail`, as the
seats are compared), because a meter can hold one person's email in other
capitals — a webhook trigger's chat once stored its `notify_user` as the
bundle wrote it, and migration 0218 leaves a value with a non-ASCII
character as it is — so one person is one row (its `user`, in the tab and the
CSV, is that normalized email) and one headcount, `active_users` never
exceeds `registered_users`, and the adoption rate never passes 100%. A
deleted account's two rows cannot be joined back into one person (deleting
the account removes the only link from its id to its email); neither counts.
One exception follows from the keying: if an account is deleted and a new one
is made with the same email, the old account's chats (keyed by email) land on
the new account's row and count as that person's — the new seat is active,
not "not yet active", and not new if the old account chatted in the previous
window — while its tasks (under the old id) stay a deleted account's row. A
webhook trigger whose `notify_user` names no account at all is left out the
same way, marked `(no account)`, not `(deleted account)`, unless an account
deletion was recorded under that address. Without a roster (`buildAdoptionReport` called with no seats) only
an account id is known not to be a live account, and an email row still
counts. The tab gives each such row no engagement tier (a **—**, its reason
in a tooltip and in a note under the table, one reason per kind) for the
same reason, and an active-users chart whose peak is 0 draws no gridline.

### The endpoint

`GET /admin/usage/adoption?from=&to=&format=` on the orchestrator API,
documented in `docs/openapi.yaml` (schemas `AdoptionReport`, `AdoptionUser`,
`AdoptionSeat`, `AdoptionDay`, `AdoptionTotals`, all bound in the `cmd/fleet`
drift tests). Same parameter contract and admin posture as `/admin/usage`:
trailing-30-day default, `to` exclusive, 366-day clamp, registered behind
`AdminOrUserAuthMiddleware` with `PermissionAdmin` enforced in-handler.
`format=csv` downloads the per-user leaderboard with a TOTAL row, as
`fleet-adoption-<first>-<last>.csv`.

### The Team Adoption tab

`web/src/app/orchestrator/AdoptionPanel.tsx`, the admin-only **Team Adoption**
tab of the Analytics page beside Spend & Budgets: KPI tiles with previous-period delta chips (active users with
the seat denominator + adoption rate, new-this-period, tokens, spend), two
daily small multiples (tokens per day, active users per day — two measures,
two charts, never a dual axis), the per-user leaderboard (rank, sparkline,
tokens + delta, active-day ratio, engagement tier, cost, turns/iterations,
last active), and the "Not yet active" seat roster. The Analytics tabs honor
a `?tab=` deep link (`/analytics?tab=adoption`); the older
`/orchestrator?tab=adoption` link redirects an admin there.

Engagement tiers are a **client-side presentation bucket** (power ≥ 50% of
window days active, regular ≥ 20%, light below) — not a server concept, not
persisted, and trivially retuned.

## Honest scope (part 3)

- **Token volume is an adoption signal, not a performance grade.** The
  report's `note` says exactly that, verbatim, in the UI. Someone burning
  tokens is *using* the tools, not necessarily producing more; the view is
  built for adoption auditing, and the caveat travels with the data.
- Dollar figures inherit the part-1 pricing caveat (#289); token totals are
  complete regardless — which is also why the leaderboard sorts on tokens.
- A user active in the previous window but not the current one appears in
  `inactive_users` (if provisioned) and in the `prev_*` totals, but has no
  per-user row — per-user churn detail beyond that is deferred.
- The seat denominator is every account, and the active users are the
  seats that were active: a deleted account's spend stays on the leaderboard
  (marked `(deleted account)`) and in the totals, and so does an address
  with no account (`(no account)`), but neither is a seat or an active user,
  so the adoption rate is "active seats / seats". An account deleted before
  the key store recorded deletions (#2230) shows its chat row as
  `(no account)`: true, but less than was once known.
  Someone who used fleet in the window and was deleted before the report is
  read is therefore not in the headcount — unless an account with the same
  email exists again, whose row then carries the old account's chats (see
  above).
- Settings → Admin keeps **all-time, chat-only** account administration
  numbers fed by `GET /api/admin/stats` (the overview's "Chat spend
  (all-time)"; conversations and tasks per account on the Users page, which
  links to Analytics) rather than pretending to be the same report. The
  three surfaces deliberately answer different questions: account admin
  (Settings), spend accounting (Spend & Budgets), adoption audit (Team
  Adoption).

## Deferred (deliberately, part 3)

- Per-user drill-down (click a row → that user's conversations/tasks).
- Team/department roll-ups (needs the chat `team_id` threaded through the
  roster seam).
- Scheduled adoption digests (email/webhook) — the notify pipeline is the
  right seam when wanted.
- Churn-specific analytics (streaks, days-since-last-active buckets).
