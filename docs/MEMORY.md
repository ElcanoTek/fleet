# User memory: typed, provenanced, reviewable

fleet's user memory is a set of per-user records injected into every chat turn
(the `## User Memories` prompt section). Since #515 they are TYPED records with
full provenance and lifecycle controls — not just fact strings. (ADR-0019.)

## The record

| field | meaning |
|---|---|
| `content` | the fact text (≤4000 runes) |
| `kind` | `fact` \| `preference` \| `identity` \| `constraint` \| `context` (unknown values normalize to `fact`) |
| `source` | `manual` (typed in the manager) \| `chat` (accepted proposal) \| `proposed` (pending review) |
| `origin` | who wrote it: `manual`, `tool` (the agent's `propose_memory`), `auto` (the post-turn extractor #234) |
| `conversation_id` | where it came from — **retained after acceptance** (provenance) |
| `learned_at` | when fleet recorded it (transaction time) |
| `valid_from` / `valid_to` | when the fact is true in the world (valid time; user-editable, unset = open-ended) |
| `pinned` | always injected first; protected from supersede-retirement |
| `retired_at` / `retired_by` | soft retirement: kept for audit, never injected; `retired_by` links the superseding memory |

**Two time axes, deliberately distinct:** `valid_from/valid_to` describe the
world; `learned_at`/`retired_at` describe fleet's bookkeeping. Retiring a fact
does not claim it stopped being true — it stops fleet from citing it.

## Lifecycle

- **Write is approval-gated** (unchanged): the agent's `propose_memory` tool
  and the background extractor only create *proposals*; a human clicks
  Save/Don't-save. Manual creation in the memory manager is immediate.
- **Injection**: active (non-retired, non-proposed) memories, pinned first
  then newest, capped at 50. Non-`fact` kinds and validity windows are
  annotated on the bullet — explainability and a recency tiebreaker;
  **retirement is the mechanism that stops stale citations**.
- **Edit / pin / retire / restore / delete**: `PATCH /memories/{id}` takes a
  partial body `{content?, kind?, pinned?, retired?, valid_from?, valid_to?}`
  (0 clears a validity bound); `DELETE` forgets outright. The memory manager
  modal (brain icon) exposes all of it, including a retired section with
  Restore.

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

**What it does not repeat.** The model is shown up to 200 active memories, and up
to 50 each of undecided suggestions, dismissed ones and the project's team
learnings. Only active memories are numbered, so a `replaces` claim can never
name anything else. Fleet then drops a fact that exactly matches any memory, and
one that shares most of its words with an undecided or dismissed suggestion.
Active memories get the exact check only, so a correction ("office is in Austin"
over "office is in Boston") still gets through.

**Limits**, the last two checked before the model is called:

| Limit | Value |
|---|---|
| Suggestions per turn | 2 |
| Undecided automatic suggestions in one conversation | 3 |
| Dismissals in one conversation, after which it suggests nothing more there | 3 |

**Dismissals** are kept in `chat.memory_dismissals` (migration 0222), written in
the transaction that deletes the proposal. A row holds the dismissed text and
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
- No automatic (non-human-confirmed) retirement policy.
- PII classification belongs to the PII redaction pass (#450), not to memory.
