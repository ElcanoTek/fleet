# ADR-0124: A connector save card may carry one test run

- **Status:** Accepted
- **Date:** 2026-12-02
- **Deciders:** fleet maintainers
- **Relates to:** [ADR-0089](0089-an-approval-may-narrow-a-declared-list-argument.md)
  (the other rule for what an approval may run besides the staged call),
  [ADR-0083](0083-a-settled-approval-card-may-start-a-turn.md) (resume after
  approval), the approval-card lifecycle in
  [`APPROVAL-CARDS.md`](../APPROVAL-CARDS.md), the "Governance is one core"
  invariant in `AGENTS.md`.
- **Design note:** [`CONNECTOR-BUILDER.md`](../CONNECTOR-BUILDER.md) §1.4

## Context

An approval card approves exactly the staged call: `executeClaimedApproval`
runs the frozen arguments the card showed, or nothing (ADR-0089 is the one
exception, and it can only run less). Building a connector that logs in to a
site therefore cost at least two cards after the credentials form. One saved
the connector (`connector_studio` `create_custom_connector`). The connector's
login tool fills and clicks, so it is critical, and its first run was a card
of its own. In the #1928 QA round a person filled the form and then met three
more cards before they were logged in, where they expected one.

Saving a connector and running it once to see that it works are, to the
person building it, one step. Pre-approving the connector's tools after a
save would also remove the second card, but it would approve every later call
of them too, with arguments nobody has seen.

## Decision

A `create_custom_connector` call (and its update aliases, which run the same
save) may carry one `test_call: {tool_name, tool_args}`. For such a call:

1. **Checked before the card.** `tool_name` must name a tool defined in the
   same call's `custom_tools`, `tool_args` must be a JSON object (or absent),
   the encoded arguments must fit on the card (2 KiB) and carry no `$secret:`
   reference, and the tool must be one a direct call in that turn could reach
   (not hidden from chat, offered by the persona, not checked by a
   `pre_tool_use` hook the approval cannot run) and must not be one the
   bundle's policy gives a card of its own (a `critical_tools` suffix, an
   outbound email tool). Anything else, and a `test_call` on any other
   card-staging action, is refused before a card exists
   (`ARGUMENTS_REFUSED`); on `search_catalog`, which stages no card, the tool
   itself refuses it. The executor checks again before it saves, and also
   refuses a connector name a bundle server already has.
2. **The card says both.** Its first row reads "Save connector `<name>` and
   test-run `<tool>` once", the next says the test runs only if the save
   succeeds and that the approval covers only that run, and Details shows
   the test's tool and its arguments whole. A save without `test_call` keeps its card.
3. **One approval, two calls, in order.** Approving runs the save. Only when
   the save succeeded does it run exactly that one call, with exactly the
   staged arguments, under the connection name and account the save
   returned, never another connector or tool. The seat behind that name is
   opened as for an approved direct call of the tool. When a built-in
   connector of the same name would answer that name instead, the test does
   not run. The
   arguments are part of the frozen staged call, so they cannot change after
   the card is shown, and the redactor's placeholder in them is refused
   before the save, as in the save's own arguments.
4. **Through the approved-call path.** The test runs through `runStagedTool`
   on an approval row naming that call (same id, conversation and approving
   user; no card, narrowing or email choice of its own), so it reopens the
   connection's own seat, brokers its sealed credentials and runs on the same
   runner and budget as an approved direct call of the tool. No new execution
   path exists. An `audit:` log line names the approval and the tool.
5. **One outcome.** The save's result and the test's result are recorded
   together as the approval's result, governed and bounded like any other, and
   that is what the next turn (an automatic resume included) reads. A failed
   test fails the approval, and its text says the connector was saved.
6. **Nothing else is approved.** The card is an argument-sensitive floor call
   (it can never become a session policy), and every later call of the
   connector's tools is gated as it would be without the test, under the
   chat's approval mode: one that changes something (a non-GET HTTP tool, a
   browser tool that fills, clicks, presses or selects) stages its own card
   by default, a read-only one runs as it always did. A save that runs
   without a card (a pre-approval: only the test-only auto-approve hatch
   reaches it) saves and does not run the test; its result tells the model
   to call the tool itself.

## Consequences

- Building a login connector needs one card after the credentials form, and
  that card says what it will do.
- One approval can now run two calls. Both are visible on the card before
  the click, the second is fixed by the first's arguments and can only run on
  what the first saved, and both are recorded in one row.
- A test call's server sees no describer-card attestation: the person
  approved the connector studio card, not a card for the tool.
- A tool the bundle's policy names (critical suffixes, email tools) cannot be
  a test: its own gate (email checks, narrowing, result cards, notify mode,
  Stop, progress) only runs on its own card, so it is saved without a test
  and called directly, as before.
