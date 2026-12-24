# Per-call tool timing

## Why

The tool-call audit ledger (`tool_call_log`, #224) has had a `duration_ms`
column since it shipped, but nothing filled it: the history the ledger is
derived from carries no timing. So when a customer reported that the platform
"got slower", a turn's wall-clock time could not be split between waiting on
the model and running tools. Every row on the affected deployment had a NULL
duration.

Duration alone still hid overlap: `started_at` was the **turn's** start on every
row, so two calls that ran side by side looked the same as two that ran one
after the other, and an MCP tool reached through the `tool_call` bridge was
recorded only as `tool_call`.

## What shipped

- **Measurement.** The outermost tool dispatch wrapper
  (`panicContainedTool.Run` in `internal/agentcore`) stamps the call's start
  time on the round's `streamSink`, reached through the stream context. When
  the result arrives, `streamSink.onToolResult` computes the elapsed time. The
  first stamp for a call id wins, because the deferred-MCP bridge dispatches its
  inner tool under the same id, and the outer dispatch is what the user waited
  on.
- **Stream.** `tool.result` frames carry `duration_ms` (an integer number of
  milliseconds) when the call was dispatched. It is absent for a call that never
  reached dispatch: invalid input, an unknown tool, or a provider-executed tool.
  The recorded chat-stream contract (`testdata/contracts/chat-stream/`)
  normalizes the value to `0`. The web, terminal and ACP consumers ignore the
  field today. A dispatched call's frame also carries:
  - `started_at_ms`: when the tool really started, in unix milliseconds;
  - `queue_wait_ms`: how long the call queued before that, `0` when it did not;
  - `inner_tool_name`: only on a `tool_call` that dispatched a tool, the name of
    that tool.
- **Ledger.** The HTTP turn buffer keeps each `tool.result`'s duration by call
  id, separately from its event window (which can evict early frames on a long
  turn). `deriveToolCallEntries` writes it to `tool_call_log.duration_ms`, and
  `GET /conversations/{id}/audit` already returns the column when it is set.
  Migration `0228` adds three nullable columns for the fields above
  (`started_at_ms`, `queue_wait_ms`, `inner_tool_name`), and the audit endpoint
  returns each when it is set. `started_at` is now the call's own start, in
  whole seconds as before; `started_at_ms` is the same instant precisely enough
  to see overlap.

## What it measures, and what it does not

- The time from dispatch to result **for the tool itself**: sandbox exec, MCP
  round trip, approval staging. The model's streaming time is excluded, because
  fantasy dispatches a step's tools only after that step's stream has ended.
- Sequential calls in one step are timed individually. Each starts when its own
  dispatch begins, not when the step's first tool started.
- `queue_wait_ms` is time spent waiting for a turn, before any work: behind
  earlier calls of the same step ([TOOL-ORDERING.md](TOOL-ORDERING.md)), and for
  the MCP server's lock or a free slot
  ([MCP-CONCURRENCY.md](MCP-CONCURRENCY.md)), including in the broker child.
  It is **not** part of `duration_ms`, and `started_at` comes after it. The
  ordering wait counts from when the step's calls were read, so a call
  behind five others in fantasy's worker queue shows that wait too.
- Two calls overlapped when `[started_at_ms, started_at_ms + duration_ms]`
  intersect.
- A call that never reached a tool has no start of its own. Its row keeps the
  **turn's** start in `started_at` and leaves the three new columns NULL.

## Deferred

- Only interactive chat turns write the ledger. Scheduled runs emit the same
  `tool.result` field into their session log observer but have no ledger table.
- The chat UI's execution-trail chips do not show the duration yet. Showing it
  there (and persisting it in the transcript, so a reloaded chat shows it too) is
  a separate, user-visible change that would also update the `/help` guides.
- Rows written before a column existed keep NULL in it, and rows from before
  `0228` keep the turn's start in `started_at`. No backfill is possible.
