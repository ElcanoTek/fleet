# Resume after approval: the agent carries on once a card is settled

Design note for `agent_policy.critical_tool_resume`: a bundle can say that,
for chosen critical tools (or fleet's own tools that stage cards for some of
their calls), a settled approval card starts one new agent turn in
the conversation, so the agent verifies the outcome and continues without the
user typing. Recorded as
[ADR-0083](adr/0083-a-settled-approval-card-may-start-a-turn.md), because it
changes the rule that every chat turn starts from something a person sent. It
builds on [APPROVAL-CARDS.md](APPROVAL-CARDS.md) (the card lifecycle),
[APPROVED-CALL-BUDGET.md](APPROVED-CALL-BUDGET.md) (the detached `executing`
path) and [INPUT-QUEUE.md](INPUT-QUEUE.md) (queued turns).

## Why

An approval card resolves outside any turn. When a person approves, declines,
or lets a card time out, fleet writes the outcome into the conversation's
history (`SetApprovalResult`, `appendToolResultToHistory`) and stops. The model
reads it only when the user types again. In the deal-update pilot, three
updates took seven user interactions ("approve", "done", "approve", …): the
agent said "after approval I'll verify" and never did, and a batch with one
card per SSP group stalled after every card. The designer's requirement R1
asks that the agent continue on its own.

## What shipped

### The bundle opts in, per tool

```yaml
agent_policy:
  critical_tools: [create_deal, update_deal]
  critical_tool_resume: [create_deal, update_deal]
  critical_tool_resume_max_per_hour: 10   # optional; 1-60, default 10
```

- Suffix matching exactly like `critical_tools` (the tool name equals the
  suffix or ends in `_<suffix>`, so a named-account variant is covered).
- **fleet's own card-staging tools opt in by name.** `playwright_browser`,
  `connector_studio`, `bash` and `chat_patrol` stage a card for some of their
  calls without being critical: a browser step that changes a page (`fill`,
  `click`, `press`, `select`), a connector or patrol change, a risky shell
  command (`agentcore/interactive_gates.go`). Listing one of them resumes after
  those cards, so an agent whose click was approved goes on to check what it
  did:

  ```yaml
  agent_policy:
    critical_tool_resume: [playwright_browser, connector_studio]
  ```

  Such a member matches the tool's name exactly, not as a suffix, because the
  entry names fleet's tool and a suffix would reach an MCP tool ending in the
  same word (`mcp_tools_bash`). Listing the tool in `critical_tools` as well
  was the only way before, and it costs more than it buys: in chat its own
  gate still decides which calls get a card (the critical gate leaves these
  four to their gates), but a scheduled run then holds every call of it until
  its audit passes, and the suffix makes every MCP tool ending in the same
  name critical. A member that is also in `critical_tools` keeps the suffix
  rule; in `notify` mode it is kept for fleet's own tool by its exact name,
  since that tool's gate still stages cards. The handler-only tools
  (`schedule_task`, `manage_tasks`, `preview_email`,
  `suggest_advanced_model`) cannot opt in: their cards never resume.
- A member that is neither a critical suffix nor one of those four tools, or
  whose `critical_tool_modes` entry is `notify`, stages no card and so could
  never resume: boot drops it with a log line, and `fleet validate-config`
  reports it in the `agent_policy` floor check
  (`agentcore.ResumeAfterApprovalProblems`, the same code). So is a cap
  outside 1–60, which falls back to the default.
- Installed at boot from `cmd/fleet/main.go` like every other `agent_policy`
  value. The scheduled `fleet run` path stages no cards and does not install
  it.
- **Absent key = today's behaviour on success, decline, or timeout.** When no
  tool opted in and the card succeeds, is declined, or times out,
  `noteApprovalSettled` returns before touching anything, no card is armed at
  staging, the approve/decline answers carry no new key, and the card payload
  gains no new field (`resume_after_approval` is only sent when true). When an
  approved action **fails at execution time** (it did nothing, and was not
  stopped by the user), `executeClaimedApproval` durably arms the row via
  `ArmFailedApprovalResume` so a single recovery turn starts with the error in
  context.
- **An action that may have taken effect starts nothing by itself**
  ([ADR-0138](adr/0138-an-approved-action-that-may-have-run-is-not-a-failure.md)).
  A timeout after the request went out, a dropped connection, a provider's 5xx
  or a server's own "outcome unknown" is not a failure to fix and retry. The
  row keeps `is_err` NULL and the card reads as `execution_unknown`. A card
  that was armed at staging still continues, with `outcome=unknown`.
  [APPROVAL-CARDS.md](APPROVAL-CARDS.md#what-an-approved-actions-end-is-called)
  has the table.

### The flow

1. **Staging arms the card.** `approvalStager.Stage` creates the approval row
   and, for an opted-in tool, sets `approvals.resume_state = 'armed'`
   (migration 072). The intent is durable from the moment the card exists. A
   card superseded by a newer call of the same tool is disarmed
   (`'superseded'`) by `SupersedePendingApprovals`, so it never resumes.
   Handler-only cards (`schedule_task`, `manage_tasks`, `preview_email`, model
   suggestions) are never armed.
2. **Every settlement kicks a debounce.** The approve path (after
   `SetApprovalResult` has committed the outcome and its history breadcrumb,
   including a call that answered `executing` and finished detached), the
   decline path, the expired click, the expiry sweep and the suggestion card
   all call `noteApprovalSettled(conversation)`. It (re)arms a per-conversation
   debounce of 2 s (`approvalResumeDebounce`). A card that did not opt in kicks
   too: it may be the card a waiting resume depends on.
3. **One transaction decides** (`store.ClaimApprovalResume`), when the
   debounce fires:
   - It locks the conversation row (`deleted_at IS NULL`). A deleted
     conversation is never resumed; its settled armed cards are marked
     `dropped`.
   - A resume runs as the person who staged its cards. The settled armed
     cards of anyone other than the owner who can no longer take part in the
     conversation (removed from it, Multiplayer turned off, their account
     disabled or made a viewer) are marked `dropped`
     (`dropUnreachableApprovalResumesTx`). The launch would refuse their turn
     anyway, but a claim would first count against the hourly cap, supersede
     the chat's model suggestions and notify them of a skip. The check is
     made here, where the turn is decided, so it holds however access was
     lost. Transferring the chat drops every armed card in it
     ([CHAT-TRANSFER.md](CHAT-TRANSFER.md)).
   - If any other card of the conversation is still pending (display-only
     `preview_email` cards excepted: they never expire) or still executing,
     nothing changes. That card's own settlement kicks again. This is the
     coalescing: several cards settled close together (one per SSP group,
     say) produce one turn, after the last of them.
   - Otherwise it claims every armed, settled card (`'claimed'`) and inserts
     ONE input-queue row of mode `resume` (migration 073/074), keyed
     `approval-resume:<first card id>`, all in the same transaction. A card can
     therefore resume at most once, whatever happens to the process between
     the claim and the turn.
   - Over the hourly cap (counted from the conversation's `resume` rows in the
     last hour), or with the conversation's queue already at its depth cap
     (20), it marks the cards `'skipped'` and appends a notice to the
     conversation instead ("Automatic continue skipped: … Send a message to
     continue."). No turn starts.
4. **The turn runs through the ordinary queue.** `maybeDrainQueue` launches
   the row through `launchQueuedTurn → startTurn → runTurnAsync →
   agentcore.Run`, the same path as a follow-up the user queued. So it has the
   same governance, persona, model (including the lockdown migration),
   connector selection and seats (read from the conversation), per-user
   concurrency cap, turn timeout and cost/token ceilings as any turn. If a
   turn is already running, the row waits in the queue (the web shows it as an
   **auto-continue** chip that can be removed or sent now) and that turn's
   completion drains it. A Stop with scope all cancels it like any queued
   input. The running turn can be an in-chat patrol's: a scheduled run is not
   held while a card waits
   ([ADR-0120](adr/0120-a-waiting-approval-card-does-not-hold-a-scheduled-run.md)),
   so a card approved during the run resumes after it.
5. **The input is fleet's, labelled.** The row's message, and so the turn's
   user-role input, reads for example:

   ```
   [Approval resolved] mcp_deals_update_deal approval_id=… outcome=approved.
   The result is in the conversation; continue the task: verify it and carry
   on, or stop if nothing remains. Do not retry a declined or timed-out action
   unless the user asks. Do not run an action whose outcome is unknown again
   unless a check shows it did not happen, or the user asks. (Written by
   fleet, not the user.)
   ```

   Several cards read `[Approvals resolved] a approval_id=… outcome=approved;
   b approval_id=… outcome=declined. …`; an approved call that reported an
   error adds `result=error`, and only then does the text say to fix and
   retry, "only what failed". The outcome is `approved`, `declined`,
   `timed_out` or `unknown` (it may have taken effect: look it up first)
   (`store.ApprovalResumeInputText`). The turn carries `agent.InputKindApprovalResume`: the
   persisted user entry has `content.kind = "approval_resume"`, `user.message`
   carries `kind`, and both `turn.started` frames carry `input_kind`. The
   blocks that read the user's words (context handles, `/skill` invocation,
   connector hints) and memory auto-indexing are skipped for it; the
   workspace, shared-file and branch blocks are not.

   "The result is in the conversation" is the staged call's own tool result.
   Replay pairs the settled outcome with the original call (every provider
   needs a result right after its call), which puts it before the text the
   model wrote after staging ("I staged a card; nothing has changed yet").
   Read in that order, a model "corrected" its accurate reply and told the
   user the write had run before approval. So replay
   (`agent.selectToolResults`, `approvalOutcomeNote`) prefixes a staged
   call's settled outcome with a note: during that turn the call was only
   staged, and the card was settled after the turn ended (or, for a click
   that landed while the turn was still running, out of band and unseen).
   The note stays inside the tool result, so the outcome keeps its
   tool-output provenance; a card still pending replays its placeholder
   unchanged. This applies to every staged call's outcome, with or without
   a resume turn.
6. **A resume never approves anything.** The new turn's critical calls go
   through the same stager and stage new cards. A tool in
   `critical_tool_no_session_approval` cannot carry a session pre-approval at
   all; for any other tool, only a policy the user set with "apply to all"
   applies, exactly as in a turn they typed.
7. **A resume of an administrator's message stays in Manual.** A card staged
   while a turn carried out an administrator's message
   ([ADR-0115](adr/0115-chat-administration.md)) records the administrator
   (`approvals.admin_email`, migration 0217) when it is created, so it holds
   however it is later armed (at staging, or after an approved call fails).
   The claim copies the administrator onto the resume row (`sender_email`),
   and the drain gives the turn the administrator, so it runs as the
   message's own turn did: Manual approvals, no session approvals, unattended
   (no optional connectors, no show_ui countdown, no Autonomous note). It is
   not a patrol's resume even in a chat with a patrol or timer
   (`isPatrolOrPatrolResume`), so an email to the owner alone stages a card,
   and its cards arm a resume only for a `critical_tool_resume` tool. Its own
   cards record the administrator again, so the chain stays clamped. Without
   this the continuation ran in the owner's Auto or Autonomous mode while
   carrying on the administrator's instructions.

### Restart: dropped with a note, never run

Choice: a resume that was due but had not started when the process stopped is
**dropped**, with a note in its conversation. It is never started by a restart.
This is the input queue's rule (boot recovery never auto-drains: a restart
must not start unattended LLM spend), and it removes any chance of a resume
running twice.

- `DropApprovalResumesAtBoot` runs at boot after `RecoverStrandedApprovals`
  (which records a card cut off mid-call as outcome unknown) and
  `RecoverInputQueue` (which returns an uncommitted running row to the queue).
  In one transaction it marks every armed, settled card `dropped`, cancels
  every `resume` row still queued, and appends one notice per conversation:
  "Automatic continue was not started because fleet restarted before it could
  run. Nothing was re-run. Send a message to continue."
- A `resume` row whose turn had committed its input before the crash is
  completed by `RecoverInputQueue` (the turn ran; stranded-turn recovery
  projects it) and is never re-run.
- A card still pending at boot stays armed: when it is settled in the new
  process it resumes normally.
- The sweep runs on its own 30 s deadline with one retry, and the guarantee
  does not depend on it: `launchQueuedTurn` refuses any `resume` row created
  before this process started (`Server.processStart`), cancels it and writes
  the same note. A settled armed card the sweep missed is only claimed if a
  later settlement in the same conversation triggers a decision, and then it
  joins that person-triggered resume.
- While the process drains for shutdown, `decideApprovalResume` decides
  nothing, so the cards stay armed for the boot sweep.

### Clients

- **Web.** The approve/decline answer carries `"resume": true` for an armed
  card, and so does any idempotent replay of it (a lost answer, a second tab,
  **Check result**) once the card is claimed. It also does for a card that did
  not opt in while another card of the conversation is still armed, since
  settling it may release the resume that was waiting on it. The card then calls `followApprovalResume`, which probes `/inflight`
  on a backoff (first look after 2.5 s) and attaches to the turn fleet started,
  which streams like any turn. It follows for 30 s after a settled card, and
  for up to 31 minutes when the answer was `executing` (the approved-call
  budget's ceiling is 30). A conversation reloaded while such a card is still
  executing follows the same way (`resume_after_approval` on the executing
  card). A running card of a tool in `critical_tool_progress` or
  `critical_tool_stop` settles through its poll of the one-card GET
  ([APPROVAL-PROGRESS.md](APPROVAL-PROGRESS.md)) rather than a POST, so that
  GET's settled card carries `"resume": true` on the same terms and the card
  follows for 30 s when it does. This is the only signal for a call that fails
  after its early `executing` answer: its recovery is armed after that answer
  was sent. A running card's poll answer carries no `resume`. If nothing
  appears in time it reloads the transcript, which shows a turn that ran
  unseen or the note saying why none started. A hidden tab keeps
  waiting without probing; the existing tab-return handler reattaches.
- The resume input renders as a muted **Continued automatically after an
  approval — not typed by you** row (exact text behind **Show**), live
  (`user.message.kind`) and after a reload (`content.kind`), with no Edit.
  Notice entries render as muted lines under the assistant message they
  follow; they never open a user row, so the recovery code's user-turn counts
  are unchanged.
- **Exports** label the input "Fleet (continued after approval)" and include
  notices in the full-detail scope. The promote-to-task and save-as-workflow
  transcripts leave the input out (it is not something the user asked for).
- **Terminal and ACP clients** see the new turn's frames if they are attached;
  the contract scenario `approval-resume` (below) proves they consume a
  `turn.started` with `input_kind` without change. Neither renders persisted
  history, so neither shows the input or notices specially.

### Observability

- A resume skipped over the hourly cap or a full queue also sends the
  conversation owner a browser push when Web Push is configured
  ([APPROVAL-PROGRESS.md](APPROVAL-PROGRESS.md)), so a person who walked away
  learns the task is waiting for them.
- Each decision that claimed cards logs an `audit:` line naming the
  conversation, the queue row and every card with its outcome, or why it was
  skipped, and counts `fleet_approval_resumes_total{outcome="queued"|"rate_limited"|"queue_full"}`.
- The queue row (`chat_input_queue`, mode `resume`) is the durable record of
  each resume, kept for the queue's retention window; the cap counts these
  rows.
- The resume turn's own frames (`turn.started` with `input_kind`, from the
  agent's Observer stream, and `user.message` with `kind`) are persisted in
  the turn's event ledger like every frame.

### At a budget's limit

The approved call runs: it asks no model. The follow-up turn waits in the queue
while the person's budget is at its limit ([BUDGETS.md](BUDGETS.md)), says so
in its row, and starts by itself when the budget opens, one chat of a person at
a time.

## Deviations

- **The durable turn journal (#798) gets no new record kind.** Its two kinds
  (tool intent, tool result) are inputs to stranded-turn recovery; a third
  kind would have to be taught to that recovery. The observer stream, the
  ledger and the queue row record each resume instead.
- **The cap and the note are per conversation, not per user or per
  deployment**, and a skipped resume is not retried later in the hour: the
  conversation gets a note and the user continues by hand.
- **"Pending" excludes preview cards.** A `preview_email` card is
  display-only and never expires, so waiting for it could block a resume
  forever.
- **A timeout resumes once, never in a chain.** When every settled card timed
  out and a resume turn staged them, no further turn starts
  (`ApprovalResumeSkipTimedOut`, the same outcome as a conversation with a
  schedule). The card carries that fact itself (`approvals.staged_by_resume`,
  migration 0206, written when it is armed), because the turn and queue rows
  can be swept before a long timeout expires. Nobody answered the first unattended turn's card, so another turn
  would only stage it again: on 2026-11-20 one unanswered chat had run a paid
  turn at each daily expiry for three days. A card the user approves or
  declines still resumes, whichever turn staged it.
- **The approve POST is the web's trigger.** Nothing pushes a server-started
  turn to an open tab; the web follows after the POST (or after a reload with
  an executing card, or when a running card's poll sees it settle) and
  otherwise relies on tab return and reload. So a turn
  started because a card **timed out** (the expiry sweep, no POST) appears in
  an open, idle tab only on tab return or reload; the user guide says so.
- **The resume input counts as a user message** for the `suggest_advanced_model`
  cooldown (`CountUserMessagesAfterTimestamp`), which counts user-role text
  rows. It is a user-role row by design: the model reads it as the turn's
  input, and the edit flow's "latest user message" must be it.

## Deferred

- **Surviving a restart.** Dropping with a note was chosen over re-running at
  boot. A resume that survives would need a per-deployment decision on
  unattended spend after a restart.
- **A live push of the turn to an open tab** (a conversation-level event
  channel) instead of following after the click.
- **Hot reload.** Like every `agent_policy` value the list is installed at
  boot; a card is armed by the policy in force when it was staged, and a card
  armed under an earlier policy still settles into a decision (and a resume)
  after a restart that removed its tool.
- **Re-checking outstanding cards at the queue head.** The "nothing pending"
  check is taken when the resume is claimed. If a turn that is running at that
  moment stages a new card before it ends, the queued resume still starts when
  that turn ends. Its model sees the new card's APPROVAL_REQUIRED placeholder,
  and that card's own settlement starts another resume if its tool opted in.
  Closing the window would need the queue row linked to the cards it claimed,
  so it can be un-claimed at launch. Follow-up.
- **Scheduled runs.** `fleet run` stages no cards, so there is nothing to
  resume there.
- **Bundles adopt the key after this release ships**: the manifest decoder is
  strict, so an older fleet refuses a bundle that carries it.
