# ADR-0130: Operators look after personal memories from the host

- **Status:** Accepted
- **Date:** 2026-12-23
- **Deciders:** fleet maintainers
- **Amends:** [ADR-0129](0129-personal-memories-in-shared-chats-follow-the-audience.md)
  (allowing a memory in team chats was its owner's act)
- **Relates to:** [ADR-0019](0019-typed-provenanced-memory.md),
  [ADR-0115](0115-chat-administration.md),
  [ADR-0128](0128-a-person-may-let-fleet-save-their-own-preferences.md)
- **Design note:** [`MEMORY.md`](../MEMORY.md#admin-cli)

## Context

Old suggestions pile up in accounts whose owners never answer them, and several
people each save the same rule, which belongs in the client bundle or a
project's Team learnings. Only a memory's owner could change it, so an operator
had hand-written SQL, which takes no lock, leaves no record and can allow a
memory in the wrong team.

## Decision

`fleet memory` counts, lists, compares, edits, retires, restores and deletes
anyone's personal memories, purges unanswered suggestions, copies a memory into a
project's Team learnings, and allows memories in their owner's team's chats.

- **From the host only.** Whoever can run it can already read the database. It
  gives no one new access, and a web administrator gets none.
- **A dry run until `--apply`.** The preview runs the same transaction and rolls
  it back, so it cannot differ from the change except by what others do meanwhile.
- **All or nothing.** An unknown or ambiguous id, or an empty `--user`, is refused.
- **Recorded, without the text.** Each applied change writes to
  `chat.admin_actions` in its own transaction, one row per person: who, what and
  which ids. `--reason` is optional, unlike for a chat: a clean-up over many
  accounts has no one conversation to explain it in.
- **An operator's clean-up is not the user's answer.** Purging or deleting a
  suggestion records no dismissal unless `--record-dismissals` asks for it.
- **Allowing in team chats may now be an operator's act.** It is bound to the
  owner's current team, as when they do it themselves, and ends when they leave.
- **Grouping is a report.** `common` compares words, and nothing is merged,
  promoted or retired because of it.

## Consequences

- An operator can read what people told the assistant about themselves, more
  easily than with SQL. The documentation says so.
- An operator can make a person's memories usable where their team can read the
  reply, and the person is not told. They can see it on the memory and undo it.
- A deleted memory cannot be restored, and the record does not hold its text.
