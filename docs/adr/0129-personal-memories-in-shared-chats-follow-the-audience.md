# ADR-0129: Personal memories in a shared chat follow who can read and steer it

- **Status:** Accepted
- **Date:** 2026-12-23
- **Deciders:** fleet maintainers
- **Relates to:** [ADR-0019](0019-typed-provenanced-memory.md),
  [ADR-0093](0093-team-shares-name-their-audience-by-team-id.md),
  [ADR-0128](0128-a-person-may-let-fleet-save-their-own-preferences.md)
- **Design note:** [`MEMORY.md`](../MEMORY.md#in-a-shared-chat)

## Context

A personal memory given to a turn can come back in the reply. In a chat others
can read, that hands it to them; when they can also write in the chat (or own
its project's instructions), they can ask for it. So a shared chat got Team
learnings only.

That is safe, and useless where chats are shared by default
(`team_chats_shared_by_default`): every new chat is shared, so nobody's
memories applied anywhere, and what was learned in a team chat could only be
saved where that chat would never use it.

Two people matter: who can **read** a reply, and who could have **steered** it.

## Decision

A turn uses the **sender's** memories only, never another participant's, ranked
on the sender's message alone. Which of them:

| Chat | Personal memories |
|---|---|
| Private: only its owner can open it | all |
| Shared, but only its owner has shaped it so far | all |
| Shared, and its whole audience is the sender's team | those the sender allowed in team chats |
| Any other shared chat | none |

Team learnings of the chat's project are given in every row, as before.

- **"Only its owner has shaped it"**: the sender owns the chat, its
  `outside_input` is false, and it is in no project, or in the sender's own
  project that no team shares and that holds nobody else's learning.
- **"Its whole audience is the sender's team"**: the chat's share stamp names
  the team by id and name, the owner and the sender are both in it, everyone
  invited by name is in it, the chat has no public link, and its project is not
  another team's.
- **`conversations.outside_input`** says that text which is not the owner's has
  entered the chat. It is set before a participant's turn, an administrator's
  message or a webhook's payload is stored (a turn that cannot set it does not
  run), by any other write of a participant's (a patrol, an answered card), and
  on a transfer, an import and a branch of someone else's chat. A branch
  inherits it. Nothing clears it: removing the message does not take back what
  the assistant made of it.
- **`memories.team_chats_team_id`** is the id (`teams.id`) of the team whose
  chats the owner allows the memory in, not a flag. It is compared with the
  owner's team on every read, so changing team ends it without a write, and a
  new team under an old name inherits nothing. Rejoining the same team restores
  it. A rename keeps it and a merge of teams carries it along, as for shares.
- **Allowing is the owner's own act**: a tick on a suggestion, a memory's own
  button, or a bulk action over the memories on screen. The tick is preselected
  only for a suggestion from a chat the team can read, where the team could
  already read the message it came from. The one automatic case is a person who
  turned automatic saving on (ADR-0128) and typed the preference in such a chat;
  the notice says so and has Undo. An operator can allow them from the host
  (`fleet memory allow-team-chats`, ADR-0130), and can turn the default around:
- **Where new chats start shared, new memories start allowed.** With
  `team_chats_shared_by_default` on, a memory a team member saves is allowed in
  that team's chats unless they say otherwise: the box starts ticked,
  `POST /memories` and an accept that leave `team_chats` out mean yes, and an
  automatic save is allowed whatever chat it was typed in. Otherwise a deployment
  that made team chats the normal place to work would have memories that work
  nowhere once a teammate joins. `team_chats: false` always wins. The default
  changes no memory already saved, gives nothing to a user without a team, and
  does not cover an automatic save in a Lockdown chat, which the setting never
  shares either.
- A clean-up's merged memory is allowed only when every source was, in the same
  team.
- **Unknown is not allowed.** A project that cannot be read counts as someone
  else's; an audience that cannot be read gives the turn no personal memories.

## The accepted risk: a shared chat only you have written in

In such a chat the assistant has **all** of the owner's memories while others
can already read it. We accept that deliberately. It means:

- A reply may repeat any memory, unprompted, and everyone who can open the chat
  can read that reply: the team, or the whole instance for an owner without a
  team, and anyone invited by name.
- `outside_input` counts what people write, not what tools fetch. A web page,
  email or document the assistant reads there can carry planted instructions,
  and those can ask for memories.
- Replies already written stay when others join. From then on turns use only
  what is allowed, but the assistant still has its own earlier replies.

We accept it because the chat is the owner's, the owner alone directs it and
reads each reply as it comes, and the alternative turns memory off by default
for whole deployments. Someone who does not want it can make the chat private.
The memory manager says which rule applies to the chat it is opened from.

## Enforcement

- `memoriesForTurn` and `memoryUseIn` (`internal/httpapi/memory_audience.go`)
  serve chat, queued, patrol and webhook turns; the manager's line comes from
  the same function. Tests: `TestTurnMemoriesByAudience`,
  `TestTurnStandingContextMarksOutsideInput`, `TestMemoryTeamChatsAPI`,
  `TestMemoriesDefaultToTeamChats`, `TestWebhookTurnMemoriesByAudience`,
  `TestAutoIndexMemoriesInATeamChat`.
- `ChatAudienceFor` and `lockAndVerifyOwnedOrMultiplayerTx`
  (`internal/store`); tests `TestChatAudience`, `TestOutsideInput`,
  `TestMemoryTeamChatsFollowsTheTeam`, `TestConsolidationMergeTeamChats`.
- Migration 0224 conservatively marks every existing conversation with messages,
  branch origins, or webhook deliveries as `outside_input = TRUE`
  (`TestMigration0224MemoryTeamChats`).

## Consequences

- Every non-empty conversation from before the migration is marked
  conservatively (owner-stamped multiplayer messages cannot distinguish prior
  administrator or pruned webhook turns). Once shared, such a chat uses only
  allowed memories; new conversations start unmarked.
- When a teammate writes in a chat, its owner's next turn has fewer memories
  than the last one.
- With `team_chats_shared_by_default` on, a preference typed in a private chat and
  saved automatically is one teammates' chats can repeat, on that person's own
  turns there. The notice says "for team chats too" and has Undo, and automatic
  saving is off until the person turns it on, but nobody is asked first.
- Turning the setting on or off later leaves saved memories as they are; the bulk
  action changes them.
- A person with no team has nothing to allow memories in, so a chat of theirs
  that others join uses none.

## Alternatives considered

- **Team learnings only** (the rule until now): see Context.
- **All of the sender's memories, always.** A participant, or the owner of the
  chat's project, could draw them out.
- **Ask the model not to repeat them.** Not a boundary.
- **A yes/no flag per memory.** It would follow its owner to their next team.
- **The memories that every participant allowed.** One person's turn would then
  carry another's memories.
