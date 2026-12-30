# Projects / Spaces: shared team workspaces

A **project** is the binding object folders never were (#509, ADR-0021):
standing instructions, a curated connector selection, default persona/model, a
**shared memory scope**, and membership — and every conversation started in it
inherits that context automatically.

## Membership

Reuses the #237 team RBAC trust-group — no new membership table:

- A project with a `team_id` is visible/usable by every user whose
  `users.team_id` matches, plus the owner.
- An empty `team_id` = personal project.
- **Only the owner edits or deletes** the definition; members chat in it and
  read/write its shared memory. Ownership can be **transferred** —
  `POST /projects/{id}/transfer {"to_email": …}`, by the owner or an admin — so
  "the owner left" is recoverable; see [`TEAM-SHARING.md`](TEAM-SHARING.md).
  Deleting an account that still owns a team-shared project is refused (`409`)
  until it is transferred.
- Sharing always targets the creator's **own** team (the server resolves it —
  you cannot share into a team you don't belong to).

### Getting a team (#1157, ADR-0047)

Sharing needs a team, and until #1157 `users.team_id` was writable only by an
admin — a path that was itself broken for an `ADMIN_EMAILS` bootstrap admin, so
a fresh box had no way to create a team and every "Share with my team" failed.
Team membership is now split by what the write grants:

- **Create / leave: self-serve.** `PUT /me/team {"team_id": "platform"}` (`""`
  leaves), surfaced as **Settings → Team**. The Projects modal briefly offered
  the same create inline; it no longer does (ADR-0057) — its copy pointed
  teammates at a "join the same name" path the server refuses, and a
  once-per-account act does not belong in a per-project dialog. A teamless
  caller is told where to go, branched on whether they are an admin.
  `GET /me/team` additionally reports what LEAVING would cost, so the confirm
  can state it before acting.
- **Join an existing team: granted.** A name another user — or a team-shared
  project — already holds is refused with `409` ("ask an admin to add you to
  it"); an admin adds you from **Settings → Admin → Users**. A shared `team_id`
  is what exposes team-shared projects and team-visible conversations, so it is
  never claimable by typing a name.

`GET /me` (and `GET /me/team`) reports `{email, role, team_id, admin}` — the UI
reads it to name the team on the share control and to phrase the "ask an admin"
path. Renaming a team afterwards is `POST /admin/teams/rename`, which relabels
members and team-shared projects in one transaction.

## Inheritance (at conversation creation)

`POST /conversations {project_id}` validates membership and seeds:

- **persona / model** from the project's defaults (explicit request values win;
  lockdown model rules still apply),
- **optional-MCP opt-in** from the project's curated `mcp_servers` (names from
  the same global catalog; credentials stay host-side exactly as for any
  conversation-level opt-in),
- the conversation's `project_id` binding (set once at creation).

The defaults follow the rules a chat's own persona, model and connectors
follow (`checkProjectDefaults`, on `POST /projects` and `PATCH
/projects/{id}`; only the fields a request sends are checked):

- `default_persona` must be a persona the bundle ships (any form a turn
  loads; it is saved under its catalog name) or one of the owner's own active
  `user:` personas, as for a new chat; anything else is a `400` and nothing is
  saved. `""` clears it.
- `default_model` is not checked against a model catalog, because a chat's
  model is not either (providers' catalogs change while the server runs).
  The one rule a chat's model has is the lockdown allow-list, for a lockdown
  chat: on a box where every chat is one (`FLEET_LOCKDOWN_ONLY`), a default
  the list refuses is a `400` ("model not allowed in lockdown mode").
- `mcp_servers` is saved lowercased, deduplicated and sorted, and every name
  must be an optional connector the owner could switch on in a chat (the
  bundle's catalog plus their own and shared hosted connections): a name that
  is not is a `400` naming it (`unknown connectors in mcp_servers: …`), and
  nothing is saved. A blank name is refused the same way (`""`), so a list
  of blanks is a `400` rather than turning into "no list". When the lookup of
  the owner's hosted connections fails, a name outside the bundle's catalog
  cannot be told apart from one of them: if the list has such a name, the
  answer is a `503` (`the connectors in mcp_servers could not be checked; try
  again`) and nothing is saved; a list whose every name is known without that
  lookup is saved as usual.
- These checks run when the request is read, so a member who is not the
  owner and sends a value they refuse gets that `400` (or `503`) before the
  owner-only `403`.

A new chat skips a default that does not apply to it and takes the normal
default instead of failing: a persona the bundle does not ship (a project
saved before these checks, or a persona the bundle dropped since; unless the
manifest gives that persona a tool policy that narrows something: then the
chat keeps it and every turn of it fails until the persona file is back, as
before, rather than running with the default persona's tools, see
[USER-PERSONAS.md](USER-PERSONAS.md)), a `user:`
persona that does not resolve among the personas of the person starting the
chat (a member does not get the owner's), a default model a lockdown chat may
not use (the chat starts on the lockdown default; before, its creation was
refused), and connector names that person could not switch on (dropped, as
the Tools picker drops them). When the lookup of that person's hosted
connections fails, the list is kept as saved instead, so their hosted
connections are not lost for good; each turn uses only the names its caller
can switch on. A curated list still replaces the person's default-on
connectors when none of its names is left for them: the chat then starts
with no optional connectors, as before. Only a project with no list gives a
new chat the person's default-on connectors.

Every turn in a project conversation then injects:

- a `## Project Instructions` system-prompt section (the standing
  instructions), and
- the project's **shared memories** as `[project]`-tagged bullets alongside
  personal memory (project-scoped rows are excluded from everyone's personal
  memory lists — the scopes never mix; #515 coordination).

## Shared project memory — "team learnings" to users

`GET/POST /projects/{id}/memories`, `PATCH/DELETE /projects/{id}/memories/{memID}`
— any member reads and writes; rows carry the writer's email as provenance and
die with the project. Typed exactly like personal memories (#515 kinds).
Deleting the writer's account (`DeleteUser`) keeps a learning written in a
project someone else owns: the row stays, its text exactly as written (so it
can still name the person), with no account as its writer
(`author_deleted: true`, `user_email` empty; the list shows **(deleted
account)**). Only that project's owner can edit, retire or delete it; no admin
route or CLI command removes it, and a later account under the same email is
not its writer.

**Changing an existing entry is narrower than writing one:** its author, or the
project owner. `PATCH` covers pin / edit / retire, and **retire is the default
remove** — the entry stops being injected, the record of what was learned and by
whom survives. `POST` with `{"from_memory_id": …}` MOVES one of the caller's own
personal memories into the project (the promotion path), rather than copying it.

Users never see the words "shared memory": the label everywhere in the UI is
**Team learnings**, listed with author and date on the project home and in the
composer's memories modal. See [`TEAM-SHARING.md`](TEAM-SHARING.md).

Both surfaces render one row per entry, and every action on it lives under a
single **⋮** menu — Pin/Unpin · Edit · Retire/Restore · Delete — revealed on
hover *and* on keyboard focus, the way a chat row's kebab works everywhere
else. Pinned is a pin glyph beside `author · date` (and sorts the entry to the
top); retired keeps its strikethrough and its `· retired`. **Delete asks in a
dialog**, quoting the entry and pointing at retire; the confirm belongs to the
click that opened it and is cleared by every other action, so no row can sit in
a "one click from permanent" state nobody asked for.

## Team-shared chats (ADR-0057)

A project shares its definition, never a member's chats — with one exception the
owner opts into per chat. `conversations.team_visible` (ADR-0013) is surfaced by
the Share dialog **only for a chat inside a team-shared project**, and the
project home grows a **Shared by your team** section listing what members
shared there. The heading names *whose* chats it holds: as plain "Team" it read
as "every team chat", while the owner's own shared chats sit in their list
above with the team badge — so its empty state said "No shared chats yet.
Share one with your team from its ⋮ menu", which was false from the owner's
vantage and told them to do the thing they had just done. It now reads
*"Nothing shared by your teammates yet. Chats you share stay in your list
above, marked with the team badge."*, plus a count of the viewer's own shares
when they have any.

- `GET /projects/{id}/team-conversations` — the section's list (other members'
  shared chats in this project; the caller's own already show under their chats).
- `GET /conversations/{id}/team-view` — the read-only transcript, gated on the
  caller's `team_id` matching the audience the owner **named** when they shared
  (`conversations.team_shared_with`, migration 054) AND the owner's opt-in
  still being on. No tool calls, no reasoning — but, since ADR-0079, the
  chat's **outputs** (files the agent presented, never uploads) minus any the
  owner unchecked, downloadable through
  `GET /conversations/{id}/team-files/<path>`, which re-checks every gate per
  request.
- `POST /conversations/{id}/branch` accepts a parent the caller can read, so a
  teammate builds on the work by forking it into a chat they own. A fork of
  someone else's chat copies only what `team-view` showed — the transcript and
  the files shared at that moment, as the brancher's own copies at the same
  paths — and keeps the parent's lockdown.

`POST /conversations/{id}/share-with-team` refuses (`409`) unless the caller is
in a team and the chat is in a project shared with that team, and reports the
state it stored. Every write that takes a chat's home away clears the flag and
the audience with it: moving it out (or into another team's project),
un-sharing the project (or re-sharing it with a different team), deleting the
project, leaving the team, and being moved between teams by an admin — and,
since ADR-0079, archiving it (unarchive brings it back as Only you, with the
owner's file choices kept). Un-sharing is never refused. Details and rationale:
[`TEAM-SHARING.md`](TEAM-SHARING.md) + ADR-0057 + ADR-0079.

Two things the project home says out loud about that state. Its header chip
**names the team** — *"Shared with Testing"*, never a bare "Shared with team" —
and when the owner is no longer in that team (an admin moved them, which
unshared their chats but left the project pointed at the old team) one line
under the chip says so and names both ways out: share it with the team they are
in now, or make it personal. And the **Sources** panel is grouped by chat
(ADR-0079): the viewer's own chats, with every file except uploads and
hidden internals such as `.fleet/` (only the outputs are shareable; other
files are download-only; a group's count is the files it lists), and the
teammates' chats shared with them in this project, with just the files those
owners shared. A person's open/closed groups and the getting-started card's
"Keep personal" are stored per user per project (`GET`/`PUT
/projects/{id}/my-state`). See [`TEAM-SHARING.md`](TEAM-SHARING.md) "Files in
a team share".

## Projects in the rail (#1755)

The chat rail's **Projects** section lists **every** project the viewer can
see (`projectGroups` in `web/src/app/chat/ui/conversationOrganization.ts`),
pinned first, then by the viewer's **own latest activity** in each: their
newest chat there or, for a project they own, when they created it (so a new
project is at the top before it has a chat). Projects they have done nothing
in come last, by the project's own `updated_at` (set on create and on
`UpdateProject`: rename, instructions, sharing). A teammate's chats never move
a project in anyone else's list. It used to be `updated_at` alone, so a busy
older project sank out of the first eight while an idle one that had been
renamed rose. People whose list changed are told once over it
(`ProjectOrderNotice`, until 2027-03-01), with **Undo**; Customize keeps the
same choice as **Projects you used last first** (`projects_by_edit` in the
layout, off by default). Each project is an
expandable group holding the viewer's chats filed in it.

- **Its own scroller.** The section scrolls independently, capped at `30vh`,
  so a long project list never pushes **New chat** and the Chats list
  off-screen; Chats scrolls in the space below it. The cap was `40vh` while the
  section held at most five projects; with every project listed, `40vh` left
  Chats about three rows on a 720–900px window, so it was lowered — a
  balance, easy to revisit.
- **Why not a cut.** The section used to show only the five most recently
  updated projects (`MAX_RAIL_PROJECTS`), "the rest reachable through the
  Projects modal" — but nothing in the rail opened that modal once a project
  existed. A sixth project, and every chat filed in it (project chats appear
  only under their project), vanished from the rail and could be found only by
  search.
- **Cost.** Grouping indexes the conversations by project in one pass
  (`O(projects + conversations)`), and the rail memoizes the tree it shows,
  rebuilding it only when the conversations, projects or search change — the
  rail re-renders on every streamed event. While searching, only the matching
  projects' tree is built.
- **Deferred.** The list is neither virtualized nor paginated: every project
  mounts a row (and its menu), and `ListProjectsForUser` has no `LIMIT`. That is
  fine at the tens of projects teams have today; a deployment with hundreds
  would want windowing in the rail and a bounded list endpoint.

Pinned by `e2e/mocked/projects-rail-scroll.spec.ts` and
`conversationOrganization.test.ts`.

## Export / audit

`GET /projects/{id}/export` (the owner, or an admin for a team-shared
project — it carries every member's conversation ids) returns the full
project config plus runtime-state references (shared memories verbatim +
member conversation ids) as one JSON document — auditable without any client
content entering fleet core.

An admin does not have to be a member of the project: like `transfer` and
`members`, the route is dispatched ahead of the membership gate and checks
who is asking itself. The owner always exports their own project, personal
or shared. The admin arm covers **team-shared projects only** (a `team_id`
set, the same test membership and transfer use): it exists for a team's work
whose owner has left, while a personal project is its owner's alone and goes
with the account ([`TEAM-SHARING.md`](TEAM-SHARING.md)). Everyone else (a
plain member, someone outside the team, an admin asking for another user's
personal project, an id that names no project) gets the gate's own `404`.

For an admin it is API-only: the **Export first** links sit in the owner's
delete confirms, and **Settings → Admin → Users**, where an admin transfers a
departed owner's projects, offers no export; an admin opens
`GET /api/projects/{id}/export` with their signed-in session. No CLI verb
calls it. fleet writes no log line or record of who took an export: "audit"
here means the document it returns. With tracing turned on
(`FLEET_OTEL_ENDPOINT` set; off by default), the request's server span
carries its method, path (which names the project id), status and request
id, not the user.

## Retention

Filing a chat into a project is a **keep** state: project conversations are
exempt from the TTL sweep, the unpinned-cap eviction, auto-archive, **and** the
bulk "Delete all unpinned" / label-filtered bulk delete. (The bulk paths were
the gap — they deleted filed chats, which made the UI's "chats in a project
don't expire" false; fixed with `project_id IS NULL`, covered by
`internal/store/team_sharing_test.go:TestBulkDeleteSkipsProjectChats`.)
Deleting a project detaches its chats, which drops them back into Temporary —
so the delete confirm says so, and quotes the counts (`GET /projects/{id}/impact`,
owner or admin like the export; a plain member gets `404`).

## Honest scope (deferred)

- Folder UI is unchanged — per-project scheduled tasks/triggers/eval-set/skill
  bindings, and model policy (allowed models / max cost /
  eval-gate-before-model-change) are follow-ons.
- No per-project RBAC beyond the team trust-group (no roles inside a project),
  and no invitations: adding someone to an existing team is an admin action
  (ADR-0047), not a request the invitee can send or accept.
- Project deletion detaches conversations (history belongs to its users) and
  deletes shared memories (they are project state).
- No campaign lifecycle (archive/complete), and no automatic proposal of team
  learnings from repeated corrections — the #516 task feedback loop that
  might have fed it was removed by ADR-0111. See
  [`TEAM-SHARING.md`](TEAM-SHARING.md) "Honest scope".
