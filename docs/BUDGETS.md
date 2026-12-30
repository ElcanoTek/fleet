# Budgets that stop chats, patrols and recurring runs

**Status:** shipped. Builds on the budgets of
[USAGE-ANALYTICS.md](USAGE-ANALYTICS.md) (Part 2), which still describes the
budget row, the spend it is measured against, the soft alert and the admin
surface. Decision: [ADR-0134](adr/0134-a-budget-can-stop-everything.md).

A hard limit used to refuse the creation of background tasks and nothing else.
A person whose budget was spent went on chatting, their patrols kept firing and
their recurring tasks kept running, all of it counted against a limit that did
nothing about it. A budget now says what its hard limit stops.

## What a hard limit stops

| `stops` | At the hard limit |
| --- | --- |
| `everything` | Nothing new starts for that person or key until the window ends or the limit is raised: see the table below. |
| `new_tasks` | Only the creation of tasks is refused, as before. |

- **A new budget stops everything** unless it says otherwise. The form on
  **Analytics → Spend & Budgets** says so in words and offers the narrower
  choice.
- **A budget that existed before the update keeps `new_tasks`.** Its row says
  **New tasks only**, with a **Stop everything** button beside it.
- `POST /admin/budgets` and `fleet sched budget create` take `stops`
  (`--stops`). Left out, a new budget gets `everything` and an existing one
  keeps what it has.

What an exhausted `everything` budget does, for the budget's person:

| Work | At the limit | Afterwards |
| --- | --- | --- |
| A chat message, Edit, Retry, **Send now** | Refused with 402 before anything changes. The text stays in the composer, under a line that says whose budget it is and when it opens; like any unsent text, it goes when the page is reloaded or closed. | The person sends it again. |
| A message already in a chat's queue | Held: it keeps its place and says until when it waits. | Goes on by itself. |
| The assistant's follow-up after an approved action | Held in the queue in the same way. The approved action itself runs. | Goes on by itself. |
| A patrol's slot | Skipped, reason `budget`. | Runs at its next slot. |
| A timer | Waits (it has no next slot); looked at again every five minutes. | Runs once. |
| **Run now** on a patrol or timer | Refused with 402. | The person presses it again. |
| The next run of a recurring task | Skipped, with the reason on the task. The last one before its end date ends the task as cancelled, and the reason says so. | Runs at its next slot. |
| A one-time scheduled task | Stays due, with the reason on the task. | Runs once. |
| A task a running task creates (`create_task`) | Refused; the run is told not to try again. | |
| A run a webhook or an email starts | 402 with `Retry-After`. The delivery is not recorded. A repeat of a delivery that already ran is answered `duplicate` as ever, before the budget is looked at. | The same delivery, sent again, runs. |
| A chat a webhook opens (bundle triggers) | The same, on the budget of its `notify_user`. | The same. |
| Creating a task | Refused with 402, as before. | |

A **key** budget covers the work that carries its key: creating tasks, their
next runs, the runs their triggers start and the tasks those runs create. Chat
and patrols carry no key, so it never stops them, and the form, the alerts and
the limit message say so in words of their own.

**What is never stopped.** Reading, pressing Stop, removing a queued message,
approving and declining. A turn or run that is already going is not cut off,
and a task run that is woken after an approval goes on.

**Who the work belongs to.** A chat turn is on the budget of the person it is
metered to: whoever sent the message, also in a Multiplayer chat, so one
participant at their limit does not stop the others. A task is on the budget of
the account or key that created it. A task another run created names only that
run, so the chain is followed to whoever began it
(`storage.TaskBudgetPrincipals`).

## How far spend can pass the limit

The check happens before work starts, so spend passes a limit by:

- what is running when the limit is reached: every turn and run already going
  finishes. Each is bounded by the per-run ceilings (`FLEET_MAX_COST_USD`,
  `FLEET_MAX_TOTAL_TOKENS`), and a person can have as many as the capacity
  limits allow;
- what starts in the same moment: two messages sent together to two chats are
  both checked against the spend before either, because a turn is metered when
  it ends;
- the small calls beside a turn (a chat's title, a summary) that are not
  checked.

A person who sends one message at a time therefore passes a limit by at most
one turn. The check reads the spend each time and keeps no cached answer, so a
stream of messages cannot run on past a stale one.

## When the budget opens

A budget opens when its window ends, or at once when an administrator raises,
narrows or deletes it. Nothing has to be pressed:

- patrols and recurring tasks run at their next slot; timers and one-time tasks
  start at the next look;
- held messages are released by the scheduler's pass, **one chat of a person at
  a time**, the one waiting longest first, and only while no turn of theirs is
  running. A budget that opens with ten chats waiting starts one turn, not ten,
  and each further one is checked against what the turns before it spent. A chat
  that cannot start one now (someone else's turn is running there) is passed for
  the next;
- an account disabled in the meantime has nothing released.

**The order within a chat is kept.** Nothing of a person overtakes what they
have held in the same chat: no drain takes a later input of theirs past it. A
new message there, sent once the budget is open, goes to the end of the queue
and releases that chat at once, without waiting for its turn among the others.
That holds while a held one is being started too, because a chat's queue starts
one input at a time ([INPUT-QUEUE.md](INPUT-QUEUE.md#one-input-is-started-at-a-time)).
Once its turn is running it is a turn like any other: with nothing else held
there, what the person types steers it.
Another participant's messages in a Multiplayer chat pass, as they are on a
different budget.

**A release cannot be lost.** Releasing a chat does not erase the hold; it
marks the rows as released (`budget_held_until` = 0), and that stays until they
have run. Whoever releases a chat also starts its queue on every way out, and
the scheduler's pass starts any chat that still has a released row and no
running turn, so one released by a process that stopped before it could start
it goes on too. The mark is what tells these rows from ordinary queued ones,
which a restart leaves waiting on purpose ([INPUT-QUEUE.md](INPUT-QUEUE.md)).

A hold is on the queue row (`chat_input_queue.budget_held_until`), so held
messages survive a restart. The follow-up after an approval is the exception:
as before ([RESUME-AFTER-APPROVAL.md](RESUME-AFTER-APPROVAL.md)), a restart
drops a waiting one with a note in the chat.

## Telling the person

Once per window, the first time the limit holds something nobody is watching (a
slot, a scheduled run, a queued message, an inbound event), however many it
holds after that:

- through the deployment's notifications, as `budget_limit` (email or webhook,
  and for a user budget the person's browser notification);
- for a user budget, by an email to the person's own address, when the
  deployment can send email and the account can sign in.

A person whose own message was refused has just been told, so that sends
nothing. The claim is a column on the budget (`stop_alert_window_start`), taken
before anything is sent, as for the soft alert. Changing the limit arms it
again; changing only what the budget stops does not. The message names the
budget and when it opens, never what was held.

**Skipped is not failed.** A slot a budget skips has no run result, so it never
counts towards the pause of a failing patrol
([PATROL-ALERTS.md](PATROL-ALERTS.md)). A run that was already queued when the
limit was reached waits like any queued message. The time it waits is not time
it failed to start.

## What the Budgets page shows

For a budget at its hard limit, the status says until when nothing starts, and
for an `everything` budget what it holds now: chat messages waiting, and the
active patrols and timers and the scheduled tasks that are due before the
budget opens. One that is due later misses nothing and is not counted. The API
gives the same as `exhausted` and `holding`.

## When the spend cannot be read

Nothing starts, in chat as for tasks. Chat could have let the message through,
and does not:

- the spend is in the database the turn itself needs, so a turn let through
  then would usually fail anyway;
- letting it through would make a database problem the way past every limit;
- waiting costs nothing here. A message is refused with 503 and stays in the
  composer, a queued one is tried again after 15 seconds, and a slot stays in
  flight and is tried again.

It is not taken for a budget at its limit: nothing is recorded as skipped and
nobody is told.

## One gate, one account of spend

Every check is `budget.Enforcer`'s, over the same metering as before (ADR-0046):

| Method | Asked by |
| --- | --- |
| `CheckCreate` | Creating a task. Every budget counts. |
| `CheckStart` | A person at the screen: a message, Edit, Retry, Send now, Run now. Only `everything` budgets count. |
| `CheckUnattended` | Everything that starts by itself. The same, and it sends the message above. |

When several budgets are at their limit, the answer names the one that opens
last, so the time given is one at which trying again can work.

**Cost.** Without a budget, a check is one indexed `SELECT` on `budgets`. With
one, it reads one person's rows through an index on the account and the time
(`turn_metrics`, `task_iterations`) instead of adding up everyone's. Measured
on 2 million chat turns of 200 people over 60 days, the chat half of a check
took 0.3 ms for a person with no turns in the window, 2 ms for 1,700 turns,
10 ms for 12,000 and 52 ms for 52,000 in a month; adding up everyone for that
month took 517 ms. The update builds these three indexes (one on `turn_metrics`,
two on `task_iterations`) inside its migration, so fleet starts only once they
are built; an installation with millions of chat turns should expect that start
to take longer.

## Limits

- **The per-run ceilings also cap a budget.** As before (ADR-0046), a hard
  limit above `FLEET_MAX_COST_USD` or `FLEET_MAX_TOTAL_TOKENS` counts as that
  ceiling. With `everything` this matters more: with the default ceiling of 50
  credits, a monthly budget of 500 stops all of a person's work at 50. So that
  this surprises nobody, the form warns beside the field as soon as the typed
  limit is above the live ceiling (`GET /admin/budgets` returns the ceilings),
  with the number that will apply and where to raise it: **Settings → Admin →
  Features → Per-run cost ceiling** or **Per-run token ceiling**. **Stop
  everything** on such a budget asks first, with the same words. `fleet sched
  budget create` prints the warning after it saves. It names a number only when
  it could read what the server is configured with: the admin setting, or the
  environment of the server's own unit or env file. It says "configured",
  because a running server may not have reloaded it yet. Run where it cannot
  read them, it says that instead. The table shows the
  ceiling and **clamped from**, and every message that names a hard limit names
  the one that applies. `POST /admin/budgets` itself says nothing: a script
  compares with the ceilings in the list.
- **The spend of a task another run created counts towards nobody**, as before:
  it carries no account or key. Its start is checked against the budget of
  whoever began the chain, but what it spends does not add to that budget.
- Work with no person and no key (the admin key's tasks, and their triggers) is
  not checked.
- A retry of a failed task run is a run too: due at the limit, a recurring
  task's is skipped with that occurrence and a one-time task's waits.
- There is no per-project budget, and no warning in the chat before the limit;
  the soft limit is the way to be told early.

## Tests

`internal/sched/budget/stops_test.go` (which budgets count, one message per
window), `internal/sched/db/budget_stops_test.go` (default and omitted `stops`,
the indexed sums against the usage report, slots and timers),
`internal/sched/scheduler/budget_gate_test.go` (recurring and one-time tasks),
`internal/sched/handlers/trigger_budget_test.go`,
`internal/store/budget_hold_test.go`, `internal/httpapi/budget_gate_test.go`
(refusals, holds, the order within a chat, release, Multiplayer, approvals),
`internal/admincli/budget_ceilings_test.go` (which ceilings the CLI names),
`web/src/app/chat/ui/useTurnStream.budget.test.ts`, and end to end
`web/e2e/live/budget-stops-everything.spec.ts`.
