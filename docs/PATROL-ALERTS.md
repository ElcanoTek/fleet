# When a patrol goes wrong: results, alerts and the pause

**Status:** shipped. Builds on [CHAT-PATROLS.md](CHAT-PATROLS.md).

A patrol works when nobody is watching, so nobody saw it stop working. The
scheduler recorded that a run was *delivered* to its chat and never how the
turn ended, and the Patrols page drew a green dot for it either way. Now every
run has a result, the person the patrol runs as is told when runs start going
wrong, and a patrol that keeps failing is paused.

## A run's result

`sched.chat_schedule_runs` still says what became of a fire: `queued`,
`busy` with a reason, `failed` to deliver. The result is separate, in
`sched.chat_schedule_run_results`, one row per run whose turn started:

| Result | When | Streak |
| --- | --- | --- |
| `running` | The turn is going. | |
| `waiting` | The turn could not start and its input is back in the queue. The app shows it as a run that has not started. | |
| `succeeded` | The turn finished. A run that ends on a waiting approval card finished too. | Ends it. |
| `problem` | The turn finished, but a connector that is on for the chat was left out because it needs signing in again. | Not a failure. |
| `failed` | The turn ended in an error, reached its time or cost limit, or could not start. | Counts. |
| `stopped` | A person pressed Stop. | Left as it was. |
| `interrupted` | A restart cut the run off. | Left as it was. |

The result is written in the transaction that ends the turn
(`store.FinishPatrolTurn`), with the schedule's own summary of it, so the two
cannot disagree. At boot, before any turn starts, a run still marked `running`
becomes `interrupted`; if its input goes back to the queue, the run it then
gets is recorded on the same row. If the end cannot be written, it is tried
again in the background for about a minute, so the streak and the alert still
come. A run from before this shipped has no result, and is drawn grey.

**A run that cannot start** (the sandbox or the database is not there) goes
back to the queue, as it did before, and tries again every few seconds. Once
it has spent 15 minutes failing to start, it has failed and its input is
cancelled, so it does not run later. Before this it went round without an end.
Only failed starts count (`start_failed_seconds`): not the time it waited
behind another turn, and a try cut off by a restart starts the count afresh.

**Waiting for a free slot is not a failure.** When every agent slot of the box
is taken, or the person has as many turns going as they may, the run stays in
the queue for as long as that takes. It is not cancelled, does not count and
alerts nobody.

**A skipped slot has no result.** No turn ran, so it neither counts nor
resets. A new reason to skip a slot needs nothing here: a slot skipped because
the person's budget is at its limit ([BUDGETS.md](BUDGETS.md)) is one.

## The cause

The reason shown is one of a closed set of sentences (`models.PatrolCauses`):
the model did not answer, the provider account is out of credits, the chat is
too long for its model, the model refused the request, the chat's model is no
longer available, the time limit, the cost limit, a safety check, the run could
not start, a connector needs signing in, or something went wrong. What the
provider or a connector answered is never stored here or sent. For a connector
the app also names it, to the patrol's own person only; a push or an email
does not.

The sentences are in the server (English, for email), the app's catalogs and
the service worker. `serviceWorkerPush.test.ts` compares the three.

## The alert

Once per streak: on the first failure or problem after a good run, and again
when the patrol is paused. A problem that turns into failures alerts again. A
good run ends the streak.

It goes to the person the patrol runs as:

- **In the app, always.** The row on the Patrols page has a red dot (failed, or
  paused by fleet) or an amber one (a problem) with the reason. The **Patrol
  bar** in the chat says the same, beside **Resume** when the patrol was
  paused; a hidden bar comes back once for that. **Patrols** in the sidebar
  counts what the person has not looked at. Opening the Patrols page, or the
  chat with its bar, takes it off the count.
- **Browser notification,** if they turned those on
  ([PUSH-NOTIFICATIONS.md](PUSH-NOTIFICATIONS.md)), in the reader's language.
- **Email,** if the deployment can send mail to one person: the notifier's
  reply-back settings, an SMTP host and a from address
  ([NOTIFICATIONS.md](NOTIFICATIONS.md)). In English, because the server does
  not know the reader's language. It never goes to the deployment's
  `FLEET_NOTIFY_EMAIL_TO` list, and `FLEET_NOTIFY_ON` does not filter it.

Both are on by default. **Settings → General → Patrol alerts** turns them off
for the person (`GET`/`PUT /patrol-alert-prefs`), and is there when the server
can send either. An account that can no longer sign in is sent nothing.
There is no deployment setting of its own to configure.

## The pause

Three failed scheduled runs in a row pause a recurring patrol. If fewer than
three of them are lasting failures, the streak must also be at least six hours
old. A failure is *temporary* when the provider did not answer after the
turn's own retries (rate limits, 5xx, network, timeouts:
`agentcore.ReasonRetryExhausted`), the run could not start, or the reply could
not be saved. So a 15-minute outage does not switch off a patrol that runs
every 5 minutes, and an hourly one whose model was withdrawn stops after three.

- **Run now** alerts like any run, but does not count towards the pause. It
  does end the streak when it goes well.
- The pause does what a person's does: runs that have not started are
  cancelled. It is recorded with `pause_reason = 'failures'` and the cause.
- **Resume** clears the streak, so it again takes three failures. So does a
  change to what failed: the patrol's task or schedule, or the chat's model,
  whoever makes it. A paused patrol stays paused, with its reason.
- The last run of a patrol with a run limit alerts, and there is nothing left
  to pause.
- A timer runs once: it alerts, and there is nothing to pause.

## A chat that changes hands

A transferred chat's patrols become the new owner's, paused. How their runs
went for the person before does not go with them: the streak, the unseen mark
and the pause's reason are cleared, and the connector names are taken out of
the run history. A run still going at that moment ends for the person it ran
as, and alerts nobody.

## What this does not do

- Only a person's own remote connectors report that they need signing in.
  A bundle connector whose shared credential has expired is not left out of
  the turn; its calls fail and the assistant says so in the chat.
- A turn that finishes is a good run, even if the assistant writes that it
  could not do the work. fleet does not judge the text.
- A timer has no row on the Patrols page and no count in the sidebar. Its chat
  shows the failed turn, and the push or email still goes out.
- Results are kept as long as the run history they belong to.
- The limits (three, six hours, 15 minutes) are constants.
- Skipped slots alert nobody.
