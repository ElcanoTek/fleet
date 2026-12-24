# The running turn bar and "Answer now"

What a person can see about a turn while it runs, and how they can end the work
without losing the answer.

## The problem

A long turn (well over a hundred tool calls is normal for an audit) showed no
running total: the cost, context and token figures arrived with
`turn.completed`. The only way to act on "this is enough" was **Stop**, which
throws the answer away.

## What shipped

### Live snapshots

`agentcore` emits `turn.progress` after every model step, tool call, tool
result and provider retry of a run that asks for it (`RunConfig.LiveProgress`,
set for chat turns). No model call is made for it. A frame is a whole snapshot
that replaces the last:

| Field | Meaning |
|---|---|
| `started_at`, `elapsed_ms` | When the turn began (unix ms) and its age when the frame was sent. The browser counts on from `elapsed_ms`, so its own clock does not matter. |
| `tool_calls`, `tool_errors`, `retries` | Counted from the transcript, so a rolled-back attempt is not counted. A call that was not run is not an error. |
| `current_activity` | The running tool's name; empty while the model works. A connector tool dispatched through the `tool_call` bridge is reported under its own name. |
| `context_tokens`, `context_limit` | The last model call: how full the window is. |
| `cumulative_input_tokens`, `cumulative_output_tokens`, `cached_tokens` | Every model call of the turn added up. |
| `cost_usd`, `budget_usd`, `soft_budget_usd` | Metered spend; the hard ceiling and the spend check-in, when set. |
| `finishing` | The turn has been asked to finish. |

`turnBuffer` keeps the newest frame and never logs or persists it: snapshots are
not history. Someone who reconnects gets it after the replay, without an SSE
`id`, so it neither moves the resume cursor nor is dropped as already seen. A
slow reader misses a snapshot rather than being disconnected. As with the
summary of a finished turn, only the turn's sender receives it.

### Answer now

`POST /conversations/{id}/finish` (browser: `/api/conversations/{id}/finish`),
optional body `{"turn_id": "…"}`:

| Answer | When |
|---|---|
| `200 {"finishing": true, "turn_id": "…"}` | Asked, or already asked. |
| `409` | No turn is running, or it is not the one named. |
| `403` | The caller neither owns the chat nor sent the turn. |
| `404` | No such chat for this caller. |

In the run (`internal/agentcore/finish_signal.go`):

- **No new tool call starts.** The gates that already refuse a call once its run
  has ended refuse it here too, with their own text. This is checked again
  after approval and policy, right before dispatch. A call already executing is
  left to end and its result is used, so an outside change is never cut in half.
- **The next model call is told to answer**, from what is there, and to say what
  is unfinished. The notice is sent with the call and never saved.
- **The step is reserved.** From the request on, a run has two model steps
  whatever its step cap says: the answer, and one more, with tools switched
  off, if the first asked for a tool anyway. The first keeps the tool choice as
  it was, because changing it makes some providers read the whole conversation
  again at full price.
- **Cost and token ceilings are not raised.** A turn already at its hard ceiling
  ends there.
- **Messages sent meanwhile wait** and run as the next turn.

### In the chat

- **The bar** (`RunningTurnBar.tsx`) sits above the composer only with **Show
  details** on. Clients pay for outcomes, so the default view shows no time,
  tool, context, token or credit telemetry. The context percentage opens a panel
  that sets the window beside the turn's added-up tokens, which are otherwise
  easy to mistake for each other. Its activity text is the transcript status
  line's ([`CHAT-WORKING-STATUS.md`](CHAT-WORKING-STATUS.md)), read from the
  same tool calls; `current_activity` stands in when the browser has none.
- **The button** (`FinishTurnButton`) is beside **Stop** whether details are on
  or off, and shows no numbers. Its label, **Answer now**, then **Answering
  now…** once pressed, is written out at every width, and its tooltip (hover or
  keyboard focus) says what it does. It appears for the chat's owner and the turn's
  sender, as the endpoint decides it. It does nothing until the server has named
  the turn (`turn.started`): it is `aria-disabled`, not `disabled`, so the
  tooltip still opens, and the request always carries that `turn_id`:
  without one, a late request could cut short the next queued turn.

## Not included

- Scheduled tasks and patrol runs outside a chat turn have neither.
- The request lives with the running turn. A server restart ends the turn, and
  the request with it.
- The model decides how good the answer is. If it asks for a tool in both of its
  steps, the turn ends as one that ran out of steps does.
- `turn.progress` is not in `docs/openapi.yaml`, which covers the orchestrator
  routes; the chat API and its stream have no generated contract (ADR-0109).

No ADR: no invariant changes. The request can only narrow what a run does.
