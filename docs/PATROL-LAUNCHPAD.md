# Patrol Launchpad

The Patrol Launchpad is a guided wizard that takes a person from nothing set
up to an assistant on patrol over their tools: connected tools, saved
non-negotiables, a chosen watch list and rhythm, and a first check already
running. It opens from **New patrol** in the sidebar's **+** menu, from the
Patrols page, or from `?launchpad=1` on any page (see "Where the wizard opens
from" below).

**The rail names the ways of working.** Its top items are **Patrols** and
**Background tasks**; there is no Chat row, because the pen starts a chat
([SIDEBAR.md](SIDEBAR.md)). Patrols and background tasks both run on a
schedule and the names alone would blur, so on the collapsed rail each item's
tooltip adds a line (`RailNav.tsx`): **Patrols** *— chats that check in on a
schedule* and **Background tasks** *· Runs without a chat* (or how many are
running, while any are). The expanded rail shows the names without those
lines, and Background tasks' running count beside its name while any are
running.
"Background tasks" replaced "Operations Center" everywhere a user sees it — the
rail, the page header, the guide title and text, approval-card and tool text the
assistant relays, the owner-digest email (since removed, ADR-0111), the README,
the default bundle's README and the installer's prompts
(`scripts/bootstrap.sh`); the guides note the old name once. URLs (`/orchestrator`, `/help/operations-center`), code
identifiers and comments, and the operator-only `fleet admin` CLI keep the old
name. The user guides moved
from the rail into the account menu, beside Settings.

**Patrols live in Chat; the Patrols page is their index.** The sidebar's
**Patrols** item opens `/patrols` ([SIDEBAR.md](SIDEBAR.md), "Patrols is a
page"), which reads `GET /api/patrols`: the caller's active and paused
recurring patrols across their own non-deleted chats, each with its chat
title (`store.ListUserPatrols`, capped at 100, served by the partial index
`idx_chat_schedules_user_patrols` from migration 096, which
`TestListUserPatrols_UsesItsIndex` pins), then the patrols shared with them
(`store.ListSharedPatrols`). Before the November 2026 sidebar redesign the
item opened a dropdown of the same list; the page replaced it.

**Where the wizard opens from** (`patrolWizard.tsx`). Any part of the page
can ask for it (`openPatrolWizard`), and one host per page mounts it (the
sidebar frame, `NavRail`), so there is one wizard however it was asked for:
the sidebar's **+** menu (**New patrol**), the Patrols page (**Use guided
setup** on its form, **Set up your first patrol** when there are none), and
the one-shot `?launchpad=1` link the guides use, which is taken back out of
the address bar so a reload does not reopen it. Closing the wizard returns
the focus to what opened it; on a phone that control is in the drawer the
wizard closed, so the focus goes to the visible **Open sidebar** button
instead. Closing it also reads the patrols again, so the Patrols page and
the sidebar's row marks follow a patrol it just launched. The wizard says
where a patrol lives (in Chat, under its name, with the Patrol bar above the composer) on
its Plan and Launch steps and on the success screen. It is portalled to
`document.body` (the phone drawer is a transformed element) and opens on the
sidebar's dialog layer. The pulsing "new" dot the old sidebar item carried
was dropped with the dropdown.

User-facing description: the Chat guide's "Patrol Launchpad" section
(`internal/clientconfig/builtin_skills/fleet-guide/chat.md`).

## What shipped

**Seven steps** (`web/src/app/launchpad/PatrolLaunchpad.tsx`):

| Step | What it does | API |
|---|---|---|
| Why | The preamble: an "expanding mind" ladder (chat → scheduled reports → patrols that analyze and decide → acting on your behalf). Each rung shows its corresponding panel from the Expanding Brain meme (`MindArt.tsx`, backed by `web/src/app/launchpad/assets/mind-1.webp` … `mind-4.webp`) alongside a punchy one-line quote of what you say to Fleet at that rung, followed by the trust path: start at Suggest & ask, turn on ⚡ Auto-approve in the Patrol bar later. The Watch step and the success screen repeat that nudge. | — |
| Plan | Lists the steps ahead (`planSteps`, derived from `STEPS`), numbered as the step counter numbers them, under a heading that counts them ("5 more steps" on "Step 2 of 7"); no time estimate. Shows how many tools are ready and memories saved; the built-in image tool, which every install has, is not counted (`connectedTool`), and while it is the only one the Tools step says that no tools are connected yet. | `GET /api/mcp-servers`, `GET /api/memories` |
| Tools | Lists usable connectors (pre-ticked = on by default for a new chat; always-on rows shown locked), connectors that need setup with a **Set up** link, and **Connect another tool**. Both links open Settings → Connections in a new tab; the list refetches on window focus. | `GET /api/mcp-servers` |
| Ground rules | **Who's on watch**: workspace personas and the person's own (`GET /api/personas`). **Non-negotiables**: each is saved immediately as a memory of kind `constraint`, then pinned. | `POST /api/memories`, `PATCH /api/memories/{id}` |
| Watch list | Seven goal cards (`PATROL_GOALS` in `launchpadModel.ts`), free text, and the autonomy mode: report / suggest (default) / act / autonomous (gated behind `AutonomousRiskModal`). | - |
| Schedule | Six presets (weekday mornings by default) or the shared `PatrolSchedulePicker`; browser time zone by default. | - |
| Launch | Summary, editable name and instructions (a template draft from the answers), optional **Draft it with AI**, then **Launch patrol**. | see below |

**Launch** uses the same endpoints Settings -> Personas' "Start patrol"
uses, in order: `POST /api/conversations` (title, model, persona if chosen) ->
`POST /api/conversations/{id}/mcp-servers` (`enabled_optional` = the ticked
optional, usable connectors; always-on rows are never sent) ->
`POST /api/conversations/{id}/schedules` (title, prompt, cron, time zone, and
always `approval_mode`: `manual` for report and suggest, `auto` for act,
`autonomous` for autonomous, with `auto_approve` true for the last two) ->
`POST .../schedules/{id}/run-now`. A failed
run-now leaves the patrol armed. Every patrol rule (five-minute floor,
ownership, auto-approve semantics, retention exemption) stays the server's.

**Draft it with AI** — `POST /api/patrol-draft` (`internal/httpapi/patrol_draft.go`)
calls `agent.Manager.SuggestPatrolDraft` (`internal/agent/patrol_draft.go`): a
short-lived, structured-output, host-side model call with a 45-second timeout
on `RecurringTaskModel` (`FLEET_RECURRING_TASK_MODEL`; a patrol is a recurring
task run in a chat), metered as the `patrol_draft` aux-usage log line. Input is
the wizard's answers (goals, notes, the ticked connectors' names and
descriptions, cadence in words, mode, persona) plus the person's memories,
which the server reads itself and renders as a patrol turn receives them
(`memoryContents`: active and unexpired only, at most 50, chosen for what the
patrol watches, each with its kind and validity window). Each memory's content is shortened to 400 characters
before that annotation is added, so a long memory keeps it. If the memories
cannot be read the request fails (503) rather than drafting without them. The
wizard holds **Draft it with AI** back the same way while the memories or the
connector catalog are unknown (a failed load says so beside the button, with
**Try again**), so a draft is never told "no tools" for a list it could not
read. A reply that is not JSON reads as a failed draft. The
body is capped at 64 KiB and each list is bounded. It returns
`{title, prompt, summary}` and persists nothing. A failed draft leaves the
template draft in place and says why once, in the person's language: a 502
(the model failed) in the wizard's own words, any other refusal as the
server's reason (translated, `backend-messages.json`), and no answer at all as
a connection problem.

The template draft (`draftPrompt` in `launchpadModel.ts`) is written in the
person's language, headings included, and in their voice ("check … and tell
me"), as their own notes are; nothing parses it. The plan, the template and
the success screen give the schedule in words (`cadenceSummary`,
`cadenceInSentence`) and name its zone only where the shared rule does
(`shared/lib/cadenceZone.ts`): a time of day names it, an interval does not.

**Launch is careful about partial outcomes.** The dialog cannot be dismissed
while launch requests are in flight. If a step fails after the chat was
created, **Back to the plan** (or closing the dialog) cancels any schedule it
armed and deletes that chat, so a retry never leaves an orphan (or an armed
patrol) behind. Each undo step counts only when the server confirms it (or
says the thing is already gone). If one fails, the dialog stays open on an
error saying what is left, keeps it, and tries again on the next Back or
close; **Open the chat** stays available.
**Open the chat** settles the launch the other way: it hands the chat over
as it is, with any patrol the launch armed still on (the chat's Patrol bar
shows it and pauses it), and nothing rolls that chat back afterwards: not
Back, not a close, not the recovery screen after a reload. Keeping the patrol
matches the error copy, which sends the person to the chat's patrol controls, and
matches a chat taken any other way. A patrol can be armed at that point in
three cases: a reload landed while the first check was being started (the
launch had in fact gone through); a rollback could not cancel it; or the arm
request got no usable answer (none at all, or a 5xx, which can come after
the patrol was armed), or a reload landed between the server arming it and
the wizard storing its ID.
**A rollback cancels the launch's own patrol, and no other.** It reads the
chat's live patrols and timers (`GET /api/conversations/{id}/schedules`:
the chat read lists them too, but answers an empty list when it cannot read
them, which would pass for none) and picks out the launch's. Once the
launch has the patrol's ID, the ID alone decides, whatever the person has
since made of that patrol. Without it, what the launch asked for decides: the
launch keeps the arm request's name, instructions, cadence and zone (`armed`
in the saved launch) from just before the request goes out, as the server
will store and list them (`patrolAsStored` in `patrolScheduleRules.ts`:
trimmed, and the cadence without a leading `CRON_TZ=`/`TZ=` prefix, which
the server takes off; the patrol contract test pins this against
`validateAndComputeNextCron`), so a patrol armed while its ID never reached
the wizard (the last case above) is still found and cancelled before the chat
is deleted. A refusal (a 4xx) armed nothing, and drops them. Without the ID,
a patrol counts as the launch's only while it is still exactly what was
sent. Anything else live in the chat is the person's: a patrol or timer they
set by hand (the chat's patrol form and the Patrols page write no message),
the launch's patrol once they edited it or changed it into a timer while its
ID was unknown, or a second patrol identical to it. Then the chat is kept, as
below. The arm request sends `allow_multiple`: the chat is new, so a patrol
set in it from another tab before the request lands is added to, not
changed in place into the launch's. Before this, the patrol of
the last case was left armed: on a deployment that soft-deletes chats it
stayed armed in the deleted chat until it next fired (the scheduler then
cancels it as gone), and stayed on if an administrator restored the chat
first. Where deletes are hard (the default), the delete drops the chat's
schedules anyway, but it also dropped a patrol the person had set there by
hand. Content, not time, tells them apart: a schedule's `created_at` is the
server's clock and the launch's moments are the browser's, there is no
server time for the moment the launch lost track of its request, and a
patrol the person sets in the chat lands on the launch's own row when it is
created without `allow_multiple` (the server updates the chat's patrol in
place), keeping that row's `created_at` while its name and instructions
change. Limits: while the launch's own outcome is unknown, a patrol the person
set by hand with the very same name, instructions, cadence and zone, as the
only one in the chat, is taken for the launch's. The schedules read is the
person's own (`ListChatSchedules` lists the caller's schedules only), so in
a chat shared through Multiplayer a patrol a teammate set there is not seen:
the chat counts as unused, and the delete removes it with the teammate's
patrol (a hard delete drops it; a soft delete leaves it armed until it next
fires). The chat is a new one only seconds or minutes old, which makes this
unlikely, but nothing stops it.
A rollback also never removes a chat the person has used. Before it cancels
or deletes anything it reads the chat (`GET /api/conversations/{id}?limit=1`)
and its schedules. The launch writes no message before its schedule is armed,
so a message means the person has used the chat (from the Chat list or
another tab while the launch sat unsettled) or the patrol's first check ran;
and the launch arms one patrol, so any other patrol or timer was set by
hand. The chat is then kept as it is, every patrol in it too, and the error
screen says so: that the chat has messages in it now, or a patrol or timer
the person set or changed themselves. That includes the launch's own patrol,
on purpose: a message may be that patrol's first check (a reload during the
first-run request, or a tab duplicated mid-launch whose original went on to
finish), where cancelling it would undo a launch that worked. When the
launch's own patrol is still on, the screen says so and points to the
Patrol bar to pause it; a patrol the person set is theirs to keep running,
and the screen never tells them to pause it. When the chat cannot be read
and the launch may have armed its patrol (it has the ID or `armed`), the
screen says the patrol could not be stopped, not only that the chat could
not be removed. A chat that cannot be read, or
whose schedules cannot, is not removed; the next Back or close reads it
again. One rollback
runs at a time: while it waits on the server, **Back to the plan**, **Open
the chat** and closing do nothing (the buttons show as disabled but keep the
focus), so a second rollback cannot race the first and the chat is never
handed over while it is being deleted.
A create whose reply is lost (the request failed in transit, or the reply
could not be read) may still have made the chat, so every launch sends its
create with a fresh idempotency key (`client_request_id` on
`POST /api/conversations`). The key decides the new conversation's ID
(`store.ConversationIDForCreateKey`, a name-based UUID of the user and key),
so a retry lands on the same primary key. The server answers a known key
with the chat it made, and the chat and its key are bound by the one
INSERT, so no crash can separate them. A concurrent duplicate gets the first
one's chat. Where deletes are soft, a key whose chat has since been deleted
is refused (409); where they are hard (the default), the ID is free again
and the key would make a new chat. A new launch always uses a new key.

Known limits, both needing a lost request plus an unlucky overlap. A create
request that arrives *after* the wizard has settled and rolled back its chat
(on a hard-delete deployment) makes the chat again; nothing then rolls it
back, and it shows in Chat to delete by hand. A retry that lands while the
first create is still initializing the chat (its default connectors, say)
returns the chat early, so a later default write can overwrite the tools the
wizard then sets. Closing these needs a consumed-key tombstone and a
create-completion state; they were left out as out of proportion to the
risk. The wizard retries a lost create once at
once with the same key. If that also gets no answer, the dialog stays open
saying so, and Back or close sends it again to learn the chat's ID and roll
it back. Nothing is matched by title.

What a launch has created (a chat, a schedule, or a create whose outcome is
unknown) is also kept in session storage until it is settled. A reload at
the error screen therefore brings the wizard back to it ("Your last launch
didn't finish"), with the step the launch stopped at marked as failed (the
step is kept with the item; an item saved without one marks **Switching on
your tools**, or **Opening the patrol chat** for an unconfirmed create), and
Back or close cleans up as before, using the same key; **Open the chat**
hands the chat over there too.

The message check has limits of its own. It and the delete are separate
requests, so a message sent (or a patrol set) from another tab in the moment
between them is not seen, and a chat used without a message or a schedule
(renamed or pinned, say) still counts as untouched. A server-side conditional
delete (refuse when the chat has messages) would close the first gap; the
second would need the server to record that a person changed the chat.
Neither was built. A tab duplicated mid-launch (the browser copies session
storage into the copy) carries the saved launch too; if the original tab's
launch then finishes, or hands its chat over, the copy can still roll that
chat back, the launch's patrol with it, while no message has landed in it.
Closing that needs a record of settled launches shared across tabs; not
built.

A non-negotiable is never saved twice: identical text (ignoring case) is
refused before any request, and a save whose reply was lost is looked for in
the memories before a retry is invited. If the
connector catalog never loaded, launch leaves the connector set the server
seeded at creation instead of replacing it with an empty one, and the Plan,
Tools and Launch steps say the tools could not be checked (with **Try again**
on Tools) instead of showing none; the Watch step's cards name no tool they
use or need until the list is read. A refused first
run (a full queue, say) is reported on the success screen — the patrol is
armed and runs at its next time — rather than claimed as running. A first-run
request that got no answer at all is reported as unconfirmed, and the copy
says to check the chat before pressing **Run now**, so a lost response never
invites a duplicate run. A
non-negotiable that saved but could not be pinned says so.

**Read-only viewers** (`GET /api/me` role `viewer`, newly routed through the
browser gateway) are moved back to the preamble, even with progress saved on
a later step, and see only it with a note that they cannot save
memories or start a patrol; every write the wizard makes is refused for that
role server-side anyway (`rejectViewerWrites`).

**Memories shown in the wizard** are the active, accepted ones only:
retired memories and unaccepted proposals (`source = "proposed"`) are listed by
`GET /api/memories` but never injected into a turn, so they are filtered out.

**Edits**: the patrol name and the instructions are tracked separately, so
renaming the patrol keeps the instructions following the plan. Custom (or
AI-drafted) instructions stay as written; if the plan changes afterwards the
review step says they may no longer match and offers **Rewrite from the plan**.

**State**: answers live in `sessionStorage` until launch, under a key scoped to
the signed-in account (`fleet.launchpad.v1:<email>`), so closing the dialog or
reloading keeps progress in that tab and a different account signing in on
the same tab never sees or launches them. Session storage is per tab, so a
new tab starts the wizard over.
`localStorage` remembers only that a patrol was launched
(`fleet.launchpad.launched`), which changes the Plan step's kicker from
"Here's the plan" to "Another patrol". The `fleet.launchpad.seen` flag went
with the pulsing dot it hid.

## Deliberately not done

- **No server-side onboarding state.** Whether someone "finished" onboarding is
  not recorded anywhere but their browser; the button stays available because
  the wizard is just as useful for a second patrol.
- **No automatic pop-up.** The wizard opens only on a click or `?launchpad=1`;
  first-time discovery is the Patrols page, which offers **Set up your first
  patrol** while a person has none, and **New patrol** in the **+** menu.
- **Goal ↔ connector matching is a keyword hint** over the connector's name,
  label, description and category. It never gates a choice: a goal with no
  matching connector can still be picked, and both the template and the AI
  draft tell the assistant to report what it needs.
- **Connector setup is not embedded.** Credentials and OAuth stay on Settings →
  Connections, opened in a new tab.
- **Persona creation is not in the wizard** — it links to Settings → Personas.
- **The wizard does not edit a patrol after launch.** Its schedule and
  instructions are changed with **Edit schedule & task** on the Patrols page
  (its creator only; [SIDEBAR.md](SIDEBAR.md), "Patrols is a page"), by asking
  in the chat (`chat_patrol update`), or it is paused from the Patrol bar or
  removed in Patrols & timers.

## Tests

- `web/src/app/launchpad/launchpadModel.test.ts` — matching, selection,
  template draft, presets.
- `web/src/app/launchpad/PatrolLaunchpad.test.tsx` — the full walk, the launch
  call order and bodies, AI draft success and failure, progress persistence,
  a failed launch.
- `web/src/app/launchpad/patrolWizard.test.tsx` — opening it from anywhere on the page, the focus hand-back, the re-read of the patrols on close, and the deep link.
- `web/src/app/patrols/PatrolsView.test.tsx` — the Patrols page: the list, a row's detail, the controls, the empty and failed states, and starting a patrol in a new or an existing chat.
- `web/e2e/mocked/patrol-launchpad.spec.ts` — the walk through the real
  gateway and bundle, the deep link, and axe on every step in both schemes.
- `internal/httpapi/patrol_draft_test.go`, `internal/agent/patrol_draft_test.go`
  — the endpoint's refusals and body cap, the schema, output normalization and
  prompt rendering.
