# Chat stream recovery — losing the socket is not losing the turn

How the `/chat` client handles an SSE stream that stops telling it what is
happening. Two rules:

- **An unknown outcome is reconciled against Postgres, never guessed.**
- **A socket that stops delivering is replaced, not mourned** — if the turn is
  still running, the stream resumes where it left off.

## The failure this exists to prevent

> I set up a long-running task on my phone and walked away. The phone locked.
> When I came back and opened the site it said the assistant hadn't replied —
> but if I refresh the page the full answer is right there, and everything
> actually worked.

Two things go wrong when a phone locks mid-turn:

1. **The socket dies while the server keeps working.** iOS/Android sever the
   TCP connection on screen-lock. The server never notices anything unusual: it
   finishes the turn, writes the transcript to Postgres, and seals the event
   buffer. The browser just stops receiving.
2. **The browser doesn't find out promptly.** A suspended page's `fetch` reader
   frequently neither delivers another chunk nor rejects. The conversation goes
   on *looking* attached long after its socket is gone — so every recovery path
   that short-circuits on "already attached" does nothing, whether the turn has
   finished or is still running.

Neither of those is the bug. The bug was what the client did next: every
finalizer in the turn loop settled the orphaned assistant slot by stamping
`state: "done"` in place. That turns "we don't know" into a **terminal
success with no content**, which the transcript renders as *"The assistant
finished without a written reply."* (or, on the live-stream path, the literal
*"No response returned."*). Both are assertions about what the model did, made
from the fact that a socket closed — and both were flatly contradicted by the
database. Refreshing worked precisely because a reload reads Postgres.

## The rule

> A finalizer may only claim an outcome it observed. Anything else asks the
> server.

`useTurnStream.ts` implements the two rules with five pieces:

| piece | role |
| --- | --- |
| `persistedAnswersLocalTurn` (exported, pure) | Does the canonical transcript already answer the turn we're holding open — i.e. would a refresh show the reply? |
| `reconcileFromPersisted` | Programmatically does what the refresh does: adopt the canonical transcript. |
| `settleStreamedSlot` | The single finalizer every path now calls instead of stamping `done`. |
| `checkStreamLiveness` | Is the attached socket actually alive? Adopt, reconnect, or leave alone. |
| `sweepStreamLiveness` | Run that check across every attached conversation, not just the visible one. |
| `supersedeStream` | Retire a dead socket in favour of a replacement without its teardown ending the turn. |

### `persistedAnswersLocalTurn` — the guard that makes adoption safe

Two conditions, both load-bearing:

- the persisted transcript ends in a **completed, non-failed assistant
  message**, and
- it covers **at least as many user turns** as the in-memory copy.

The second is what keeps recovery from adopting a *stale* transcript. A
conversation whose previous turn completed also "ends in an assistant reply";
without the user-turn count, recovery would swap the live turn's prompt out of
the transcript and pass the old answer off as the new one. Counting user
messages (not history rows) is the comparison that survives
`historyToMessages`' grouping — it merges an assistant's text/tool_call/
tool_result rows into one message but never merges user rows.

The count is for a prompt whose stored row is not known. Usually it is: the tab
holds the row, or the read that asks says it (`sent`). Then only a finished
reply in that prompt's own turn answers it (`answersPrompt`), so the answer to
an earlier message whose response was lost is not taken for this one's.

Only a turn's reply counts as the assistant message (`isAssistantReply` in
`history.ts`). `historyToMessages` also draws a compaction summary and a
message that only carries fleet's notices (an administrator's notice, a model
switch) as assistant messages, and either can be written after a prompt that
has no answer: a turn that failed before writing anything, or one still
running. Both are skipped, never read as the reply, so a failed turn keeps its
error and Retry after a dropped stream, and a running turn's recovery does not
end early. A notice written while a turn runs is joined by that turn's
own rows; its reasoning or turn_summary makes the message the turn's reply.

### `settleStreamedSlot` — what a lost stream becomes

Called with the slot the drained stream was writing to. It acts on two shapes:

- a slot still **mid-flight** (`thinking`/`streaming`) — the stream ended
  without a terminal event, so the outcome was never learned; and
- a slot already `done` but **empty after a replay gap** — the terminal event
  arrived, the answer did not (see *Replay gaps* below).

Order of resolution:

1. **Ask Postgres.** If `persistedAnswersLocalTurn` holds, adopt the canonical
   transcript and stop. This is the walk-away case, and it is the common one.
2. **Waiting on the user?** A slot holding a pending approval or memory
   proposal is blocked on a decision, not on the network — resolving the card
   resumes the turn. Settle it quietly; a "Turn failed / Retry" banner over a
   live action card would tell the reader to discard the very decision being
   asked for.
3. **Otherwise, say what happened.** `failed: true` plus *"The connection
   dropped before the response finished."*, keeping any partial answer that did
   arrive. This is honest and it offers Retry — as opposed to a blank bubble
   asserting the assistant said nothing. This step is reached only on a
   definitive answer from the server; see the next section for what happens
   when the server could not be asked at all.

Every finalizer routes through it: the reattach pump's `finally`, the live
`streamTurn` tail, and both the catch and the `finally` in `submitPrompt`.

### "Could not ask" is not "the server said no" (#1583)

Step 1 above has a third outcome. `reconcileFromPersisted` returns `"adopted"`,
`"absent"`, or **`"unreachable"`** (a thrown fetch, or a 5xx from the proxy),
and the `/inflight` probe the `submitPrompt` catch runs first
(`probeInflightTurn`) distinguishes an `answer` from `unreachable` the same
way. Only an *answer* may drive a terminal verdict.

The case this protects is the phone unlock. The OS severs the SSE socket while
the radio is off; the page wakes, its `reader.read()` rejects, and the probes
run **before the network is back** — every one of them throws. Before this,
a thrown probe took the same branch as a definitive "nothing in flight, nothing
persisted" and the slot was stamped `failed: true` with the raw `network
error`, while `/inflight` — asked the moment the network returned — reported
`inflight: true`. Reproduced on fleetdev by taking Chromium offline and
restarting the proxy mid-turn; a page reload then showed the finished reply,
exactly the "Turn failed until I refresh" report.

On `unreachable` the slot is **left mid-flight** (`state: "streaming"`, partial
content kept), the attach handle is released so a reattach can claim the
conversation, and `scheduleRecoveryRetry` re-probes: 1, 2, 4, 8, 16 s and then
a steady beat, one chain per conversation, for as long as the outcome stays
unknown. It does **not** give up — a conversation left unsettled is no longer
in `attachedConvIdsRef`, so `sweepStreamLiveness` does not visit it, and an
outage longer than the backoff would otherwise strand the slot until the user
happened to switch tabs. A hidden tab reschedules without probing (the
tab-return handler covers that, and background polling is waste), and every
recovery request is bounded by a timeout so a blackholed connection costs one
beat rather than the whole chain.

That steady beat **lengthens with the age of the outage** (#1594): 30 s to
roughly two and a half minutes, a minute apiece to roughly seven and a half,
then a 5 min ceiling it keeps indefinitely. A flat 30 s is the right cadence
for an outage of minutes and far more than one of hours warrants — a tab left
open overnight behind a dead VPN spent 120 requests an hour re-asking a
question whose answer had not changed, and the hidden-tab skip does not help a
tab that stays visible. The promise the user guide makes is "the page re-checks
by itself", not "every 30 seconds".

Nothing carries a clock beside the ladder: the attempt number **is** the age of
the outage, because every tick — one that probed, and one skipped because the
tab was hidden — is booked by the same `recoveryDelayFor`. And every path that
learns the outage may be over restarts the chain at attempt 0, so the long
rungs are never what a returning user waits out: `online`, `visibilitychange`
and `focus` all reach `nudgeRecovery`, and a tick whose probe is **answered**
clamps back to the first steady rung rather than climbing — what failed there
is the attach, not the network, and the long rungs are sized for a client that
cannot reach the server at all.

Each tick asks `/inflight`: still unreachable → next tick; a **different**
turn id than the one the chain is recovering → our turn is over, adopt its
answer from Postgres and chase the new turn (below); live or retained →
`reattachToConv`, bound to the turn id this tick saw and judged afterwards by
whether the slot still needs settling (the await spans the whole replay, so
the attach handle is already gone when a replay ran to its terminal event);
otherwise `settleStreamedSlot`, which asks Postgres and applies the same rule.

That binding matters. `reattachToConv` takes its own `/inflight` look, and
between the two the recovered turn can finish and a queued successor start.
Without an expected turn id it would attach to that successor and reuse the
caller's still-open assistant slot, pouring one turn's replay into another
turn's bubble. **The chase is bound too**: it carries the successor id the
chain discovered, because two queued inputs can drain in quick succession and
an unbound attach would take the later turn and replay its answer under the
earlier one's committed prompt.

The same goes for whoever takes up a reply whose own stream was lost: the
send's error path, the retry after an evicted stream and the reconnect after a
dead one all name the turn that reply belongs to. A message sent in that moment
has a turn of its own by the time they ask.

Four callers attach **unbound**, to whatever is running. The queue follower
(looking for whatever ran a queued row) and the follower of a settled card
(`followApprovalResume`) look for a new turn. A return to the tab and
`followOpenReply` after a reload do have an open reply, and do not know its
turn: they decline a turn the server names another send for, or whose prompt is
stored as another row than the one above that reply. All of them stand aside
while recovery owns the conversation or a hand-off is pending (next section).

## A message sent just as an answer ends

The server finishes a turn a moment before the tab has closed that turn's
stream. A message sent in that moment goes out as one for the queue
(`mode: "steer"`, or `"queue"` for a card's answer), and the server, with
nothing to queue it behind, starts its turn on that very response. Until
2026-12 the tab then tried to attach once, was refused because the old stream
still held the conversation, and nobody tried again: the message ran, and the
open chat showed neither it nor its answer nor its approval card until a
reload.

The tab now records the turn (`recordDirectHandoff`: its id is on the response,
`X-Fleet-Turn-Id`) and `performDirectHandoff` puts it on screen as soon as
nothing else holds the conversation. There is no poll: whatever lets go calls
it. A stream's end, a chain and a chase do so through `followQueueDrain`, an
attach that came to nothing through `reattachToConv`. A chain hands over on
every way out, one that finds its reply settled already included. Until then the
conversation stays busy, so Stop is offered throughout.

**While a hand-off is pending nobody else attaches.** Only the hand-off knows
whether an older reply is open or a turn is missing before the running one;
anybody else (a settled card's follower, a tab return, the retry of an older
send) would show the running turn without that, or twice. `reattachToConv`
declines them, and a chase ends and hands over.

- The attach is **bound** to that turn and replays it from its first event, a
  turn that is already over included: one that failed before it stored its
  prompt exists nowhere else.
- When other work may be missing before it (a chase, a queued message this tab
  has not shown, a second message whose turn the server also started), or the
  turn can no longer be attached to, the stored transcript is adopted first.
- Only the newest such turn is pending, because the server starts one directly
  only once the turn before it is over: the stored transcript shows that one.
  Newest means sent last. The sends are numbered, so an answer that arrives
  after a later send's does not take its place.
- **A turn that failed before it stored its prompt** is in no transcript. When
  nobody watched it (a later message took its place, the server went on to
  another turn, or Stop was pressed), `keepUnsentSends` asks what became of the
  send (`?sent=<input_id>` on the chat read, without its history) and keeps its
  text as an unsent message with the turn's reason and **Retry**, above the
  messages sent after it. Those are found by their input or by the row the same
  answer names, never by their text, which can be in the chat before.
- A reply the old stream left unfinished is settled first, or the new turn
  would be written into it.
- **A stream that never closes** (a half-open connection) is retired:
  `checkStreamLiveness` runs when the message is sent and on every sweep. The
  server has already said that the old turn is over, so only the grace window
  below is waited out, not the silence before it.
- The browser gateway rebuilds a stream's response headers, so the turn's name
  arrives only because `ssePassthroughHeaders` lists it
  (`scripts/check_sse_passthrough_headers_test.go` compares that list with what
  `internal/httpapi` names). For a response without it the tab asks for the turn
  by the send's `input_id`, with the same read.
- **Every hand-off ends**: with its turn on screen, with that turn over, with
  Stop (which drops it and reads the stored transcript), or with a chat that is
  gone. The server answers 404 for a chat that was deleted or is no longer
  shared with this person, and 403 for an account that may read none; the
  conversation goes idle then, and the text stays as an unsent message. Only a
  server that cannot be reached is asked again, on the ladder above. A chain that
  has the conversation goes first, though, and takes a 403 for such a server.

## Chasing a successor

A different turn is not handed back to the ordinary paths; it is chased. The
chain settles its own slot from Postgres, releases ownership and calls
`followSuccessor`, which holds the conversation busy and retries attachment on
the same backoff and steady cadence — indefinitely, because a released chain
is no longer swept by the liveness watchdog and nothing else would put that
turn on screen without a focus event or a reload.

When the server reports a live turn that is *not* the one being chased, the
chase first reloads the canonical transcript — putting the finished turn's
answer on screen — and only then re-targets to the new id. It re-targets only
if that reload actually landed: the reload is bounded, and accepting its
timeout as success would attach the new turn's replay to a transcript still
ending in the old turn's prompt.

The chase is tracked in its own map, registered **before** its first request,
so three things can reach it: **Stop** (`cancelRecovery` drops it, so it stops
re-marking the conversation busy and stops polling for a turn the user has
killed), the tab-return nudge, and unmount. It has no assistant slot of its
own to settle — the turn it follows belongs to a later submission — which is
why it does not live in `recoveryOwnedRef`. Ending it frees the conversation
unless a live stream has taken over, and an unexpected throw books the next
tick rather than stranding a registered chase with no timer.

It may adopt the persisted transcript **only** when `/inflight` reports
nothing live. A turn the server merely remembers is over and has stored its
rows, so it is adopted and not waited for: attaching declines a finished turn,
and until 2026-12 the chase then held the conversation busy until the server
forgot it (`FLEET_SSE_BUFFER_DURATION`, an hour by default). A live turn is
registered and exposed before its
user message is committed, so during that window the canonical transcript
still ends at the predecessor's completed answer and reads exactly like a
finished successor; adopting there would abandon a turn that is running.

**A send that never arrived has no turn to chase.** Whatever turn `/inflight`
names is then another's, and the id the chain holds is the previous turn's. So
before it compares ids, the chain asks what became of a prompt with no known
row (`GET …/queue/inputs/{input_id}`). A 404 settles the slot at once, with
**Retry**; a turn that is running is then followed. The outcome of a turn
(`GET …/turns/{id}`) is not asked for such a prompt either: the only id at hand
is the previous turn's, whose reason would be shown for this message.

**A send that did arrive has a turn of its own to ask about**, even when the
answer was lost before the tab learned its id and the server has gone on to
another turn. The read that asks after the send names it (`sent`, `turn_id`), so
the slot ends with that turn's own outcome, and the running turn is followed.

**A running turn that names no send is not this one's.** The server names the
send of every turn it starts for one; a patrol's turn, or one fleet starts itself,
names none. Its answer is not written under the person's message, whether that
message waits in the queue or never arrived, and also not while the server
cannot be asked which.

Ownership (`recoveryOwnedRef`) spans the chain's whole life, not merely a
pending timer: it is set when the chain is armed and released only when the
outcome is known. While it holds, no other finalizer may settle the slot and
neither stream finalizer marks the conversation idle — the turn may still be
running, so Stop stays offered and a follow-up queues instead of racing. The
chain therefore owes the conversation its `markConvIdle`, which
`releaseRecovery` performs unless a live stream has re-claimed it.

Leaving the slot mid-flight is also what keeps the existing recovery paths —
the `online` / `visibilitychange` / `focus` handler in `chat-experience.tsx`
and the liveness watchdog — treating it as recoverable: a slot already stamped
`done + failed` is terminal to all of them, which is why the old page could
never self-heal. The page never invents a verdict the server did not give.

## `checkStreamLiveness` — the zombie socket

The visibility/focus listener in `chat-experience.tsx` used to bail out the
moment a conversation looked attached. Under a locked phone that is exactly
when it should *not* bail. **"Attached" is not the same as "alive":** the fetch
reader of a severed socket frequently neither delivers another chunk nor
rejects, so the conversation goes on looking attached long after its
connection is gone, and nothing notices until the multi-minute idle timeout
trips.

Two different things can be true behind that silence, and they need opposite
responses:

- **the turn finished while we were away** → there is an answer in Postgres.
  Adopt it (`reconcileFromPersisted`), retire the socket, idle the composer.
- **the turn is still generating** → there is nothing to adopt yet. Replace the
  dead socket and resume the live stream from our last applied event id, so
  tokens start landing again instead of the user watching an indicator that
  will never move.

`checkStreamLiveness(convId, { force })` is the single entry point for both. It
returns `"idle" | "healthy" | "recovered" | "reconnected"`.

### Proving a socket is dead

The whole difficulty is telling a **dead** socket from a merely **quiet** one.
Guessing wrong in the timid direction leaves the user stuck; guessing wrong in
the eager direction tears down a working stream.

Suspicion comes from either of two independent kinds of evidence. Confirmation
always comes from the same grace window.

**Evidence A — the server has emitted past us.** `/inflight` reports
`last_event_id`; compare it against the client's applied
`lastEventIdByConvRef`. If the server is ahead, events exist that we are not
receiving.

**Evidence B — the promised keepalives stopped arriving.** Evidence A alone has
a blind spot, and it is a big one: while the agent sits in a long tool call the
server emits *nothing*, so it can never get ahead of us, and a socket that dies
in that stretch is invisible. The keepalive does not care what the turn is
doing — an attached stream writes at least one byte every
`FLEET_SSE_HEARTBEAT_INTERVAL` (a real event resets the timer, otherwise a
`: keepalive` comment fires). Miss several in a row and the connection is gone,
whatever the turn is doing.

The client knows the cadence because **the server advertises it**, on both
halves of the existing discovery surface: the
`X-Fleet-Heartbeat-Interval-Ms` response header (what a `fetch` client reads)
and a `heartbeat_ms` field on the synthetic first `fleet.capabilities` frame
(what a header-blind `EventSource` would get). Guessing a cadence would be
wrong in both directions — too short and every healthy stream on a slow
deployment gets killed, too long and the blind spot stays open. **Keepalives
disabled is advertised as `0`, and the client then treats silence as proving
nothing** and falls back to Evidence A alone; assuming a cadence that will
never arrive would eventually declare every healthy stream dead.

The threshold is four intervals (a full minute at the 15s default),
deliberately generous: three consecutive keepalives can be lost to a GC pause
or a slow paint without the socket being dead, and being late costs the user a
few seconds while being early costs a needless reconnect.

**Confirmation — our socket then produces nothing.** Wait
`streamLivenessGraceMs` (2.5s) and check the stream's *pulse*. A socket that
was merely frozen — a backgrounded tab, a suspended process — flushes its
buffered bytes as soon as the page thaws, well inside that window. A severed
one delivers nothing, ever.

The pulse (`streamPulseRef`) is stamped by the stream pump on **every** chunk,
including a heartbeat comment. It records both a timestamp (used by the
silence gate below, and by Evidence B) and a monotonic counter (used for the
grace-window comparison, so a socket that delivers and then goes quiet again
still counts as alive).

**A false positive is cheap by construction.** The replacement attaches with
`Last-Event-ID` set to what we already applied, the server replays from there,
and `stepStreamDedup` drops anything already seen. The cost of being wrong is
one reconnect — never a duplicated or a lost token.

### Retiring a stream without tearing down its turn

Aborting the old socket is the subtle part. Both stream owners have teardown
that assumes an ending socket means an ending turn:

- `submitPrompt`'s catch reads `signal.aborted` as **the user pressed Stop**
  and marks the turn cancelled;
- both its `finally` and `reattachToConv`'s release the attach handle, idle the
  composer, and `settleStreamedSlot` the assistant slot — which, with a turn
  still running and nothing yet in Postgres, stamps a "connection dropped"
  failure and forces the replacement onto a second, duplicate bubble.

`supersedeStream` marks the specific controller in `supersededStreamsRef` (a
`WeakSet` keyed on the controller object — no rename migration, no leak) before
aborting it. Every teardown path consults that marker and, when set, touches
nothing but its own controller entry: the handles and the slot belong to the
replacement now. It then waits (bounded) for the retiring stream's
`reattachInFlightRef` guard to clear, or the replacement would refuse to
attach and the conversation would end up with no stream at all.

### When the check runs, and over what

`sweepStreamLiveness` runs `checkStreamLiveness` over **every attached
conversation**, not just the one on screen. Chats stream in parallel — the
sidebar paints a working dot per busy chat — and a background conversation's
socket dies exactly the same way the foreground one's does; it just has nobody
watching it. The attached set is snapshotted first (a reconnect mutates it) and
per-conversation failures are contained, so one bad conversation cannot abort
the sweep.

It is driven from two places:

- **Tab return** (`visibilitychange` / `focus` / `online`) with `force: true` —
  an explicit return is always worth a probe.
- **A watchdog interval** (`STREAM_WATCHDOG_INTERVAL_MS`, 10s). A phone that
  unlocks straight back into the chat may produce exactly one visibility event,
  before the turn it was watching has finished; without a recurring check, a
  socket that dies while the tab stays open is only noticed by the idle
  timeout.

Both no-op while the tab is hidden: a hidden tab's timers are throttled and its
sockets may be legitimately frozen, so probing then would be unreliable and
pointless. The tab-return listener covers the wake-up.

The sweep is nearly free on a healthy stream. `checkStreamLiveness` carries a
**silence gate** sized from the advertised cadence (two intervals, floor 5s;
20s when no cadence is advertised), so an unforced tick on a stream that has
produced bytes within one keepalive reads a ref and returns without spending a
request. Only genuine silence buys a probe. A *forced* call still skips a
socket that delivered inside the grace window it would otherwise sit through —
on desktop `focus` fires often, and those probes could only ever conclude
"healthy". Overlapping runs are self-guarded per conversation, so a tick
landing on top of a tab return is a no-op.

## Replay gaps

A turn's server-side event buffer is a sliding window
(`FLEET_SSE_BUFFER_MAX_BYTES_PER_TURN`, 5 MiB). A long, chatty turn can outrun
it, and a client reattaching after the window slid gets a synthetic
`reconnect` frame carrying `missed_events`.

The client now records that as `ctx.gap`. A gap means an empty assistant slot
is evidence that **we missed the answer**, not that there wasn't one — so a
`turn.completed` under a gap no longer writes "No response returned.", and the
slot is reconciled against Postgres once the stream drains.

## Retain window vs. the database

`bufferRetainTTL` (`FLEET_SSE_BUFFER_DURATION`, default 60 minutes) keeps a
finished turn's buffer around so a client returning quickly gets the missed
events replayed. Beyond it there is no buffer, and `/inflight` legitimately
reports nothing about a turn that completed perfectly. Recovery therefore does
not depend on the retain window at all: the buffer is a fast path, Postgres is
the source of truth, and the reconcile path is the one that always works.

## Coming back to an idle chat

Everything above is about a turn this tab was following. A chat also moves on
without the tab: the person goes on with it on their phone, a patrol runs in
it at 6 am, a teammate writes, an approval card is answered elsewhere. Nothing
in the tab then looks unfinished, so until 2026-12 a tab return refreshed the
chat list and left the transcript as it was. The Multiplayer and patrol poll
did look, but learned of a finished turn only from the retained buffer, so a
run older than `FLEET_SSE_BUFFER_DURATION`, or from before a restart, was
never shown.

`GET /conversations/{id}/inflight` now also says what is stored, read from the
database on every call:

```json
"history_mark": { "last_id": 4182, "rows": 96, "id_sum": 392448 },
"open_cards":   { "approvals": ["…"], "running": [], "memories": [] }
```

- `history_mark` is the newest message row's id, the number of rows and the sum
  of their ids. A new turn, a notice, a summary, and rows deleted by an Edit or
  Retry all move it.
  A rename or a pin does not, which is why it is not
  `conversations.updated_at`. The outcome row of a settled approval is left
  out: the card itself shows that, and it would tell the tab that pressed
  **Approve & run** that its own click was news.
- `open_cards` lists the ids of the caller's own cards that are pending or
  running, since settling one changes no message that `history_mark` counts.
- If either read fails, both keys are missing and the probe answers the rest.
  A client that does not know the keys ignores them.

`GET /conversations/{id}` returns the `history_mark` its history was read at,
except with `omit_history=1`. The mark is read before the history, so a turn
stored between the two reads is noticed next time, never missed. If it cannot
be read, the chat opens without it, and the next look reads the chat.

**The comparison** (`web/src/app/chat/ui/catchUp.ts`). The tab keeps the mark of
what it shows. A load sets it, and a turn the tab follows advances it by the
rows `history.persisted` names, so its own turn is not news; a turn that
failed after storing rows names them too, for that reason. What the tab missed
*before* its own turn still shows: a turn added or deleted leaves the count
different, and one run again elsewhere (as many rows, with higher ids) the
sum. An Edit or Retry in the tab deletes rows only the server can name, so the
tab forgets its mark and the next look reads the chat once. Cards are compared with those on screen. Only a difference, or a running turn the
tab is not following, reads the chat again (`catchUp` in
`chat-experience.tsx`): in the background, keeping the scroll position, the
loaded older pages and the mounted rows.

**When it looks:** on a tab return, once for the `visibilitychange` and
`focus` that arrive together; when the browser comes back online; and on the
poll (5 seconds in a Multiplayer chat, 15 in one with an active patrol). An
idle return costs one probe and the chat lists.

**When it does not touch the chat:**

- a stream is attached, or a recovery chain owns the chat;
- the person has opened another chat, or is opening one;
- a message is being edited or an older page is loading. A tab return looks
  again every 2 seconds, without a request, until that is over;
- the server refuses the probe (403, 404): what is on screen stays, as before.

These are checked again when the chat's response arrives. A probe that failed
(a waking phone is often not online yet) is retried after 2, 5, 15 and 30
seconds, then left to the next return.

**What only the tab has.** Some of what is on screen is in no table: a message
whose send failed, with the failed reply under it; and the reply of a turn that
gave up before it stored anything but its prompt, which holds the reason,
**Retry** and the model picker. One rule covers all of it, applied in one place
(`mergeReload` in `web/src/app/chat/ui/tabOnly.ts`), for a catch-up and for a
recovery that adopts the stored transcript alike:

> A background reload replaces what the server stores and nothing else. What
> only this tab has stays, once, in its place among the messages it was among,
> until the server has it, or until the turn it belongs to is deleted. And no
> reply is left in progress without something that will finish it: a stream, or
> recovery.

The known cases in which that last sentence does not hold are listed below, under
"What it does not cover".

- **What the tab has** is marked where the tab makes it: a prompt it sent
  (`Message.sentAs`), a reply it is writing or a message steered into it
  (`Message.madeHere`). A prompt it learns of from a turn's stream is marked with
  the send `/inflight` names, when it is the person's own; a teammate's or a
  patrol's is not theirs to send again, and goes when the server has no row for
  it. So does a message the person sent again (Edit or Retry) while its first
  turn, already failed, was still finishing on the server: the second send has
  it now. It is never deduced from a missing row id: the loader
  gives some stored rows none, such as a notice under a turn that failed. The
  marks live as long as the page, like the snapshot that carries the chat over a
  visit to Patrols or Background tasks.
- **An owner for a reply in progress.** Leaving the chat for Patrols or
  Background tasks, which loads no new page, drops its streams and its recovery,
  and keeps the transcript. So every reload that is not recovery's own ends in
  `followOpenReply`, and so does a reload that failed: it attaches to the running turn, or arms the recovery chain, which
  ends the reply with a reason and **Retry**. A turn the server merely names is
  not written into a reply whose prompt is not known to be stored, unless it
  names that prompt's submission: it may be the turn before. When the server
  went on to a later prompt, the reply's turn is over, and it ends where it
  stands. A reply slot that is left under a reply that is over (its stream never
  opened) goes: if that turn still runs, it is attached to anew.
- **One turn, once.** A turn reads as `inflight` until its work after the reply
  (title, memory, escalation) is done, seconds after its rows are stored, so a
  load can show a turn whose events can still be replayed. `/inflight` therefore
  names the turn's prompt: its stored row (`prompt_id`, left out until it is
  stored) and the send it was started for (`submission_id`). It also says when
  the turn's own rows are stored (`reply_stored`: set as they are committed, for a
  turn that finished, failed or was stopped). The tab does not attach to a turn
  only when the server says that **and** the stored reply is on screen
  (`storedTurnShown`). A row under the prompt is not proof: the outcome of an
  answered card, and a notice, are stored the moment they happen, also while the
  turn runs. Any other turn on screen is told in the reply it already has there, a
  failed one's included (`replySlot`), or in the message made of such rows
  (`withTurnLast`), which is where a load puts them once the turn is over. A
  turn whose stored prompt has a later one below it is over too, and is not
  attached to.
- **Its own prompt.** A turn that fails right after its prompt is stored leaves
  that prompt with no reply, and the next turn streams in right below it. The
  message above a reply is taken for the turn's own prompt only if the row or the
  send `/inflight` named does not say otherwise (`promptAbove`). A running turn
  with no `prompt_id` yet is not the one of a prompt that is already stored. If
  a load brought its prompt just after `/inflight` said so, `history.persisted`
  names the row, and the copy the replay added goes.
- **A replay from the first event** starts by emptying that reply
  (`beforeReplay`): after a visit to Patrols the tab holds half a reply and no
  longer knows which event it had come to. Its cards and notices stay: the replay
  announces a card as it was before the person answered it, and must not ask
  again.
- **Its place.** A kept reply stays under its stored prompt, below a card that
  still waits there, since Retry is offered on the last message. A kept message
  stays above the message it was above. One that was last goes below a turn from
  elsewhere that has finished, and stays above one that is still running, whose
  reply streams in at the end.
- **Whether the server has it** is never guessed from the text: the same words
  can come from the phone. The read names each send whose row the tab does not
  know by the `input_id` it was sent with (`?sent=ID`, repeatable, 100 at most),
  and the answer comes with the history:
  `"sent": {"ID": {"state": "completed", "message_id": 4183, "turn_id": "…"}}`. No
  entry means the server never took the send; the message stays. `message_id`
  names its stored prompt, which replaces the tab's copy; when no load follows,
  the tab's message takes the row, so that Retry deletes the stored turn before it
  sends it again. One that waits in the queue, was
  steered into a running turn, or was stored and deleted since is not kept
  either. If the server cannot say, that read fails as a whole and the next look
  tries again; a read that asks nothing, such as opening the chat, is not
  affected.
- **Retry and Edit** work on an unsent message wherever it stands, since
  re-sending it deletes nothing, and Regenerate stays on the last turn above it.
  A read of the chat that began before one of them deleted a turn is dropped: it
  would bring that turn back.

Opening the chat again starts from the server's copy, as before.

**What it does not cover:**

- A chat that is neither Multiplayer nor has an active patrol is not polled, so
  it catches up on a return and not while it stays in view.
- A reply can still be left in progress: when a turn stops for want of a model
  (`turn.model_required`) and the next read fails; and when a tab was following on
  from its own turn and the turn elsewhere failed with only its prompt stored.
  When a message is sent in the moment after the stream of another turn failed to
  open, and then fails too, that turn's reply reads "Thinking" until the next
  return.
- For a tool the bundle lists in `critical_tool_resume`: the outcome of a command
  approved while its turn runs, whose card reads "Command running" after a visit
  to Patrols, and the turn fleet then starts, show only on the next return.
- The note that a memory was saved by itself, with its **Undo**, comes only over
  the stream, after the reply is stored. A tab that loaded the stored reply
  does not attach, so it does not show the note; a page reload never did. Before,
  it stood beside a second copy of the reply.

## Reattaching to a turn that is already on screen

`reattachToConv` declines when the conversation already ends in a **completed**
assistant message and the turn it is being sent at is one whose events we have
already applied. Without that, a reattach finds no live slot to reuse and
appends a fresh `thinking` one; every replayed event is then dropped by the
Last-Event-ID dedup, because we applied them the first time. Nothing lands in
the slot and no terminal event clears it — a spinner under a finished answer.

Two snapshots can send the client back at such a turn, and only the first was
originally guarded:

- **`inflight: false` with a `turn_id`** — the server is holding the finished
  turn's retain buffer. Once `loadConversation` pulled the persisted shape the
  buffer is redundant (PR #94).
- **`inflight: true` for a turn we already streamed** — the lagging snapshot.
  `followQueueDrain` re-reads the queue milliseconds after a turn ends, and
  both that read and `/inflight` can still describe it as running, so the
  follower is sent back at a turn that is already rendered.

The second case is why the guard tests the turn id rather than only the
`inflight` flag: it declines when `currentTurnIdByConvRef` already matches the
probed `turn_id` *and* at least one event has been applied for it. That cannot
swallow a genuinely new turn (different id), nor one not yet started (no events
applied), nor a resume after a dropped socket (the slot is still `thinking` or
`streaming`, so it is reused rather than re-created).

`settleStreamedSlot` does erase such a slot on the way out — which is why this
presented as an *intermittent* orphan rather than a reliable one. It stops
erasing it when another attach is in flight concurrently, because
`loadConversation` short-circuits while the conversation still looks attached.
Declining the reattach removes the slot at the source instead of depending on
the cleanup winning that race.

## Naming what the server is talking about (#1591, #1592)

Everything above reasons about a conversation and a turn the client can
already name. Two forks reach the same evidence and cannot be decided from the
browser's own state at all — in both, the missing fact is an **identity the
server has and the client does not**. Each is closed by one field on the wire.

### A brand-new conversation has no id yet (#1591)

A brand-new chat posts under a per-submission pending key
(`nextPendingKey()`) and learns its real id from the first `conversation` SSE
frame. Every recovery endpoint is keyed by conversation id:
`probeInflightTurn` short-circuits on a pending key, and
`reconcileFromPersisted` has nothing to read. So a socket that died *between
the response and that frame* left the whole chain with nothing to ask about,
and the tab showed a failed turn over an answer the server was still writing
to the database — recoverable only by a reload.

`POST /chat` now names its conversation on the **response headers**,
`X-Fleet-Conversation-Id`, which are written before any frame (`startTurn`,
just before `buf.Attach`). `streamTurn` reads it as soon as the POST resolves
and runs `promotePendingTarget` — the same rename the `conversation` frame
does, now shared by both callers so they cannot drift: the transcript, the
abort controller, the attached/streaming sets, the composer draft and the
user's active view all move onto the real id together. The frame that follows
is then an idempotent no-op, and a stream that dies immediately leaves the
chain a conversation it can probe.

The Next.js proxy rebuilds the response header set rather than passing it
through, so `src/app/api/chat/route.ts` forwards this header explicitly.

### A turn the server started for someone else (#1592)

A client believes a conversation is idle while the server still has a turn
running on it — two tabs, two devices, or a tab that missed the turn. It
submits; `postChat` queues the input behind the running turn and answers with
a JSON acknowledgement, and **that response is lost in transit**. The browser
lands in the `submitPrompt` catch holding a fresh optimistic slot, probes
`/inflight`, and is told a turn is live — the **pre-existing** one. Attaching
binds the new bubble to it, so a running turn's output renders as the answer
to a prompt it never saw while the user's actual question waits in the queue.

No evidence available to the browser separates the two. The turn id cannot:
the client never saw the pre-existing turn, and a brand-new id is exactly what
its own turn would have. The transcript cannot: `startTurn` registers and
exposes a turn *before* the manager commits its user message, so "my prompt is
not the last user row yet" is equally consistent with my turn having just
started. And the POST outcome is unknown by construction — that is the branch
we are in.

So the submission carries an identity the server can echo. `submitPrompt`
mints one per submission and sends it as `submission_id`; the server stamps it
on the `inflightEntry` for the turn it starts, stores it in the queue row's own
`submission_id` column when it queues instead (so the turn that eventually
drains that row still names it), and `/inflight` returns it as
`submission_id`.
`answersOurSubmission` compares:

- **`true`** — the live turn is ours; attach as before.
- **`false`** — the server is running a turn it started for a *different*
  submission. Do not attach. The slot is left mid-flight and re-probed, the
  same posture `unreachable` gets (#1583): when our input drains into its own
  turn, `/inflight` names us and the next tick takes it.
- **`null`** — one side said nothing (an older server, a webhook or scheduled
  turn, a client that sent no id). **No evidence**, not a denial: every
  pre-existing rule applies unchanged.

The rule lives in both places that reach the fork — the `submitPrompt` catch
and the chain tick's "we never learned our turn's id" branch. The chain's
matters as much as the catch's: its `reattachToConv` is *bound* to the turn
its probe named, so without the rule it attaches to the predecessor for real.
In the chain it is applied only after `reconcileFromPersisted` has come back
`absent`, so a turn of ours that did finish is still adopted first.

## One tab waits out the outage (#1595)

Everything above is per tab, and for the resolving it should be: each tab
holds its own slot, sent its own submission, and has its own transcript to
fill. The *waiting* is not. Two tabs open on the same conversation ran two
ladders of `/inflight` probes re-learning the same "still nothing" for as long
as the outage lasted — the overnight-VPN case the ladder above is sized for,
doubled.

The rule is one sentence.

> **A tab stands down only while its OWN last probe could not reach the
> server, and any answer — its own, or one another tab relays — puts it
> straight back on its own ladder.**

`recoveryElection.ts` is that rule and nothing else. It sits between
`scheduleRecoveryRetry` and `setTimeout`: `book` answers "is this beat mine to
book?", and where it is not, the module holds the beat until it is worth
running. Everything the chain does when a beat fires is unchanged.

### Who asks

A tab that has just had a probe refused takes an exclusive **Web Lock** named
for the conversation (`fleet.chat.recovery:<id>`). Whichever tab is granted it
keeps its ladder exactly as before. The others queue for the same lock and
park their beat instead of booking a timer, and the conversation stays busy
under them: the chain still owns the slot, so Stop is still offered, a
follow-up still queues, and nothing settles behind their back.

A parked beat runs when any of four things happens:

- **the asking tab's probe is answered.** It relays that over a
  `BroadcastChannel` before it does anything else with the answer, and every
  parked tab runs its beat at once — so it probes, attaches and renders in the
  same moment the asking tab does, rather than waiting out a ladder of its
  own. This is the case that decides whether standing down is safe: the asking
  tab may now sit inside a live stream for the length of the turn, ending
  nothing and releasing nothing.
- **the lock arrives.** Either the tab holding it finished (its chain settled,
  adopted or attached, and `releaseRecovery` leaves the election) or it went
  away. A lock held by a tab that crashes, is closed, or navigates is released
  by the *browser*, so a tab that dies mid-recovery has its work picked up
  rather than leaving the others waiting on a dead leader. The beat keeps the
  deadline it was booked with, so a takeover neither restarts a wait already
  served nor cuts one short.
- **the user comes back to that tab.** `nudgeRecovery` — the `online` /
  `visibilitychange` / `focus` path — takes the next beat back unconditionally.
  The tab a person is looking at never waits on another tab.
- **the tab goes hidden.** A hidden tab's chain deliberately spends nothing
  (it reschedules without probing), so it drops the lock, stands for nothing,
  and goes back to its own free ladder. A hidden tab holding the lock away
  from a visible one would starve the only tab that can actually ask.

**The relay is a wake-up, never a verdict.** It names a conversation and says
"the server answered someone"; it carries no turn id, no outcome and no
transcript. A woken tab asks the server itself and applies its own rules —
ownership, the expected turn id, `answersOurSubmission` — to what it gets
back. So no tab can settle, adopt or fail a turn on another tab's say-so, and
the server remains the single source of truth for every tab independently.

### Where it exists, and where it does not

Election needs `navigator.locks` **and** `BroadcastChannel`. `navigator.locks`
is secure-context-only; without it (or without the channel) the module reports
`mode: "independent"`, every `book` is local, and **every tab runs the
independent per-tab chain described in the rest of this document** — correct,
idempotent, convergent, and merely duplicative, exactly as before.

There is no `localStorage` lease, and one would not close that gap:
`localStorage` has no atomic compare-and-set, so two tabs can both read a
lapsed lease and both write themselves in. It cannot promise the single owner
its name would imply, whereas the fallback above says exactly what happens. A
lock manager that refuses a request is treated the same way — the tab leads
itself, because a chain must never hang on a grant that is not coming.

## Tests

- `useTurnStream.reconcile.test.ts` — `persistedAnswersLocalTurn`, including
  the stale-transcript refusals and the notice and compaction-summary skips.
- `useTurnStream.reattachRecovery.test.ts` — drives `reattachToConv` against a
  severed stream, a truncated (clean-EOF, no terminal event) stream, and a
  healthy one; the pending-approval case; and `checkStreamLiveness` across all
  four of its outcomes, including a full reconnect over both a reattach socket
  and a live `POST /chat` socket (asserting the resume point, the reused slot,
  the preserved partial answer, and the absence of any stray
  cancelled/failed marker from the retired stream).

  Each guard was mutation-checked: removing the superseded marker from either
  teardown path, the grace-window check, either evidence test, the silence
  gate, the retire identity check, the disabled-keepalive fallback, the sweep's
  visibility gate, its error containment, or its coverage of background
  conversations each fails exactly one test. The harness deps object is typed
  as `TurnStreamDeps` rather than cast through `unknown`, so adding a
  dependency is a compile error there instead of an `undefined` at runtime.

- `useTurnStream.queueDrain.test.ts` — the follow-the-drain suite, including
  *"does not re-stream a turn already on screen when the queue snapshot lags"*,
  which pins the guard above. It asserts on the **number of streams opened**
  rather than on the leftover slot: opening the second stream is the defect,
  and the `settleStreamedSlot` cleanup that usually hides it is not part of the
  contract. Asserting the slot instead reproduces only under concurrency, which
  is what made this a ~5% CI flake instead of a failing test.

- `useTurnStream.reattachRecovery.test.ts` also covers the two identity forks:
  a brand-new conversation whose stream delivers nothing at all (recovered
  through the id the POST response named, and still settling honestly when no
  header arrives), and the lost acknowledgement (no attach while the live turn
  names another submission; the attach happens on the tick that finds ours).
  Mutation-checked the same way: disabling the header promotion stamps the
  brand-new turn `failed`, and disabling either submission-id guard — the
  catch's or the chain's — binds the bubble to the pre-existing turn. Each
  fails exactly one test.

- `recoveryElection.test.ts` — the election itself, driven entirely through
  injected fakes, because the two primitives it rests on are the two a test
  environment does not have: Web Locks needs a secure context, and one process
  cannot model a tab that dies without closing. The fake lock manager can
  therefore `kill` a holder, which is the case the whole design turns on.
  Covers: independent mode when either primitive is missing; a tab that does
  not stand down before its own probe has been refused; a parked beat run by a
  relayed answer, by the lock arriving, and by the tab going hidden; the
  deadline a parked beat keeps; a nudge taking the next beat back; a refused
  lock leading itself; a relay for another conversation, a malformed one, and
  a channel that throws on post.

- `useTurnStream.election.test.ts` — two tabs on one fake server, so the
  quantity under test (requests it receives) is counted in one place. Three
  runs of the same outage: the elected one spends **one** ladder's probes over
  a window that used to cost two and still lands the answer in both tabs'
  transcripts, with the stood-down tab mid-flight rather than failed
  throughout and the lock free again once the chains end; the asking tab is
  killed mid-recovery and the other picks the work up; and the same scenario
  with no `navigator.locks`, where both ladders run and both tabs settle —
  six probes, not three. A fourth pins the case standing down could have
  broken: the turn is still generating when the radio returns, so the asking
  tab attaches and stays inside that stream, and the other tab has to be
  relayed awake to attach and render the same tokens.

  Mutation-checked: removing the relay, the run-on-grant, the own-outage
  condition, the both-primitives gate, either half of the hidden-tab rule, the
  nudge's claim, the fail-open on a refused lock, the parked beat's deadline,
  the chain's report of what its probe learned, or the election-leave in
  `releaseRecovery` each fails a named test.

- `useTurnStream.directHandoff.test.ts` — a message sent just as an answer ends,
  against a small model of the server: the old stream closes after the hand-off,
  before it, or never; the chat is switched; a second message follows at once;
  the turn finishes, or fails before it stored its prompt, before the stream
  closes; a card's send; Stop; recovery, a chase or another path has the chat;
  two answers arrive in the other order. `web/e2e/live/message-as-answer-ends.spec.ts`
  does the same in a real browser by holding back the end of the first stream.
  `useTurnStream.sendOrder.test.ts` sends three to five messages in random orders
  from fixed seeds, with lost requests, broken streams and failing turns, and
  expects each message and each answer on screen once and the chat idle.

- `catchUp.test.ts` and `chat-experience.catchUp.test.tsx` — an idle chat
  catching up: a turn from another device, a deleted turn, a card settled
  elsewhere and a patrol run the server no longer holds in memory; what was
  missed before the tab's own turn, Edit or Regenerate; messages that failed to
  send and turns that failed; and each thing that must stop it.
  `tabOnly.test.ts` holds the rule for what only the tab has against every
  combination of what became of the prompt, its reply, what stands below it and
  what the server returns, over several reloads in a row.
  `chat-experience.sharedTurns.test.tsx` holds the sequences in which a turn is
  on screen from its rows and from its stream; they were found by random walks
  over the chat against a model of the server, which are not in the repository.
  `web/e2e/live/open-chat-catch-up.spec.ts` does a turn and a card from
  elsewhere, a send that never arrived (also over a visit to Patrols) and one
  whose response was lost, in real browsers. Go: `history_mark_test.go`,
  `inflight_marks_test.go`, `TestSentInputs`.

- Go: `capabilities_test.go` covers the advertised cadence in both the header
  and the `fleet.capabilities` frame, and that keepalives-off advertises `0`.
  `submission_identity_test.go` covers the two server-side halves end to end:
  `POST /chat` naming the same conversation on the header as in the
  `conversation` frame, and `/inflight` reporting the running turn's
  submission id — the pre-existing one while it runs, the queued one once it
  drains — plus the omission when a turn names no submission.

## Detection latency

With the default 15s keepalive, a dead socket on a visible tab is caught within
roughly **a minute**: four missed keepalives (60s) plus the 2.5s grace window,
found by a watchdog tick at most 10s later. A dead socket discovered on tab
return is caught in the 2.5s grace window alone. Both replace the five-minute
`streamIdleTimeoutMs`, which is now only a backstop.

## Honest scope

- **The idle timeout is unchanged** (`streamIdleTimeoutMs`, 5 minutes). It is
  no longer the primary recovery path but is kept as the backstop for the one
  case liveness detection deliberately cannot cover.
- **With keepalives disabled** (`FLEET_SSE_HEARTBEAT_INTERVAL=0`), Evidence B
  is unavailable by construction and detection falls back to Evidence A alone.
  A socket that dies during a quiet stretch on such a deployment is caught by
  the idle timeout, as before. This is a deliberate consequence of not
  assuming a cadence the server has told us it will not send — the fix, if a
  deployment wants it, is to leave keepalives on.
- **Detection is foreground-only.** Both the watchdog and the tab-return sweep
  no-op while the tab is hidden, because a hidden tab's timers are throttled
  and its sockets may be legitimately frozen. Backgrounded *conversations* are
  covered (see the sweep); a backgrounded *tab* is not, and does not need to
  be — nothing is on screen to be wrong, and the wake-up is handled on return.
- **Server-side change is limited to discovery.** The buffer, the retain
  window, the keepalive itself and the persistence ledger are untouched; the
  additions are advertising the keepalive cadence the server was already
  sending, naming the conversation on the POST response headers, and echoing
  the submission id the client itself minted — three facts the server already
  had, so the client can reason instead of guessing.
- **`submission_id` is identity, not idempotency**, and it has its own column
  to keep it that way. It is stored on the in-memory inflight entry and, when
  the submission queues, in `chat_input_queue.submission_id` (migration 062) —
  deliberately NOT in `client_input_id`, which carries the unique index
  `(conversation_id, client_input_id)`. It was carried there once and that was
  the bug: a caller sending both ids had the idempotency key echoed back as its
  identity and refused to attach to its own turn, and a caller sending only a
  submission id had it deduplicated against a repeat it never asked to be
  idempotent. So a re-POST carrying the same `submission_id` is not
  deduplicated, and `input_id` remains the only idempotency key.
- **The conversation header closes the window it names, and no more.** A POST
  whose response headers never arrive at all still leaves a brand-new
  conversation unreachable from the client: there is no id, and
  `accepted.value` is false, so nothing is attributed to the submission and
  the slot settles. That case degrades rather than breaks: the conversation and
  its answer are written to the database and appear on the next load.
- **Both identities are process-local.** `/inflight` and its `submission_id`
  read the same in-memory registry the retain window lives in, so they answer
  for the process that ran the turn — the same locality `/inflight` always
  had.
- **Postgres holding no answer is not by itself a verdict.** A turn that
  failed before it could reply leaves exactly the transcript a turn that
  produced nothing leaves, so the finalizer asks the server what became of
  that particular turn before settling it: see
  [`TURN-OUTCOME.md`](TURN-OUTCOME.md) (#1593).

- **Recovery state is per tab; the WAITING is shared, and only that (#1595).**
  One tab per conversation spends the probe ladder while the server is
  unreachable; the others park their beat and are woken by its answer, by the
  lock, by the user returning to them, or by going hidden. Everything else is
  per tab as before: a tab that is being answered never stands down, so two
  tabs resolving their own slots after an outage still probe twice — that is
  each tab's own question and no other tab can answer it. The successor chase,
  the reattach, the live stream, the liveness watchdog and the queue follower
  are untouched for the same reason: attaching is how a tab's transcript gets
  its content, so there is nothing there worth sharing.
- **A tab is never worse off for standing down.** Its slot stays mid-flight,
  and it is woken the moment the server answers anyone — which is at least as
  soon as its own ladder would have asked, and usually sooner. Where it might
  not be (a hidden tab, whose ladder deliberately spends nothing) it does not
  stand down at all.
- **What the election cannot claim.** It is per browser profile: two devices,
  or two profiles, are two elections, and nothing coordinates them — nor needs
  to, since each converges on the server independently. It does not exist at
  all without `navigator.locks` and `BroadcastChannel`, where the page keeps
  today's independent per-tab recovery. And it decides *when* a tab asks,
  never *what it concludes*: the relay carries no outcome, so a tab's verdict
  still comes from the server and from that tab's own guards.
