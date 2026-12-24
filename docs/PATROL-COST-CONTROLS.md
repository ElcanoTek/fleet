# Patrol cost controls: cold wakes, carry-forward and summaries that reuse the cache

**Status:** shipped 2026-12-24. On by default; each patrol has an opt-out
(`full_history`).

## The problem

A provider keeps a prompt cached for minutes, at most an hour. A chat patrol
that runs every few hours therefore wakes on an expired cache and pays the full
input price for its whole history, every time. Two things made that worse:

- Before a turn's first provider call the size of the history was estimated at
  about four characters a token. Tables of numbers cost up to several times
  that, so a wake of 150K real tokens could read as under the 80K resend budget
  and nothing shortened it.
- A compaction summary was asked for with a system prompt of its own and no
  tools. That is a different prompt from its first byte, so the provider charged
  the full price for messages it had just served from its cache.

## What shipped

### 1. A calibrated first estimate

`internal/agentcore/token_calibration.go`. After every step the engine compares
the input size the provider reported with its own estimate of the history it
sent (system prompt and tools subtracted at the plain rate). The ratio is stored
on the turn's `turn_summary` as `token_rate` and scales the next turn's estimate.

- Clamped to 1.0–6.0, so a calibrated estimate is never below the plain one.
- A fresh measurement replaces it. A history too small to measure (under 2,000
  estimated tokens, or under half of the prefix) moves it halfway back to 1.
- It belongs to one model. A turn on another model starts at 1.
- A chat from before this shipped derives it from `prompt_tokens_last_step`.
- When a wake rewrites the history the rate is adjusted: the excess is taken to
  sit in the tool results, and shrinks with them.
- Interactive turns (chats and patrols) use it. Scheduled tasks do not.

It moves an estimate only. A size the provider reported is used as it is.

### 2. Cold-wake elision

`internal/agentcore/wake_elision.go`, `internal/agent/wake_replay.go`. When a
patrol wakes more than an hour after the chat's last turn ended, the tool
results of 2 KiB or more from before the previous patrol run are replaced with a
stub: tool name, arguments (200 characters), original size, the saved artifact's
path when there is one, and how to get the data back. The previous run stays
whole. So do all human and assistant text, every tool call, the run's plan,
skill files the assistant read, images, and the outcomes of approval cards. It
is skipped when it would save under 4,000 estimated tokens.

### 3. Compact on sleep

`internal/agent/carry_forward.go`, `internal/httpapi/patrol_sleep.go`. When a
patrol run finishes normally, the same model is asked, behind the prompt it has
just cached, for the notes the next run needs: open issues, baseline values,
what was ruled out, standing requests, files, and what to do first. It happens
only when all of these hold:

- the chat's next active patrol or timer is further away than an hour plus the
  three minutes the notes may take, so a patrol every 15 or 30 minutes, or every
  hour, never pays for it;
- that next patrol is not set to keep its full history;
- the history is about 20,000 tokens or more (calibrated);
- the run is under its cost ceiling, and fleet's own records could be read.

The notes are half of the record. The other half is written by fleet and never
by the model:

- **Actions taken** in every turn since the previous record (or since the chat
  began), from the turn journal, and from the stored history for turns whose
  journal is past its retention: each critical tool call and each call to
  fleet's own scheduling tools, with its call id, arguments and outcome.
  A call with no recorded result says its outcome is unknown. Other calls are
  counted by tool. The newest 40 lines carry over from record to record.
- **Approval cards settled** (the newest 20) and **still waiting**, from the
  approvals table, with their ids. Approved, ran, failed and still running are
  kept apart. In a multiplayer chat these are every participant's cards, and a
  waiting one that is not the patrol owner's says so (without naming anyone).

The next cold wake is sent, after the system prompt and tools: the patrol's
instructions word for word, the record, the newest messages people sent word for
word (10, up to 16 KiB), the last run's final report, any approval card settled
since with its call, every turn after the record, and the wake message. The
record tells the model that the lists are authoritative over the notes.

A record that could not be written is no error: the next cold wake falls back to
elision.

### 4. Summaries that reuse the cache

`internal/agent/cached_summary.go`. A live turn's compaction and the
carry-forward notes repeat the run's own request (system prompt, tool
definitions, history, provider options) and append the instruction as one more
user message. The tools are declared and cannot run: every call is refused by a
wrapper that has no way to reach the tool. `tool_choice` is left as the run sends
it, because changing it drops Anthropic's cached messages. If the provider
rejects the request, it does not fit, or the model writes nothing after one
refused call, a compaction falls back to the earlier isolated summary. The run's
cost and token ceilings are read before each call, the one after a refused tool
call included.

The notes call repeats the run's last request as it was sent, with the reasoning
blocks the model is sent back between steps. A compaction in the middle of a turn
does not: like the round after it, it drops the reasoning of the steps before it,
so on a model that is sent its reasoning back it reads the cache only up to the
first of those steps.

The summary is always written by the model the run is on. Reasoning effort is
not changed.

## Why the cache is not thrashed

What a wake did is stored on the patrol's own message as `wake` and committed
before the first provider call: `carry_forward`, `elide_before` with the length
and SHA-256 of the previous patrol's message, or `full_history` when the run
undid earlier rewrites. It holds no content. Replay
applies the same pure functions at the same place, so the wake's later steps,
every later turn, and a retry after a crash send the same bytes. A card settled
after the wake is placed where its outcome was stored, behind everything already
sent. See [`PROMPT-CACHE-CONTRACT.md`](PROMPT-CACHE-CONTRACT.md).

Nothing stored is deleted or edited. People see the whole conversation.

## Turning it off

`full_history` on a patrol sends every run the whole conversation: no elision at
its wakes and no record written for it.

Turning it on also brings back what earlier wakes replaced or shortened. The
next run of that patrol replays the chat with no wake applied, and without the
compactions made on top of one, whose summaries cover only what the wake had
left. That restoration is recorded once on the run's message, so the turns after
it send the same history and use its cache. The run that restores pays the full
price for it. Compactions of the whole history still apply. If another patrol in
the chat keeps the default, its next cold wake shortens the history again.

- In **Patrols & timers**, edit the patrol: **Reread the whole chat on every run**.
- Ask in chat (`chat_patrol` with `full_history: true`; the card shows it).
- `POST` / `PATCH /conversations/{id}/schedules…` with `full_history`.

The setting is `sched.chat_schedules.full_history` (migration 0227), false for
existing patrols. A run reads it when it launches. There is no server-wide
switch. The compaction and size-estimate changes have no opt-out: they do not
change what the assistant is shown, except that a dense history can now be
compacted at its true size.

The note under a reply says when notes were saved, and the patrol's message
tells the assistant that it may not see everything and how to get it back.

## Limits

- The notes are a model's summary and can leave something out. The run is told
  to read data again rather than assume.
- A run that writes notes ends later by the time they take (at most three
  minutes). The answer has already streamed.
- "Critical" is the bundle's `critical_tools`, the base email tools and tools a
  connection marks critical. Another connector's write is only counted, not
  listed, unless it went through an approval card.
- The hour is a fixed assumption about provider caches. fleet cannot ask one
  whether an entry is still there.

## Deferred

- **Summarize earlier messages** (the button) and scheduled tasks still use the
  isolated summary.
- Skill files are not attached to a record. The run is told to read them again.
- Savings are not measured here. `turn_metrics` holds cached and uncached input
  per turn, which is where to compare.
