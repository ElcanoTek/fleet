# ADR-0083: A settled approval card may start one chat turn, through the queue

- **Status:** Accepted
- **Date:** 2026-10-10
- **Deciders:** fleet maintainers
- **Relates to:** the "Governance is one core" invariant in `AGENTS.md`,
  [ADR-0080](0080-generative-ui-cards-are-declarative-data.md) (a card never
  acts; its submit is an ordinary user turn), the input queue's
  no-auto-drain-at-boot rule ([INPUT-QUEUE.md](../INPUT-QUEUE.md)).
- **Design note:** [`RESUME-AFTER-APPROVAL.md`](../RESUME-AFTER-APPROVAL.md)

## Context

Until now every interactive turn started from something a person sent: a
message, a queued follow-up, a card's submit (ADR-0080 makes even that an
ordinary user turn). An approval card's outcome is written to history outside
any turn, and the agent reads it only on the user's next message. For
multi-step work that ends each step on a card (a batch of record updates, one
card per group), the agent therefore stalls after every card: it promised to
verify and could not, because nothing ran it.

Letting fleet start a turn on its own touches three properties the project
relies on: governance happens in one loop; unattended model spend is bounded
(the reason boot recovery never auto-drains the queue); and a person can tell
their own words from text fleet wrote (ADR-0058's split of injected context).

## Decision

A bundle may list critical tools in `agent_policy.critical_tool_resume`. When
a card for such a tool is settled (approved with its outcome recorded,
declined, or timed out) and no other card of the conversation is still pending
or executing, fleet starts **one** new turn in that conversation, under these
rules:

1. **Opt-in per tool on success/decline/timeout; automatic recovery on execution error.** For a successful, declined, or timed-out card, a turn starts on its own only when the tool is listed in `agent_policy.critical_tool_resume` (or staged by an unattended in-chat patrol turn). When an approved action fails at execution time before post-execution output governance (and was not stopped by the user), fleet durably arms the row (`ArmFailedApprovalResume`) and starts one recovery turn so the agent can inspect the error in history and recover gracefully instead of stopping dead.
2. **Through the ordinary queue, so through `agentcore.Run`.** The turn is an
   input-queue row (mode `resume`) drained by the same launch path as a
   follow-up the user queued: same governance, persona, model, connectors,
   seats, concurrency cap and ceilings. It never runs beside another turn of
   the conversation, and Stop covers it.
3. **At most once per card.** The claim of the settled cards and the insert of
   the row commit in one transaction; cards settled close together coalesce
   into one turn.
4. **Bounded.** A per-conversation hourly cap (default 10, bundle-settable
   1–60) and the queue's depth cap; past either, the conversation gets a note
   and no turn.
5. **Never after a restart.** A resume that had not started when the process
   stopped is dropped at boot with a note in the conversation, consistent with
   the queue's no-auto-drain rule.
6. **Fleet's words are labelled as fleet's.** The turn's input is a fixed,
   labelled notice naming the cards and their outcomes, persisted with
   `kind = "approval_resume"` and rendered as a notice, never as the user's
   message.
7. **It approves nothing.** Any critical call the new turn makes stages a new
   card.

## Consequences

- The invariant becomes: an interactive turn starts from a person's input,
  from a settled approval card of a tool the bundle opted in (or an in-chat
  patrol card), **or** from an approved card whose execution failed (and was
  not stopped by the user), through the queue. No other server-started chat
  turn exists.
- Opted-in deployments spend model tokens without a message from the user,
  bounded by the cap; every resume is an audit log line, a counter, and a
  durable queue row.
- Clients must not assume every turn has a user bubble: the web renders the
  notice row and follows the conversation after a resumable card's answer;
  the stream contract records a turn with `input_kind`.
- A restart loses a due resume (with a note) rather than risking an
  unattended or duplicate run.

## Amendment — an action that may have taken effect is not a failure (2026-12-30)

[ADR-0138](0138-an-approved-action-that-may-have-run-is-not-a-failure.md)
narrows "failed" in rule 1: an approved action that may have taken effect (a
timeout after the request went out) arms nothing.

## Amendment — fleet's own card-staging tools may opt in (2026-11-30)

`critical_tool_resume` also accepts, by exact name, the four tools of fleet's
own that stage a card for some of their calls without being critical:
`playwright_browser` and `connector_studio` (a browser step that changes a
page; a connector change), `bash` (a risky command) and `chat_patrol` (a
patrol created or changed). Before, a member had to be critical. Listing one
of these in `critical_tools` as well did opt it in, since in chat its own gate
still decides which calls get a card, but at a cost unrelated to resuming: a
scheduled run held every call of the tool until its audit passed, and the
suffix made every MCP tool ending in the same name critical. Every rule above
is unchanged: the bundle opts in per tool, the turn goes through the queue,
the cap and the restart rule hold, and a resume approves nothing. The
handler-only tools (`schedule_task`, `manage_tasks`, `preview_email`,
`suggest_advanced_model`) still cannot opt in. Found in the #1928 QA round.
