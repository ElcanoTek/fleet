# ADR-0134: A budget can stop everything, before it starts

- **Status:** Accepted
- **Date:** 2026-12-30
- **Deciders:** fleet maintainers
- **Extends:** [ADR-0046](0046-remove-per-key-spending-caps.md)
- **Design note:** [`BUDGETS.md`](../BUDGETS.md)

## Context

ADR-0046 made the rolling budget the one spend gate, asked when a task is
created. Chat turns, patrols, timers, the next runs of recurring tasks and the
runs that webhooks, emails and other runs start all count towards a budget, and
none of them asked it. So a "hard" limit bounded the smaller part of what a
person spends.

## Decision

- **A budget says what its hard limit stops**: `new_tasks` (what it did) or
  `everything`. Budgets that exist at the update keep `new_tasks`; a new one
  gets `everything` unless it says otherwise. Omitting the field never changes
  an existing budget.
- **Still one gate and one account of spend.** Every new caller asks the same
  `budget.Enforcer`, which reads the same metering. Reading one person's spend
  by index is a second query over the same rows, pinned to the usage report's
  sums by tests.
- **The check is before work starts, never during it.** Spend can pass a limit
  by what is already running.
- **Nothing a person wrote is lost.** A message is refused before anything is
  stored and stays in the composer; one already accepted is held in the queue
  and goes on by itself, one chat per person at a time.
- **A skipped slot is not a failure**, and the person is told once per window.
- **The budget is that of whoever the work is metered to**: the sender of a
  message, the creator or key of a task, and for a task a run created, whoever
  began the chain.
- **Unreadable spend starts nothing**, in chat too.

## Consequences

- An administrator can now stop a person's chat with a number. New budgets do
  this by default, which the form says before saving.
- The clamp to the per-run ceilings (ADR-0046, `min(budget, ceiling)`) now
  decides when a person's whole work stops. It is kept, and shown.
- Every chat message of a person with a budget costs two indexed reads more.

## Alternatives rejected

- **Widen every existing budget at the update.** Someone's chat would stop
  because of a limit that was set when it could not.
- **Cut off a running turn at the limit.** It would lose work already paid for
  and could stop between two halves of an outside change. The per-run ceilings
  already bound one run.
- **Let chat through when the spend cannot be read.** See the design note.
- **Release everything held when the window opens.** A burst of turns would be
  checked against the same unspent budget and pass it at once.
- **A cached answer per person.** The indexed read is fast enough, and a cached
  "open" is how a stream of messages would run past the limit.
