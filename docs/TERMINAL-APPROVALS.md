# Terminal chat and scheduled-task approvals

`fleet chat` is a thin client of the governed chat API. New conversations use
the workspace's advertised default model unless `--model` is supplied. Resumed
conversations retain their stored model. One-shot output reports the conversation
ID on stderr so automation can resume the same thread.

Accepted model suggestions are scoped to their conversation. New threads use
the workspace default (or the explicit CLI/slash-command override); other
resumed threads retain their stored selection absent an explicit override.
Idempotent suggestion decisions return the current server-side conversation model.
Terminal reloads request settlement-only resolved identifiers, excluding completed
card bodies. SSE accepts up to 24 MiB per line to accommodate three 1 MiB review
copies after JSON escaping. Reviewed numeric arguments retain their exact JSON
number representation through approval execution and the credential broker.

One-shot review selects the requested approval ID rather than downloading other
pending cards. Superseding a pending card preserves executing cards for result
retrieval. Startup recovery marks interrupted approval executions as outcome
unknown without retrying them. Model suggestions freeze the recommended slug at
staging; changing the workspace advanced tier cannot change an existing card's
target. Legacy suggestions lacking that target must be dismissed and replaced.
One-shot retries can retrieve a previously settled result after a lost response.
Restart recovery also records the unknown outcome in conversation history so the
next model turn is told not to repeat the action automatically. Historically
approved model suggestions retain their successful outcome because their pin and
approval were committed atomically.
Completed execution outcomes and their conversation-history tool results also
commit atomically. Legacy preview dismissals with the exact fixed no-send result
remain known successes. One-shot stdout is buffered until the turn ends so only
the authoritative reply is printed; progress continues on stderr.
Interactive reload first fetches an identifier index, then reviews one bounded
card response at a time. Outcome-persistence errors return explicit uncertainty,
never success. Crash recovery applies authoritative `text.replace` events as
well as deltas. The test auto-approval flag covers executable tools only;
handler-only cards require explicit API decisions even in unattended tests.
Startup restores turn history before appending interrupted approval outcomes.
Child-agent progress also replaces its preview when the final answer retracts
earlier drafts.
Accepted suggestion slugs are display-only in the terminal: later messages defer
to the stored conversation model, including changes made by another client.
An explicit `/model` re-enables a request override. Even empty completed answers
emit a replacement so a rolled-back draft cannot remain visible after a retry.
Normal completion always replaces visible text, including direct finalize-hook
drafts. Web supersession, like terminal supersession, retains executing cards
and their result-retrieval control.
Failed outcome writes remain unknown on retries in the same process; web reloads
retain executing cards outside the completed-card display limit. Conversation
events refresh the terminal's model label without changing request overrides.
Approval results are escaped on a real terminal; redirected stdout preserves the
raw result for scripts.

## Review and resolve

- `/approvals` shows pending cards, one-line summaries, the complete frozen
  execution arguments, expiry deadlines, and local edits. `/approvals reload`
  refreshes server state. An email card (`*_send_email`, `preview_email`)
  replaces an HTML body over 300 characters with its length, cuts other long
  text to 200 characters and shows workspace paths relative to the
  conversation; recipients, subject and attachments are never cut.
  `/approvals full [id]` prints the complete arguments of the oldest card, or of
  the one named. See [LIVE-QA-HARDENING.md](LIVE-QA-HARDENING.md).
- `/edit {"name":"Report","prompt":"...","cron":"0 9 * * *"}` edits the oldest
  scheduled-task card. Omitted fields stay unchanged. `cron` may only change a
  recurring card; adding it to a one-time/`run_at` card, or clearing it on a
  recurring card, is rejected locally so approval cannot claim the card and
  then fail validation. Edits are local until approval; the server revalidates
  them before creating a task.
- `/approve` or `/deny` resolves the oldest card. Supply its full ID to select
  another card explicitly.
- `/approve [id] session` or `/deny [id] session` applies that decision to future
  calls to that tool in this conversation. `pattern arg=glob` narrows it to
  matching arguments. Executable-tool policies live in server memory and reset
  on restart. Handler-only tools (including schedule_task and manage_tasks) use
  a terminal-session policy: each matching card still resolves through the real
  approval endpoint. These decisions end when the terminal exits and are keyed
  by conversation, so switching threads cannot authorize another thread's work.
  Policies accumulate and a matching deny takes precedence. Patterns match
  string arguments by their original names (for example, `name`, `cron`, or
  `to_email`, not the email summary's `to` label). For executable tools, an
  argument name matches in any letter case (Fleet's own tools read names that
  way), and every spelling of it in a call is checked: a deny applies when any
  of them matches, an approve only when all of them do. A handler-only card's
  pattern arguments keep each name as the call writes it and leave out one the
  call gives more than once (in any letter case), so a terminal pattern on that
  name leaves the card for you. For the two browser tools
  (`playwright_browser`, `connector_studio`), an `action=` pattern also
  matches the action's canonical name, and an alias in the pattern stands for
  its action (for `playwright_browser`, `action=start_session` also matches
  `live`). The terminal shows the
  handler-only argument strings supplied by the server; older servers without
  that metadata cannot support handler-only patterns. Spaces are allowed in a
  pattern, such as `/approve pattern cron=0 9 * * *`. A glob must match the
  whole value; `[...]` matches one character of a class (`[^...]` one outside
  it), and `\` makes the next character literal. In a deny, `*` and `?` match
  `/` too, so `command=rm *` covers `rm -rf /tmp/x`. In an approve they stop
  at `/`, as in a file name: `command=ls *` covers `ls -la` but not `ls /tmp`,
  and `cron=*` does not cover `*/15 * * * *`, so those cards wait for you. The
  terminal refuses a malformed glob before sending anything.
- `/resume <conversation-id>` switches to an owned conversation and reloads its
  cards. Starting with `--conversation` also loads cards. It does not load the
  historical transcript into the terminal; server-side model context is retained.
- One-shot `--conversation <id> --approve <approval-id>` and `--deny` settle one
  card. These alternatives are mutually exclusive. Expired/rejected approvals
  and tool-execution failures exit nonzero.

Approval requests are serialized with sends and conversation switches. Transport
failures retain the card for retry; server idempotency prevents replaying resolved
actions. Expired cards stop appearing pending. Approval requests have an
eleven-minute transport deadline, exceeding the ten-minute staged bash window.
All decisions use the existing server authorization and approval gates.

### Execution outcome fields

`status` on an approval is consent (`pending` / `approved` / `rejected`), not
whether the staged tool succeeded. The POST body and GET `resolved_approvals`
echo the same extra keys so a retry or reload cannot look like success:

| Field | When | Client |
| --- | --- | --- |
| `is_err` | Execution finished (`true` = failed, an email its provider refused included; `false` = succeeded) | Failure is an error; `is_err: false` is the only success |
| `executing` | Claim won, tool still running (`result_text` is the named sentinel `Approved — executing…`) | Not success. TUI returns `approvalRunningError`, keeps the card, empty status. `/approve <id>` is idempotent result retrieval. Web hydrates `executing` on the pending card: no deny/edit/apply-all, expiry countdown suppressed, **Check result** retrieves the outcome. |
| `execution_unknown` | Approved row with no stored `is_err`: the call may have taken effect, or an older row | Not success. TUI errors with the authoritative status and the `result_text` (what to check, and the cause); web shows “outcome not recorded”, never “Email sent ✓”. |

Do not infer failure by parsing `result_text`. In-flight rows also appear on
GET `resolved_approvals` with `executing: true` so `/approvals reload` can
re-attach them; they are exempt from local expiry and auto-decision. Handler-only
tools (schedule_task, manage_tasks, preview_email, suggest_advanced_model) never
receive the executable-tool auto-approve sentinel.

## Scope and verification

This closes the initial terminal deferrals: scheduled-task editing,
session/pattern decisions, and switching conversations to resolve saved cards.
Edit fields match the existing web endpoint (name, prompt, cron). Authenticated SSE `tool.approval_required` events and GET pending cards expose
`frozen_args` for every staged tool: `{complete: true, args: <ArgsJSON object>}`
or `{complete: false}` when the snapshot is missing, unparseable, trailing,
typed JSON null, not an object, over 4 MiB of raw ArgsJSON, or over 1 MiB as
fleet re-encodes it (the bound is on what clients receive, however the model
escaped its JSON).
JSON number literals (integers above 2^53, exponents) are preserved. Display summaries stay
truncated for cards; they are not the review record. Terminal review
automatically prints those execution arguments as escaped JSON before any
approve — schedule_task, manage_tasks, bash, email, model suggestions, and
bundle-declared critical tools alike; the interactive terminal's email cards are
shortened as described above, one-shot review is not. Local `/edit` values overlay the printed
object so it matches what the POST will send. Approval is refused when
`complete` is not true, including legacy payloads that omit `frozen_args`.
Deny and in-flight result retrieval do not need a complete snapshot.
One-line summaries, frozen JSON, `result_text`, and approval errors sanitize
C0/C1/ESC/CR and bidirectional formatting so they cannot drive the TTY.
Broker-resolved credentials are never copied into `frozen_args`; the snapshot
is the model-authored ArgsJSON the handler already owned.

Tests cover expired/failed outcomes, retry after transport failure, rehydration,
editing, scoped requests, superseded cards, conflicting flags and prefixed email
names. Live dev checks exercised scheduled calculation and two-MCP analysis jobs.

Those live tests also exposed concatenated pre-audit/final answer drafts. The
runtime now prefers the final completed response when available, preserving prior
work in the transcript carried into enforcement rounds. When the run finishes, the live stream emits `text.replace` with that
authoritative text so web, TUI, and one-shot clients drop superseded
pre-audit drafts; a reload and a live view then agree. (Since #1826 a
scheduled run keeps the answer it gave before its self-audit as part of that
final text, so that answer is no longer dropped; see
[SCHEDULED-REFRESH-RELIABILITY.md](SCHEDULED-REFRESH-RELIABILITY.md#the-answer-given-before-the-self-audit-1826).) One-shot stdout is
the reconstructed final text, not every intermediate delta. Abort and
round-cap paths keep the partial transcript. The production email summarizer includes frozen
`attachments` and `inline_attachments` metadata (paths and CIDs, not file
bytes) so terminal review cannot hide a workspace file that `/approve` would
send.
