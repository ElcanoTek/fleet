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
| `team_chats` | the owner allows it in [chats shared with their team](#in-a-shared-chat). Stored as that team's id (`team_chats_team_id`), so it ends when they change team |
| `retired_at` / `retired_by` | soft retirement: kept for audit, never injected; `retired_by` links the superseding memory |

**Two time axes, deliberately distinct:** `valid_from/valid_to` describe the
world; `learned_at`/`retired_at` describe fleet's bookkeeping. Retiring a fact
does not claim it stopped being true — it stops fleet from citing it.

## Lifecycle

- **Write is approval-gated**: the agent's `propose_memory` tool and the
  background extractor create *proposals*; a human clicks Save/Don't-save. The
  one exception is [automatic saving](#per-user-settings) of a person's own
  preferences, on by default and theirs to turn off. Manual
  creation in the memory manager is immediate.
- **Injection**: up to 50 saved memories that are neither retired nor expired
  ([which ones](#which-memories-a-turn-gets)). Non-`fact` kinds and validity
  windows are annotated on the bullet, as an explanation and a recency
  tiebreaker. **Retirement and expiry are what stop stale citations.**
- **Edit / pin / retire / restore / delete**: `PATCH /memories/{id}` takes a
  partial body
  `{content?, kind?, pinned?, retired?, valid_from?, valid_to?, team_chats?}`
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

In a chat other people can read, only some of the sender's memories are eligible
to begin with: see [In a shared chat](#in-a-shared-chat).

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

**Where they go.** `## User Memories` is the last section of the chat system
prompt, so a change to it leaves the sections before it as they were
([the prompt's layers](PROMPT-CACHE-CONTRACT.md#system-prompt-layers)). It tells
the model to apply memories without announcing them, and that what the user says
now, the admin Agent Notes, the safety and approval rules and the Project
Instructions win over a memory that conflicts with them.

## In a shared chat

A reply can repeat a memory, and in a shared (team-visible or Multiplayer) chat
others read it and may have steered it
([ADR-0129](adr/0129-personal-memories-in-shared-chats-follow-the-audience.md)).
A turn never uses anyone's memories but the sender's, and of those:

| Chat | Personal memories |
|---|---|
| Private | all |
| Shared, only its owner has written in it, and it is in no project or in the owner's own unshared one | all |
| Shared, and everyone who can open it is in the sender's team | those with `team_chats` |
| Any other shared chat: someone invited from outside the team, open to the whole instance, or with a public link that has not expired | none |

The project's Team learnings are given in every case. When the audience cannot be
read, the turn gets no personal memories.

"Only its owner has written in it" is `conversations.outside_input`: set before
anyone else's text enters (a participant's turn, patrol or answered card, an
administrator's message, a webhook's payload), and on a transfer, an import and a
branch of someone else's chat. It is never cleared, and it does not count what
tools fetch. **In a chat that is shared but still only the owner's, the assistant
may repeat any memory where others can read it**; the ADR records why that is
accepted.

**Allowing a memory.** `team_chats` is accepted by `POST /memories`,
`PATCH /memories/{id}` and `POST /memories/{id}/accept`. Left out of a create or an
accept, it means no, or yes for a user in a team while
`team_chats_shared_by_default` is on; an explicit `false` always wins. That setting
also allows what is saved automatically, whatever chat it was typed in (Lockdown
chats aside), and starts the web UI's boxes ticked. It changes no saved memory.
`POST /memories/team-chats` with `{"ids": […], "team_chats": true|false}` (at most
200) changes many, ignores ids that are not the caller's saved memories, and
returns `{"updated": N}`. Allowing without a team is a 400. The change does not
count as an update of the memory, so its place in the selection stays. Moving a
memory to a project ends it.

**What clients are told.** `GET /memories` returns `team` (the caller's, `""` for
none) and, with `?conversation_id=`, `chat`: `{shared, memories, team_only}`, where
`memories` is `all`, `team_chats` or `none`, by the rule the caller's next turn
there would get, and `team_only` says the caller's team is its whole audience. A
proposal's `team_chats` is what its card should preselect: true
when it was made in a chat whose whole audience is the user's team.

## Per-user settings

`GET`/`PUT /memories/prefs` (`chat.user_memory_prefs`, migration 0223). A setting
the body leaves out keeps its value.

| Setting | Default | Effect |
|---|---|---|
| `auto_suggest` | on | Off: the extractor does not run for this person, and costs nothing. Asking the assistant to remember something still works. |
| `auto_save_preferences` | on | On: some of what the extractor finds is saved without a card (with inline Undo); off: every suggestion asks first. |

**Automatic saving** ([ADR-0128](adr/0128-a-person-may-let-fleet-save-their-own-preferences.md))
applies to a `preference`, `constraint` or `identity` that replaces nothing, was
not said in a team's project, and is not on the topic (by shared words) of a
memory the person has, a suggestion still waiting for their answer, or one they
declined or undid. Everything else is still a card. It also needs a client that
shows the notice with an Undo: the web UI and `fleet chat` (`/undo-memory`)
auto-save, while `fleet acp`, any other `X-Fleet-Client`, a script with an API
key, and a message a terminal left in the queue fall back to a suggestion. The chat stream carries
`memory.auto_saved` (`{id, content, kind, conversation_id, team_chats}`, to that person only),
and `POST /memories/{id}/undo` deletes the memory and records it as dismissed. It
does so for any saved memory the extractor wrote (`origin: auto`), an accepted
proposal included.

In a chat whose whole audience is the person's team, the memory is also allowed in
team chats, and the note says so: that team could read the message it came from.
With `team_chats_shared_by_default` on, it is in any chat but a Lockdown one.

The chat notes `memory.auto_saved` on the reply with **Edit**, which changes the
text in place (`PATCH /memories/{id}`), and **Undo**. The note is live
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
  chat, so a team destination is offered only in the chat it was made in. A
  Multiplayer chat in no project offers all of the user's team projects.
- **Use in team chats** is a box on each suggestion (also in the chat) and on the
  form that adds a memory, and a button on each memory, for a user in a team. The
  boxes start ticked in a chat that is only that team's, and everywhere while
  `team_chats_shared_by_default` is on. With two or more memories listed,
  one button does it for all of them, after a second press; under the **Team
  chats** filter it takes them back.
- **Save to memory** under a reply and the Patrol Launchpad leave it to the
  server's default; the reply says when team chats may use what it saved.
- Opened from a shared chat, the dialog says which of the user's memories that
  chat uses.
- **Auto-extracted** filters the list to what the extractor found
  (`origin: auto`), saved automatically or accepted from a suggestion: the record
  does not say which. The filter shows only when there are some.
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

**The agent's `propose_memory` tool** is separate, and is for explicit requests
("remember that ..."): its instructions leave a preference, rule or identity the
user merely states to the extractor, so that it is saved with Undo rather than
asked about. Those instructions are the same for every user, whatever their
settings, to keep the prompt cache; a model can still ignore them. With the
extractor off, only an explicit request is remembered. At most 2 cards per turn, and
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
A merged memory is allowed in team chats only when every source was, in the same
team.

`POST /memories/consolidate/apply` takes `{"actions": […]}`: the ones the user
kept, as the preview gave them. In one transaction, each is applied or, when a
memory it names is no longer the caller's, saved, unretired, unpinned and
unchanged since the preview, skipped whole. It returns
`{retired, merged, pinned, skipped}`, counting actions. Nothing is deleted: a
retired source can be restored.

**What it does not check:** that a merged sentence keeps every detail. That is
what the review is for.

## Admin CLI

`fleet memory` lets an operator on the host look after everyone's personal
memories ([ADR-0130](adr/0130-operators-look-after-memories-from-the-host.md)).
There is no web page or HTTP route for it. It works on the database, with the
server running or stopped; a change counts from a person's next turn.

```
fleet memory summary [--user EMAIL]
fleet memory list [--user EMAIL] [--status active|proposed|expired|retired|all] [--origin auto|tool|manual] [--kind KIND] [--search TEXT] [--limit 50]
fleet memory common [--min-users 2] [--kind KIND] [--markdown]
fleet memory purge-proposals [--user EMAIL] [--origin auto|tool|all] [--older-than 30d] [--record-dismissals]
fleet memory retire (--id ID... | --expired [--user EMAIL])
fleet memory restore --id ID...
fleet memory delete --id ID...
fleet memory edit --id ID [--content TEXT] [--kind KIND] [--pin=true|false] [--team-chats=true|false] [--clear-expiry]
fleet memory promote-to-project --id ID --project-id PID [--retire-source]
fleet memory allow-team-chats (--user EMAIL | --all-users)
```

Everything takes `--json`. **The commands from `purge-proposals` down only show
what they would do, until `--apply`.** The preview is the same change, rolled
back. One command is one transaction: an unknown or ambiguous id changes nothing.
An id may be shortened to its first 8 characters.

- **`list`** shows active memories unless `--status` says otherwise. Every
  memory has one status: retired, else proposed, else expired, else active.
  The summary's pinned and team-chat counts are of active memories, and
  `over_cap` marks a person with more active memories than a turn is given (50).
- **`common`** groups what several people have saved: the same words first, then
  wordings that share at least 60% of their topic words, name the same numbers
  and are both, or neither, negated. It compares words, not meaning, so a group
  that is not `exact` lists each wording: read them before you act on them. `--markdown` prints
  one bullet per group for a persona or system prompt, and nothing else. It is
  people's own text: review it before it becomes everyone's instructions.
- **`purge-proposals`** deletes suggestions nobody has answered (`auto` ones by
  default), not those a person has declined. A purged fact may be suggested again
  when its user says it again. `--record-dismissals` prevents that by recording
  each as if they had pressed **Don't save**; those also count towards the three
  that end suggestions in a chat.
- **`retire`** keeps a record and can be undone with **`restore`**; **`delete`**
  is for good. Deleting a suggestion does not record a dismissal.
- **`edit --team-chats=true`** and **`allow-team-chats`** allow memories in the
  chats of the team their owner is in now. Someone in no team is refused, or
  skipped with `--all-users`. In a chat their team can read, a reply may repeat them.
- **`promote-to-project`** copies an active memory into a project's Team
  learnings under its author's name. If the project already has that exact
  text, none is added. `--retire-source` retires the original as replaced by it.

To move a rule everyone keeps saving into the client bundle: `common --markdown`,
review and add the bullets to the persona, deploy the bundle, then `retire` the
ids `common` listed.

Each applied change is recorded in `chat.admin_actions` (`fleet chats actions`)
under `--as` (default `<unix user>@<host>`), with `--reason` when given: whose
memories and which ids (the first 20), never their text. **The people are not
told.** Team learnings are not listed or changed here, beyond adding one.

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
- No automatic (non-human-confirmed) retirement policy: a memory is retired by its
  user, or by an operator with `fleet memory`. An expired memory stops
  being injected on the date its owner set; it is not retired.
- PII classification belongs to the PII redaction pass (#450), not to memory.
