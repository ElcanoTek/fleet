# ADR-0138: An approved action that may have run is not a failure

- **Status:** Accepted
- **Date:** 2026-12-30
- **Deciders:** fleet maintainers
- **Relates to:** [ADR-0083](0083-a-settled-approval-card-may-start-a-turn.md)
  (a failed approved action starts one recovery turn; this narrows "failed")
- **Design notes:** [`APPROVAL-CARDS.md`](../APPROVAL-CARDS.md#what-an-approved-actions-end-is-called),
  [`RESUME-AFTER-APPROVAL.md`](../RESUME-AFTER-APPROVAL.md)

## Context

An approved action that returned an error was recorded as failed, and a turn
started that told the assistant to fix and retry. Only an error holding the
exact words "outcome is unknown" was left out. A timeout after the request had
gone out has other words, so an email or a record write that had in fact
happened was called failed and proposed again. The agent loop already had a
rule for this, for calls that run without asking.

## Decision

1. **One rule.** Whether an approved connector call may have taken effect is
   read by the loop's own rule, from the broker's mark on the error (not sent,
   refused, or neither) and the server's answer. "Not sent" over HTTP means that
   no connection was ever made, on any hop. Error text is never searched
   for fleet's own words, because a server can write them. fleet's own actions
   (shell, browser, tasks, patrols, connectors) say it with a typed error from
   the place that ran them.
2. **Three outcomes.** Succeeded, failed (it did nothing), or unknown. Unknown
   is an approved row with no error bit, as after a restart in mid-call, and
   the model's tool result says to look it up before anything else.
3. **Unknown starts nothing by itself.** Only a failure arms the recovery turn.
   A card whose tool resumes after approval still continues, and that turn's
   text says to check, and speaks of retrying only for actions that failed.
4. **In doubt, unknown.** An error with no mark counts as unknown: asking a
   person to check once too often costs less than doing an action twice.

## Consequences

- After a timeout the chat waits for the person unless the tool opted in.
- A JSON-RPC error answer carries no mark, so it reads as unknown even when the
  server refused the arguments: some servers send the same code after the tool
  ran.
- Except for an email, whose answer has a reader of its own, a normal answer
  that says `"success": false` is still stored as an action
  that ran, where the loop counts it as a failure: it can stand for a batch
  applied in part.
- Rows written before this keep the outcome they were stored with. An email's
  open answer stored as a success is read as unknown on its card.
