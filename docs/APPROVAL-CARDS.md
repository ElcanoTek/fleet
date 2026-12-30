# Approval cards: the human-review surface in chat

Approval cards are the inline cards a chat turn stages when the agent wants to
do something a human must see first (send an email, run risky bash, create or
change scheduled tasks, any bundle-declared critical tool) or has just done
under notify mode (#1153). This page records the 2026-08 rework of how those
cards behave over their whole lifetime — staging, waiting, timing out,
resolving, and re-appearing after a reload — and what was deliberately left
alone. The timeout mechanics live in
[AGENT-RUNTIME.md](AGENT-RUNTIME.md) ("Approval timeouts" and "Per-tool approval
MODE"); this page is the card UX.

## The card classes

| Card | Tools | Pending actions |
| --- | --- | --- |
| Email send | `send_email`, `*_send_email` | Send / Cancel (+ apply-all, unless the bundle requires a decision per call) |
| Email preview | `preview_email` | Dismiss only — display-only by design |
| Bash | `bash` (risky commands) | Approve & run / Cancel |
| Schedule | `schedule_task` | Approve & schedule / Edit… / Cancel |
| Manage tasks | `manage_tasks` (prompt edits show as old → new; a full replacement shows its new text up to 6,000 characters (a shortened block says so), marked as replacing everything — [MANAGE-TASKS-PROMPT-EDITS.md](MANAGE-TASKS-PROMPT-EDITS.md)) | Approve & stop/update / Cancel |
| Advanced-model nudge | `suggest_advanced_model` | Switch & retry / Just switch / Dismiss |
| **Generic action** | everything else (bundle critical tools, e.g. a pages deploy) | Approve & run / Cancel (+ apply-all, unless the bundle requires a decision per call) |

### The generic action card (new)

Any critical tool without a tailored card used to **fall through to the email
card**: a pages deploy staged as "ACTION REQUIRED · Send this email?" with a
"(no subject)" header, resolved as "Email sent ✓", and was declined into
history as "User declined to send this email". That is exactly the wrong copy
on the one card class whose entire job is telling a human what is about to
happen. The generic card renders instead:

- the humanized action and its server ("Run \"Deploy page\"?", `via pages ·
  mcp_pages_deploy_page`),
- the call's **top-level arguments verbatim** (sorted keys, values compacted
  and rune-truncated server-side; unparseable args fall back to the raw
  payload) — fleet cannot know what a bundle tool's arguments mean, so showing
  them unedited is the honest floor for a review step,
- action verbs end to end: `Approve & run` / `Cancel`, resolved as
  `completed ✓` / `cancelled` / `timed out` / `failed`, and rejection history
  that names the tool instead of claiming an email was involved,
- the seat badge as "Runs as … on …" (the email card keeps "Sending as"),
- the same countdown, apply-all (#300) and seat semantics as the email card.

A bundle can also give a critical tool a **readable card**: it declares a
read-only describer tool, fleet calls it when the call is staged, and the card
shows a plain-words title, the records with their ids and links, each change
as before → after, and flags, with the raw arguments under "Details". Any
describer failure leaves this generic card. See
[APPROVAL-CARD-DESCRIBERS.md](APPROVAL-CARD-DESCRIBERS.md).

A **notify-mode record** (#1153) or an **Autonomous-mode checked plan receipt**
renders on the same chrome in an informational form: muted border, title
"... · ran without asking", no buttons, and the persisted record text (plus any
bundle-authored undo hint or structured `result_card`) as its body. It is
written as its call starts, so until the call returns its title says
"... · running without asking" (an email's **Sending without asking…**), with
no ✓; a record still running when fleet stopped reads "outcome unknown" after
the restart, never "ran". It never
masquerades as a past human click. Every other card reads a record the same
way, from one helper: an Autonomous email to its owner reads **Email sent
without asking**, and an optional connector turned on without asking reads
"Enable MCP connector · ran without asking", each with the record's 📓 and
muted frame (docs/APPROVAL-RESULT-CARDS.md, "Every card reads a record the
same way").

## Tools that need a decision per call (no apply-all)

### Why

The email and generic cards carry a small checkbox below the buttons, "Apply
my choice to every <tool> request in this chat" (#300). The tool is named in
words, never by its id: the connector's `display_name` and the humanised
action ("every Index Exchange “Execute plan” request"), from
`web/src/app/chat/ui/approvalToolLabel.ts`. The seat badge names the
connector the same way ("Runs as elcano on Index Exchange") when the chat
knows its display name. The raw id stays where it is read as code: the
generic card's call line and a readable card's Details. Ticked, the click
registers an in-memory session policy, and every later call of that tool in
the conversation skips its card until the process restarts. That is right
for a run of similar, reversible actions, and wrong for an action where each
call is a separate commitment (a record create or update in an external
system, for example): one tick turns every later call into an unreviewed
one. A bundle needs a way to say "this tool always gets its own card".

### What shipped

```yaml
agent_policy:
  critical_tools: [create_deal, update_deal]
  critical_tool_no_session_approval: [create_deal, update_deal]
```

- `agent_policy.critical_tool_no_session_approval` is a list of bare
  suffixes, matched exactly like `critical_tools` (the tool name equals the
  suffix or ends in `_<suffix>`, so a named-account variant is covered by its
  base suffix). It rides `Bundle.AgentPolicy()` into
  `agentcore.ConfigureAgentPolicy` at boot (`cmd/fleet/main.go`; the
  scheduled `fleet run` path stages no cards and does not install it), and
  `agentcore.SessionApprovalAllowed(tool)` is the one predicate every layer
  asks.
- **The card hides the checkbox.** `approvalClientFields` adds
  `no_session_approval` (a boolean) to the live `tool.approval_required`
  event and to every `pending_approvals` row. The web email and generic cards
  render no apply-all checkbox when it is true, and always post
  `scope: "once"`. Approve, Cancel, the countdown and the seat badge are
  unchanged.
- **The server refuses a wider scope.** `handleApproval` answers a pending
  card's POST with any scope other than `""`/`"once"` (`session`, `pattern`,
  `pattern:<arg>=<glob>`, approve or deny) with 400 and "this action needs its
  own decision for each call …; use scope once", before anything is claimed,
  so the card stays pending. A settled card still answers its recorded
  outcome, as before. `maybeRegisterSessionPolicy` also skips such a tool, in
  case a later caller reaches it without that check. The terminal client
  shows the 400 text and keeps the card.
- **The terminal client enforces it for handler-only cards.** `fleet chat`
  settles `schedule_task`, `manage_tasks`, `preview_email` and
  `suggest_advanced_model` cards one at a time on the server and keeps
  `/approve session` and `/approve pattern …` for them as its own policy,
  applied card by card. The server only ever sees one-off decisions there, so
  it cannot refuse the scope. The flag on a card is also only as fresh as the
  moment it was read, and it follows the conversation's current mode
  (switching a chat to Autonomous makes a waiting `schedule_task` card
  per-call). So before the terminal takes a session or pattern decision on
  such a card, and before it applies an earlier one to a card automatically,
  it re-reads that card's `no_session_approval` from the server
  (`GET /conversations/{id}?approval_id=…`). If the server says per-call, or
  cannot be asked, or no longer lists the card, nothing is posted, no policy
  is recorded, and the card stays for a person to decide. A card that already
  arrived per-call is never settled automatically. A plain `/approve <id>` or
  `/deny <id>` needs no re-read. `/approvals` lists only those two commands
  for a per-call card. Because the re-read decides, a chat switched back
  from Autonomous accepts session scope again without a reload.
- **Staging ignores a session policy for it.** `approvalStager.Stage` skips
  the registry for a matching tool, so a policy registered before the rule
  existed (or by any path that missed the refusal) cannot pre-approve or
  pre-deny a call: each one stages its own card.
- **`fleet validate-config` checks the list.** The `agent_policy` floor check
  reports a member that is not a critical suffix (the same merged list the
  audit gate uses, base email suffixes included), because no card is ever
  staged for such a tool and the entry would do nothing. At boot the same
  problem is one log line, and the member is still installed: refusing a
  session scope is the safe direction.

### Deviations and deferred

- **Deny-all is refused too.** A session pre-denial is harmless on its own,
  but the rule is "one decision per call" and the checkbox serves both
  buttons, so the server refuses every non-`once` scope rather than splitting
  the two.
- **`FLEET_AUTO_APPROVE_IN_TEST` is untouched.** It is a test-only escape
  hatch, not a session policy, and still auto-approves executable tools.
- **The terminal client checks the flag only where it must.** For a tool
  the server settles itself, it sends what the user typed and the server,
  which reads the conversation's current mode, answers with its 400. For a
  handler-only card the scope never reaches the server, so the terminal asks
  the server for the card's current flag first (above).
- **Boot-time only**, like every other `agent_policy` value: a change needs a
  restart. Bundles adopt the key after the release that understands it,
  because the manifest decoder is strict.

## The schedule card names the task's connectors

A task scheduled from chat — by the agent's `schedule_task` call or by
promote-to-task — inherits the conversation's connector selection
([ADR-0068](adr/0068-chat-scheduled-tasks-inherit-connectors.md)). The stager
snapshots the opted-in optional servers (with their seats) and the user's
hosted connections into the staged args as `connectors`, plus the bundle's
available always-on servers as `always_on_connectors`; the summary exposes both
and a `no_connectors` flag. The card renders a `Connectors:` line, or
`always-on only (…)` when nothing was selected but the bundle binds servers
anyway, and a warning box when the task would run with no connector at all —
the failure that used to surface only as a self-audit abort on the first run.
The chat confirmation after approval repeats the connector list. Cards staged
before the snapshot existed carry no keys and render the warning.

## The schedule card names the task's time zone

A cron at a time of day is a different moment in every zone, and a task made
from chat names none, so the scheduler saves it in its default zone
(`FLEET_DEFAULT_TIMEZONE`, else UTC; UTC also when the setting does not load).
The chat server used not to know that zone, so the card said "in the
workspace's default time zone" and the model, which never learned it either,
told the person "every weekday at 9:00" with no zone at all.

- **One answer, from the scheduler.** `storage.TaskTimezoneFor("")` is the zone
  an enqueue without a zone saves (the same resolution `EnqueueTask` applies).
  `cmd/fleet` hands it to the chat server (`httpapi.WithTaskTimezone`); httpapi
  reads no scheduler setting of its own.
- **Snapshotted with the card.** Like the connectors, the stager writes it into
  the staged args as `timezone` (overwriting anything the model put there: the
  tool schema has no zone), the summary sends it for a recurring task, and
  approval creates the task in that zone. So the card names the zone its task
  is really saved with, even if the setting changes before someone approves.
- **The card** names it beside a cadence at a time of day ("Recurring · At
  09:00, Monday through Friday in America/Sao_Paulo (cron 0 9 * * 1-5)"), by
  the rule of `cadenceZone` (an interval such as every 30 minutes names none),
  and a cron with an inline `CRON_TZ=` prefix names the prefix's zone
  (`cronInZone`), as the task board does. The zone may break after its slashes
  (`ZoneName`). A card staged before the snapshot existed still says "in the
  workspace's default time zone", which is the zone its task gets.
- **The model** learns the zone twice: the staging result says which zone the
  cron is read in and tells it to name that zone when it says when the task
  runs (`agentcore.TaskZoneReporter`), and the confirmation after approval says
  `Schedule: recurring (cron "0 9 * * 1-5", time zone America/Sao_Paulo)`. A
  `manage_tasks` schedule change reports each task's zone the same way
  ("schedule 0 10 * * 1-5 (time zone America/Sao_Paulo)"). All three name it
  exactly when the card does — not for an interval, not beside a `CRON_TZ=`
  prefix — by `cronzone.Named`, the server's twin of `cadenceZone`. The
  terminal client prints the zone after every cron, an interval too, as
  `fleet sched task list` does.
- **One reading of the prefix.** `internal/cronzone` reads an inline
  `CRON_TZ=`/`TZ=` prefix with `internal/cron`'s semantics (`Local` is the
  schedule's own zone, an empty zone is UTC) for every server-side place that
  names a cron's zone: the card's confirmation and the model's note,
  `manage_tasks`, the terminal client, `fleet sched task list` and the
  Discuss-this-run digest. Its tests mirror `cadenceZone.test.ts` and check
  the zone it names against the zone `internal/cron` fires in.
- **Not covered:** the `schedule_task` tool description still names no zone
  (it is the same text on every deployment), so the model learns the zone when
  the card is staged, not before it writes the cron. The headless `create_task`
  tool's result does not name the zone of a recurring follow-up either. A
  default of `Local` is named as "Local" (a separate follow-up).

## An email its provider refused

A provider that refuses an email answers the call normally, with the refusal in
the answer (`{"status_code": 400, "error": "…"}`). The call did not fail, but the
email did not go out, so the approval reads as failed (`is_err: true`) in every
answer: the reply to **Send**, a reload, a group's result, the terminal client and
the Slack and Teams messages. The email card says **Send failed** in the danger
frame, over a result that says **Not sent** and why. A card settled before this
release reads the same, because the stored answer is read again each time.

An answer says the email did not go out when it has an `error` with something in
it (text, an object such as `{"message": "…"}`, a list, `true`), or `"success":
false`, or a `status_code` outside 200-299, as a number or as text. The server
(`internal/httpapi/approval_email_outcome.go`) and the web
(`web/src/app/chat/ui/emailSendAnswer.ts`) each have one reader, and
`testdata/contracts/email-send-results.json` holds both to the same answers. It
covers `send_email` and `send_template_email` tools only; another approved tool's
answer is not read this way.

A refusal is stored as an error on the approval and in the history the model
reads, and starts the one recovery turn a failed action starts (below).

An answer that leaves open whether the email went out is not a refusal: it is an
unknown outcome like any other
([What an approved action's end is called](#what-an-approved-actions-end-is-called)),
and the card says **Email may have been sent**. Such an answer reports a timeout,
a dropped connection, a code for an unknown outcome (`ses_outcome_unknown`), or a
provider's own error (5xx, as a number or as text), or it has `"status_code": 0`
with no error: a sender that got no answer and does not say why
(`emailRefusalOpen`; the fixture's `open` rows). The first release that read
answers this way stored these as a success with the answer; such a row is read
again and says the same on every card and in a patrol's list. An export, the
administrator's transcript and the call's chip in the transcript still show its
answer as that release did.

An email that went without asking uses the same two titles.

## Resolved cards survive reload

The conversation GET used to return only *pending* approvals, so every
resolved card ("Email sent ✓" with its humanized delivery details, a schedule
confirmation, a notify record) existed only for the live SSE stream and
vanished on the next reload — the transcript silently changed shape the first
time the user left and came back. For notify mode this broke the feature's own
contract: its entire audience is the user who walked away, and the "ran
without asking" card plus undo hint reached only the stream nobody was
watching.

The GET now also returns `resolved_approvals` (capped at the most recent 100
per conversation — approvals are one row per human-gated action, so the cap is
a pathological-payload bound, not a UX limit). Each card re-attaches to the
message holding its `tool_call_id`, falling back to the last assistant message
for rows that predate call-id capture, mock turns, and promote cards. Notify
records are recognized by their stable `"Ran without asking"` result prefix
(which `"Ran without asking, outcome unknown"`, a record whose call's outcome
is unknown, opens with too), `"Running without asking"` for a record whose
call has not returned yet, or `"Approved without asking"` for a record whose
call was refused before it ran, or the exact text `"Not run without asking:
its record could not be written."` of a record row declined because its
record could not be written (the approvals table stores no mode column; the
text is the durable trace of how the row resolved), and carry
`recorded: true` so the card renders its informational form
(docs/APPROVAL-RESULT-CARDS.md says what each reads as).

A reload in the middle of a turn reads that turn's cards before its tool
calls are in the history, so each lands on the message before (the fallback
above), or, on a conversation's first turn, on an empty reply made to hold
them. The stream then replays the turn from its first event, announcing the
same cards again (`tool.approval_required`, `tool.action_recorded`, and a
memory proposal's `memory.proposed`). The announcement moves the copy already
on screen to the turn's reply rather than adding a second card, and every
later event about a card (`tool.action_record_ran`,
`tool.action_record_settled`, `tool.action_record_card`) updates it wherever
it is, as does the answer a person gives the card
(`web/src/app/chat/ui/transcriptCards.ts`). The empty reply made to hold
cards goes once its last card has moved. Before, the second copy took the
live updates while the first kept what the reload read: a record still saying
"running" beside one that said "ran", or a pending card whose twin had been
answered.

Which copy the card keeps follows from how its row is written. The row is
written in steps before it is announced: a record is inserted pending, then
marked running (`RecordAction`, `recordAutonomousAction`), and a staged card
is inserted before it is armed, grouped, narrowed and given its described
card (`stage`). A reload between those steps reads a copy that is pending and
incomplete, and the announcement carries the finished row. So a copy nobody
has decided (pending, not running) takes the announcement, merged over it so
what only the copy holds (the call id the reload read, a decision error)
stays; without that, a record read mid-write stayed an "Approve & run" card
after its call ran. A decided copy (answered, settled, or running) moves as it
is: its row was finished when the reload read it, or a person's answer changed
it, so it is at least as new as the announcement. A memory proposal follows
the same rule.

Nothing else the replay sends before the announcement can change the copy:
every event a client acts on about a card names it by id, and none names it
before its announcement (`tool.approval_card_fallback`, sent just before it,
is a diagnostic no client acts on). That includes a supersede:
`tool.approval_superseded` carries `approval_ids`, the cards the server
rejected, each staged before the card that replaced them, and a client marks
only those. A server from before `approval_ids` named only the tool (with
`kept_approval_ids`, the batch the same turn kept), and the web client then
marks every other pending card of that tool. Replayed, that cancels the card
the reload read pending for the turn that staged it, so the card keeps its
copy from before, and its announcement, which comes after the supersede, puts
that copy back before the rule above applies: a supersede that came before a
card's announcement came before the card existed. The other clients (`fleet
acp`, `fleet chat`) build their pending lists from the stream's own
announcements, which arrive after the supersede, so matching by tool cannot
cancel a newer card there.

When only part of the conversation is loaded, a settled card whose call is in
no loaded page is held back for the page that holds it
(docs/CHAT-HISTORY-WINDOW.md). If the turn's
replay has put that card on screen by the time its page loads, the copy held
back is dropped rather than placed beside the live one; a record whose call
is still running is never held back, like a pending card.

The prefix is a display marker, not proof of how a row resolved. A person's
approved call stores the tool's own output as its result, so output that
happens to open with one of these prefixes reloads tagged `recorded`, and its
card reads "ran without asking" rather than "completed ✓". Nothing reads the
tag to decide what runs or what a record says: the stager settles only the
record rows it wrote, by their ids, and the outcome flags come from `is_err`
and exact fleet texts (`not_run`), not from the prefix.

## Timeouts: what changed and what did not

Default-deny on timeout stays (#225) — it is the right posture for real
actions. What changed:

- **The default window is 86400s (24h), not 300s**, and the global layer is now
  admin-settable live (`approval_timeout_seconds`, Settings → Admin →
  Features, 60s–7d). Five minutes measured from *whenever the agent staged
  the card* — often deep into a run the user had reasonably stopped watching —
  mostly denied the final, wanted action (the same observation that motivated
  notify mode). Per-tool bundle windows and the per-conversation override
  still win over the global layer.
- **`preview_email` never expires.** It stages with `expires_at = 0`: the card
  is display-only, so there was never an action for default-deny to protect
  against. Before this, the sweep "auto-denied" previews and wrote "the action
  was not taken" into history — misleading the model (the preview WAS
  displayed) and the user, whose rendered draft flipped to a timeout notice
  while they might literally be reading it. Legacy pending preview rows that
  still carry a deadline sweep with honest copy ("Preview closed. It was
  display-only; nothing was sent.").
- **`preview_email` is not a pending approval.** It keeps its approval row (the
  audit trail, and the card on reload), but no count of waiting cards includes
  it: the sidebar badge and "needs approval" filter, the dashboard's status
  light, Admin → Chats and the patrol sweep (`store.notDisplayOnlyCardSQL`, and
  `awaitsDecision` in the web client). Its card reads **Preview available**,
  **Draft dismissed** or **Replaced by a newer draft**. `send_email` is
  unchanged.
- **A click after the deadline resolves the card as timed out, immediately.**
  It used to lose the atomic claim, get the row's still-`pending` state echoed
  back, and silently reset — clickable forever until the next sweep tick. The
  handler now claims the expired row with the same primitive the sweep uses
  (default-deny stays authoritative; nothing executes) and the card settles.
  Cancel/Edit buttons also disable at expiry, matching Send.
- **Timed-out cards offer "Ask again."** One click submits a user turn asking
  the agent to re-stage the action (the old card's claim is spent and its
  arguments may be stale, so re-staging — not re-arming — is the only honest
  recovery). Recovery used to require composing that request by hand.

## How long an approved action may run

An approved MCP call runs under a budget: 60 s by default, or what its server
declares in the bundle (`approved_call_timeout_seconds`, scaled for a
`deal_ids` batch). A call on a server that declared one and is still running
after about 50 s answers the approve POST with `executing`, so the card shows
its still-running state and **Check result** fetches the outcome once it is
recorded. See [APPROVED-CALL-BUDGET.md](APPROVED-CALL-BUDGET.md).

## The agent can carry on once a card is settled

For tools a bundle lists in `agent_policy.critical_tool_resume` (its critical
tools, or fleet's own card-staging tools such as `playwright_browser`), a settled
card (approved and its result recorded, declined, or timed out) starts one new
turn in the conversation once no other card there is pending or executing, so
the agent verifies the outcome and continues without the user typing. In
addition, if any approved action fails at execution time (and was not stopped
by the user), fleet automatically arms the card and starts one recovery turn so
the agent can diagnose the failure from the tool result and recover gracefully.
An action that may have taken effect is not such a failure (below).
The turn runs through the input queue (a running turn makes it wait), its input renders
as a "Continued automatically after an approval" notice, an hourly cap bounds
it, and a restart drops a due resume with a note instead of running it. The
approve/decline answer says `"resume": true` for such a card so the web
follows the conversation for that turn. See
[RESUME-AFTER-APPROVAL.md](RESUME-AFTER-APPROVAL.md) and ADR-0083.

## What an approved action's end is called

An approved call that did not report success either did nothing, and fixing and
retrying it is right, or may have taken effect, and running it again could do
it twice. For a connector call the rule is `agentcore.ApprovedMCPCallOutcome`,
the one the agent loop reads its own calls by; the broker's mark on the error
decides, never the error's words.

| What happened | Outcome | Continues by itself |
|---|---|---|
| Never sent (`mcp.RequestNotSent`): no such server, a stop or a deadline before dispatch, or no connection was ever made (refused port, unknown name, blocked address, failed TLS handshake; `netguard.Do`) | failed | yes |
| Refused by the server (HTTP 4xx), or answered with a result flagged as an error | failed | yes |
| An email's answer that says it did not go out ([above](#an-email-its-provider-refused)) | failed | yes |
| Any other normal answer with `"success": false` or an `error` in the text | as it worked, with that text | no |
| The deadline passed or the connection dropped after the request went out, also on the way to a redirect | unknown | no |
| The server answered with a JSON-RPC protocol error | unknown | no |
| The answer reports a provider 5xx, a timeout, or its own "outcome unknown" code | unknown | no |
| fleet itself failed (a contained panic) while the call ran | unknown | no |
| `bash` reached its time limit or was cancelled; on Kubernetes also when the connection to its pod broke while it ran | unknown | no |
| A browser run or live session ended without its worker's report | unknown | no |
| A task, patrol or connector write whose database answer was lost (deadline, dropped connection) | unknown | no |
| The database, or fleet's own validation, refused such a write | failed | yes |
| `probe_http`, or a look at a live browser session, that got no answer: it only reads | failed | yes |

Unknown is stored as an approved row with `is_err` NULL
(`store.SetApprovalOutcomeUnknown`) and a result text that opens with
`store.ApprovalOutcomeUnknownPrefix`, followed by what the call said (its two ends,
when the whole is over the output limit). The
model's tool result carries the same text, flagged as an error. Every surface
already read such a row as "outcome not recorded": the web card adds one
sentence in the person's language asking them to check, an email's title says
it may have been sent, Slack and Teams say the outcome is not known, and the
push is `⚠ May have been applied, please check: …`.

What this does not do:

- A second, identical proposal is still possible. It asks the person again,
  unless they allowed the tool for the session or granted the email, and then
  it runs. A new card does not mention the earlier one, which stays above it
  in the chat.
- Except for an email, a normal answer that reports a failure in its text
  (`"success": false`) is
  stored as an action that ran, as before; its text is on the card and in the
  chat. Calling it failed would start a turn told to retry, and such an answer
  can stand for a batch that was applied in part, or carry `"error": false`.
- With Podman, a command whose container is killed under it (out of memory,
  say) ends with an exit status like any other, and reads as finished.
- A browser run whose worker reports that one step failed is a failure, though
  the steps before it ran; the error names the step.
- A result with its own outcome card
  ([APPROVAL-RESULT-CARDS.md](APPROVAL-RESULT-CARDS.md)) keeps that card, which
  says per item what to check.

## One card for the actions one turn stages

For tools a bundle lists in `agent_policy.critical_tool_group_approval`, the
cards one turn stages carry the turn's `group_id`, and two or more pending ones
render as one card: **N actions to approve**, a checkbox per call (its readable
card or arguments, its seat badge), one countdown on the earliest deadline, and
**Approve all (k)** (the checked calls approved, the unchecked declined, in one
request to `POST /conversations/{id}/approval-groups/{groupId}`), **One at a
time** (the individual cards) and **Cancel all**. Each call is still decided by
the same code as its own card, with its own claim and execution. See
[GROUPED-APPROVALS.md](GROUPED-APPROVALS.md).

## A connector save may carry one test run

A `connector_studio` `create_custom_connector` call may carry a `test_call`
naming one tool of the connector it saves. Its card says "Save connector
`<name>` and test-run `<tool>` once" and shows the test's arguments under
Details; approving runs the save and, only if it succeeded, that one call with
those arguments, through the same path an approved direct call of the tool
takes. Both results are the card's outcome. The card approves only that
one run: later calls of the connector's tools are gated as they would be
without it. See [CONNECTOR-BUILDER.md](CONNECTOR-BUILDER.md)
§1.4 and ADR-0124.

## Leave records out of one call

For tools a bundle lists in `agent_policy.critical_tool_narrowable_args` (with
the list argument a person may narrow, e.g. `execute_plan: {arg: deal_ids}`),
a readable card's rows whose `key` names a staged value get a checkbox. The
person unticks the ones to leave out ("Left out") and presses **Approve 2 of
3**; the call runs with only that argument narrowed to the ticked values, in
staged order, and nothing else changed. Nothing ticked declines. The grouped
card does the same per call. The approval records both lists, the server is
told the staged list in `_meta["fleet/narrowed"]`, and the settled card says
**Approved 2 of 3 · 1 left out**. See
[APPROVAL-NARROWING.md](APPROVAL-NARROWING.md) and ADR-0089.

## Edit an email before sending it

An outbound email card has **Edit…**: the person changes To, Cc, Bcc, Subject or
the body in place and presses **Send edited email**. Their version is checked as
a staged email is, sent once, and shown on the settled card as **Edited** with
the original kept. Nothing else about the email can change. See
[APPROVAL-EMAIL-EDIT.md](APPROVAL-EMAIL-EDIT.md) and ADR-0135.

## Keep an email out of the team Outbox

The bundle's email sender copies every email it sends to the team Outbox,
which the whole organization can read. A `send_email` card (payload
`private_option: true`; a `send_template_email` card renders without it) has a
**Private: don't save to the Outbox** box, ticked to start when the model
passed `private` (the person asked for it in chat). The person's choice goes
with Send (`private` on the approve POST, a `private` map on the group
decision), is written in the claim itself (`chat.approvals.private_choice`,
migration 0214), and reaches the sender as `_meta["fleet/private_emails"]`,
which wins over the model's argument either way. The settled card says
**Private: not saved to the Outbox**. A request with no choice (the CLI, an
older client) runs with the model's own argument. A call that runs without a
card (allow all for this session) also keeps the model's argument. A
scheduled task's `private_emails` option sends `fleet/private_emails: true`
with every MCP call of its runs, so email a server sends from inside another
tool stays out too.

## The email preview shows the bundle's header logo

An email's inline images are `cid:` references, which only resolve inside a
sent message, so the card's summary swaps each one for the workspace file its
`inline_attachments` entry names. The header logo the bundles' renderer writes,
`cid:brand-logo`, had no such file when a draft named no entry for it and
showed as a broken image. It now falls back to the bundle's own
`assets/email-logo.png` (`Bundle.EmailLogoPath`).

- An `inline_attachments` entry for `brand-logo` always wins, even when its file
  cannot be shown: that file is what the email would carry.
- The path is fixed, resolved inside the bundle at load. The file must be a PNG
  of at most 256 KiB; otherwise, or with no file, the reference stays as it was.
- Only the preview changes. The stored arguments, and so the email sent, do not:
  a sender that needs the attachment still refuses a call without it.

## A running call shows its progress

For tools a bundle lists in `agent_policy.critical_tool_progress`, an approved
call asks its MCP server for progress (`_meta.progressToken`), the running card
polls for it and shows a bar and "12 of 24 · message", settles on its outcome
by itself, and the owner gets a browser push when the call finishes or when
the automatic continue is blocked. See
[APPROVAL-PROGRESS.md](APPROVAL-PROGRESS.md).

## A staged call's tool chip is not an error

A call a gate stages for approval resolves its tool call with the gate's
`APPROVAL_REQUIRED: … (approval_id=<id>) …` placeholder, and that result is
`is_err`: the model must read the call as not run. The web's execution-trail
chip took `is_err` at its word and drew the call in the danger colour, right
above the card asking the person to approve it (seen live on a deal booking,
2026-10-11). The terminal client already shows such a call as "⏸ awaiting
approval" (`internal/chattui`).

The web now draws that chip neutral, with a muted **· sent for approval** tag
and the expanded result no longer in the error colour. The tag claims nothing
about the card's state: until a reload the chip keeps the placeholder result
while the card goes on to pending, expired, running or decided, so the card,
not the chip, says how it went (an earlier "awaiting approval" wording went
stale after a decision or an expiry; Codex on #1721). The chip is neutral only
when both hold (`isStagedForApproval`, `web/src/app/chat/ui/ToolChips.tsx`):

- the result is the gate's placeholder: it starts with `APPROVAL_REQUIRED:` and
  names an `approval_id` on its first line. A staging failure ("Could not stage
  it …") names no id and stays red;
- that id is an approval card of the same message, live or re-hydrated. A tool
  whose own error text merely contains the words cannot make its chip neutral.

Nothing else changes: the model-visible result, `is_err`, the stream frames and
the stored history are the same, and every other chip renders as before. The
check is generic (fleet's own gate text, not a bundle's), so it applies to every
bundle's staged calls, email sends and risky shell commands included.

## A running call can be stopped

For tools a bundle lists in `agent_policy.critical_tool_stop`, a running
approved call's card shows **Stop** ("Asks the server to stop after its
current item; the result says what ran"). Fleet records the stop on the row, sends the MCP
`notifications/cancelled` for the request and keeps waiting for the server's
answer; a cooperating server finishes its current item and answers with what
it did not run, and the settled card offers **Run the remaining N**. See
[APPROVAL-STOP.md](APPROVAL-STOP.md) and ADR-0090.

## A settled card reads the call's own outcome

For tools a bundle lists in `agent_policy.critical_tool_result_cards`, the
tool's result can carry a `result_card`. The settled card (or a notify record)
then shows a one-line outcome, a row per record with both of its ids, a status
and a link, plain failure wording, and **Retry failed (N)**, which sends a user
turn and so needs a new approval. The raw result moves under **Details**. A
readable pending card follows the designer's layout. See
[APPROVAL-RESULT-CARDS.md](APPROVAL-RESULT-CARDS.md) and ADR-0084.

## No card for a call the server is certain to reject

A gated MCP call is checked against the tool's own input schema before a card
is staged, and before a notify-mode call is recorded
(`prevalidateStagedMCPArguments`, from `Stage` and `RecordAction`). The check is narrow on purpose: a
top-level string argument whose value is outside the closed set the schema
declares for it (`enum`, `const`, or a union of those, including a root
`oneOf`/`anyOf` discriminated by that argument). That is the `action` of a
multiplexed tool. The call is refused with the allowed values
(`ARGUMENTS_REFUSED`), nothing is staged and nothing runs, and the model can
call again.

Why: in an Autonomous chat the model called Fast.io `storage` with an action
that does not exist. The Autonomous floor only lets known read actions through
without a card, so the unknown one became a card; the user approved it minutes
later and the server rejected the arguments.

Everything else stays the server's to judge: wrong types, missing required
arguments, open strings, `$ref`/`allOf` declarations. A false refusal would
block a legitimate call outright, which is worse than a card for a call that
then fails.

`connector_studio` does the same for the refusals its own handler is certain
to give, such as `test_custom_tool` for a saved tool that types, clicks or
writes (`CONNECTOR_STUDIO_REFUSED`, which tells the model to call the tool
directly), or a vaulted credential the user has not confirmed for the site the
call sends it to (also for a `playwright_browser` run,
`PLAYWRIGHT_BROWSER_REFUSED`); [CONNECTOR-BUILDER.md](CONNECTOR-BUILDER.md)
lists which checks moved and which did not.

## Honest scope / deliberately not done

- **No approvals-table mode column.** Notify records are tagged by their
  result-text prefix, shared as one constant between the writer and the reload
  marshaller. A column is the cleaner design if a second consumer ever needs
  the distinction; one display consumer did not justify a migration.
- **Resolved statuses are the row's statuses.** A send that was approved and
  then failed in the provider stays `approved` with the failure in
  `result_text` (the DB never stored a `failed` status); the card renders the
  failure text honestly.
- **Live SSE for the sweep is still not emitted.** A card that times out while
  the transcript is open greys out via the client countdown; its rejected
  state lands on the next reload. The expired-click fix makes any interaction
  settle it immediately, which removes the confusing half of that gap.
- **Card placement on reload anchors to the staged `tool_call_id`.** Rows
  without one (pre-capture rows, promote cards, mock turns) keep the previous
  last-assistant-message fallback.
