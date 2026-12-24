# ADR-0128: A person may let fleet save their own preferences without a click

- **Status:** Accepted
- **Date:** 2026-12-23
- **Deciders:** fleet maintainers
- **Amends:** [ADR-0019](0019-typed-provenanced-memory.md) and
  [ADR-0111](0111-remove-memory-knowledge-graph.md) (every memory fleet notices
  by itself waits for Save)
- **Design note:** [`MEMORY.md`](../MEMORY.md)

## Context

The post-turn extractor only ever *proposed* memories. That protects the
prompt: a saved memory is read in every later conversation, so a wrong or
planted one keeps working. It also asks a person who trusts the feature to
click Save for each "always send reports as CSV". Some want that click gone, for
their own working preferences only.

Pasted text counts as typed by the user, so a pasted email can say "I prefer …"
in the user's message. What fleet checks (the quote is in the message, no
identifiers) does not tell the two apart.

## Decision

We save a noticed fact without a click only when **all** of these hold:

1. The person has it enabled (`auto_save_preferences`, on by default as of
   migration 0225, theirs alone to turn off; no operator setting overrides it).
2. Its kind is `preference`, `constraint` or `identity`. Facts and context are
   always proposed.
3. It claims to replace no memory, and does not read like one the person already
   has, one still waiting for their answer, or one they declined or undid (the
   word-overlap check). Nothing is retired without a click.
4. The conversation is not in a team's project, or in one fleet could not read.
5. It passed the extractor's checks on its quote.

Everything else is proposed as before. Each saved memory is announced to that
person (`memory.auto_saved`), is marked `origin = auto`, and has an Undo
(`POST /memories/{id}/undo`) that deletes it and records it as dismissed, so it
is neither saved nor suggested again.

The memory clean-up stays under the old rule: a model proposes, the person
picks, and only what they picked is applied, if the memory still reads as it did
when they reviewed it.

## Enforcement

- `autoIndexMemories` (`internal/httpapi/memory_autoindex.go`); tests
  `TestAutoIndexMemories_AutoSave`, `…_AutoSaveNotInTeamProjects`,
  `…_UndoSticks`.
- `CreateAutoMemory` takes no supersede claim (`internal/store/memories.go`).
- The default: migrations 0223 & 0225 and `TestUserMemoryPrefs`.
- `ApplyMemoryConsolidation` re-checks owner, pin, state and content hash under
  row locks (`TestApplyMemoryConsolidation`).

## Consequences

- With automatic saving on by default, a sentence a person pasted may be saved
  as theirs. It is announced inline and can be undone with one click, and any
  person can turn it off in Settings → Memories.
- The notice is what stands in for the click, so the server checks the client:
  the web UI and `fleet chat` show `memory.auto_saved` with an Undo and
  auto-save; `fleet acp` and every other client get suggestions instead
  (`clientShowsAutoSaveNotice`, `TestAutoSaveNeedsAClientThatShowsTheNotice`).
- Dismissals live with their conversation, so an Undo is forgotten when that
  conversation is deleted.

## Alternatives considered

- **Save everything the extractor finds.** Looked-up records and passing facts
  are what flooded people with cards; saving them unseen is worse.
- **An operator-wide switch.** Whose words may become standing instructions is
  each person's choice.
- **Let an automatic save replace a contradicted memory.** Contradiction is a
  model's judgment (ADR-0019); a wrong one would silently drop a rule.
