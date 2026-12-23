# User memory: typed, provenanced, reviewable

fleet's user memory is a set of per-user records injected into every chat turn
(the `## User Memories` prompt section). Since #515 they are TYPED records with
full provenance and lifecycle controls — not just fact strings. (ADR-0019.)

## The record

| field | meaning |
|---|---|
| `content` | the fact text (≤4000 runes) |
| `kind` | `fact` \| `preference` \| `identity` \| `constraint` \| `context` (unknown values normalize to `fact`) |
| `source` | `manual` (typed in the manager) \| `chat` (accepted proposal, or saved automatically) \| `proposed` (pending review) |
| `origin` | who wrote it: `manual`, `tool` (the agent's `propose_memory`), `auto` (the post-turn extractor #234) |
| `conversation_id` | where it came from — **retained after acceptance** (provenance) |
| `learned_at` | when fleet recorded it (transaction time) |
| `valid_from` / `valid_to` | when the fact is true in the world (valid time; user-editable, unset = open-ended). Past `valid_to` it has **expired**: kept and listed, no longer injected |
| `pinned` | injected first; protected from supersede-retirement and clean-up |
| `retired_at` / `retired_by` | soft retirement: kept for audit, never injected; `retired_by` links the superseding memory |

**Two time axes, deliberately distinct:** `valid_from/valid_to` describe the
world; `learned_at`/`retired_at` describe fleet's bookkeeping. Retiring a fact
does not claim it stopped being true — it stops fleet from citing it.

## Lifecycle

- **Write is approval-gated**: the agent's `propose_memory` tool and the
  background extractor create *proposals*; a human clicks Save/Don't-save. The
  one exception is a person who turned on
  [automatic saving](#per-user-settings) for their own preferences. Manual
  creation in the memory manager is immediate.
- **Injection**: up to 50 saved memories that are neither retired nor expired
  ([which ones](#which-memories-a-turn-gets)). Non-`fact` kinds and validity
  windows are annotated on the bullet, as an explanation and a recency
  tiebreaker. **Retirement and expiry are what stop stale citations.**
- **Edit / pin / retire / restore / delete**: `PATCH /memories/{id}` takes a
  partial body `{content?, kind?, pinned?, retired?, valid_from?, valid_to?}`
  (0 clears a validity bound); `DELETE` forgets outright. The memory manager
  modal (brain icon) exposes all of it, including a retired section with
  Restore.

## Which memories a turn gets

With 50 or fewer eligible memories, a turn gets all of them. With more
(`internal/httpapi/memory_select.go`; no model call):

1. **Always, up to 30:** pinned memories, then standing rules (`preference`,
   `identity`, `constraint`), each newest first.
2. **By relevance, the rest of the 50:** everything else, including what did not
   fit in the 30, scored by the words it shares with the user's message. A word
   counts for more the fewer memories hold it. Being recent adds a little,
   halving every 60 days. An empty message takes the newest.

Shared turns (multiplayer or team-shared conversations) inject only the
project's shared Team learnings, never a participant's private personal
memories, so another member cannot draw private memories into a shared
transcript.

A webhook turn matches against its prompt, and the Patrol Launchpad's drafter
against what the patrol is to watch.

`GET /memories` says how each memory stands: `expired`, and `injection`
(`always`, `relevance`, or absent when no turn gets it), beside `injection_cap`.

**Limits.** Matching is on whole words: "invoice" does not find "invoices", nor
one language another. Above 50 memories the list can change with each message,
and it sits in the system prompt ahead of the conversation, so the provider's
prompt cache misses whenever it does; the chosen memories keep a fixed order so
that an unchanged choice does not. Team learnings are not selected this way: the
first 50 unexpired ones are injected, pinned first.

## Per-user settings

`GET`/`PUT /memories/prefs` (`chat.user_memory_prefs`, migration 0223). A setting
the body leaves out keeps its value.

| Setting | Default | Effect |
|---|---|---|
| `auto_suggest` | on | Off: the extractor does not run for this person, and costs nothing. Asking the assistant to remember something still works. |
| `auto_save_preferences` | off | On: some of what the extractor finds is saved without a card. |

**Automatic saving** ([ADR-0128](adr/0128-a-person-may-let-fleet-save-their-own-preferences.md))
applies to a `preference`, `constraint` or `identity` that replaces nothing, does
not read like a memory the person already has, and was not said in a team's
project. Everything else is still a card. The chat stream carries
`memory.auto_saved` (`{id, content, kind, conversation_id}`, to that person only),
and `POST /memories/{id}/undo` deletes the memory and records it as dismissed. It
does so for any saved memory the extractor wrote (`origin: auto`), an accepted
proposal included.

The chat notes `memory.auto_saved` on the reply with an **Undo**. The note is live
only: it survives a refresh of the open transcript, not a page reload, after which
the memory manager is where to delete it.

## In the web UI

Chat's **Memories** dialog and **Settings → Memories** are built from the same
parts (`web/src/app/shared/memories/`): the suggestions, the summary and filters,
the two settings, the clean-up and the memory row. A reply's suggestions
(`MemoryProposalGroup.tsx`) and the managers' share one hook for saving and
dismissing, `useMemoryProposalActions`.

- **Save all** leaves out a suggestion that replaces a memory, so every
  replacement is a click of its own with the older text in view. It saves one at a
  time; one that fails stays pending with its error.
- A suggestion saved in a manager goes to personal memory. It may come from any
  chat, so a team destination is offered only in the chat it was made in.
- The clean-up's changes start ticked. Applying them is the consent.
- Not offered: setting `valid_from` or a chosen `valid_to`. An expired memory can
  be extended by 30 days or have its expiry cleared.

## Automatic suggestions

The post-turn extractor (`FLEET_MEMORY_AUTOINDEX_ENABLED`, on by default)
suggests memories from what the user says. It used to read the assistant's reply
as well, and turned looked-up records into a stream of cards. Now:

**What it reads.** The user's typed message (its first 4,000 bytes), and nothing
else: not the reply, not tool output. Turns nobody typed are skipped: webhooks,
patrols, approval resumes, administrators' messages, and `show_ui` form
submissions.

**What fleet checks, whatever the model answers** (`memory_grounding.go`):

- each fact carries an `evidence` quote found in the message, ignoring case,
  spacing and quote style, and at least two words or ten characters long (four
  characters in scripts written without spaces);
- every word of the fact with a digit in it is also in the message;
- the fact holds no UUID, no hexadecimal string of eight or more characters with
  a digit in it, and no run of five or more digits.

**What it does not repeat.** The model is shown up to 200 active, unexpired memories, and up
to 50 each of undecided suggestions, dismissed ones and the project's team
learnings. Only active memories are numbered, so a `replaces` claim can never
name anything else. Fleet then drops a fact that exactly matches any memory, and
one that shares most of its words with an undecided suggestion or any of the
last 1,000 dismissed ones.
Active memories get the exact check only, so a correction ("office is in Austin"
over "office is in Boston") still gets through.

**Limits**, the last two checked before the model is called:

| Limit | Value |
|---|---|
| Suggestions per turn | 2 |
| Undecided automatic suggestions in one conversation | 3 |
| Dismissals in one conversation, after which it suggests nothing more there | 3 |

**Dismissals** are kept in `chat.memory_dismissals` (migration 0222), written in
the transaction that deletes the proposal, or that undoes an automatic save. A row holds the dismissed text and
goes with its conversation or its account. It is never injected into a prompt
for a turn; only the extractor sees it.

**The agent's `propose_memory` tool** is separate: at most 2 cards per turn, and
no card for a fact that is already saved or already waiting in the same
conversation (the model is told `MEMORY_NOT_NEEDED`, which is not a failure). It
ignores past dismissals, so "remember that ..." always works.

**What this does not do:** a matching quote proves the user wrote those words,
not that the fact follows from them, and pasted text counts as typed. The
word-overlap check catches light edits, not paraphrases. The user's Save is still
what decides.

**Dismissing many at once:** `POST /memories/proposals/dismiss` with
`{"ids": […]}` (at most 200) answers "Don't save" to each and returns
`{"dismissed": N}`. Ids that are not the caller's pending proposals are ignored.
Each dismissal counts toward its conversation's limit of three.

## Clean up and consolidate

`POST /memories/consolidate/preview` shows `FLEET_MEMORY_MODEL` the caller's first
200 saved memories (pinned, then newest) and returns up to 30 proposed actions,
with `reviewed` and `total`. It changes nothing. One preview per person at a time;
it fails after 30 seconds.

| `type` | Names | Effect when applied |
|---|---|---|
| `retire` | `target_id` | retired |
| `merge` | `source_ids` (two or more) | a new memory with `merged_content` and `merged_kind`; the sources are retired with `retired_by` naming it |
| `pin` | `target_id` | pinned |

Each action has a `reason`, and by memory id `content_hashes` and `previews` (the
first 300 characters). Whatever the model answers, fleet drops an action that
names an unknown or pinned memory or one an earlier action uses, and a merge of
memories with different validity windows, of one too long to have been shown in
full (600 bytes), or whose text has a number none of its sources has.

`POST /memories/consolidate/apply` takes `{"actions": […]}`: the ones the user
kept, as the preview gave them. In one transaction, each is applied or, when a
memory it names is no longer the caller's, saved, unretired, unpinned and
unchanged since the preview, skipped whole. It returns
`{retired, merged, pinned, skipped}`, counting actions. Nothing is deleted: a
retired source can be restored.

**What it does not check:** that a merged sentence keeps every detail. That is
what the review is for.

## Contradiction candidates (stage 2)

The post-turn extractor can flag that a new fact *supersedes* an existing
memory. That claim is surfaced on the proposal card ("replaces: …") and takes
effect only on human Accept — the superseded memory is then retired with
`retired_by` linking its replacement, guarded: not if pinned, not if it was
edited since the claim was made (content-hash check), not if already retired.
Nothing is ever retired silently.

## Honest scope

- **The derived knowledge graph (#523, ADR-0029) was removed (ADR-0111)**:
  memories remain typed, provenanced, reviewable records with human-confirmed
  contradiction retirement (`supersedes` / `retired_by`).
- **Deterministic auto-conflict rules are deferred**: conflict handling remains
  the stage-2 human-confirmed supersession, until pin/retire/supersede
  acceptance rates in the field show what the right policy is.
- No automatic (non-human-confirmed) retirement policy. An expired memory stops
  being injected on the date its owner set; it is not retired.
- PII classification belongs to the PII redaction pass (#450), not to memory.
