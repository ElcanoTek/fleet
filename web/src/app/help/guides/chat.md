# Chat

Chat is the working surface of the platform: the place you ask questions of your
data, analyze it with the assistant, build reports, and review the results. This
guide covers the screen and its controls, how to get answers you can rely on,
what the assistant can reach and what it will ask you before acting, and how the
work you want repeated moves from a conversation into the prompt library and
onto a schedule.

## 1. What Chat is

### Terminal chat

On the server, `fleet chat` opens terminal chat. It signs in with your own
API key, which an admin creates with `fleet sched apikey create <name> --type
user --user you@example.com`; save it to `~/.config/fleet/api-key`. New
threads use the workspace default model by default; `--model` or `/model` selects
another model. `--message "..."` and `--no-tui` support scripts and piped input.
One-shot stdout is buffered until the turn ends so it contains the final reply
instead of superseded drafts; progress and approval notices go to stderr.
One-shot mode prints the conversation ID to stderr; `--conversation <id>` resumes
its model context and loads pending approvals in interactive mode.
Accepting a model suggestion changes only that conversation. `/new` returns to
the workspace default unless you selected an explicit `--model` or `/model`
override; resuming another thread keeps its stored model unless that explicit
override is set.
After accepting a suggestion, messages use that conversation's stored model,
including later changes made by another client; `/model` sets a new explicit
override.
Model suggestions show the target frozen when the card was created. Older cards
without a frozen target must be dismissed before requesting a new suggestion.
A new terminal thread (including `/new`) starts with the same optional
connectors a new web chat would: the ones you have on by default under
Settings → Connections. `--connector NAME` (repeatable) replaces that set for
the new thread, for example `--connector email --connector lens`; an unknown or
unavailable name is refused before anything is sent. `--connector` does not
change an existing thread: use the web Tools picker (or ask the assistant in chat
to enable a bundled optional MCP connector for that conversation).

Routine server updates, restarts, and stops (`fleet update`, `fleet restart`, `fleet stop`) refuse by default while a chat turn, approved action, or scheduled task is in flight, and quiesce new work admission while draining when `--wait` is used (`--wait-timeout` sets the limit, 90 minutes by default; `--force` bypasses the check). If the server restarts during an approved action, its outcome is shown as unknown;
verify the external result before trying another action.

The terminal shows staged actions and a pending count. `/approvals` displays
complete frozen execution arguments, one-line summaries, and deadlines;
`/approve` and `/deny` decide the oldest card,
or take a full approval ID. `/edit {"name":"...","prompt":"...","cron":"..."}`
changes the oldest scheduled-task card locally before approval. Omitted fields
stay unchanged. `cron` can only be changed on a recurring card — not added to a
one-time task, and not cleared (that would make the task run immediately). The
server validates edits when you approve. After an edit, the card's one-line
summary is re-rendered from the edited values, so the name, prompt and cron you
see described are the ones that will be submitted — including the approximate
runs-per-month hint, which is recomputed for the edited cron rather than left
describing the old schedule. A schedule that fires more than about a thousand
times a month is shown as a floor (`≥1000 runs/month`), because the count stops
there. An edited cron the terminal cannot parse shows no hint at all rather than
a guess.
Every staged tool automatically shows its complete frozen execution arguments as
escaped JSON; the one-line summary is not the review record. An email card is the
exception: a long body is shortened (recipients, subject and attachments are
not), and `/approvals full` prints the oldest card's complete arguments, or
`/approvals full <id>` another card's. Read them there, or on the web, before
you approve. If the server does
not provide a complete snapshot (or the arguments exceed the 1 MiB review cap),
the terminal refuses to approve. Control characters in reviews, results, and
errors are escaped so they cannot drive the terminal.
Approval-result stdout redirected to a pipe or file preserves the raw result for
automation; direct terminal output remains escaped.

Add `session` to a decision to apply it to future calls of that tool in the same
conversation, or `pattern arg=glob` to restrict that policy to matching arguments.
Patterns use original string argument names, such as `name`, `cron`, or
`to_email` (not the summary label `to`). For executable tools, argument
names match in any letter case, and when a call gives the same argument more
than once, a deny applies if any of its values matches and an approval only if
all of them do. On a scheduled-task or other handler-only card, a pattern
matches a name only as the call writes it, and never one the call gives more
than once, so that pattern leaves the card for you to decide. For the built-in
browser tools, an `action=` pattern also matches the action's usual name, and another name for
the same action in a pattern stands for it (for `playwright_browser`,
`action=start_session` also covers `live`). Spaces are allowed in globs, and a
matching deny takes precedence over approvals. In a deny, `*` and `?` also
match `/`, so `command=rm *` covers `rm -rf /tmp/x`; in an approval they stop at
`/`, so `command=ls *` covers `ls -la` but not `ls /tmp`. `/approvals` shows
the available handler-only pattern arguments; this requires a server that
supplies them.

Some actions need their own decision every time: a tool your administrator
listed that way, or, in an Autonomous conversation, scheduling a task or
changing your tasks. On those cards `/approvals` offers only `/approve <id>`
and `/deny <id>`, `session` and `pattern` are refused and the card stays
waiting, and a `session` or `pattern` decision you made on an earlier card
never settles them for you. This follows the conversation's mode at the time
you decide, so a card that was waiting when the chat was switched to
Autonomous needs its own decision too.
Executable-tool policies reset on server restart. Scheduled-task and other
handler-only card policies last for this terminal session and still resolve each
card through the server's approval endpoint. `/resume <id>` switches conversation and
loads its cards; `/approvals reload` refreshes cards. Expired cards are removed,
and failed network requests retain the card for retry. One-shot callers use
`--conversation <id> --approve <approval-id>` or `--deny`. A rejected or failed
action returns a nonzero exit code rather than claiming success.

Chat is the conversation with the assistant: you ask, it works, you read the
result and steer. Most of what runs on your deployment took shape here first, in
a conversation someone could watch and correct before it was trusted to run on
its own.

Recurring work usually follows one loop. A conversation produces something worth
keeping. That conversation becomes a saved prompt in the prompt library. The
prompt becomes a scheduled task. The task runs on its own and emails the result
to whoever should see it. This guide covers the first two steps in depth; the
**Background tasks guide** covers the rest.

> conversation → saved prompt → scheduled task → your inbox
> *(this guide covers the first two)*

The two surfaces divide the work simply. Chat is **hands on**: you are in the
conversation, asking, reading, and redirecting as it goes, and that is where a
report gets shaped until it comes back right. Background tasks are **hands
off**: the same conversation, once it is right, runs there on a schedule and
delivers itself, and you only look in when something needs you. The skills are
the same in both places; only your role changes.

Quick-start cards in a new chat can collect a few inputs before starting work.
Text fields keep spaces as you type; larger text boxes accept several lines.
The prompt preview preserves those line breaks so you can check what will be
sent before pressing the card's run button.

### Patrol Launchpad: your first patrol, step by step

The quickest way to put the assistant on patrol is the **Patrol Launchpad**, a
guided wizard that takes you from nothing set up to a running patrol. Open it
with **New patrol** in the **+** menu at the top of the sidebar, on any page
(the **+** stays in the collapsed sidebar; on a phone, open the sidebar
first). The [Patrols page](#the-patrols-page) opens it too: **Set up your
first patrol** when you have no patrols yet, and **Use guided setup** in its
**New patrol** form once you do. Patrols themselves live in Chat — each one is
a chat that wakes on its schedule — and the Patrols page is where you see
them all together.
The Launchpad starts with **Why patrol?** (step 1), a four-rung Expanding Brain ladder from
chatting, to scheduled reports, to patrols that analyze and decide, to letting
the assistant act on your behalf, plus the trust path:
start at **Suggest & ask** and turn on **⚡ Auto-approve** in the Patrol bar once
you trust its calls. **Show me the plan** opens step 2, which lists the steps
still ahead, numbered as the Launchpad counts its steps:

3. **Hook up your tools.** Every connector you can use is listed; the ones on
   by default for a new chat start ticked, and you tick or untick the rest for
   this patrol. A connector that still needs credentials shows **Set up**, and
   **Connect another tool** opens **Settings → Connections** — both in a new
   tab, and the list refreshes when you come back. With nothing connected yet,
   the step says so; you can still go on, and the patrol has only the
   assistant's built-in tools until you connect one.
4. **Set your ground rules.** Pick **Who's on watch** (the workspace default
   persona unless you choose another, including your own personas), and save
   your **non-negotiables** — tap a suggestion or write your own and press
   **Save**. Each one is saved straight away as a pinned memory, so the
   assistant reads it in every chat, patrols included; edit or delete it later
   in **Settings → Memories**.
5. **Pick what to watch.** Choose any of **Catch misconfigured deals**,
   **Alert when spend drops off**, **Make sure reports get delivered**,
   **Triage my inbox**, **Suggest optimizations**, **Prep me for my day** and
   **Watch my data for anomalies**, and add anything else in your own words.
   Each card shows which of your ticked tools fit it (**Uses …**) or what kind
   of connector it would need. Then choose how hands-on it is: **Just report**
   (never changes anything), **Suggest & ask** (stages approval cards for you;
   the default), **Act for me** (turns the chat's **⚡ Auto-approve** on and
   lists everything it did), or **Autonomous** (executes live platform actions
   with receipt cards after you accept the Autonomous risk prompt, while
   external messages, calendar invites, schedule changes, destructive storage
   or permission changes, `git push`, and deployment-blocked actions still
   ask). A note under the choice suggests starting at
   **Suggest & ask** and stepping up later.
6. **Choose a rhythm.** **Weekday mornings** (8:00, Monday–Friday; the
   default), **Twice a workday**, **Every 2 hours**, **Every hour**, **Every
   morning** or **Monday kickoff**, or **Custom schedule** for the full
   schedule builder and time zone (your browser's zone by default).
7. **Launch.** Review the plan, the patrol's name and **What it does each
   run** — the instructions the assistant receives every time the patrol
   wakes, pre-written from your answers. **Draft it with AI** asks the
   assistant to write them for you instead; if it cannot, your draft stays.
   Edit anything, then press **Launch patrol**.

Launching creates a new chat with your chosen persona and tools, attaches the
patrol, and runs the first check straight away; **Watch it work** opens that
chat; unless you chose **Act for me** or **Autonomous**, the success screen also suggests
turning on **⚡ Auto-approve** once its calls keep being right. From then on it
is an ordinary in-chat patrol (below): pause it from the Patrol bar, change
or stop it in **Patrols & timers** (**More options** (`•••`) → **Patrol &
schedule** in the composer) or on the Patrols page, or ask in the chat to
change it. Nothing is created until you press **Launch patrol** — except the
non-negotiables you saved, which are memories as soon as you press **Save**.
Close the Launchpad at any point with the **×** at its top right or `Esc`,
except while **Draft it with AI** is writing (up to about 45 seconds) or
during the few seconds of launching. The first page also has **Maybe later**,
which closes it too; on the pages after it, **Back** takes its place and goes
back a page. Your answers stay in that browser tab until you launch, even if
you close the Launchpad or reload the page; a new tab starts over. A
non-negotiable you have typed but not saved stays while you move between
pages, until you close the Launchpad. A read-only account sees the
**Why patrol?** page with a note that it cannot save memories or start a
patrol, and a **Got it** button instead of the rest of the wizard.

If a launch stops partway, the Launchpad shows which step failed.
**Back to the plan**, or closing the Launchpad, removes what the launch had
already set up (the new chat, and its patrol if one was armed) so you can try
again. **Open the chat** keeps the chat instead: once you have opened it, it is
yours as it is, with anything the launch had already set up in it, and the
Launchpad never removes it. Nor does it remove a chat you have used in the
meantime, for example from your Chat list: one you have written in, or one
where you have set a patrol or timer yourself. It keeps that chat as it is,
patrols included, and says so. If the page reloads before you choose, the
Launchpad brings that screen back the next time you open it in the same tab.

### The Patrols page

**Patrols**, by default the first item in the sidebar on every page, opens a
page that lists every recurring patrol you have set up, across all your chats, and under
**Shared with you** the patrols your teammates run in chats they have shared
with you. Search finds a patrol by its name, its chat or its owner. One-shot
timers are not listed here; they stay in their chat's **Patrols & timers**.

Each row shows the patrol's name, its schedule, how many times it has run, its
chat's approval mode and the chat it lives in, with the time until its next
run at the right (or **paused**). A schedule that runs at a set time of day
names the time zone it runs in, for example **Daily 10:00 · Europe/Prague**. On a patrol of your own the row also has
**Run now** and a pause or resume button. Every row ends with **Open chat**,
which goes straight to the patrol's chat without opening the row, on your own
patrols and on a teammate's alike.

The dot at the left says how the patrol is doing: green after a run that went
well, red when the last run failed, amber when it finished with a problem, grey
before there is a result, and a ring when you paused it. Red and amber come
with the reason under the name (see
[When a patrol goes wrong](#when-a-patrol-goes-wrong)).

Click a row to open it:

- **Approval mode** changes how much the patrol may do without asking. It is
  the chat's setting, so it applies to every patrol in that chat, and choosing
  **Autonomous** asks you to confirm first.
- **Recent runs** lists the patrol's latest runs: when each fired, whether it
  ran on schedule or because you pressed **Run now**, how it ended (failed and
  why, finished with a problem, stopped by a person, cut off by a restart, or
  still running), and when a run was skipped, why. Runs from before Fleet
  recorded how they ended show a grey dot. It records what happened, not what
  the assistant found; open the chat for that.
- **Each run** shows what the patrol is asked to do every time it wakes;
  **Show full task** expands a long one.
- **Edit schedule & task** changes the schedule, the task and the label, and
  **Remove patrol** stops it for good and takes a second click to confirm. An
  edit you have not saved stays while you open another patrol or search the
  list; closing its own row discards it. What you have not changed in it
  shows the patrol as it is now, so a change made elsewhere meanwhile is
  not undone by your save.

A teammate's patrol is there to read. Its row carries its owner's initial
and, like every row, **Open chat**; opening the row says whose it is and
shows its recent runs. Only the person who set a patrol up can run, pause, change or remove it,
and what it is asked to do each run is shown only to them.

**New patrol**, at the top of the page (only its **+** when the bar is too
narrow for the words), opens a form: say what to check and
do each run, pick a schedule and an approval mode, optionally give it a
label, and press **Start patrol**. Under **Runs in**, **A new chat** makes a
chat for the patrol, named after its label, and **An existing chat** adds the
patrol to one of your chats, beside any patrols it already has (sealed chats
are not offered). If the patrol cannot be started in a new chat, that chat is
removed again, unless the patrol may have started there and that could not be
checked or undone: then the chat is kept, and the page names it so you can
look in its **Patrols & timers**. **Use guided setup** opens the Launchpad instead. With no
patrols yet, the page offers **Set up your first patrol** (the Launchpad) and
**Or write one yourself** (the form).

### In-chat patrols and timers

You can also run a recurring **patrol** or a one-shot **timer** directly inside
a chat conversation, without leaving the thread or promoting it to a separate
background task. Each time a patrol or timer fires, the assistant wakes up
in the same conversation, with its workspace files and enabled connectors.
What it rereads of the chat depends on how long the chat was idle (see
[What a patrol run rereads](#what-a-patrol-run-rereads)).

Start a patrol or timer in either of two ways:

- **Ask in chat:** tell the assistant what to patrol and how often (for example,
  *"patrol my deals every 2 hours and update the dashboard if pacing drops"* or
  *"check back in 30 minutes and verify the backfill"*). The assistant uses the
  `chat_patrol` tool (`create`, `list`, `update`, `pause`, `resume`, `cancel`) to
  attach or adjust the schedule on the current conversation. Setting one up or
  changing its schedule or instructions this way waits for you to approve a
  card (pausing, resuming or stopping it doesn't); once you approve it, the
  Patrol bar (and the clock on the composer toolbar, where it shows) shows the
  change at once. Another tab or device that has the chat open shows it within
  about 30 seconds (see below).
- **Use Patrols & timers in the composer:** open **More options** (`•••`) in
  the composer toolbar and click **Patrol & schedule** (or, once the chat has a
  patrol, click the **clock** on the toolbar; on a phone or a narrow window the
  clock shows only while the Patrol bar is hidden). In a chat with no patrol yet,
  **Patrols & timers** opens straight on the **New patrol or timer** form;
  otherwise press **New patrol or timer** under the list. Describe what to check
  and do each run, pick a schedule under **Repeats** (**Every 1h**, **Every
  2h**, **Every 4h**, **Every 6h**, **Weekdays 9am**, **Daily 9am**, or
  **Custom** to build a recurring schedule by hours, minutes,
  daily/weekday/specific days of the week and time zone — with an **Advanced
  cron** option) or under **Once (timer)** (**In 30m**, **In 2h**, or **Custom**
  in minutes or hours), choose the approval mode, optionally give it a label,
  and press **Start patrol** (or **Set timer**).

Each form that sets a recurring patrol's schedule (the Launchpad's **Custom
schedule**, **Patrols & timers**, the **Patrols** page and the suggested
patrols in **Settings → Personas**) checks it the way the server does, before
anything is created. A patrol runs at most once every 5 minutes; each field of
a cron expression must be in range (minute 0–59, hour 0–23, day of month 1–31,
month 1–12, day of week 0–6, with Sunday as 0); the schedule must fall on a
real date (not February 30); and a custom time zone must be an IANA name such
as America/New_York, spelled exactly that way. When a schedule breaks one of
these, the line under the schedule says which, and **Next**, **Launch
patrol**, **Start patrol**, **Save changes** or **Create persona** stays greyed
out until it is fixed. Editing a patrol checks its schedule only once you
change the schedule, so a saved schedule never holds up an edit to the
patrol's task or label. On a persona's card, **Start patrol** shows the reason
at the top of the page instead of creating the chat. The browser and the
server each keep their own copy of the time zone rules, and the two can
differ, so rarely the server still refuses a schedule the form accepted, or
would have taken one the form refused. If the server refuses a schedule as the
Launchpad arms the patrol, **Back to the plan** removes what the launch set up
and opens **Rhythm**, with the server's reason above the choices, until you
change the schedule.

When a conversation has an active or paused patrol or timer, the **Patrol bar**
appears above the composer showing each one's name, cadence, countdown to the
next run (or **Paused**), and run count, with an **Approval mode** dropdown,
**Run now**, **Pause / Resume**, and a **Hide** button (the down arrow at the
right). **Hide** only folds the bar away; the patrol keeps running. The clock on
the composer toolbar gets a ring (on a phone or a narrow window, the clock
appears then), and a **Patrol bar hidden** note with **Undo**
shows for a few seconds. This browser remembers the choice for that chat. A
hidden bar comes back on its own while an approval card is waiting, with a
**Review** button that takes you to the card (the clock turns amber too).
A cadence that runs at a set time of day names the patrol's time zone, in the
bar and in **Patrols & timers**, for example **Daily at 10:00 · Europe/Prague**:
the time is that zone's, which may not be yours (10:00 in Prague is 04:00 in
New York). The countdown is always from now. An interval such as **Every 2h**
reads the same everywhere and names no zone.
The bar also follows a change made anywhere else, without a reload: in
another tab or on another device, on the **Patrols** page, by an
administrator, or when a timer finishes. While the page is on screen it
catches up within about 30 seconds; a tab that was in the background catches
up as soon as you go back to it. In a Multiplayer chat the bar shows only
your own patrols and timers, not your teammates'.

Three things affect when a patrol or timer runs:

- **Daylight saving time.** A patrol set by clock times keeps to its zone's
  clock when the clock changes. On the night the clocks go forward, a run time
  the clock skips (02:30 in New York, say) does not happen that day; on the
  night they go back, a run time the clock passes twice (01:30) runs twice, an
  hour apart. An interval preset such as **Every 2h** follows the clock too, so
  on each of those nights one gap between runs is 3 hours instead of 2.
- **When the server was down.** A patrol that missed one or more runs while
  the server was down runs once when the server is back, not once for each
  missed run, and then keeps its schedule. A timer that came due meanwhile
  runs once too.
- **Pause and resume.** **Resume** runs a patrol at its next scheduled time;
  the runs it missed while paused are not made up. A timer starts its whole
  delay again when you resume it: a 2-hour timer paused with 30 minutes left
  runs 2 hours after you resume it.

Click the clock (or open **More options** → **Patrol & schedule**, at any
width) to open **Patrols & timers**, which lists every patrol and timer
in the chat with **Run now** and **Pause / Resume**. Expand one to change the
approval mode, read what it does each run, **Edit schedule & task**, or
**Remove patrol** (**Cancel timer** for a timer); removing takes a second click
to confirm, so a patrol is never stopped by one click. An edit you have not
saved stays while you open another patrol or the **New patrol or timer**
form, until you collapse its card or close **Patrols & timers**; what you
have not changed in it, the approval mode included, shows the patrol as it
is now, so a change made elsewhere meanwhile is not undone by your save. **Show bar
above composer** brings a hidden bar back. The approval mode belongs to the chat, so
it applies to every patrol in it, and switching a running patrol to
**Autonomous** from the bar asks you to confirm first.
Choosing **⚡ Auto-approve** (in Patrols & timers, the Patrol bar, or **Approval
mode** under **More options** in the composer) lets session-approvable tool
calls run hands-free while you are away, while **Autonomous** (after you confirm
the Autonomous risk prompt) runs bundle-configured live platform actions, optional
connector activations, and self-addressed owner emails without pausing and
leaves durable receipt cards in the transcript (external emails/chats/invites,
scheduled-task and patrol schedule changes, destructive storage or permission
changes, bundle-blocked actions in `agent_policy.critical_tool_autonomous_blocked`,
and `git push` still ask, and only turns triggered by the conversation owner use
Auto-approve or Autonomous). If the patrol emails the same people each time, you
can [stop being asked about them](#stop-being-asked-about-the-same-recipients) the
first time its card appears.
If a patrol turn does stage an approval card, the card stays open for 24 hours
by default (never less for a patrol, and a conversation or workspace can extend
it up to 7 days) and automatically resumes the patrol turn as soon as you
approve it.
A card that is waiting for you does not hold the patrol: its next scheduled run
goes ahead on time, and so does a timer. The waiting card is not changed by
that. It keeps its own deadline, and you can still approve or decline it
afterwards. The run is told which cards are waiting, and asked to report them
as waiting, not done, and not to request the same action again. In a later
turn, a new request for a tool usually replaces the card already waiting for
that tool (the replaced card says it was superseded). A run is asked to do that
only to bring its own earlier card up to date (today's report in place of
yesterday's), to leave a card you asked for alone, and to say when it replaced
one.
Conversations with an active or paused patrol are exempt from retention sweeps
until the patrol is stopped.

A patrol runs as the chat's persona, so a persona of your own — a digital twin,
say — can keep watch for you: press **Start patrol** on one of its suggested
patrols in **Settings → Personas** (see
[Your own personas and digital twin](#your-own-personas-and-digital-twin)).

### When a patrol goes wrong

A run **fails** when it ends in an error, reaches its time or cost limit, or
cannot start. It finishes **with a problem** when it had to go without a
connector you need to sign in to again. Skipping a run, pressing **Stop**, a
waiting approval card and a server restart are not failures. Neither is waiting
for a free slot when Fleet is busy: the run stays in the queue and starts later.
A run that keeps failing to start is dropped after 15 minutes and has failed.

You are told once, on the first bad run after a good one, not on every run:

- **On the Patrols page and in the Patrol bar**, always: a red or amber dot and
  the reason, with **Sign in again** when a connector needs
  it. **Patrols** in the sidebar shows how many need attention until you look
  at them.
- **As a browser notification**, if you turned those on.
- **By email**, if your deployment sends email. These are in English.

The notification and the email say which patrol and the reason in one short
sentence, never what the run wrote. **Settings → General → Patrol alerts**
turns both off; it is there when your deployment can send either.

After **3 failed runs in a row** Fleet pauses a recurring patrol and tells you
once more. The Patrol bar then says why, beside **Resume** (a hidden bar comes
back for this). When the runs fail for a reason that usually passes, such as
the AI model not answering, Fleet waits until they have failed for 6 hours, so
a short outage does not pause a patrol that runs every few minutes. A failed
**Run now** tells you but does not count towards the pause. Fix the cause,
press **Resume**, and the count starts again. Changing the patrol's task or
schedule, or the chat's model, starts it again too. A timer runs once, so it can tell
you that it failed, but there is nothing to pause.

A run that finishes counts as a good one even when the assistant's answer says
it could not find something, so read what it writes now and then.

### What a patrol run rereads

Rereading a long chat costs the most when the chat has been idle for more than
an hour. So by default a run that starts more than an hour after the last turn
does not reread everything:

- When a run finishes, the next one is more than about an hour away and the chat
  is long enough, the assistant saves notes for that next run: open issues, the
  values to compare against, what was ruled out, and which files matter. The
  platform adds, from its own records, the important actions taken and the
  approval cards settled or still waiting. A line under the reply says **Notes
  saved for the next run**. The next run starts from the patrol's instructions,
  those notes, the recent messages people sent and the last report.
- Without such notes, the run gets the whole chat with large tool results from
  before the previous run shortened. The assistant can read that data again.

You still see the whole chat; nothing is deleted. Notes can leave something out,
so if a run misses a detail from long ago, tell it, or turn this off for that
patrol: open **Patrols & timers**, expand the patrol, press **Edit schedule &
task** and turn on **Reread the whole chat on every run** (or ask the assistant
to do it). Its next run gets the earlier messages back too. That costs more. A patrol that runs every hour or more often is not
affected while it keeps running.

### ACP clients (Zed, Neovim, Emacs, JetBrains, Buzz)

`fleet acp` lets an Agent Client Protocol client talk to fleet. The client
launches it, and each message becomes a normal fleet chat turn as the user named by
`--email` or `FLEET_USER_EMAIL`. The conversation appears in the web chat like
any other. Replies, reasoning and tool steps stream to the client. If a step
needs approval, the reply ends with a link or a `fleet chat --approve` command,
because approvals are settled in fleet, not in the client. Images and audio are
not accepted. JetBrains sends a screenshot you drop into the chat as its file
name only, so the assistant never sees the image, and nothing warns you.

Files you attach in your editor reach fleet as the editor sends them. When it
sends only a link to a file, as JetBrains does for a file you attach and for the
file open in the editor, `fleet acp` asks the editor for the file's text, if the
editor lets agents read files (JetBrains and Emacs agent-shell do), and sends
that with your message. Up to 100 KB of a file, and 300 KB of all the files a
message links to, are sent: a longer file is cut, and one over 1 MB is not sent
at all; either way the assistant is told. In JetBrains this means the file open
in the editor goes to fleet with every message, each time adding its text to the
conversation, so close a file holding secrets before you chat.

If your operator has added fleet to your Buzz workspace, you @mention it
there. By default only the person who set it up, and their own agents, can
instruct it; your operator can let others too. Its reply comes once its turn
ends, in the thread of your message,
and @mentions you: nothing appears while it works, and replies are not
streamed or edited. If you send fleet another message while it works, it
answers both in one reply. Files attached in Buzz cannot be read by fleet,
and Buzz's agent instructions and memories do not reach it. The conversation
is also in fleet's web chat, under the user the agent runs as.

MCP servers your editor sends are not used by fleet: the ones you set up and,
unless it is turned off, the one built into JetBrains. fleet's tools and
connectors are the ones your operator set up, and they run on the fleet server.
The first reply in a session says so, naming the servers your editor sent.

When the client opens a session, `fleet acp` checks your user and token with the
fleet server first. A wrong token, an email that is not a fleet user, a
read-only viewer, or an address the server does not admit stops the session
from opening, with an error that says which and how to fix it. A server that
cannot be reached does not: the session opens, and your first message reports
the problem.

A reply ends in the client as soon as its answer is complete. fleet may still
need a few seconds to finish the turn (by default it names a new conversation
after its first reply); a message you send in that time waits, for up to 90
seconds, rather than being queued.

A message sent from the client while an earlier one is still running does not
stop it. It waits, and messages on the same session run one at a time, in the
order the client sent them. A cancel from the client stops the reply running
and the messages sent before the cancel that are still waiting; a message sent
right after the cancel still runs. `fleet acp` waits up to 2 seconds for a
message that is slow to reach it to keep that order, then goes on without it,
so in that rare case a cancel can miss the message sent just before it. Up to
20 can wait behind the one running. A
21st is refused straight away with an error saying the session already has a
prompt running and 20 waiting. It is not sent to fleet, so send it again once
the earlier ones have been answered, or cancel them from the client.

If you close the editor, or stop the agent, while a reply is still running, and
the editor lets the agent shut down (Neovim's CodeCompanion.nvim does), that
turn is stopped in fleet too. Messages from the client still waiting behind it
are dropped: they never reach fleet. A message fleet itself had already queued
(behind a turn started from the web chat, say) still runs. An editor that
force-kills its agent leaves the turn running: stop it from the web chat. Zed
does that when it quits; in Emacs, quitting Emacs stops the turn, but killing
the agent-shell buffer does not.

### What happens when you ask

The assistant does the work rather than describing it. It has a private working
space for each conversation with a shell, a Python runtime, and file tools, so it
can open the data you have given it access to — attached, connected, or shared —
work through it, and hand you the result in whatever form you asked for. Every
step it takes is visible in the transcript as a trail you can expand. Anything
with consequences outside the conversation, such as sending an email or
scheduling a task, stops and asks you first.

That working space is a **sandbox**, and it is not optional: every command, every
line of Python, and every file the assistant reads or writes runs inside it,
isolated from the machine the platform runs on. Credentials for connected systems never
enter it.

If your operator has made the shared workspace itself a git repository, git
commands that write to that repository — commit, stash, switching or creating
branches — fail in the assistant's sandbox with "Read-only file system" (with
some deployment settings the sandbox does not show the repository at all). A
repository the assistant creates in the conversation's own folder works as
usual.

## 2. Reading the screen

Three regions: the rail on the left holds your conversations, the transcript in
the middle holds the work, and the composer at the bottom is where you ask.

### The rail

The rail is one sidebar, and it is the same on every page: Chat, Patrols,
Background tasks, Settings, Guides and Analytics. Wherever you are, one click
on a chat in it takes you back to that chat. Everything between the search
field and your account menu scrolls together, as one list.

At the top are your deployment's logo and name, a gear that opens a short
[Customize](#customizing-your-sidebar) panel, and a button that collapses the
rail to a strip of icons. Under them:

- **Search**, also reachable with `⌘K` or `Ctrl K`, searches everything in
  the rail at once (see **Searching the rail**, below the table).
- The **pen** starts a new chat.
- The **+** opens a menu: **New chat**, **New patrol** (the
  [Patrol Launchpad](#patrol-launchpad-your-first-patrol-step-by-step)),
  **New background task**, **New project** and, where your deployment offers
  it, **New sealed chat** (a chat in Lockdown mode). A sealed chat has no
  network access: the assistant cannot read web pages, use its built-in
  browser or build and probe connectors there, your saved browser connectors
  do not run there, and it downloads only files a connection hands it (a
  Fast.io download link, say). Where your administrator limits network access
  to a list of sites, every chat's web reads, downloads, built-in browser,
  connector probes and live browser sessions, and saved browser connectors
  reach only those sites.

Next come the top items, which stay in view above your lists: **Patrols**
(the [Patrols page](#the-patrols-page)), **Background tasks** (formerly the
Operations Center) and anything you choose to keep there, such as a
dashboard (see [Customizing your sidebar](#customizing-your-sidebar)). Below
them are your lists:

| List | What it holds |
| --- | --- |
| **Pinned** | What you have chosen to keep at hand: your pinned projects and pinned chats, and any teammate's chat you pinned from its menu, in one list. Your own pinned conversations never expire. With two or more entries, **Reorder** in the heading lets you put them in your own order (see [Ordering your chats](#ordering-your-chats)). |
| **Projects** | Workspaces with standing instructions, shared learnings, and their own conversations. A project shared with your team carries a team glyph. The ones you used last come first: a project moves up when you chat in it, and projects with none of your chats are at the end. Eight are listed; **All N projects** shows the rest and **Show fewer** folds them again. Click a project's name to open its page; the arrow at its left (shown when you point at the row, and always on a touch screen) shows or hides the project's chats in the sidebar; `⋮` opens its menu. A pinned project is listed in **Pinned** instead. See [Memory and projects](#7-memory-and-projects). |
| **Chats** | Your other chats and, by default, your teammates' shared chats, in one list, most recently active first, under the date headings **Today**, **Yesterday**, **This week** and **Older**. When the list holds teammates' chats or patrol chats, chips above it narrow it to **All**, **Mine**, **Shared** or **Patrols**; a chip appears only when it would change the list. The menu beside the heading holds **Sort** (**Recent activity**, **Newest first** or **Title A–Z**; an A–Z list has no date headings), **Needs approval** (shows only chats with a pending approval card waiting for your decision; a quick **Needs approval** chip also appears above the list whenever any chat is waiting on you, and each waiting row shows an amber dot), **Filter by label**, **Select chats…** and **Delete temporary chats…**, which deletes all your temporary chats at once after you confirm; the confirmation counts any of them still replying (those whose row shows the pulsing dot), as deleting stops those replies. A chat of yours that is not pinned, in a project, shared or on patrol is temporary: it is deleted after a period without activity (90 days by default). For the last part of that period (14 days by default) its row shows the days it has left, and a line under the heading counts the chats about to be deleted; click it to go to the first. Sending a message in a chat starts its period again. Pin a chat, move it into a project or archive it to keep it. |
| **Team chats** | Conversations shared with you or open in **Multiplayer mode** from teammates. By default they are in **Chats**, among your own, each with its owner's initial; [Customize](#customizing-your-sidebar) can give them a **Team chats** list of their own, or hide them. Each row's `⋮` menu holds **Pin**, **Move to the top** and **Set as start page** (none of them on a read-only **Viewer** account) and **Copy link**. **Pin** moves the chat into your **Pinned** list, for you alone: nothing changes for its owner or for anyone else, and it does not stop the owner's chat from expiring. **Copy link** copies: for a chat shared with your team, the team link, which opens it for anyone on your team; for a chat you were added to in Multiplayer, its chat link, which opens it for the people in it. A Multiplayer chat you take part in also has **Download chat…**. Renaming, filing, archiving and deleting stay with the chat's owner. |
| **Archived** | At the foot of **Chats**, once you have archived a chat, and collapsed by default. Conversations you have put away but not deleted; open it to bring one back. |

**Searching the rail.** Type in the search field and the groups above step aside for one list of
results. Search looks through all of your chats (pinned, temporary, and filed
in a project), your teammates' **Team chats**, your **Projects**, and your
**Archived** chats, whichever lists you have folded or hidden in your sidebar.
Clear the field and the rail returns exactly as you left it.

- Every word you type must appear in the name, in any order; capitals and
  accents do not matter. The matched words are highlighted.
- Results are grouped by where they live — **Chats**, **Team chats**,
  **Projects**, **Archived** — each with a count. A chat in a project shows
  the project's name before its title, and a patrol chat carries its patrol
  mark.
- A teammate's chat is also found by its owner: type a colleague's name to
  see the chats they shared.
- **In messages** lists chats where the words appear in the conversation
  itself, with the matching line beneath. This covers your own chats,
  archived ones included (tagged **Archived**), and the chats shared with
  you: your teammates' chats, marked with their owner's initial. In a shared
  chat it searches what was asked and answered. A deployment can switch
  message search off, in which case this group does not appear.
- If a result comes from a list you have hidden, the group says **Hidden in
  your sidebar** and offers **Show it**, which puts that list back in your
  sidebar (not offered on a read-only **Viewer** account).
- From the field, `↓` moves into the results, `↑` and `↓` move between them,
  `Enter` opens the first one, and `Esc` empties the field.
- When nothing matches, the rail says so and **Clear search** empties the
  field.

A row is its title, with at most one status at its right edge, shown only
when it matters and explained when you hover. The first of these that applies
is the one shown: a pulsing dot while a reply is being written (in Chat only: the sidebar on other pages does not show it); an amber dot when
a card waits for your approval; a check and **Ready**, with the title in bold,
when a reply finished and you have not looked at it yet (opening the chat
clears it, on your other devices too; patrol runs and replies that failed or
that you stopped never set it); the days left
on a temporary chat that is about to be deleted; a pulse line on a **patrol**
chat, with the time until its next check (or **Paused**); a green dot on a
**Multiplayer** chat; a team glyph on a chat
shared with your team; a link on a chat shared by link; a lock on a sealed
chat. A teammate's chat also carries its owner's initial. A chat with a patrol
is kept, not deleted for inactivity. A temporary chat shows nothing until it
is close to being deleted, and labels are not drawn on rows: a chat's labels
are in its tooltip and under **Labels** in its menu, and **Filter by label**
in the Chats menu shows only the chats that carry them. Click a project's
name to open its home (and expand it); the chevron only folds it. A folded
project shows the amber dot or **Ready** for the chats inside it. Hovering a
project shows its menu: **Open project**, **New chat**, **Reorder chats**
(when it holds two or more of your chats), **Move to the top** and **Set as
start page**, and, for the owner, **Pin**, **Rename**, **Share…**, **Project
settings…** and **Delete project**. See [Keeping, shaping, and sharing conversations](#8-keeping-shaping-and-sharing-conversations).

Drag the rail's right edge to make it wider or narrower, and double-click the
edge to go back to the default width. From the keyboard, move the focus to the
edge and press the left and right arrow keys, `Home` and `End` for the
narrowest and widest, or `Enter` for the default. The width is remembered in
this browser. Collapsed, the rail is a strip that keeps the logo, a button to
expand it again, the **+** menu, the top items and your account menu. On a
phone the rail is a drawer, opened with the menu button at the top left of
each page.

Just above your account menu, a dot and a line such as **5 of 8 agents busy**
show how busy this workspace is right now. A workspace runs a fixed number of
agents at once (8 by default), shared by everyone's chats, patrol runs and
background tasks. The dot is green while there is room, amber when a quarter
or less is free, and red when every agent is busy: a message sent then waits
a few seconds for one to finish, and is otherwise turned away with *"the
workspace is at capacity"*. While every agent is busy, a red strip along the
top of the message box says so too, so you see it before you send. Press the
line to see how many agents are on background tasks and how many on chats and
patrols. It updates every 15
seconds while the page is open. In the collapsed strip it is the dot over
**5/8**.

Your account menu at the foot of the rail switches between **Light**, **Dark**,
and **System** appearance and opens **Settings**, **Guides** (these user
guides) and **Context & Connections**; administrators also find **Admin
Settings** and **Analytics** there. Its **Sign out** asks you to
confirm first, because it also signs you out of every app that shares your
sign-in.

A link to a Fleet page (a chat, a new chat with a message already in the
composer, a task) that you open while signed out, or after your session has
expired, takes you to sign in first and then on to where it pointed. That
works for 30 minutes after you open the link, in the same browser. After that,
or in another browser (a sign-in email opened somewhere else, say), you land
on your usual start page. If you open another such link before you sign in,
or a Fleet page once you are signed in, it replaces the earlier one. A link
longer than about 2,000 characters also lands on the start page, except the
link for your team, which still opens its chat without the rest of the link.
A message a link puts in the composer is never sent until you press Send.

If your session expires while a Fleet page is open, a **Session expired**
dialog covers the page until you sign in again. It offers two ways back:

- **Sign in in a new tab** keeps this page as it is. Sign in there with the
  same account, then switch back to this tab: the dialog closes by itself, and
  your unsent message and its attached files are still in the composer, ready
  to send.
- **Sign in again** signs in on this page, which reloads it. When you are back
  in Chat in the same tab, signed in with the same account, the chat you were
  in opens with your unsent message text in the composer. Attached files are
  not kept, so attach them again; other unsaved changes on the page are lost
  too.

**Settings → General → Language** selects the interface language: **English**,
**Español**, **Português**, **Deutsch**, **Français**, **Italiano**,
**हिन्दी**, **বাংলা**, **Українська**, **中文**, **日本語**, **한국어**,
**Русский**, **العربية**, **עברית**, **Polski**, **Nederlands**, or **Türkçe**.
**العربية** and **עברית** use right-to-left (RTL) layout. These guides are in
English only, whatever the interface language. Each guide opens with a
**Prefer to just ask?** note suggesting you ask the assistant in **Chat**,
which looks through the guides for you; in any other language the note, in
that language, also says the guide is in English and that the assistant
answers in your language. Your choice is saved in this browser. Before you
choose, the platform walks your browser's preferred languages and uses the
first supported one, otherwise English. Changing the language reloads the
current page and keeps its path and section; the URL's `lang` parameter also
preserves the choice when browser storage is unavailable. Conversations,
files, prompts you saved, and other content you wrote stay in their original
language.

**Settings → Branding** is there only when the deployment runs in demo mode (off
by default). It puts another brand on this Fleet for everyone, the sign-in page
included: a logo (PNG, SVG, WebP or JPG, up to 1 MB, applied as soon as you
choose it), a **Loading spinner** (**Ring**, **Halo**, **Pulse** or **Orbit**),
colors (a ready-made palette or your own codes), the app name, and the sign-in
title and tagline. **Live preview** shows your changes before you press **Save
branding**. Other people see them when they next load a page. **Reset to
default** removes everything, the logo included. A **Viewer** account can look
but not change anything.

**Settings → General → Browser notifications** turns on alerts in the browser
you are using, even while the tab is in the background. By default you get one
when a task you created finishes, when an action in one of your chats needs your
approval, when a reply that took more than two minutes finishes and you are not
looking at that chat (**✓ Reply finished** and the chat's name; turn it off
under **Long replies**, just below), and, if your account has a usage budget, when new work of yours
starts while your spending is past its soft limit (**⚠ Budget alert**: creating
a task, and with a budget that stops everything also a message, patrol or
scheduled run; it is checked then, not the moment spending crosses the limit),
and once when
[your budget's limit](#when-your-budget-reaches-its-limit) first holds
something you are not watching. You also get one when
[a patrol goes wrong](#when-a-patrol-goes-wrong), and
[Cards that ask for a decision](#6-cards-that-ask-for-a-decision) describes the
others. The browser asks for permission the first time. An alert about a chat
names the chat, then the action waiting on you or finished there, so you know
which one to open; a sealed (Lockdown) chat's name is left out. Other alerts
show only a short title (the start of the task's prompt and how it went, or the
budget and its window), and for a patrol the reason in one of Fleet's own
sentences. No alert shows the conversation or a result. An email draft the
assistant only shows you sends none. The switch is per browser and per account, so turn it on in each
browser you want alerts in. A **Viewer** account cannot turn them on: the
switch is greyed out and the line under it says so (if they were on before the
account became a Viewer, it can still turn them off). They work in Chrome,
Edge, Firefox and Safari, and in browsers that use the same push services as
those; in a browser that uses a different push service, the switch reports an
error, so turn them on in one of those browsers instead. When the switch is
greyed out for any other reason, the line under it says why: the browser does
not support them, they are blocked for this site in the browser's own settings
(allow them there, then reload), or your deployment has not set them up. If
your deployment changes its notification keys, a browser gets no alerts until
you next open Fleet in it, which renews them by itself; if the switch then says
they could not be renewed, reload the page.

Administrators manage account access under **Settings → Admin → Users**. Chat
defaults to **Contributor**; **Viewer** is read-only: a Viewer's sidebar lists, searches and opens chats and projects but offers nothing to create, pin, rename, label, move, share, archive or delete. **Fleet Admin** grants full
Chat and Background tasks permissions and highlights the included Contributor choices.
Selecting Fleet Admin again turns it off and safely defaults to Chat Contributor
with no Background tasks access. A person has one Fleet account: Chat and
Background tasks share its email, password, and Fleet Admin role, and its
Background tasks access is part of the same account. Accounts created and granted Fleet in central Auth are added
here automatically with the roles selected there. When your deployment signs
people in through central Auth, central Auth manages everyone by default: the
sign-in page offers single sign-on only, and this page lists people and their
usage without any controls (no **Add user**, no row editor, no **Rename team**)
and links to central Auth, where people are added and removed and their roles,
teams and passwords are changed. **Settings → Team** then shows your team but
cannot change it. Moving someone between teams in central Auth moves them
here too, with the same effect as moving them yourself: what they shared with
their old team stops being shared. Renaming a team in central Auth renames it
here and keeps everything shared with it shared with the renamed team.
Otherwise, renaming a team here keeps everything shared with it shared with
the renamed team; a new team that later takes the old name starts with
nothing shared.
**Delete user** in a person's row removes their account with their chats,
personal memories, connected MCP servers, connector settings, skills, personal
projects, API keys and uploaded files. Team learnings they wrote in other
people's projects stay in those projects exactly as written (so their text can
still name the person), with **(deleted account)** as the writer. Only each
project's owner can edit or delete them; no admin page or command removes
them. Their requests, replies and approved
actions in progress are stopped first (an action someone approved in one of
their chats too); if any is still running after about 15 seconds, nothing is
deleted and the page says to try again. When the account is deleted but a step
does not finish (their API keys could not be removed, say), the page says so
in a notice above the table, with what is left and how to remove it.

### Customizing your sidebar

The rail is yours to arrange. The **gear** at the top of the rail opens a
short panel with the choices people change most:

- **Fleet opens to** picks your start page: **The last chat you had open**
  (the default), **Background tasks**, anything you keep at the top of the
  rail, or anything you have pinned.
- **Density** switches the rows between **Comfortable** and **Compact**.
- **Show** turns **Patrols**, **Background tasks**, **Projects** and
  **Teammates' shared chats** on or off.

**More options** in that panel, or **Customize sidebar** in your account
menu, opens the full panel. It slides in from the right and leaves the rail in
view, so every change shows in it as you make it. Changes are saved to your
account a moment later, so your sidebar is the same in every browser you sign
in to. A read-only **Viewer** account can open both panels but not change
anything.

- **Fleet opens to** is the same choice as in the short panel. Your start
  page is where fleet takes you when you open it without a link to something
  else: a dashboard, a chat, a project, Background tasks or a page. Moving
  around inside fleet never sends you back there, and a link to a chat still
  opens that chat. With no start page set, fleet opens the last chat you had
  open.
- **Start from** offers five arrangements: **Classic** (Patrols and
  Background tasks, then Pinned, Projects and Chats), **Just chat** (your
  chats and pins, nothing else), **Dashboards first** (what you keep at the
  top comes before Patrols and Background tasks), **Automation** (Background
  tasks and Patrols lead) and **Team room** (your teammates' chats in a list
  of their own, first). Choosing one rearranges the rail; your pins and your
  density stay as they are, and so does your start page unless the
  arrangement hides it.
- **Top of the sidebar** lists Patrols, Background tasks and whatever you
  keep there. **Add** adds a chat, a patrol, a teammate's shared or
  multiplayer chat, a project, a recent background task, or a page (Guides,
  Settings, and Analytics for administrators). Drag a row, or use its arrows,
  to move it; type over its name to rename it; press its icon to pick another
  icon or any emoji; switch it off to hide it; press **×** to remove it;
  press its map pin to make it your start page. A chat can open as a **Chat**
  or as a **Dashboard**, straight into [Dashboard view](#dashboard-view).
- **Pinned** lists your pinned chats and projects in their order: use the
  arrows to reorder them, the bin to unpin one, and **Pin** to pin another
  chat or project.
- **Lists** orders, renames, hides or folds **Pinned**, **Projects** and
  **Chats**. Search still finds what is in a hidden or folded list.
- **Teammates' shared chats** puts your teammates' chats **In Chats** (mixed
  with your own; the default), in an **Own list** (a **Team chats** list you
  can place above or below your chats), or **Hidden** (not listed; search
  still finds them).
- **Group chats by date** turns the **Today**, **Yesterday**, **This week**
  and **Older** headings in Chats on or off, and **Status on rows** does the
  same for the status at the right of each row.
- **Ready on finished replies** turns the **Ready** mark on or off, and leaves
  the other statuses as they are.
- **Projects you used last first** orders **Projects** by your own latest
  activity. Turn it off for the ones edited last first.
- **Project chats in Chats too** also lists your chats that are in a project
  in **Chats**, by date with the others and with the project's name in front.
  They stay under their project as well. It is off until you turn it on.
- **Density** is **Comfortable** or **Compact**, as in the short panel.

**Move to the top**, in the menu of a chat, a project or a teammate's chat,
keeps it among the top items without opening the panel (a chat you last read
as a dashboard is kept as a dashboard). It then leaves the list it was in,
and keeps its `⋮` menu at the top: point at its row (on a touch screen the
`⋮` is always shown) and the same menu is there, where the item now reads
**Remove from the top** and puts it back in its list. A page or a background
task kept at the top has a short `⋮` menu of its own with **Remove from the
top** and **Set as start page**. Patrols and Background tasks have no menu. **Set as start page**, in
the same menus, makes that chat, dashboard or project the page fleet opens
to; it does not have to be a top item, and the item then reads **Remove as
start page**. **Reset to default** in the panel returns you to your
workspace's sidebar. A chat kept at the top that you can no longer open is
shown faded, so you can remove it.

Administrators set the sidebar everyone starts with under **Settings → Admin
→ Sidebar** (the **Workspace default** tab at the top of the full panel goes
there): the same editor, without the Pinned list, saved with **Save for
everyone**. Its **Add** list offers only chats and projects shared with your
team (your own sidebar can keep private ones too), and one that is not shared
is marked **Not shared with the team**. People who
have not customized their own sidebar get it the next time they load a page,
and **Reset to default** brings anyone back to it. A chat kept there shows
only to people who can open it, which makes a shared or multiplayer chat (a
team-wide patrol, say) a good start page for everyone; a start page someone
cannot open is skipped for them. Background tasks cannot be added there,
because only their owner and administrators can open one. **Start from my
sidebar** copies your own arrangement as a starting point, and **Reset to
fleet's default** removes the workspace sidebar.

### The header

Above the transcript sit two quick desktop controls on the right: **Dashboard**
switches the conversation to [dashboard view](#dashboard-view), and **Keyboard
shortcuts** shows the same list as the [last section](#13-keyboard-shortcuts) of
this guide. On narrow mobile screens (`< 40rem`), the
**Dashboard** and **Keyboard shortcuts** buttons are hidden from the header to keep
the top bar compact (switch to dashboard view via **More options → Dashboard view**).
**Memories** and **Show details** (which toggles the assistant's reasoning, working notes, tool calls, and per-turn cost figures on or off across the conversation) live inside **More options** (`•••`) in the composer so they carry clear labels and stay reachable in both standard chat and dashboard view.
When your operator configures a support
contact in the deployment's bundle (`branding.support`), the top bar also shows
that support button across Chat, Background tasks, Settings, and Guides
(collapsing to a compact **Help** label — or `branding.support.mobile_label` — on
mobile screens);
pressing it opens a dialog with your operator's message, a **Copy email** button,
and a **Send email** (`mailto:`) action (omitted by default when not configured).
Every conversation also shows who can see it — **Only
you**, **Shared with your team**, **Multiplayer**, or **Public link** — in the header, and **Share this chat** in **More options** (`•••`) in the composer (plus an active sharing indicator on the composer toolbar whenever the chat is shared).
Both open the share dialog.

### The transcript

Your own messages appear as you typed them; very long messages (over 4,000
characters) collapse to a preview by default with a **Show full message** /
**Show less** toggle underneath. When the platform adds something to a
message that you did not type, such as an attached file or a note from the shared
file library, it appears as a collapsed note beside your message rather than
inside it, so what you wrote and what was added stay visibly separate.

A chat you left open catches up when you come back to its tab: a message you
sent from another device and its reply, a patrol's run, or a card you answered
elsewhere is there without a reload. If you are editing a message in the chat,
it waits until you are done. A message that failed to send stays in the chat
until you send it or open the chat again; in a chat you own, it keeps its
**Retry** and **Edit** even when later messages have appeared below it. A reply
that failed before the assistant had done anything keeps saying why until then
too.

Each reply from the assistant is laid out in a fixed order, top to bottom, so
your eye lands on the answer and then on anything that needs you:

| Part | What it is |
| --- | --- |
| Execution trail | A row of chips, one per tool the assistant used: a file it read, a connector it called, code it ran. Click a chip to see exactly what went in and what came back. This is how you check the work. A chip in the danger colour is a call that failed; the chip of an action that went to an approval card is not: it is marked **sent for approval**, and the card says whether it ran. Nor is the chip of a call that never started because the turn ended first (you stopped it, pressed **Answer now**, it reached a limit, or the server restarted): it is marked **not run**, and the call did nothing. Shown only when **Show details** is on (for turns run under another person's account in a multiplayer or shared chat, **Turn details hidden for other users' turns** appears instead of their private tool calls, reasoning, and per-turn cost figures). |
| Reasoning | The assistant's narrated thinking. Also shown only when **Show details** is on. |
| Running turn bar | While the assistant works, a line above the composer with how long the turn has taken, what it is doing now, its tool calls (with errors and retries, if any), how full the context window is, and the credits spent so far, against the turn's cost ceiling when there is one. Press the context figure for the token counts: what is in the window now, and separately what every step of the turn has sent to the model added up, how much of that was read from cache, and what the model wrote. Shown only when **Show details** is on, and only for a turn you sent yourself. |
| Working notes | While a reply is in progress, the short notes the assistant writes between steps ("Let me look up the deal first."). Shown only when **Show details** is on, and only until you reload the page: the saved conversation keeps the answer, not the notes. With details off, a status line takes their place: **Thinking**, or the step under way, such as **Running shell** or the plan item it is working on. The step says what it is on when that is short: a file's name, the first words of a search, or a site's name (**Reading plan.md**, **Searching inbox for “Amazon”**). Tools running at the same time are shown together: **Searching inbox · Reading file**, **Searching inbox (3)** for three searches at once, or the first with how many more. Between steps the last one stays on the line, **· 3 steps** counts the tool calls done so far, and the last three steps are listed above it with a check mark until the answer appears. After you press **Answer now** it reads **Answering now…**. |
| The answer | Text, tables, charts, and images. A chart the assistant draws with Python appears here by itself, whether or not **Show details** is on. Code and data come in copyable blocks. When the assistant produces an HTML report, it renders as an **HTML preview** with a **Show source** toggle. |
| Interactive cards | A form, picker, checklist, comparison, chart or small calculator the assistant built for this answer. Fill it in and press its button; your answers go back as your next message. See [Interactive cards](#interactive-cards). |
| Status | Banners for anything unusual about the turn: retrying, cancelled, failed. See [When a turn goes wrong](#11-when-a-turn-goes-wrong). |
| Cards | Anything asking for your decision: an approval, a proposed memory, a suggested model switch. See [Cards that ask for a decision](#6-cards-that-ask-for-a-decision). |
| Footer | The actions on a finished reply: **Copy**, **Regenerate** and **Retry with** the stronger model (both under the latest reply only, and not when it answers a patrol run, an automatic continue, a message from an administrator or a teammate's message in a Multiplayer chat, which are not your words to resend; **Retry with** when the chat is not already on it and no switch card is waiting, since the card offers the same), **Branch**, **Save as workflow**, and **Save to memory** (the answer, as a memory). On a phone, or in a window too narrow to show them all on one line, **Copy** and **Regenerate** stay in view and the rest open from the **•••** (more actions) button beside them, each with a line saying what it does. Each is covered where it belongs later in the guide. |

Copying from a conversation—either by highlighting text and pressing `Ctrl+C` / `⌘C`, or by pressing **Copy** (`Y` for the last reply)—strips Fleet's background and theme colors so pasted text does not carry a highlight into Teams, Outlook, Word, or Docs. Plain prose pastes as unstyled text; headings, bold, lists, links, and tables paste with clean formatting in rich-text apps and as plain text (or raw Markdown for **Copy** / `Y`) in plain-text editors. Replies that include an HTML preview fall back to raw Markdown so the preview source is kept, and code or diff **Copy** buttons always copy plain text.

Every message has a small time underneath it: when you sent it, when a patrol
or timer turn started, and when a reply was finished. It always shows the day
with the time, today included, so a patrol run you read later says which day it
ran; the year is added once it is from another year. Hover the time for the full date, the seconds and the time zone. Times are
shown in your own time zone. A message you sent while another turn was still
running shows when the assistant started on it, and a reply that is still being
written has no time yet. A message the assistant took into a turn that was
already running has no time of its own; the reply's time covers it. Messages
copied into a branch keep their original times.

Long conversations collapse their older turns behind **Show N earlier turns**,
and a minimap along the edge lets you jump between messages (it is hidden in
dashboard view).

### The composer

The toolbar beneath the message box keeps everyday controls upfront and groups secondary options into **More options** (`•••`). Left to right:

| Control | What it does |
| --- | --- |
| Model selector | Shows the model this conversation runs on, with a credit-usage meter (one to four pips, green for low through red for very high) where its pricing is known. Click to change it. See [Picking the model](#picking-the-model). |
| Attach files | Add files to your next message. Dragging a file anywhere onto the conversation does the same. |
| Tools | The wrench. Its badge counts the connectors on in this conversation, **Always on** ones included; hover it for "Tools, N on". See [Connectors in a conversation](#5-connectors-in-a-conversation). |
| More options (`•••`) | Opens a labeled menu organized into three groups: **Prompt library**, **Email templates** (only when your deployment has any), **Persona** (active on any new or empty chat before the first message is sent, and shown disabled with *"Personas can only be changed in a new chat"* once chatting has started), and **Memories**; **Share this chat**, **Patrol & schedule**, **Approval mode** (**Manual**, **Auto-approve**, or **Autonomous**), and **Summarize earlier messages** (once a conversation has messages, showing how full the chat is); and **Show details**, **Dashboard view**, and **Send on Enter**. When a non-default persona, a patrol schedule, sharing (**Multiplayer**, team sharing, or a public link), **Auto-approve**, or **Autonomous** is active, **More options** shows an accent dot, and on desktop screens a quick status pill or indicator also appears directly on the toolbar so you can see or change it in one click. |
| Send | At the far right. While the assistant is working it becomes **Stop**, with **Answer now** beside it. See [While a turn is running](#while-a-turn-is-running). |

While a chat you picked is still opening (from the sidebar, **New chat** in a project, or **Branch** under a reply), the message box is read-only and its controls are off until that chat is on screen. Anything typed, pasted or dragged in meanwhile is not kept, so nothing goes to the chat you are leaving.

### Side panel

On a computer, one thing from a conversation can stay open beside it while you
keep talking: an email, a chart, a picture, a CSV file as a table, an Excel
workbook, a PDF, or an HTML report or deck.

- **Open it from where it is.** An email preview and a chart have **Open in
  side panel**; click a picture or a file's name to open it. The chat shows
  a short line in its place, with **Show here** to put it back. Opening
  something else replaces what is in the panel.
- **Find anything again.** **Made here**, beside the chat's name, lists every
  email, chart and file from the chat, newest first. Click one to open it, or to
  download it if it cannot be shown.
- **Ask for changes.** The assistant is told what you have open, so "make the
  subject shorter" is enough. When it makes a new version, the panel shows it
  and says **Updated**. If you opened an older email, it stays, with a link to
  the newer one.
- **Sending stays on the card.** The panel only shows; **Go to card** takes you
  to the email's **Send** and **Cancel** buttons.
- **Make room.** Drag the divider between the chat and the panel, or use
  **Full screen** (`Esc` leaves it). The width is kept in this browser.
- **HTML reports and decks run here, cut off from everything else.** They cannot
  read your chat or reach the internet, so parts they load from elsewhere are
  missing (the panel says so) and their links do not open. What you change
  inside a deck here is not saved: ask the assistant, or download it.
- **Excel workbooks show one sheet at a time.** Pick a sheet at the bottom. The
  rows and columns have Excel's own numbers and letters, so you can ask for "B7
  in bold". Charts, pictures and anything hidden in the file are left out, and
  the panel says so. A formula Excel has not worked out yet shows as written.
- **Download** is at the top for a file. A long table or sheet shows
  its first 1,000 rows; the download is always the whole file.
- **Prefer downloading?** Turn off **Settings → General → Open files beside the
  chat**, and clicking a file downloads it as before. Word and
  PowerPoint files, and old `.xls` workbooks, always download.

Phones and [Dashboard view](#dashboard-view) have no side panel.

### Dashboard view

Dashboard view turns a conversation into a live board: the assistant's charts,
numbers and tables stay on screen as panels, and the chat narrows to a rail
beside them. Use it for anything you want to keep an eye on while you keep
talking: a pipeline, a campaign, a launch checklist, a comparison you are
refining. Turn it on with **Dashboard** at the top of the chat (on desktop screens), **Dashboard
view** in **More options**, or `D`; leave with **Exit**, or `Esc` when you are
not typing in the message box. The rail stays beside the board as its strip
of icons, so the top items and the **+** menu are one click away. The expand
button at the top of the strip slides the whole sidebar in over the board, so
you can move to another dashboard or chat without leaving the view; `Esc`, or
a click outside it, closes it again and leaves you on the board. On a phone,
the sidebar button at the left of the board's header opens the sidebar. A chat
[kept at the top of your sidebar](#customizing-your-sidebar) as a dashboard
opens straight into this view.

- **Ask for what you want to watch.** "Turn this into a dashboard", "add a
  panel for open deals", "refresh the revenue panel". The assistant builds
  panels from the same [interactive cards](#interactive-cards) it uses in chat,
  and updates a panel in place when you ask it to refresh, so the panel keeps
  its spot and shows a small version number (**v2**, **v3**) and a brief glow.
  Messages you send from dashboard view tell the assistant you are looking at
  the board and which panels are on it, in order, so "update this chart",
  "refresh the second panel" or "add last week to the revenue panel" reach the
  right one, including a card you pinned yourself. They also ask it to update
  panels rather than repeat their numbers in the chat.
  An empty board offers a few starter requests; picking one puts it in the
  message box for you to edit and send.
- **What goes on the board.** Cards that only show something (charts, figures,
  tables, checklists) go on the board, and so does any card the assistant
  marked as a panel. Forms that ask you a question stay in the chat, where the
  conversation is; **Pin to board** under a form adds it as a panel. A card on
  the board shows in the chat as a one-line pointer; click it to jump to the
  panel.
- **Arrange it.** Drag a panel by the handle at the left of its title, or focus
  the handle and use the arrow keys. The buttons on a panel widen or narrow it,
  **Focus** it to fill the board (`Esc` or the close button returns), and
  **•••** moves it or takes it off the board; its card then goes back to the
  chat. The layout, and whether a conversation opens in dashboard view, are
  remembered in this browser only, so a teammate opening the same chat sees the
  panels in their own arrangement.
- **Keep it current with a patrol, and share it with your team.** An
  [in-chat patrol](#in-chat-patrols-and-timers) can refresh the board on a
  schedule: ask for it in the same chat ("patrol this every morning and update
  the panels"), and each run redraws the panels it has new figures for. In a
  [Multiplayer](#sharing-with-your-team) chat everyone sees the same panels,
  whoever's message or patrol drew them, and anyone in the chat can ask for a
  panel to be updated or added: the assistant works from the whole chat,
  including what it did on a teammate's turns, so it changes the existing
  panel instead of adding a second one.
- **Nothing changes about what the assistant can do.** You type, attach files,
  and answer approval cards in the chat rail exactly as before, and emails and
  other actions still wait for your approval. The status light at the top says
  **Standby**, names the step in progress while the assistant works, or shows
  how many approvals are waiting; click it to jump to the first one.
- **On a phone**, the top bar has **Board** and **Chat** buttons to switch
  between the two.
- **The conversation list is out of sight**, so its shortcuts (`J`/`K`, `P`,
  `A`, `R`, `#`) do nothing in dashboard view, and `⌘ K` leaves dashboard view
  to open search.
- **Switch back any time.** Leaving dashboard view returns the normal chat with
  every card in place and whatever you had typed, in the message box or in a
  card, still there. Coming back restores the board as you left it.

Panels are cards, so the limits under [Interactive cards](#interactive-cards)
apply: a panel from before a compaction is marked **archived** and can't be
answered, and the board appears only in the web app.

## 3. Getting good answers

If a provider fails after a completed tool step, the assistant can continue
with that step's results through bounded recovery. A tool begun during the failed
step still stops recovery to avoid repeating an uncertain action. Check the
execution trail before manually repeating a request that ended with an error.

Brief the assistant the way you would brief a capable colleague: say what you
want, name what it should use, and react to what comes back. The quality of the
answer follows the quality of the ask, and a few habits raise it every time.

| Habit | Why it works |
| --- | --- |
| **Name the source** | Say which report, which sender, which connector. "The most recent daily delivery report in the mailbox" works; "the latest file" leaves the assistant guessing, and a wrong guess can look very much like a right one. |
| **Name the identifiers** | Deal names, campaign codes, and IDs are the things most likely to be misread, even when every number around them is correct. Spell out exactly which identifiers you want, and ask for them to be shown as they appear in the source. |
| **Anchor on the data** | Reports trail the calendar by a day or more, so ask for "the latest date in the file" rather than "yesterday". Each source has its own latest date; let the assistant find them from the data instead of assuming. |
| **Ask it to show its work** | "Show me the rows behind that number" is the fastest check there is. The execution trail shows what it did; this shows you the evidence. |
| **Flag, don't guess** | Tell it plainly: "if something cannot be opened or is missing, say so and continue with the rest." A report you can trust is one that tells you what it could not do. |
| **Small asks, one at a time** | Build in steps. Get the data right, then the comparison, then the format. React to each result: "too much detail", "show that as a table", "put the dates up top". The correction conversation is how a report reaches its final shape. |

### When a tool keeps failing

If you see `LOOP_GUARD` in the execution trail, check the last error before
retrying. After three matching failures on one tool, Fleet prompts the
assistant to change approach. After **six matching failures**, Fleet blocks
that tool until another tool succeeds or you send a new message. Changing
just a file ID or a number can still produce the same error.

Fleet also blocks the fourth identical call in the last 12 calls, even when
the assistant alternates between two requests. Checks on jobs that report
they're still working have a separate limit of 20 follow-up checks per job.

### When a tool shows only a preview

An MCP connector result can take up to **12,000 estimated tokens** and
**64 KiB** in the assistant's context. Your administrator can lower the byte
limit. Dense columns of numbers can reach the token limit first. For tables
Fleet recognizes, the preview shows the row count, column names and the first
and last two rows. Other large text results show the beginning and end.

If the preview includes a workspace path, ask the assistant to use the saved
file for calculations across all rows. Otherwise, ask for a narrower date
range or fewer columns. The file reader (`view_file`) uses a **64 KiB** page
by default, including room for file details and the next reading position.
The assistant can read further pages as needed.

### Picking the model

Every conversation runs on a model you can change at any point, including
mid-conversation. Click the model selector to open the picker; type to search,
and pick the one that fits the job. Models your deployment marks **recommended**
sit at the top of the list. The first is the **default model** — our smartest
frontier model, which every new conversation starts on so you get the best
reasoning and tool use out of the box — and the second is the **fallback model**,
another smart frontier model that tasks and
patrols fail over to automatically and that the assistant offers to switch to if
a turn struggles. By default those two are **Gemini Helium** (new conversations
start on it) and **Gemini 4 Neon** (the frontier fallback model); your admin
can point either slot at a different model, and when your admin upgrades the
workspace's primary or fallback model, existing conversations and recurring
tasks can move to the new model automatically with a short note in active chats. When you want to optimize your spend
on routine pulls, checks, or formatting, you can switch to a cheaper or free
model in the picker. Your admin can also pin models just below the two
recommended frontier models, sometimes under their own name and with a tag such
as **alpha** that marks a model still in trial.
A pinned model can also show **Free** where its credit-usage meter would be. The
rest of the list is marked by status (**tested**, **new**, or **experimental**),
and a model whose pricing the deployment knows shows a credit-usage meter: four
pips, of which one to four are filled, coloured green for low usage through
amber to red for very high. Hover it for the model's blended price in credits
per million tokens, so you can see what you are about to spend. Costs are shown
in credits throughout fleet. No meter means the price is unknown rather than zero
— worth asking about before running something long on it.

The picker uses your workspace's active model providers, including providers
configured by the deployment. **Workspace** models route directly through their
named provider. Recommended and public-catalog choices that the workspace cannot
route are hidden once provider information loads. A saved conversation or default
that is no longer available stays visible with an explanation: use **Choose a
model**, pick an available workspace model, then retry. Fleet does not silently
switch an existing conversation to another provider, with one exception: a
**lockdown** conversation may only run on the models your admin allows for
lockdown (by default the workspace's default and fallback models), so if that
list changes under it, its next turn runs on the lockdown default and the
conversation keeps that model from then on. The model picker shows the switch
when the turn starts. That switch needs a specific model to move to: if your
admin has written the lockdown list entirely as patterns rather than named
models, there is nothing to switch to and the conversation keeps refusing —
start a new lockdown chat and tell your admin the list needs a named model
first. Admins can fix the provider
configuration under **Settings → Admin → Model providers**, and set the default
and fallback model under **Settings → Admin → Features → Model tiers**. Besides
OpenRouter, Anthropic, OpenAI and Ollama, that page can add any
**OpenAI-compatible** server (it needs its Base URL; a key is optional), the
**Vercel AI Gateway** (it needs a key), an **Azure OpenAI** resource (it
needs a key, and the resource's endpoint as its Base URL; its models are the
resource's deployment names), **Google Gemini** (it needs a Gemini API key
from Google AI Studio) and **Amazon Bedrock** (Claude models only; it needs a
Bedrock API key and the AWS Region the key was made in, us-east-1 by default,
and its models are Bedrock inference profile ids such as
`us.anthropic.claude-sonnet-4-5-20250929-v1:0`). On Azure, a GPT-5+, o-series or
gpt-oss deployment needs its model in its name, such as `gpt-5-prod`,
`gpt-6-luna-pro`, or `o4-mini`, or its turns fail. A
Vercel model listed there takes that
model over from OpenRouter, so it then runs through Vercel. A
provider added there, other than OpenRouter, needs its **Context window** (in
tokens, the smallest limit among the models it serves) before it can be
enabled. One without it is marked **No context window**, and a turn on its
models usually stops before any reply with "The selected model could not
complete this turn": if that happens every time on one workspace model, ask
your admin to set it. A task you
schedule from chat does not keep the chat's model: unless you ask for a specific
model, it runs on the workspace's task model, which is the stronger model by
default.
If a direct provider takes precedence over OpenRouter, available OpenRouter
choices are labeled with their configured provider name and use an explicit
provider-prefixed route.

The assistant will sometimes suggest a switch itself: a card offering **Switch &
retry** when a question is heavier than the current model handles well, or a
one-line banner when you attach a large spreadsheet to the fast model. Fleet can
show the same card on its own after a reply that clearly struggled (it ended with
several tool steps failing in a row, or kept repeating the same step) and, if your
admin hasn't turned it off, when your message reads as pushback on a wrong answer.
All of these are suggestions. Nothing changes unless you accept. If an answer is
wrong and you don't want to wait for a suggestion, **Retry with** under the latest
reply asks again on the stronger model straight away.

### Personas and skills

A **persona** is a saved working style your deployment may ship, chosen from the
composer. A **skill** is a packaged capability the assistant can pick up on its
own when a task fits, or that you can invoke directly by typing `/` at the very
start of a message and choosing from the list. The platform ships a small pack
of general-purpose skills, and your deployment can add its own. Under
**Settings → Skills**, you can also create personal skills, publish a skill to
**Workspace skills** (**Share with your workspace**), click **Add to my skills**
on a teammate-shared skill in Workspace skills to enable it for your own chats
and tasks (a skill marked **On for everyone** was switched on for the whole
workspace by an admin and already works in your chats, so it has nothing to
add), or click **Clone & edit** on any workspace skill to load its
instructions into the editor and customize it (you can also ask the assistant in
chat to propose a skill or edit an existing one, then click **Approve** or
**Approve & share** in **Settings → Skills**). Your active personal skills appear
alongside the workspace's skills in the composer's `/` autocomplete menu (and if
you customize a workspace skill under the same name, your version overrides the
default description and instructions for your runs). An admin sees one more
button on their own shared skills, **Turn on for everyone**: it makes the skill
work in every person's chats without anyone adding it, and later edits by that
admin reach everyone. It applies to chats and chat patrols, not to scheduled
tasks, and **Turn off for everyone** or **Unshare** undoes it.

### Your own personas and digital twin

Under **Settings → Personas** you can write personas of your own. They are
private: only chats you start can use them, and they appear under **Yours** in
the composer's persona menu (inside **More options** `•••`).

- **Build your digital twin.** Describe yourself (your role, what you watch, how
  you decide, how you like things written), choose whether the twin may read
  what you typed in your recent chats, and choose **Suggest actions** or **Act on
  my behalf**. **Build with the assistant** opens a new chat with that request
  already in the composer; nothing is sent until you press Send. The assistant
  can read only the messages you typed — not its own replies, and never
  lockdown, archived or deleted chats — asks a few questions, then stages a
  **draft** persona with suggested patrols. **Write it myself** opens the editor
  on a twin template instead.
- **Drafts wait for you.** A persona the assistant proposes shows **Proposed —
  review it** (or **Proposed edit to …** when it changes one you have) and does
  nothing until you press **Approve**; **Discard** deletes it. You can also ask
  the assistant in any chat to create or improve a persona; it uses the
  `persona_studio` tool and the result lands here the same way.
- **New persona** opens the editor, optionally starting from a template
  (**Digital twin**, **Patrol analyst**, **Writing partner**). Set a display name
  (the short name is derived from it and cannot change later, because chats
  refer to it), one line on what it is for, **Digital twin** or **Specialist
  assistant**, **Suggest actions** or **Act on my behalf**, the workspace
  persona it **Builds on** (its expertise and tool access carry over — your
  persona adds instructions, it cannot unlock tools the workspace persona does
  not have), the instructions, and up to 8 suggested patrols (a title, quick
  cadence presets or the schedule builder for hours, minutes, daily, weekdays,
  or specific days of the week, a time-zone selector, and what to do each time;
  at least 5 minutes apart, with an **Advanced cron** option when needed).
  You can keep up to 50 personas.
- **Start chat** opens a new chat on the persona. **Start patrol** on a
  suggested patrol opens a new chat on the persona, attaches the patrol to it,
  and runs the first check right away. A persona set to **Act on my behalf**
  turns that chat's **⚡ Auto-approve** on; one set to **Suggest actions** leaves
  approval cards in place. Either way, autonomy is an instruction to the
  assistant plus that one default — the chat's approval setting still decides
  which tool calls stop for you.
- **Edit** changes every chat that uses the persona from its next turn.
  **Delete** leaves those chats in place; they continue on the workspace default
  persona.
- **Workspace personas** lists your deployment's personas: **Start chat** on
  one, or **Customize** to start your own persona from it. If your deployment
  stops offering one, chats on it continue on the workspace default persona,
  and your personas that build on it keep their instructions on top of that
  default, unless your deployment gave the missing persona its own tool
  limits: then each message in those chats fails until it is offered again.

For Bento presentations, your deployment can supply a default branded starter.
Ask for a different theme or a blank deck whenever you prefer; the starter's
layouts and styling are editable. Download the `.bento.html` file and open it in
a browser to view and edit it offline.

## 4. Getting data in

Four ways data reaches a conversation. Most days you will use the first two.

| Route | How it works |
| --- | --- |
| **Attach a file** | Click **Attach files** or drop a file onto the conversation, then ask about it in the same message. Spreadsheets, CSVs, PDFs, documents, and images all work. Files that are too large are refused when you pick them, with the limit stated, rather than failing later. An attachment belongs to the conversation it was sent in, and a note beside your message records what was added. While a file uploads, its chip shows how much has been sent. If the connection drops or the server is restarting, the upload tries again on its own a few times. A file you already uploaded is not sent again: the server attaches the copy it holds, so it is ready at once. |
| **Connected sources** | Mailboxes, reporting APIs, and other systems your deployment has connected. The assistant reads from them when you ask, using only the connectors turned on for this conversation. Name the source in your ask; see [the next section](#5-connectors-in-a-conversation) for how connectors are switched on. |
| **Shared file library** | Reference files an admin has published once for every conversation to read: historical data, price lists, lookup tables. They live under **Settings → Shared files**, and the assistant sees them in every chat without anyone re-attaching them. The assistant can also save text files there that every chat on the server can read, such as a team log of optimizations: ask it to "log this to the shared optimization log", and a brand-new chat can later answer "what did we do on this deal last month?" from it. Those files are marked **written by chats**; files an admin uploaded stay read-only to chats, and an admin can turn chat writing off in **Settings → Admin → Features**. |
| **Files the assistant makes** | Anything it produces in a conversation — a spreadsheet, a chart, an HTML report, or an image generated when the optional **Image generation** (`image_generation`) connector is on (**Google Nano Banana 2.1**, `google/gemini-nano-banana-2.1` by default) — stays in that conversation's working space. Download it from the transcript, preview HTML in place, and ask about it in later turns by name. Names starting with `.fleet-move-` are reserved for fleet's own use while it moves private files in a Multiplayer chat or a chat being transferred: a file or folder with such a name, or inside one, is never listed or downloaded, even from a link in a reply. When a Multiplayer turn passes between people, or the chat is transferred, fleet deletes any such entry named `.fleet-move-` and exactly 16 characters from 0–9 and a–f at the top of the chat's working space or among the chat's uploaded files. |

> **Inline handles, if enabled.** Some deployments allow typed handles in a
> message: `@url:` followed by a web address pulls that page into the turn, and
> `@file:` followed by a filename pulls in a file the assistant made earlier in
> this conversation. Both are off unless an operator turns them on, so if a
> handle does nothing on your deployment, the feature is off and attaching works
> the same way.

For connectors that advertise binary file inputs, Fleet can send a hash-checked
workspace file chunk directly through the connector. This avoids copying large
base64 strings into the conversation and works without sandbox HTTP access.
The whole file can be up to 64 MiB, sent in chunks of at most 8 MiB each; the
connector may set lower limits of its own. The connector's existing permissions and publication checks still apply; a
staged upload alone does not mean a page or document was published.

Files from a link — a report link in an email, a signed download URL a
connector hands back, a public CSV — the assistant saves into the
conversation's working space with its download tool. A file can be up to 512 MB
(a larger one is not saved at all), and a download may take up to 5 minutes by
default, 30 at most. When a link first shows a "your download will start" page
or a page whose only link is the file, the assistant follows it to the file, up
to three pages deep. If a link that names a spreadsheet or report returns a web
page instead, usually a sign-in page or an expired link, the assistant is told
so rather than treating the page as the file. Links to private or internal
addresses are refused. Downloading the same link again reuses the earlier file
when nothing changed, and a download is refused when it would leave the server
short of free disk space. The same file reached through a different link (a
signed link changes on every request) is also saved only once per folder: the
assistant is given the file that is already there, under the name it was first
saved with, instead of a second copy. An administrator can set a number of days
after which a downloaded file that was not used again, was not changed, and can
be fetched again from where it came is removed from long-lived chats and
recurring tasks; the assistant downloads it again when it is next needed. This
is off unless your administrator turned it on, and files the assistant made or
you uploaded are never removed by it. A chat or task that must keep every
download (old snapshots a source may since have replaced) can say so: ask the
assistant to create an empty file named `.fleet-keep-downloads` at the top of
its working space.

## 5. Connectors in a conversation

A connector is a live link to a system: a mailbox, a reporting API, a document
store. Turning one on has two layers in Chat, and a third in the Operations
Center.

| Layer | Where | What it decides |
| --- | --- | --- |
| Availability | **Settings → Connections** | Which connectors exist for you at all, whether each is on by default in new chats, and which account it uses when a connector has more than one. Set once, lasts. |
| Selection | The **Tools** menu (the wrench) in the composer, its library, or an **Enable MCP connector?** card in chat | Which of your available connectors are live in *this* conversation. Narrow it when a chat only needs one source; if a task needs a connected bundled optional MCP connector that is currently off in the conversation, the assistant can suggest turning it on for you to approve (or turn it on itself when **Auto-approve** is active). |
| Binding | The task form on the Background tasks page | Which connectors a scheduled task may use, fixed when the task is created. A later change to your preferences never rewrites an existing task. |

**Settings → Connections** shows four connections under **Included with your
workspace** at first, and the ones you added yourself under **Added by you**.
A connection you added from **Find more connections** carries the name and
description of its directory card here and in the **Tools** menu; one you
added by URL under a name of your own keeps that name. A connection you add (by
URL or in Connector Studio) cannot reuse the name of a connector **Included with
your workspace** — matched without regard to case, including ones that still
need setup — and Fleet asks you to pick a different name. If an older connection
already shares a name with a built-in connector, the built-in connector takes
precedence and the colliding connection is hidden from **Tools**. If the directory now
lists a different address for a connection (it is marked **Directory
changed**), the connection keeps its own name until you remove it and add it
again from the directory.
A connection that needs you to sign in has an amber outline and shows **Sign in**
(**Sign in again** while it is connected, to refresh the sign-in). If a
sign-in fails, a message at the top of the page says why, and it stays until
you close it with **×**. A short message that was showing when a popup, or
the sidebar on a narrow screen, opened over the page waits behind it: an
error or a warning comes back when you close the popup, and a confirmation
comes back only if its few seconds are not up.
**Show all**
opens a popup with every workspace connector and the same availability,
new-chat, and default-account controls. A link to a connector outside the
preview opens that popup automatically. **Credential accounts** lists the named
accounts your connectors can use (one per client seat, for example), four at
first; **Show all** expands the list below it and **Show less** folds it back
up. The list is read-only: your administrator adds and removes these accounts
on the fleet server (`fleet mcp account set`), and their secrets are never
shown in the browser.

**Find more connections** starts with eight curated **Popular** picks:
Microsoft 365 (Outlook), GitHub, Slack, Gmail, Google Drive, Notion, Linear, and
Salesforce. A workspace with a different catalog may show different picks.
Below the search field, category pills (**Popular**, **All**, and category
filters with counts) and the **Explore by category** cards let you browse
connectors by category or view the full directory grouped by category with
**Show more** / **Show all** pagination. Search by name or keyword to find
connectors across the directory (or within the selected category); clearing the
search restores the currently selected view (**Popular**, **All**, or the
active category), and clicking **Back to Popular** returns to the popular picks. A
**Set up…** form you have started keeps what you typed while the pills or a
search show other connectors, apart from an **API key**, an **OAuth client
secret** or a token, key or password the address itself asks for, which you type
again; leaving **Settings → Connections** clears it.
If the connector you want is missing, use **Contact Elcano** below the search
to request it.

The Tools menu opens with its search field ready: type to filter by a
connector's name, its description, its category, or the name of one of its
tools (a match inside a connector shows under it, as in `↳ ix_clone_deal`).
Connectors that are on sit first under **On**, and the rest under their
category headings, such as **SSPs** or **Deal Management**, with **Misc
Tools** last. The **On** list keeps its order while the menu is open, so a
row does not jump as you switch it. `↑` and `↓` move through the list,
`Space` or `Enter` switches the highlighted connector, and `Esc` clears the
search, then closes the menu. A connector that needs setup, or is
unavailable right now, is hidden until a search finds it; it is shown dimmed,
with no switch, and selecting it opens it in the library. **All on** and
**All off** switch every connector the menu is showing, so with a search
they cover only the matches ("All 3 on"); the count beside them says how
many are on. The expand icon beside the search, or **Open library** at the
foot of the menu, opens the **Tools & connections** library: every
connector you can use in Chat with a category and status filter on the left, the list in the
middle, and the selected connector on the right with its switch, its status,
**Show N tools** for the names of its tools, and **Manage in Settings** for
whether it starts on in new chats. On a phone or a narrow window the filters
scroll sideways as chips, and tapping a connector opens its details on their
own screen; the back button at the top (or `Esc`) returns to the list.
A deployment can reserve some connector tools for scheduled tasks, typically a
raw write that Chat reaches through a reviewed flow instead. Chat leaves those
tools out of the Tools menu, its search, the library's **Show N tools** list
and every tool count, and does not list a **Bundled** connector whose every
tool is reserved. A third-party connector you signed into yourself is listed
either way, because its tools are only known once a conversation opens it. The
assistant cannot call a reserved tool in a conversation, whatever you turn on; a scheduled task still can, so the task form on the Background tasks page may show
tools and connectors that Chat does not. When a connector has more than one
account, an account menu on its row and in the library picks the one this
conversation uses; the default reads as your deployment's name, or as the
account you chose in **Settings → Connections**. Click an account to
switch to it; the menu closes. A **Bundled** connector's menu also has a **Use
several accounts** switch at its foot. Turn it on and the list becomes a
checklist: tick two or more and this conversation uses the connector as each
of them at once, up to six. The menu's button then reads the first account and
how many more, as in `Elcano +2`. At least one account stays ticked; the
connector's switch is what turns it off. A conversation that uses more than
one account opens the menu as the checklist. Turn **Use several accounts** off
to go back to one account, the first one (the one the button names), or
untick down to one. The menu never runs past the edge of the window: a long
account list scrolls inside it, and the switch stays at its foot. With more
than one account on, the assistant names the account in its answers and
before each action, asks which one you mean when a request does not say, and
every action that needs approval gets its own card showing the one account it
runs as. A task you schedule from that conversation keeps all of its
accounts. A third-party connection you signed into yourself still uses one
account per conversation. The default you set in **Settings → Connections**
is always a single account. Your deployment may also offer **account
groups**: a row of chips at the top of the Tools menu and its library, under a
heading your deployment chooses (for example **Clients**), one chip per named
set of accounts. Click a chip to switch on every connector in that group with
the group's accounts; the first one replaces the default account, and a second
one adds its accounts beside the first. Click it again to remove that group's
accounts; a connector left with no account is switched off. Connectors the
group does not include are left alone. A chip with a warning icon includes a
connector or account that is not set up here (hover it to see which); it still
applies the rest, and it never falls back to the default account. Searching the
menu filters the chips too. A link from another app can open a new chat with
one group already switched on: its chip shows pressed, and you can still change
it before you send. If the link's group is not available here, a short notice
says so and the chat opens without it. A connector that **Needs
setup** has credentials your administrator adds on the server; an
administrator's **Set up in Settings** link opens its card there. Fleet mounts at most eight third-party connections in one
turn — the ones you signed into yourself and any shared with you together
(Bundled ones do not count); turn on more and the turn tells the assistant
which were left out — the first ten by name and a count of the rest — so it
can say so when you ask for one. Keep a conversation to the connectors it
needs. Some connectors are marked **Always
on**: they are part of the deployment and cannot be switched off per
conversation, and the two buttons leave them alone. Each connector is also badged as
**Bundled**, shipped and operated with the deployment, or as a third-party
service you have signed into yourself, so you always know whose system you are
reaching. When a third-party connector needs a scheme in front of its API
key, the key form says so (for example `Authorization: Token token=<key>`);
paste only the key. A connector served from more than one host, such as a
vendor's EU region, shows an **Endpoint** choice on its card and on a
connection's **Add another account** form; pick yours before adding. A **Beta** badge means it works but still has rough edges. A
**Directory changed** badge on a third-party connection in **Settings →
Connections** means the directory entry of that name now lists a different
address, sign-in method or key placement from the connection; the row says
what differs. A connection keeps what it was added with, so remove it and add
it again from the directory to take the change — an existing sign-in cannot be
carried over. A connection you set up by hand under a directory name shows the
badge too, and can be kept as it is.

Most directory entries add with one click and then ask you to sign in at the
vendor. Some vendors (such as Slack, GitHub, or Google Workspace) do not let
 the platform register itself automatically. When your administrator has already
configured the workspace's OAuth app on the server, those entries are one-click
too: click **Add** and sign in with your own account. When no shared app is
configured on the server yet, the entry opens a short form instead: it shows
the **Authorization callback URL** to give the vendor, then asks for an
**OAuth client ID** and, where the vendor needs one, an **OAuth client secret**
(the form says when the secret is required). The client comes from an app
registered at the vendor for that callback URL — follow the setup note on the
card (for example, on Slack at `api.slack.com/apps`: create an internal
workspace app, add the **Authorization callback URL** under **OAuth &
Permissions → Redirect URLs** along with the **User Token Scopes** you want,
and turn on **Model Context Protocol** under **Features → Agents & AI Apps**).
An administrator can also set that app's client ID and secret once on the
server so everyone else in the workspace connects with one click. After the
form, you sign in at the vendor as usual.

When the service you need is not in the directory — or only has an HTTP API or
a web portal — click **Build a connection in chat** in **Settings →
Connections** (or type `/connector-builder` in Chat) to open a guided
Connector Studio chat. The assistant checks for an official MCP server first,
falls back to a custom HTTP API connector (badged **Custom API**) or a headless
Chromium automation connector (badged **Browser automation**, with an optional
live Co-Pilot browser view when you need to complete SSO, 2FA, or a CAPTCHA
yourself), collects any API key or password through a masked password field so
the secret stays on the host, and saves the connection for you alone or for the
whole workspace. If you can already use a connection for that site, your own or
one shared with you, the assistant tells you and asks whether to use it as it
is, update it, or add a separate one, instead of adding a second connection on
its own. Only the person who owns a connection can update it. A live browser
view ends when you click **End Session**, when the assistant closes it, after
10 minutes without activity, when Fleet restarts, or when Fleet needs its place
for a newer session; its link then opens a page saying the session is no longer
available, and the assistant can open a new one.

The form that asks for a password or key normally also asks for the site's
address, which the assistant fills in for you. A credential from that form is
used only at the site the form names, so if the address is wrong, correct it on
the form before you submit.

The card that saves a connector can also try it once. It then reads **Save
connector "…" and test-run "…" once** and shows that test's arguments under
**Details**. Approving saves the connector and, only if the save worked, runs
that one tool with exactly those arguments; the card's result shows both. The
card approves only that one run: later uses of the connector's tools ask or
not as they would without it (by default, one that changes something, such as
a login, asks every time).

When the live browser view can't do something you ask, a short note at its top
says so, and for an address it won't open (one that isn't a web page, say), why.

Masked credentials submitted on a chat form stay in that conversation's
temporary vault as a `$secret:` reference. If a connector or browser call ever
carries a `[REDACTED]` placeholder, or passes a `$secret:` reference into a
scheduled task or saved custom connector (which use the connection's own stored
credentials instead), Fleet refuses the call rather than sending the
placeholder or reference text — submit the credential again on a fresh form or
update the saved connection in **Settings → Connections**.

Some connector calls cannot run whatever you decide, so Fleet turns them down
at once instead of showing you a card that would only fail after you approve
it: a test of a saved tool that types, clicks or otherwise changes something
(the test runs only tools that just read), or a call Fleet would refuse anyway,
such as one to an address it won't open. The assistant is told why. To try such
a tool, it calls the tool itself, and that call shows its own card by default.
If an earlier change to that connection is still waiting on its card, the
assistant is told the test read the tool as it is saved now, and may ask you to
approve that change first.

A call that would use a password or key you entered on a form is turned down
the same way when you have not confirmed the site it goes to: a credential is
used only at a site you named on that same form or in a chat message after you
sent it (or, for a connection your administrator lists, at that connection's
own address). The assistant is told to ask you for that address (a form with
an address field next to the credential or, when the form named no site, a
chat message with the full address, starting `https://`), and then tries again.

Every connector call shows up in the execution trail as a chip. If a figure looks
wrong, open the chip and read what the connector actually returned before
questioning the arithmetic.

> **Credentials never leave the platform.** The assistant uses a connection; it
> never sees the credential behind it. Keys and tokens are held on the host, are
> brokered into a call only at the moment it is made, and never enter the
> sandbox, the conversation, or the model's context.

## 6. Cards that ask for a decision

When the assistant wants to do something with consequences outside the
conversation, it stops and stages a card. Nothing happens until you answer, and
if nobody answers, the answer is no.

That is how cards behave by default. A deployment can also put an individual
tool into **notify** mode, where the call runs first and its card is the record
of what was done rather than a gate before it — so read the card's buttons, not
just its presence: a card offering you a decision is holding the action, and one
that only offers to be dismissed is telling you about it. Notify mode never
covers a message an administrator sends into your chat, a tool on a connection
you added yourself, or a tool you declined for every later call in the chat:
those calls are handled like any other action that needs your decision. The
rules below are about the first kind.

| Card | When it appears | Your choices |
| --- | --- | --- |
| Send this email? | The assistant has drafted a message and wants to send it. The card shows the sender, the subject, and the To, Cc, and Bcc recipients each on their own line, lists every file that goes out with it by name, inline images included (visible even with the body collapsed), and shows the body (for HTML emails that exceed the preview height — or on a phone, where the collapsed preview lets vertical scrolling pass through — press **Expand full email** / **Collapse email preview** to view or interact with the full message). If the email's header logo (`cid:brand-logo`) has no attached file, the card, like an **Email preview** card, shows your workspace's own logo in its place when it has one. That is for the preview only: a logo you see in the body but not in the list of files is not attached and will not be sent, and the email service may refuse the email until the assistant attaches it. When your workspace keeps a team Outbox, every email sent is saved there; tick **Private: don't save to the Outbox** before **Send** to keep this one out (it starts ticked when you asked the assistant to keep the email private). To correct the email yourself, press **Edit…** (see [Edit an email before it is sent](#edit-an-email-before-it-is-sent)). | **Send** · **Edit…** · **Cancel** |
| Email preview | The assistant wants to show you a draft without sending it. It is never counted as waiting for your approval, and once settled it reads **Draft dismissed**, or **Replaced by a newer draft** when the assistant showed a newer one (with the same **Light** / **Dark** inbox toggle, **Mobile** / **Desktop** size toggle on wide screens, **Show source**, and **Expand full email** / **Collapse email preview** controls). | **Dismiss** — display-only by design |
| Run this shell command? | A command the platform treats as risky. | **Approve & run** · **Cancel** |
| Run "Connector studio"? · Run "Playwright browser"? | The assistant wants its built-in browser to type, click, press a key or choose an option on a page, usually while building a connection. The card lists each step in words, names where a password comes from (the form field you filled in) instead of showing it, and when the steps run in a live browser session shows the site the session started on and the site its page is on now, with a note when they differ. The call's own arguments, with the same values hidden, are under **Details**. | **Approve & run** · **Cancel** |
| Schedule a task | The assistant proposes a scheduled task, usually because you chose **Make a background task…**. See [From chat to a task](#10-from-chat-to-a-task). The card says the schedule in words with its cron, and a schedule at a time of day names the time zone the task will run in: the workspace's default zone for tasks (UTC by default; the Operations Center clock's tooltip names it beside **New tasks default to** when it differs from the server's zone), or the zone a `CRON_TZ=` prefix on its cron names. | **Approve & schedule** · **Edit** · **Cancel** |
| Change a task | The assistant wants to stop or update an existing scheduled task. Approving a stop does what **Stop** does in Background tasks: a task that is already running stops at its next checkpoint and keeps what it has done so far. A prompt change shows each edit as the text it replaces and the text it becomes, or text added at the end; the rest of the prompt is kept. A full rewrite shows the new prompt (a very long one is shortened on the card, and says so) under a warning that it replaces everything. (Without a card, the assistant can list all of your active tasks — up to 25 with prompts, or an overview above 25 — or read specific tasks by filter or id.) | **Approve & stop** or **Approve & update** · **Cancel** |
| Start a patrol · Set a timer · Change a patrol | The assistant wants to set up a patrol or timer in this chat, or change one (see [In-chat patrols and timers](#in-chat-patrols-and-timers)). The card says it in words: the patrol or timer by name, how often it repeats and in which time zone (for a timer, how long after you approve it goes off), its run limit, whether each run rereads the whole chat (when the assistant sets that), and the instructions each run is given. A change names the patrol or timer and shows each setting it changes as before → after. Its instructions are marked unchanged when they are the ones it already has, and as new instructions when they differ. A change does not resume a paused patrol or timer, and the card says so. Unless the assistant asks for a second patrol, a new one takes the place of your patrol in this chat if you have one: approving gives it the new name, instructions, schedule, time zone and run limit, and resumes it if it is paused, so the card shows it as a change of that patrol. The call's own arguments are under **Details**. | **Approve** · **Cancel** |
| Enable MCP connector? | The assistant needs one or more connected bundled optional MCP connectors that are not yet turned on in this conversation. The card marks each one **Read-only**, **Write-capable**, **Read and write**, or **Access not declared** (not every tool is marked read-only, so assume it can make changes), says that it applies to this conversation only, and names any requested connector that was already on. Approving turns them on for this conversation and continues the reply with their tools mounted (unless the conversation's hourly auto-resume cap or input queue limit has been reached, in which case a notice is posted and the newly enabled tools take effect on your next message); when **Auto-approve** is active in the conversation, the assistant enables connected bundled optional connectors without stopping on a card and continues automatically when within those limits. | **Approve & continue** · **Decline** |
| Run an action | Any other connector action that changes something, such as updating a record in an external system. The card names the action, the system it runs against, and the arguments it was called with. A deployment can make it read in plain words instead: **APPROVAL NEEDED** with the countdown, a title, the record with its id and a link (**Open in …**), each change as before → after, and warnings such as "Deal is Active" as badges, with the raw arguments under **Details**. Long lists show the first 10 with **Show N more**, and a search box when there are more than 25. | **Approve & run** (**Approve** on a plain-words card) · **Cancel** |

Three rules for every card. **Read what is about to happen**, not just the
button: the card exists to tell you. **Cancel is free**: the assistant continues
without doing the thing, and you can ask it to try a different way. **Cards
expire**: a card left unanswered times out to no, and the transcript records that
it did. By default an action card waits a day (24 hours), and a conversation or
workspace can extend that up to 7 days. The countdown on the card shows the time
left, for example **23h 59m**.

After you approve, the card shows what actually happened: it ran, it failed, it
is still running, or its outcome is not recorded. The last one means the action
**may have taken effect**: it ran out of time or lost its connection after the
request went out, or fleet restarted while it ran, or it is an older card from
before outcomes were stored. When an email ran out of time or lost its
connection, its card says **Email may have been sent**. Check in the other app
(or ask the assistant to look it up) before you run it again. A plain-words card says it in one
line (**Applied**, **Not applied**, **Declined**, **Timed out — not applied**),
with the action's own result underneath and the records under **Details**.
A deployment can also have chosen actions report their own outcome. The
finished card then says what happened in one line ("Created 1 Index Exchange
deal · verified"), with a row per record: its name, its ids, a status
(**Done**, **Not applied**, **Check didn't match**, **Needs a check**,
**Outcome unclear**, **Already done**, **Not run**), and a link. The raw
result moves under **Details**. **Needs a check** means the record was
applied, but a later step for it failed (for example the deal exists, but its
exclusion list was not added); its note says what, and it is not offered for
retry, because the record already exists. When some records failed, **Retry failed (N)** asks the assistant
to try only those again, and the retry comes back to you as a new card to
approve: nothing runs from the click. A record that may already exist is never
offered for retry. An action that ran without asking can say what it did the
same way ("Campaign ID ELC07375 allocated"). A still-running card is not a new
decision: Cancel, Edit, and the expiry countdown are withheld, and **Check
result** fetches the outcome without running the action twice. In terminal chat
the same flags apply: `/approve <id>` on a running card retrieves the result;
an unknown historical outcome is an error, not success.

By default an approved connector action (a **Run an action** card, or an email
send) has a minute to finish. A deployment can give a slower connector's actions
longer (creating or updating a record in an external system, for example), and
such an action that is still running after about 50 seconds shows as still
running straight away rather than holding the page: use **Check result** a
little later to see how it ended. Shell commands and task cards keep their own
limits.

A deployment can also have chosen actions **report their progress** while
they run (creating many records in an external system, for example). Their
running card then shows a bar and a line such as **12 of 24 · creating deal
12**, refreshed every couple of seconds while the tab is open and still there
after a reload, and it switches to the outcome by itself when the action ends,
without **Check result**. If you have turned on browser notifications
(**Settings → General → Browser notifications**), you also get one when
such an action finishes (**✓ Done**, **✗ Not applied**, or **⚠ May have been applied, please check**,
with the chat's name and the action), and one when the assistant could not carry on by itself after a card
was approved, declined or timed out; clicking it opens the conversation, in
your Chat tab if you have one open (it reloads, so an unsent message there is
lost) or in a new one. Safari on
a Mac does not open new tabs from notifications, so there it opens, after a
moment, in the Fleet tab you used last, which reloads too; with no Fleet tab
open, the click opens nothing.

Browser notifications go to the account that turned them on in that browser.
Signing out from the account menu turns them off there, so the next person to
use the browser does not get yours; closing the tab or letting your session
lapse does not, so sign out on a shared computer. The switch shows whether this
browser gets **your** notifications: if someone else turned them on in it, or
they are no longer on record for you, it reads off, and you can turn it on
again.

Your deployment can also send **out-of-band approval alerts** — for example, an
email or a Slack message — whenever a blocking approval card is waiting for your
decision. These alerts are sent directly by Fleet without running the assistant,
include a link back to the conversation and the action waiting on you (never the
staged arguments), and use a short per-conversation cooldown (60 seconds by
default) so a batch of cards staged together sends one alert instead of several.
Which channels are active depends on how your deployment is configured (and, for
a per-user channel like Slack, whether you have connected it under **Settings →
Connections**).

Alerts addressed to individual people go only to accounts that can currently
open the chat: a missing or disabled account (including the chat owner's) is
skipped. When a rule alerts Multiplayer **participants**, listed participants
are notified only if their accounts are enabled, are not Viewers, and have not
been removed from the chat (being on the chat's team is not required). If the
chat is archived or in **Lockdown** (including when the deployment enforces
server-wide Lockdown), Multiplayer participants are not alerted and only the owner and acting user are eligible. Shared-channel rules
that deliver once per conversation are unaffected by individual account status.

You can mute all approval alerts — or turn off individual channels such as email
or a shared Slack channel — for yourself under **Settings → General → Approval
alerts** without affecting teammates. Administrators can add, edit, reorder,
test, disable, or reset workspace approval alert rules to the bundle defaults
live under **Settings → Admin → Approval alerts**. You can also press `/` or use
the search bar at the top of **Settings** to jump straight to any personal or
admin setting.

**Approving from Slack.** If your administrator has connected Slack, **Settings →
General** has a row called **Approve from Slack**. Press **Link Slack**, then
type the command it shows (`/fleet link` and a code) in any Slack conversation.
The code works once and expires after 10 minutes. From then on the Fleet bot
sends you a direct message when a card waits for you, with **Approve**,
**Reject** and a button that opens the chat. A few things to know:

- The message shows the whole request, such as the full text of an email, and
  stays in your Slack history. Formatting and images in an email are not shown.
- **Approve** is missing when the message cannot show all of the request, or when
  the card has choices Slack cannot show, such as rows to untick or a schedule.
  A long email is one case. Another is an email with a design: colours, fonts,
  pictures, buttons or a table, or a formatted one in Hebrew or Arabic. An email
  of plain paragraphs, lists and links can be approved in Slack. Open the chat to
  approve the others.
- Attached files are listed by name and size. What is in them is not shown, so
  open the chat if you want to look first.
- The **Private** box of an email is only in the chat. Approve the email there
  if you want to change it.
- To change an email before it goes out, use **Edit…** on the card in the chat.
  The message in Slack then shows the email you sent. **Approve** in Slack sends
  the email as the message shows it: changes you have open in the chat are not
  sent, and the card there says so and keeps your text.
- For a chat in **Lockdown** the message only says that something is waiting.
- A press counts for that one action, never for the rest of the chat. If the
  card was already answered or has expired, the message says so and nothing runs.
- The card in the chat then says **Approved in Slack** or **Rejected in Slack**.
- The switch in the same row turns the messages off, and **Unlink** (or
  `/fleet unlink` in Slack) ends the link.

If you do not see the row, Slack is not connected in your deployment.

**Approving from Microsoft Teams** works the same way, if your administrator has
connected it. In **Settings → General**, press **Link Microsoft Teams**. Then
open your chat with the Fleet app in Teams and send it the message shown (`link`
and a code). The messages arrive in that chat. To end the link, press **Unlink**
or send the app `unlink`. If you link both Slack and Teams, both get a message:
the first answer counts, and the other message loses its buttons.

A deployment can also **group** chosen actions (booking the same plan in
several external systems, for example): when the assistant asks for two or
more of them in one reply, they arrive as one card titled **N actions to
approve**, one row per action, each with a checkbox, its own plain-words card
or arguments, and the account it runs as. **Approve all (k)** runs the k checked
actions and declines the unchecked ones in one decision; **Cancel all**
declines them all; **One at a time** shows the usual separate cards instead.
An email in the group has its own **Edit…**, which opens it as a separate card;
**Approve all** is off while a checked email has changes you have not sent.
The countdown shows the earliest deadline among them; if it expires, the banner
offers **Review one at a time** so you can switch to the individual cards,
retry any expired actions, and decide any that are still pending. Once decided, each action
shows its own outcome card (running, applied, declined), exactly as if you had
decided it on its own card.

A deployment can also let you **stop** chosen actions while they run (a plan
working through many deals, for example). Their running card then has a
**Stop** button: it asks the connector to stop after the record it is on,
and the card reads **Stop requested** until the action ends. Whether it
stopped there is up to the connector, so the finished card's result says what
ran; a finished card with no outcome summary of its own is titled **Stop
requested**, never **Applied**. Where the connector does summarise its
outcome, the finished card says how far it
got (for example "Stopped after 12 of 24") and offers **Run the remaining N**,
which asks the assistant to run the records it never reached; that comes back
to you as a new card to approve. If the connector does not support stopping,
the action runs on to its end and the card says so in its result.

A deployment can also let you **leave records out** of one action that covers
several (a plan that updates many deals, for example). Its plain-words card
then has a checkbox on each record, all ticked, and a count such as **3 of 3
selected**. Untick a record to leave it out: it greys out and reads **Left
out**, and the button becomes **Approve 2 of 3**, which runs the action for the
ticked records only, in one click. Nothing else about the action changes, and
it can never add a record you did not see. Unticking every record turns the
button into **Decline**. On a grouped card each action's records have their own
checkboxes, and an action with none ticked is declined. After you approve, the
card says **Approved 2 of 3 · 1 left out** and marks the left-out record, and
the assistant is told which ones you left out. In terminal chat, `/approve`
approves the whole action.

A deployment can also have the assistant **carry on by itself** once you decide
a card for chosen actions (updating a record in an external system, or a
click or form entry in the browser, for example), so it can check the result and continue without you typing "done";
and if an action you approved fails with an error (and you did not press
**Stop**), the assistant automatically starts one recovery turn to diagnose the
error and fix or retry it gracefully.
An action that **may have taken effect** (it ran out of time after it was sent,
for example) is not treated as failed: nothing is run again, and nothing
starts by itself unless the action is one chosen to carry on. The assistant is
then told to look up what happened first.
A couple of seconds after you approve, decline, or the card times out — or,
for an action that was still running, once its result is in — a new turn
starts on its own. It opens with a muted **Continued automatically after an
approval — not typed by you** line (**Show** reveals the exact note the
assistant was given). After you approve or decline in the open chat it streams
like any reply; a turn started because a card timed out appears when you come
back to the tab or reload. If several such cards are
waiting, it waits until you have decided them all and then continues once. If
a turn is already running, it waits behind it as an **auto-continue** item in
the queue under the composer, which you can remove. It never approves anything
on your behalf: anything it then wants to do that needs approval shows a new
card. By default a chat continues on its own at most 10 times an hour; past
that, or if fleet restarted before it could continue, a short note in the chat
says so and you send a message to carry on.

Some cards carry a checkbox that widens your decision to every later call of the
same kind in this conversation, turning the button into **Approve + allow all**.
Leave it unticked unless you know exactly what the rest of the conversation will
do. A deployment can turn the checkbox off for actions that need your decision
every time; their cards have no checkbox, and each call shows its own card. You
can also set the conversation's **Approval mode** under **More options** (`•••`)
in the composer toolbar (even while a reply is streaming): **Manual** asks on
every critical tool, **Auto-approve** shows a lightning-bolt badge on the
toolbar and runs session-approvable connector actions and shell commands without
stopping on a card, and **Autonomous** (after confirming the Autonomous risk
prompt) shows an amber **Autonomous** badge and runs live platform actions,
optional connector activations, self-addressed owner emails, and eligible
prefilled forms (after a 10-second countdown you can pause) without pausing
while recording durable receipt and result cards in the chat (external
messages/invites, scheduled-task and patrol schedule changes, destructive
storage or permission changes, bundle-blocked actions in
`agent_policy.critical_tool_autonomous_blocked`, and `git push` still ask, and
only turns sent by the conversation owner use Auto-approve or Autonomous). Cards are not for exploring what an action would change; ask the assistant to
describe the change first, then approve the card once you agree with it.

Which tools are gated and which merely report is set per deployment, not by the
assistant, and it is worth knowing which is which for anything that touches a
system outside the conversation. Your administrator can tell you. The card of
an action that ran without asking is a receipt, not a decision, whatever kind
of card it is: it is marked with a notebook icon, and its title says the action
ran without asking ("Enable MCP connector · ran without asking"; an email to
yourself, or to people you
[chose not to be asked about](#stop-being-asked-about-the-same-recipients), reads
**Email sent without asking**). The card appears as the action
starts, so until it finishes the card says it is still running (an email to
yourself reads **Sending without asking…**, another action "… · running
without asking"), with no ✓, and then what became of it. The card of an action that ran
without asking and then failed says it failed, not that it ran, including when
the service it called refused the request. When it cannot be known whether such
an action took effect (the connection dropped or timed out after the request
went out, or the service reported an error of its own), the card says its
outcome is unknown instead: check the other system before running it again.
The same goes for an action that was still running when Fleet restarted: after
the restart its card says its outcome is unknown, not that it ran.

### Edit an email before it is sent

When a **Send this email?** card has a typo or the wrong recipient, press
**Edit…** and correct it there, instead of asking the assistant to write it
again. You can change **To**, **Cc**, **Bcc**, **Subject** and the body, then
press **Send edited email**. **Cancel edit** goes back to the email as it was.
The sender and the attachments stay the same.

- If something is wrong (an address that is not one, an empty subject, a rule
  of the email service), nothing is sent: the card says what to change and
  keeps your text.
- The body keeps its format. A plain-text body stays plain text. A simple HTML
  body is edited as HTML, with a preview below as you type. An email with a
  designed layout can have its recipients and subject changed, but not its
  text: press **Cancel** and ask the assistant for that. The text of a template
  email that is not on the card cannot be edited either. Nor can recipients or
  text that the email carries a second time in another field: the card shows
  that copy and says so.
- Your changes stay on the card when you scroll away or open another chat, but
  not when you reload or close the page. If the card times out, or is decided
  in another window first, your changes are not sent; the card says so and keeps
  your text there to copy.
- An edit is for that one email. It does not change later ones, unless you also
  tick [**Don't ask again**](#stop-being-asked-about-the-same-recipients).

The card then shows the email as it was sent, marked **Edited**, with the
replaced parts under **Original email**. The assistant is told what you
changed. An email without **Edit…** cannot be edited on its card in your
workspace.

If the email service refuses an email you sent from its card, edited or not, the
card says **Send failed**, with **Not sent** and the service's reason below. If the
service's answer leaves open whether the email went out (an error of its own, or
no answer in time), the card says **Email may have been sent**: check before you
send it again.

### Stop being asked about the same recipients

When a chat keeps writing to the same people, such as a patrol that sends a client
its weekly numbers, you can stop answering the same card. On a **Send this
email?** card in a chat you own, tick **Don't ask again in this chat for these
recipients** and choose:

- **Only** the addresses on this email. This is what it starts from.
- **Anyone with an address at** their domain, such as `client.example`. Addresses
  where anyone can get one, such as Gmail, Outlook, Google Groups or a private relay,
  can only be allowed one by one. Fleet does not know every such service, so choose a
  domain only when it belongs to the client.

Then press **Send**. If you edited the recipients, the choice is about the ones
you wrote. If you change **Private** on the card, the box is not there: the next
email would not have that change. From then on, emails in this chat that go only to them, or to you, are
sent without a card, in every approval mode.

- The card comes back for anything else: one more recipient, also in Cc, Bcc or
  the reply address; another domain, a subdomain or a look-alike; a name written
  beside the address; another sender or email account; a template; or anything
  unusual in the email, such as a line break in the subject.
- Up to 20 emails in 24 hours go this way in one chat. After that the card comes
  back and says why.
- Each one leaves a card, **Email sent without asking**, with the email and the
  address or domain that allowed it.
- It works for messages you send here and for your own patrols in this chat. In a
  Multiplayer chat, emails from other people's turns still ask, and so do turns
  started by an administrator, a webhook, an API key or the terminal.
- Only you can turn it on, by pressing **Send** here with the box ticked. The
  assistant cannot do it for you.

To be asked again, press **Remove**: on such a card, in the chat's **Patrols &
timers**, on the [Patrols page](#the-patrols-page) when you expand the patrol, or
under **Settings → General → Emails sent without asking**, which lists every chat.
It also ends when the chat gets a new owner or is deleted, when your account is
disabled, and when an administrator changes the instructions or the name of a patrol
in the chat. After an administrator's change the chat shows a line that says so. A
copy or branch of the chat starts without it.

If a card has no such box, the choice is not possible for that email or your
workspace keeps it to a decision each time.

### Two gentler cards

**Memory suggestions.** When the assistant learns something worth keeping about
you or your work, it suggests a memory under the reply: **Save** or **Skip**.
Several suggestions share one bar, such as "3 memory suggestions": **Review**
opens the list, and **Dismiss all** skips every one. In the open list, **Save
all** saves them together, except one marked **Replaces:**, which would retire a
memory you already have and so needs its own **Save**. If one cannot be saved, it
stays in the list and says why. Once all are answered, the bar shrinks to a line
such as "2 saved, 1 dismissed".

In a project, one choice covers the whole list, **Save to: My memory** or
**Team learnings**; inside a project shared with your team, Team learnings is
preselected and you can flip it. A Multiplayer chat in no project offers
**Team learnings** too, with a choice of project if your team shares several.

If you are in a team, each suggestion also has a **Use in team chats** box. It
starts ticked in a chat shared with your team and nobody else, and in every chat
if an administrator has made team chats Multiplayer by default. See
[Memory and projects](#7-memory-and-projects).

**Model suggestions.** When a question is heavier than the current model handles
well, or a reply clearly struggled, a card offers **Switch & retry** (when the latest turn was your own
message), **Just switch**, or **Dismiss** (unless the reply is already waiting on an action
approval card). Declining costs nothing. Once you dismiss one, Fleet doesn't offer
another on its own for the rest of that chat, and if you dismiss two of Fleet's own
suggestions within 14 days, it stops offering them in all your chats for 14 days.
The assistant can still ask for a switch itself, but not until you have sent a few
more messages. You can always change the model yourself or use **Retry with**. If you
switch and later move back to the fast model, a suggestion can appear again.

### Interactive cards

When a visual answer works better than prose, the assistant can build a card on
the spot: a form that collects several details at once, a list of items you can
add to, duplicate and remove, options it fetched from a connected system, a
checklist of what passed and what needs fixing, a table to pick rows from, a
chart, or a small calculator whose totals update as you type. It decides when a
card helps; you can also simply ask for one ("give me a form for this").

- **Fill it in, then press its button.** Fields marked with a red asterisk are
  required; the card says how many need fixing and takes you to the first. A
  **Fix** link next to a checklist line jumps to the field it is about. Self-contained calculators, checklists, and what-if cards update their totals, charts, and progress bars live as you adjust inputs without needing to send a message, and may offer a copy button (**Copied**) to copy a formatted summary to your clipboard or a **Reset** button to restore default values. Once you change any input on an editable card, **Reset** also appears in the card's header (whenever no usable reset button is shown in the footer) to put the starting values back and clear any saved draft.
- **Your answers become your next message.** Pressing a button sends what you
  entered as an ordinary message, shown as a compact summary of the card's name,
  the button you pressed and your answers (**Show what was sent** reveals the
  exact text); if it could not be sent, the summary says **Not sent** and the
  card stays open to try again. The card itself never acts: the assistant reads your answers and
  carries on, and anything it then does that needs approval still shows its
  usual approval card.
- **Some buttons ask first.** A button that asks a question before sending
  shows **Yes** and **Back** in its place; **Back** (or `Escape`) returns
  without sending.
- **A sent card locks.** It keeps your answers on screen. **Edit and resend**
  unlocks it to change something and send again; **Cancel edit** puts back
  what you sent.
- **A card waits for its answer to arrive.** If the assistant is still
  replying, or the connection dropped as you pressed the button, the card
  shows **Sent · … — waiting to reach the assistant** and keeps its buttons and
  fields off so you do not send twice. **Unlock** frees them if you want to
  send again anyway. If your answer never arrives (the connection recovers and
  it is not there, or you remove it from the queue under the message box), the
  card unlocks by itself and says **Not sent. Try again.**
- **An optional single choice can be undone.** A list of round options shows
  **Clear choice** once you pick one, and a table you pick one row from shows
  **Clear selection**, if the question is optional. A table where you can pick
  several rows has a checkbox in its header to select or clear every row at once.
- **Updated cards replace older ones.** When the assistant checks your answers
  and comes back with a corrected version, the earlier card collapses to a
  one-line note (**Show** opens it), with any problems marked on the new card's
  fields.
- **Unsent answers are kept in this browser** while you scroll or reload, until
  you send them, for up to 7 days and for the 20 cards you edited most recently.
  Sending from a card leaves whatever you are typing in the message box alone.
- **Very large answers are not sent.** If your answers (usually a long pasted
  list) are too big for one message, the card says so and sends nothing.
  Shorten the list and press the button again.
- **Cards from before a compaction are read-only.** Once a conversation is
  compacted (see [Long conversations](#long-conversations)), a card from the
  summarized part can't be answered, because the assistant no longer has that
  card's details. Ask it to show the card again.

Interactive cards appear only in Chat in the web app. Scheduled tasks never show
them. Terminal chat names the card and points you to the web chat; editor
clients connected over ACP show only the raw tool call, so open the
conversation in the web app to use the card. A shared or read-only view shows
the answers you sent but not the card.

## 7. Memory and projects

Two ways to give the assistant context it keeps. Memory is yours and travels with
you into every conversation. A project is shared with your team and shapes every
conversation inside it.

### Memory

A memory is a short fact the assistant is given at the start of every one of your
conversations: a preference, a standing rule, a piece of context about your work.
Your memories are personal: nobody else's messages use them. In a chat you share,
see [Memories in shared chats](#memories-in-shared-chats). Whoever runs your
fleet server can read, change and remove them. A project adds a
second, shared kind, covered below.

The assistant is given at most 50 of them at a time. If you have more, your
pinned memories and standing rules (preferences, constraints and who you are)
come first, up to 30, and the rest are the ones that best match your message.

Memories arrive five ways:

- **You type one** into the manager.
- **You ask for it.** Tell the assistant to remember something and it suggests
  the memory for you to **Save** or **Skip**.
- **You keep a reply.** **Save to memory** in the footer of any reply saves what
  the assistant just said.
- **The assistant suggests one** it noticed in what you typed. By default this is
  on. It suggests at most two after a turn, stops while three in a conversation
  wait for your answer, and does not suggest again what you skipped, for as long
  as that conversation exists. After three skipped in a conversation it stops
  suggesting there; you can still ask it to remember anything.
- **It is saved for you.** A preference, a rule or a fact about who you are that
  you type is saved without asking, by default (below).

A suggestion is not used in any chat until you save it.

Open **Memories** from **More options** (`•••`) in the composer or under **Settings → Memories**. Inside a project chat, the manager has two tabs, **My memory** and **Team learnings**; a team learning you are writing or editing stays while you look at **My memory**, until you close **Memories**.

**Suggestions** still waiting for an answer, from any chat, are at the top, each
with **Save** and **Skip**, and **Dismiss all** for the lot. **Save** here always
puts them in your own memory; to save one to **Team learnings**, use the
suggestion in its chat.

Above the list, a summary says how many memories are active and how a chat gets
them, for example "12 active memories · up to 50 injected per chat: 5 always
included, 7 matched by relevance". Filter the list with **All active**, **Always
included**, **Matched by relevance**, **Expired** and **Retired** (and **Team
chats**, if you are in a team), by kind, or by searching. **Auto-extracted**,
shown once there are some, lists what the assistant noticed in your messages,
saved automatically or by your **Save**.

Each memory shows where it came from (**Manual**, **Saved from chat**, or
**Auto-extracted from chat**) and offers these actions:

| Action | What it does |
| --- | --- |
| **Pin** | Given to the assistant before any other memory, and protected from being replaced by a newer memory. Use it for the rules that must never lapse. |
| **Retire** | Keep it for the record, stop giving it to the assistant. Retiring does not claim the fact stopped being true; it stops it being cited. The right move for anything stale. |
| **Restore** | Bring a retired memory back into use. |
| **Extend (+30d)** | On an **Expired** memory, one whose end date has passed and which the assistant no longer gets: use it again for 30 days from today. |
| **Clear expiry** | On an **Expired** memory: use it again, with no end date. |
| **Use in team chats** | If you are in a team: let the assistant use this memory in chats your team can read. It gets a **Team chats** badge. **Stop using in team chats** takes it back. |
| **Move to team learnings** | Move a personal memory into a project's team learnings so every member's chats in that project get it. It moves rather than copies: the memory stops applying to your conversations outside the project, and it is not given to the assistant twice inside it. If a rule should follow you everywhere and also serve the team, keep the personal memory and add a team learning separately. If you are in several projects, you pick which one. |
| **Delete** | Remove it entirely, after a second press on **Confirm delete**. |

Two switches in the manager are yours alone:

- **Suggest memories from my chats** is on by default. Turn it off and the
  assistant stops suggesting on its own; asking it to remember something still
  works.
- **Auto-save my preferences & rules (with Undo)** is on by default. A
  preference, a rule or a fact about who you are that you typed yourself is
  saved without asking. The reply then shows **Saved to memory** with what was
  saved, **Edit**, which corrects the wording there, and **Undo**, which removes
  it. Turn it off if you prefer to confirm each suggestion first. Saved in a chat that only your team can
  open, or in any chat but a Lockdown one where team chats are Multiplayer by
  default, it is used in team chats too, and the line says so. It never replaces or retires a memory you
  have, and does not run in a project shared with a team. Something close to a
  memory you have, a suggestion still waiting or one you skipped or undid is
  suggested rather than saved. It needs suggestions to
  be on. The **Saved to memory** line goes when you reload the page; the memory stays in the
  manager, where you can delete it.

**Clean up & consolidate** appears once you have two or more memories. The
assistant reviews them, which can take up to 30 seconds, and lists what it would
**Retire**, **Merge** or **Pin**, each with its reason and the memory now and
after. Untick what you disagree with, then press **Apply**. Nothing changes before
that, and nothing is deleted: retired and merged memories are under **Retired**,
where you can restore them. Read a merged sentence before you accept it, since a
detail can get lost. With more than 200 memories, only the pinned and newest are
reviewed.

> **Good memories are rules, not data.** "Deal names may contain intentional
> typos; never correct them" is a memory. Today's spend figure is not. Memory is
> for how you want work done; the data belongs in the sources.

### Memories in shared chats

In a chat other people can read, the assistant may repeat a memory in a reply. So
which of your memories it uses depends on who is there:

| The chat | Your memories it uses |
| --- | --- |
| Only you can open it | All of them |
| It is shared, but only you have written in it | All of them |
| Others have written in it, and only your team can open it | Those you marked **Use in team chats** |
| People outside your team can open it, including through a public link | None |

A shared chat inside a project your team shares, or inside someone else's
project, counts as one others have written in. So does a chat that was handed to
you, or that you branched from someone else's. Team learnings are used in every
case. The assistant uses the memories of whoever sent the message, never another
participant's.

**While only you have written in a shared chat, the assistant may still bring up
any of your memories where others can read it.** If that matters, make the chat
private.

Opened from a shared chat, **Memories** says which of these applies. To allow many
memories at once, filter the list to the ones you mean and press **Use N memories
in team chats**, then press it again to confirm. Under the **Team chats** filter
the same button stops using them there. If you change team, none of your memories
is allowed in the new team's chats until you allow it.

By default a memory you add is not used in team chats until you say so. If an
administrator has enabled **Multiplayer team chats by default**, it is the other
way around for anyone in a team: the **Use in team chats** box starts ticked, and
memories saved from a reply, in the Patrol Launchpad or automatically are used in
team chats too. Untick the box, or press **Stop using in team chats** on the
memory, to keep one out. Memories you saved before that stay as they were.

### Projects

A project is a workspace for a body of related work: an account, a campaign, a
family of reports. It carries **instructions** that every conversation inside it
follows, and **team learnings**, a shared memory that every member can read and
add to. Any conversation in the project, whether started there or moved in later,
has both in place, so a team working on the same thing does not re-explain itself
chat by chat. Conversations inside a project are exempt from the expiry rule.

Every private conversation in a project is fed three layers of context, in this
order: the project's instructions, its team learnings, then your own memory.
A shared conversation (team-shared or Multiplayer) gets the first two as well, and
of your own memory only what
[its audience allows](#memories-in-shared-chats).
Instructions are set by the owner alone; team learnings are written by any
member.

### Setting one up

**New project** (in the **+** menu at the top of the rail) asks for a name, an
optional set of instructions, and **Who can see it**: **Only you** (a private
project) or your team. Shared with your team, everyone on it sees the project's
instructions, its team learnings, and any chat shared with them — but each chat
stays **Only you** until its owner shares it. You need to be on a team for the
team option to be available. Teams are set up in **Settings → Team** and members
are added by an admin, or, when your deployment signs in through central Auth,
both are done there by an administrator. Creating a project lands you on its home. The same choices
are reachable later from **Project settings** (the gear on the project home, or
the project's menu in the rail), which only the owner can open.

The project's owner can hand it over with **Transfer…** to another member, so a
project outlives its creator's involvement; transfer is available once the
project is shared. You keep using the project as a member of its team; if you
have left that team, handing it over also ends your access, and your chats in
it become temporary again — the transfer panel says which applies. Deleting a project asks first and names what goes with it:
its team learnings, and how many people's chats leave it and become temporary
again, with **Export first** offered. Switching a shared project to **Only you**
shows, before you save, how many shared chats become Only you and how many
teammates' chats move back to their own unfiled chats. Nothing in either case
deletes a conversation; chats always stay with their owner.

### The project home

The rail lists every project you can see: pinned ones in **Pinned**, the rest
under **Projects**, the ones you used last first: a project moves up when you
chat in it, and one you just created starts at the top. Teammates' chats do not
move it, and projects with none of your chats come at the end. To list the
projects edited last first instead (renamed, or their settings or sharing
changed), turn off **Projects you used last first** in
[Customize](#customizing-your-sidebar). **Projects** shows eight, with
**All N projects** for the rest; the rail scrolls as one list, so no section
scrolls on its own.

Open a project from the rail to reach its home. Its title carries a pill saying
who can see it — **Only you** or **Shared with** your team; in a shared project
the pill explains what the team sees. Until you have shared a chat in the
project, a short **getting-started card** walks the next steps (share the
project, add instructions, share a chat), each with a button that does it. The
**×** hides it for now; in a personal project, **Keep personal** hides it for
good. Then, top to bottom:

| Area | What it holds |
| --- | --- |
| **Your chats** | Your conversations in this project, with how many are shared with the team and a search box scoped to it. Each row has a pill, **Only you** or your team's name (plus a **Live** badge when **Multiplayer** mode is on): switch it to share the chat (and its files) or to stop sharing it; **More sharing options…** opens the share dialog. In a shared project, **New chat** asks whether the new chat starts as **Only you** or shared with the team. |
| **Shared by your team** | Conversations your teammates have shared into this project, with the owner and date. Open a read-only shared chat to read or branch it, or open a chat marked **Live · Multiplayer** to join the live conversation directly; see [Sharing with your team](#sharing-with-your-team). A row you have already branched says **You branched this**, and still opens the owner's live chat. |
| **Instructions** | The standing instructions. Editable by the owner. |
| **Team learnings** | One row per learning, each with who wrote it and when. **New team learning** adds one. The row menu holds **Pin**, **Edit**, **Retire** or **Restore**, and **Delete**. The same list is the Team learnings tab of the memory manager, so you can tend it without leaving a conversation. |
| **Sources** | Files, grouped by chat. In a shared project, **From your team** comes first — the files teammates shared, each downloadable — then **Your chats**. Each of your groups shows how many files it lists and, for a chat shared with the team, how many of them are shared; the toggle on a file shares or unshares it, and the arrow downloads it. Files you uploaded and your personal skills never appear here; neither do hidden or internal files (names starting with a dot) unless the assistant presented one to you in a reply, and never a name starting with `.fleet-move-` (see **Files the assistant makes**). Copies that came with a branch are labeled **Your copy**. Each section lists the 50 most recently active chats with files; past that, the panel says it is showing the newest files only. |

Permissions in one line: **members manage their own learnings; the owner manages
all of them.** Retire is the polite default when a learning stops being true. It
stops being given to the assistant, and the record of what was learned and by
whom survives. When an administrator deletes the account of someone who wrote a
learning in your project, the learning stays, with **(deleted account)** as its
writer, and only the owner can change it.

> **What belongs in team learnings.** The same test as personal memory, applied
> to the team: rules and context, not data. "The client wants deal names shown
> exactly as they appear in the source report" is a learning. This week's numbers
> are not. A learning that everyone on the project keeps re-stating in chat is
> the one to write down.

Any existing conversation can be filed into a project with **Move to project**,
and taken out again with **Remove from project**, which confirms that the chat
becomes temporary again and offers **Pin it and remove** so nothing expires by
accident. If a project is more structure than you need, **labels** are the
lighter option: tag conversations from their menu, then choose **Filter by
label** in the menu beside the **Chats** heading.
Labels organize; they carry no instructions or learnings.

## 8. Keeping, shaping, and sharing conversations

Every conversation in the rail has a menu behind the `⋮` button that appears when
you hover over it (on a touch screen it is always shown). The menu is the same
on every page. From a page other than Chat, an item that needs one of Chat's
dialogs (sharing, downloading, a patrol, archiving, deleting and so on) takes
you to Chat and carries on there; **Pin**, **Rename** and **Labels** happen
in place. Here is everything in it, in order.

| Item | What it does |
| --- | --- |
| **Pin** | Keep it indefinitely and show it under **Pinned**. Pin anything you would mind losing. A chat in a project has no **Pin**: it is kept with its project. |
| **Move to the top** | Keep it among the top items of the rail, above your lists; it reads **Remove from the top** once it is there. See [Customizing your sidebar](#customizing-your-sidebar). |
| **Rename** | By default, conversations take a title from their first exchange. A chat made for a patrol by the Patrol Launchpad, by a persona's **Start patrol**, or by **A new chat** on the Patrols page when you give the patrol a label keeps the patrol's name instead, and a name you give is never replaced by an automatic one. Rename the ones you keep so the rail reads as a list of work, not a list of first sentences. |
| **Move to project** | File it under a project. The conversation picks up that project's context from its next turn. |
| **Labels** | Add or remove labels. **Filter by label**, in the menu beside the **Chats** heading, then shows only the chats that carry the labels you tick. |
| **Set as start page** | Make this chat the page fleet opens to; it reads **Remove as start page** when it is. See [Customizing your sidebar](#customizing-your-sidebar). |
| **Add a patrol…** | Opens the chat's **Patrols & timers**, to put it on a schedule; it reads **Patrols…** once the chat has one. Not offered on a sealed chat. See [In-chat patrols and timers](#in-chat-patrols-and-timers). |
| **Make a background task…** | Ask the assistant to turn this conversation into a scheduled task. See [From chat to a task](#10-from-chat-to-a-task). |
| **Save as workflow…** | Turn the whole conversation into a reusable workflow template in the prompt library or a personal **Agent Skill (`/skill-name`)**. See [From chat to a task](#10-from-chat-to-a-task). |
| **Share…** | Opens the share dialog: sharing with your team first, then **Share outside your team** (a public link). See [Sharing with your team](#sharing-with-your-team). |
| **Download chat…** | Export the conversation in one of three formats: **Web page**, which opens in any browser, looks like the chat, and prints to PDF; **Text document**, for pasting into email, Word, or Docs; or **Raw data**, the complete record for developers. **Include the agent's work** adds the tool calls, results, and reasoning; it is off by default so a long chat downloads as the conversation, not its machinery. |
| **Transfer ownership…** | Hand the chat to someone else; see **Transferring a chat** under [Sharing with your team](#sharing-with-your-team). Not offered on a sealed chat. |
| **Archive** | Put it away without deleting it. Archived conversations never expire and can be unarchived from **Archived**, at the foot of the **Chats** list. Archiving pauses the chat's patrols and timers and cancels a prefilled form's Autonomous countdown, so a chat nobody is reading stops running; the patrols and timers stay paused when you unarchive it, until you resume them from the Patrol bar. A reply still being written when you archive the chat is not stopped: it finishes in the archived chat (press **Stop** first to end it). A teammate's reply in a Multiplayer chat is the exception: archiving ends their access, and their reply stops with it. Archiving a chat shared with your team stops sharing it (it asks first, with the number of shared files), and archiving a chat in **Multiplayer mode** turns Multiplayer off (it asks first too); when a teammate's reply is still being written, the confirmation names them. Unarchived, it comes back as **Only you**. An archived chat can't be shared with your team; unarchive it first. |
| **Delete…** | Remove the conversation and everything it produced. There is a confirmation, and no undo. For a chat shared with your team, the confirmation says what the team loses; teammates who branched it keep their copies. If the chat has a patrol or timer, the confirmation says that it stops too. Deleting also stops a reply still being written in the chat, and the confirmation says so: it asks the server, so it knows about a reply started on another device or by a teammate in a Multiplayer chat, not only one whose row shows the pulsing dot. Its button reads **Checking…** for a moment while it asks. |

To pin, label or delete several conversations at once, choose **Select
chats…** in the menu beside the **Chats** heading. Tick the chats you mean,
then use the bar at the foot of the rail: **Pin selected**, **Add label**,
**Delete selected**, and **Exit selection** to finish. If the selection
includes chats shared with your team, the delete confirmation says how many,
and that the team loses them and their shared files; teammates who branched
them keep their copies. If any of them has a patrol or timer, the confirmation
says that it stops too; if any are still replying, it says how many, and that
those replies stop. It asks the server, so a reply started on another device
counts too, however many chats are selected; its button reads **Checking…**
while it asks.

> **What expires, and when.** An unpinned conversation that is not in a project,
> not archived, not shared, and has no patrol or timer is temporary: it is
> deleted after a period without activity — 90 days by default. Sending a
> message in it starts the period again. For the last part of the period (14
> days by default) the chat is flagged: its row in the sidebar shows the days
> it has left, a line above the list counts the chats about to be deleted, and
> the chat itself carries a notice with a **Pin to keep** button. There is also
> a per-person cap on how many temporary conversations are kept at all (500 by
> default): past it the least recently active go first, and the sidebar tells
> you when you are close. Pinning, archiving, filing into a project, or
> sharing exempts a conversation from both. The files and images you send in
> a conversation are kept for as long as the conversation is; a file you
> attach but never send is removed after the same period. Nothing is sent by
> email, and a deleted conversation cannot be brought back.
>
> An administrator can also free disk space at once under **Settings → Admin →
> Server → Storage**: **Delete old data** removes the temporary conversations
> (and, with **Delete old uploaded files**, the unused uploads) idle for longer
> than the **Cutoff** in days. Pinned, archived, shared and project
> conversations are kept, as above. The cutoff is a whole number of days from
> 1 to 36,500 (100 years); a larger number typed there becomes 36,500.

### Ordering your chats

What you pin and the chats in a project start out newest first. To put them in
your own order:

- **Pinned:** press **Reorder** in the **Pinned** heading.
- **A project's chats:** open the project's `⋮` menu and choose **Reorder
  chats**.

Each chat then shows a handle and a pair of arrows. Drag a chat to where you
want it — with a mouse by any part of its row, on a phone or tablet by the
handle at its left — or press its up and down arrows, which also work from the
keyboard. Every move is saved as you make it, to your account, so the order is
the same on every device you sign in from. Press **Done**, above the list (or
`Esc`), to go back to the ordinary rows.

The **Pinned** list is one order for everything in it: a pinned project and a
teammate's chat you pinned are moved like your own chats, so a project can sit
between two chats. The full Customize panel has the same list, with arrows.

A chat you pin, or file in the project, for the first time appears at the top
of the list, above the ones you have ordered, until you move it; one you unpin
(or move out) and bring back returns to its old place. **Reorder** is offered for
up to 500 chats at a time, and not to a read-only (viewer) account, which
cannot save an order. In a project you order your own chats; each teammate
orders theirs.

The **Chats** list has a sort instead, in the menu beside its heading:
**Recent activity** (the default), **Newest first** (by when the chat was
started) or **Title A–Z**. The choice is remembered on this device. Temporary
chats expire when left alone, so they are sorted rather than hand-placed; to
give one a place of its own, pin it or move it into a project.

### On the transcript

**Edit message** on any of your own messages lets you change it and resend from
that point. While the chat's model cannot be used, or a turn is still running,
**Resend** stays off and your edit stays open until it can go. Only your latest
message can be resent, so if a newer message arrives meanwhile, **Resend** stays
off for good: copy your edit or press **Cancel**. On any reply, the footer offers **copy** and **branch**; under the
latest reply it also offers **regenerate** (ask again, optionally on a different
model) and **Retry with** the stronger model (ask again on it, and keep it for
the rest of the chat), unless that reply answers a patrol run, an automatic
continue, a message from an administrator or a teammate's message in a
Multiplayer chat. **Branch** starts a new, independent conversation
that begins with everything up to that reply, so you can explore an alternative
without disturbing the original. Branch when you want to keep both paths; edit
when the earlier version was simply wrong. The footer's two save actions, **Save
as workflow** and **Save to memory**, are covered in [From chat to a task](#10-from-chat-to-a-task)
and [Memory and projects](#7-memory-and-projects).

### Sharing with your team

Sharing a conversation with your team is how a good piece of work travels. A chat
is shared with a team only when it sits in a project shared with that team **and**
its owner shares it; sharing the project alone never shares its chats.

**The share dialog** (**Share this chat** inside **More options** `•••` in the composer, the visibility badge in the header, or **Share…** in a
chat's menu) always leads with your team and offers one button that does the
whole job for the situation you are in:

| Situation | The button |
| --- | --- |
| The chat is in no project | **Move and share** into a project already shared with your team, or **Create shared project** if there is none yet — the chat moves in and is shared. |
| The chat is in a personal project | **Share project first**, which takes you to the project home with the confirmation open; afterwards the getting-started card offers to share the chat in one click. |
| The chat is in a project shared with your team | **Share with your team**. **Includes N files · Choose…** lets you untick files before sharing. |
| The chat is shared | **Copy link for your team**, plus **Stop sharing** (which asks first and, when it can count them, says how many files stop being shared). |
| You are not on a team | Nothing to share with yet; the dialog says how to get onto one. |

**What it shares.** Your messages, the assistant's replies, and the **files the
assistant presented in its replies** (the file links in the chat) — including
files it presents later, because a shared chat is live. Files you untick stay
unshared, even if you stop sharing and share again or archive and unarchive the
chat. Files you uploaded are never shared, and files the assistant wrote without
presenting them are not shared either. Tool calls, tool results, and reasoning
are left out. In your own shared chat, each file link shows **Shared** or **Not
shared**; click it to manage files in the project's **Sources**.

It shares **read-only**: a conversation has exactly one owner, and nothing a
teammate does changes yours. Teammates see new messages as you keep working.

**The link for your team** opens only for signed-in members of your team, on the
read-only view — or, for a chat in **Multiplayer mode**, straight into the live
chat for everyone who can take part in it, so they join it instead of
branching it. Anyone else who opens it sees that the chat is shared with your
team and nothing about it; a signed-out teammate is sent to sign in and then
straight to the chat. Once a chat stops being shared, its link says so.

**When sharing ends.** A team-shared conversation always has a home: the project
it sits in. Moving it into another project shared with the same team keeps it
shared. Moving it anywhere else, removing it from the project, archiving or
deleting it ends the share — each asks first and says how many shared files go
with it. Making the project personal, deleting it, or leaving the team ends the
share too. Moving a chat into a shared project never shares it by itself; the
confirmation offers **Share with** your team. Ending the share of a chat in
**Multiplayer mode** also ends its teammates' access, and a reply one of them
is still getting stops: the confirmation (**Stop sharing**, a move, **Remove
from project**, **Archive**) names them, and its button reads **Checking…**
for a moment while it asks the server. A chat in Multiplayer mode that isn't
shared with a team (its owner has none) leaves Multiplayer mode whenever it
moves into, out of or between projects, so those moves ask first too.

**Share outside your team** is the separate public link: anyone with the URL can
read the transcript, never the files.

**Reading a teammate's chat.** Open it from **Shared by your team** on the
project home, or from a link they sent. You get the transcript with the owner's
name; shared files are live downloads, and files the owner kept back show as
locked names. Where the composer would be is one action: **Branch to continue in
your own chat**. That creates a private conversation of your own, filed into the
same project, starting with everything in the transcript, and **the shared files
come with it as your own copies** — the assistant in your branch can use them.
Your copies never change afterwards, even if the original is unshared or deleted.
When you open a chat you have already branched, a banner links to your branch and
says whether the owner has added messages since; **Branch again** starts a fresh
branch from the current version.

**Multiplayer mode.** For teams that want to jump in and work inside the same
live conversation together, the share dialog also includes a **Multiplayer mode**
section (**Turn on** / **Turn off**). New chats start as **Only you** by default,
unless an administrator has enabled **Multiplayer team chats by default** in
**Settings → Admin → Features** (`FLEET_TEAM_CHATS_SHARED_BY_DEFAULT`), in which
case new unfiled or team-project chats (outside Lockdown mode) created by team
members start in **Multiplayer mode** automatically (chats created inside a
personal project stay private until Multiplayer mode is turned on in the Share
dialog). A branch is never shared automatically: it always starts as **Only
you**, even when the chat you branched was shared or in Multiplayer mode, until
you share it yourself. When Multiplayer mode is on:

- Teammates (and anyone else added to the chat) see it in the rail, among
  their **Chats** by default, with the green dot of a Multiplayer chat, can
  open it directly in the chat view, and can send messages into the shared
  thread. It opens the same live chat however they reach it: from the rail,
  the project home, a search result, the link for your team, or the link
  back to it on a branch they made of it. Someone you removed, or who is not
  allowed to take part, gets the read-only view instead while the chat is
  shared with their team.
- A teammate's message, and the reply to it, appears in a chat you have open
  within a few seconds; you do not need to reload.
- Every message shows the sender's email above their bubble, and each turn runs
  under **the sender's own account** — using the sender's email, skills,
  per-user connector accounts, approval cards, and those of their personal
  memories that [the chat's audience allows](#memories-in-shared-chats). Because a turn's tool calls, reasoning, and token/cost summary belong to the person whose credentials ran it, turning on **Show details** shows **Turn details hidden for other users' turns** on turns started by someone else. That keeps your screen clear; it is not a privacy wall. The assistant works from the whole chat, including what it fetched on a teammate's turn, and can repeat it, so turn Multiplayer mode on only with people who may see what the chat's turns bring in.
- Only the chat's owner gets **Edit**, **Retry**, **Regenerate** and **Retry
  with** on the latest turn, and only when its message is the owner's own:
  they resend that message as the owner's words, which would run a
  teammate's words under the owner's account. Under a teammate's message,
  send a message of your own to ask again.
- By default, everyone on the owner's team (or workspace) can participate. In the
  share dialog under **People who can participate**, the owner can take someone
  out with **Remove**, let them in again with **Add back**, or invite someone
  with **Add person by email**. Someone removed is out at once, in a chat they
  already have open too: a reply running for them stops, and a message they
  send is refused. While the chat is also shared with the team, a teammate you
  removed can still read it; choose **Stop sharing** to end that.

**Transferring a chat.** To hand a chat to someone else, with its dashboard,
files and patrols, open the chat's `⋯` menu in the sidebar and choose
**Transfer ownership…**, then enter the new owner's email. They need an active
account here and can be on another team. The chat becomes theirs as soon as
you confirm; they are not asked to accept. Its patrols and timers move with it
and are paused, because a patrol runs with its owner's connectors: the new
owner presses **Resume** in the Patrol bar to start them again. The chat
becomes private to the new owner (team sharing, Multiplayer mode and any
public link are turned off, and approval mode goes back to **Manual**), and
you lose access to it unless they share it with you. Nothing in it continues
by itself for the new owner: queued messages are cancelled, and deciding an
approval card that was waiting no longer makes the assistant carry on by
itself, so they send a message to continue. An archived or Lockdown
chat can't be transferred, and a chat with a turn running has to finish or be
stopped first. An admin can also transfer a teammate's shared chat from
its `⋮` menu.

### While a turn is running

**Stop** halts the current turn; the partial reply stays in the transcript,
marked **Turn stopped.** with **Retry** on the latest turn, and it still reads
that way after a reload. A turn the platform ends early is marked the same way:
one that reaches the per-turn time limit (4 hours by default) or cost or
token ceiling, or one a server restart cut off partway, which also carries a
note saying so. When a turn ends while the assistant is using tools, a call
already running ends as its tool allows, and the calls it asked for that had
not started yet are not run: their chips are marked **not run**.
So are actions Fleet records as run without asking (in Autonomous mode, or ones
your deployment only reports): the card of one that had not started says **not
run** (an email's says **Not sent**), not that it ran.
**Answer now**, beside **Stop**, ends the work but not the answer.
A tool call already running is left to end; the assistant starts no more, and
writes its best answer from what it has gathered, saying what it did not get
to. The button reads **Answering now…** until the answer is
done. Calls it asked for that had not started are marked **not run**. Use
**Stop** when you want no answer at all. The button is there whether or not
**Show details** is on, for the chat's owner and for whoever sent the running
turn. A message you send while it is finishing waits and runs as the next turn.

Typing and sending while a turn is running does not stop it: the assistant
reads your message at its next step and takes it into account, and the message
appears in the conversation where it was read. Until then it waits under the
composer with a line saying what will happen to it ("will read this at the next
step", or "Runs after this answer" for a message with attachments, which waits
for the current answer to finish). A message the turn has not read when it ends
runs as the next turn, and waiting messages survive a reload or a switch to
another chat.

By default, once a single turn has spent about 5 credits, the assistant is told to
pause: it sums up what it has found so far, says what is still open, and asks
whether you want it to go deeper. Reply to continue (a plain "yes, go on" is
enough); it picks up in the same chat as a new turn, with its own 5 credits before it
checks in again. If the work is already finished, you just get the answer. This
is a nudge to the assistant, not a hard stop: it happens at most once a turn, the
total can land somewhat above 5 credits, and an assistant that carries on anyway is
still bound by the turn's cost ceiling. It applies only to turns a person sends.
Patrols, timers, scheduled tasks and other runs that start by themselves never
pause to ask, since nobody may be there to answer; their cost ceilings still
apply. Your operator can change the amount or turn the check-in off.

**Send now** on a waiting message stops the current answer and sends that
message right away ("Sending now…"); whatever the assistant already found or
wrote stays on screen. If the assistant is in the middle of an approved change
on a connected platform (a deal or floor update, for example), that one change
finishes first, so nothing is left half-done ("Finishing a change, then
sending"). The cross removes a waiting message. **Stop** ends the answer and
also cancels the messages waiting in the queue, so nothing runs after it.

In a Multiplayer chat, **Stop** reaches only what is yours to stop. The owner's
**Stop** ends the running turn, whoever sent it, and cancels every queued
message. Anyone else's **Stop** ends their own running turn and cancels their
own messages that have not finished, whether still queued or just starting; the
other people's turns and queued messages carry on, in the order they were sent.
When nothing running or queued is theirs, their **Stop** stops nothing.

### Messages from an administrator

A workspace administrator can send a message into your chat, for example to
ask a patrol to publish a log it keeps. It appears in the transcript as
**Message from an administrator** with their email, never as your words, and
a short note in the chat says what was changed and why. The reply runs with
your connections, and always asks you before anything that needs approval,
even if the chat is set to approve automatically. Its reply offers no
**Retry** or **Regenerate**: those resend your own last message, and this one
is not yours, so send a message of your own to ask again. An administrator can also
change one of your patrols' instructions or its schedule (how often and at
what time it runs), or pause or resume it; each change leaves the same kind
of note in the chat. An administrator can also archive or delete a chat.
Deleting it stops the reply being written, and a message sent to the chat from
then on is refused, as the chat is gone. A deleted chat stays in a recycle bin
for 30 days, so ask them to restore it if it was a mistake; a chat they delete
for good cannot be restored.

An administrator can also **pin a note** to your chat. It sits above the
conversation, titled **Note from an administrator** with their email, until
they remove it. Press **Got it** to tell them you have read it; the note then
folds to one line that opens again when you click it. In a Multiplayer chat
everyone in the chat sees the note, and the first **Got it** counts for the
chat. The note is not part of the conversation: the assistant never reads it,
so typing a reply in the message box will not reach the administrator.

To help you, an administrator can read your chat. They cannot type as you or
answer your approval cards; those stay yours.

### Long conversations

A long conversation opens on its most recent messages, so it is ready to read
and reply to straight away. **Load earlier messages**, at the top of the
transcript, brings in the messages before them a page at a time and keeps your
place while it does. The cumulative cost in the totals line and the panels in
Dashboard view cover the whole conversation, whether or not all of it has been
loaded.

As a conversation grows, **Summarize earlier messages** in **More options** (`•••`)
shows how full the chat is, as a percentage of the model's context window. With **Show
details** on, a totals line above the composer gives the same figure as a
percentage alongside the conversation's cumulative cost. When a conversation gets
full, a banner says so and the assistant starts to slow down and cost more per
turn. **Summarize earlier messages**, in **More options** or on the banner, replaces the earlier
turns with a short summary so the conversation fits comfortably again; the
transcript keeps its history, only the assistant's working view is shortened.
If the conversation changes while the summary is being written (a reply lands
from another tab, say, or a reply is retried), the summary is not saved and the
chat says *"The conversation changed while it was being summarized, so the
summary was not saved. Summarize again."* Summarize again to cover the
conversation as it is now.
You do not have to watch for it: by default, once a request reaches about
200,000 tokens (90,000 on Claude Haiku 5.5, which costs more per token on long
requests), or about 90% of the model's limit where that is lower, the platform
summarizes the oldest part of that working view
by itself — between turns, or in the middle of a long turn that keeps pulling in
data — and a note in the reply says so (it is still there when you reload the
chat). If the assistant had read a skill before that point, the summary keeps
the skill's full instructions where it can, and the note names the skills it
kept in full. A skill it cannot keep in full (a very long one, one past the
summary's room for skills, or one the assistant read only in part) is listed
for the assistant to read again before it carries on. If a model still rejects a request as
too long, the platform summarizes and retries on its own instead of failing the
turn. When a topic changes entirely, a new conversation is cheaper and clearer
than compacting an old one.

## 9. The prompt library

The library is where a finished prompt lives. Chats are where prompts get built;
tasks are where they run; the library is the one place both of them look.

There is one library, visible from three places: **Prompt library** inside **More
options** (`•••`) in the composer, **Settings → Prompts**, and the prompt field in the task form on the Background tasks page
all open the same list, so a prompt saved from a conversation is, word for
word, the prompt a task can run. It holds two kinds of entry:

| Kind | What it is |
| --- | --- |
| Deployment prompts | Shipped with your deployment and kept up to date from outside the app. Read-only, marked **Git** in the list. Use them as they are, or insert one and adapt it into a prompt of your own. |
| Workspace prompts | Created by your team. Each is either **Private**, visible only to its author, or **Workspace**, visible to everyone on the deployment. Only the author or an admin can edit or delete one. When an administrator deletes the author's account, their **Private** prompts are deleted with it; their **Workspace** prompts stay, marked **Shared by a deleted account**, and only an admin can edit or delete them. |

### Using a prompt

Open the library, search or scroll, and select an entry to read it in full. **Use
prompt** inserts it into your draft; send it as it is, or add to it first. On the
Background tasks page the same action fills the task's instructions and seeds the
task's title from the prompt's name.

Some deployment prompts are **forms**, marked **Form** in the list. Selecting one
shows its questions instead of its text. Fill in the fields marked `*`; some
forms keep extra settings under **More options**. **Use prompt** stays
unavailable until every required field has an answer, and the **Prompt preview**
under the form shows exactly what it will insert. An optional text, number or
date field you leave empty is left out of the prompt, so there are no
placeholders to hunt down afterwards. The finished prompt lands in
your draft like any other, ready to read, change or attach files to before you
send it. What you type into a form stays while you look at other entries,
until you close the library or leave **Settings → Prompts**. **Insert raw prompt** inserts the template with its `{placeholders}`
instead, if you would rather fill it in by hand.

### Creating and editing

**New prompt** opens a form with a name, an optional description ("helps
teammates find it"), and the prompt text. If you already have text in the
composer, it is carried into the form. **Share with this workspace** decides
Private or Workspace; leave it unticked until the prompt has been reviewed and is
the team's agreed version. Your own entries offer **Edit**, **Duplicate**, and
**Delete** when selected; deployment and teammate-shared entries offer **Clone &
edit** so you can customize a copy of your own.

One convention worth adopting from the start. **One team version per report**:
once a prompt is shared, the private drafts that led to it should go, and the
task that runs it should be created by whoever will maintain it, since a task's
row is visible only to its creator and to admins.

### Backing up

**Back up JSON** downloads the library as you see it, deployment prompts
included, as a plain file. Keep a copy in the team's shared drive now and then;
it is the whole of your prompt work in one file.

> **Why the library is the contract.** A task runs whatever it was given when it
> was created. If the report needs a fix, fix the library prompt, then re-select
> it on the task so the task picks up the new version. Editing instructions
> inside a task instead creates a fork nobody else can see, and the library copy
> quietly stops being true. The task's other settings — its schedule, its
> recipients, the connectors it may use — are fields of their own on the task
> form, and inserting a prompt there does not disturb them.

### Email templates

If your deployment has standard emails, **More options** (`•••`) also lists
**Email templates**. A template is the fixed shape of an email the team sends
again and again, such as a weekly client update: the same sections, in the same
order, at the same length, whoever asks for it and in whichever chat. The entry
is not shown on a deployment that has none.

Select a template to see two things side by side: an **example email** built
from sample data, and the template's **sections in order**, each with what
belongs in it and its limits (for example *Up to 3 bullets*). Below them are the
rules for the whole email and the phrases it never uses. Some templates come
with your deployment; others are ones your team added, marked **Team** with
the name of whoever added them.

Choose **Use this template** and fill in the short form. Besides the
template's own questions it can ask who the email goes to and how it looks:

- **Send to** lists the addresses you mail most under **Frequently used**;
  select one to add it, or type any other address and choose **Add**. An
  address you type is offered again next time. Leave it empty to get a review
  copy yourself.
- **Style** shows each look with its colors, and the example email beside the
  form takes on the look as you pick it. **Custom colors** lets you pick a
  client's header and accent colors instead, and **Recently used** brings back
  the looks you used last, so you set a client's colors once.

Your answers stay while you go **Back to the rules** or look at another
template, until you close **Email templates**.

Then choose **Use prompt**. Like a library prompt, this
only puts a request in your draft; nothing is written or sent until you send
the message. The assistant then writes the email to that template and puts it
on an approval card that shows the email and names the recipients. It is sent
only when you choose **Send** on that card; reject it, or ask for changes, and
nothing goes out. A draft that breaks the
template, by running long or adding a section, is not built: the assistant is
told what to fix and tries again, so what you get back fits the example.

**Adding a template.** When an email came out the way you want it every time,
ask the assistant to keep it: *"Save this email as a template called Monthly
QBR recap."* Or choose **New template** in the library, which writes that
request into your draft for you to finish. The assistant builds the template
from the email in the chat (its sections, their order and their length), checks
it, and asks you to approve it on a card. Once approved it is in the library
for your whole team, with that email as its example. The example is visible to
everyone, so ask for invented names and numbers if the real ones should not be
shown. To change a team template, save a new version under the same name; to
remove one, ask the assistant by name. Templates that came with your
deployment cannot be changed from chat.

## 10. From chat to a task

You have a conversation worth keeping. Two steps turn it into something that runs
on its own: get a prompt out of the chat, then get the prompt into a task. Each
step has more than one route, and the right one depends on what you want to keep:
the exact report, or the method behind it.

### Getting the prompt out of the chat

**Ask the assistant to write it.** The route for a report you want reproduced
exactly, every time. The assistant knows what it just built, and you can push
back on the draft in the same conversation before anything is saved. Ask for
something like:

> Write me a prompt I can save to the prompt library that will recreate this
> exact report in a single run. Lock in this layout as the template: same
> sections in the same order, same tables, same formatting, with only the data
> changing. It needs to work in a brand new chat with no other context.

Read the draft, ask for changes, then paste it into **New prompt**.

**Save as workflow.** The route for a method you want to reuse on different
inputs. From the conversation's `⋮` menu or the footer of any reply, the platform
reads the whole conversation — including what the assistant did and where it went
wrong along the way — and writes it up as a workflow template: an objective, the
inputs as bracketed placeholders, the steps with the tool each one used, the
output, and notes. This run's names, dates, and targets are generalized; the
method stays specific. In the save dialog, choose **Destination**: save it to the
**Prompt Library** (private by default, or **Share with workspace**) or save it
directly as an **Agent Skill (`/skill-name`)** (personal by default, or published
to **Workspace skills** so teammates can click **Add to my skills**).

Save as workflow is a good fit for the afternoon you spent getting the assistant
to profile a new dataset, compute a baseline, and draft a note, because next
quarter you want that recipe aimed at a different client. It is the wrong fit for
a locked daily report, where you want one exact question answered the same way
every morning; use the first route for that.

**Write it yourself.** Fine for simple asks. The checklist below still applies.

Whichever route, check the draft before saving. For a report prompt: every source
named; identifiers spelled out; layout and section order locked; and the rule
that anything unavailable is flagged and the rest continues. For a workflow
template: the placeholders cover everything that changes between runs, and no
step says "analyze the data" where the conversation actually did something
specific. If the draft mentions recipients or a run time, it will still work, but
those details are best set on the task itself, where they can be changed without
touching the prompt. Then **test it**: open a new chat, insert the saved prompt
from the library, and send it. You should get the same report on current data. If
it differs, go back to the build conversation, tell the assistant what changed,
and update the saved prompt.

### Getting the prompt into a task

**From the library, on the Background tasks page.** The recommended route. On
the Background tasks page, **New task** (or **New background task** in the rail's **+**
menu, from any page) opens the task form; insert the prompt from the
library, then set the schedule, the model, and the recipients. The prompt has one
home and the task points at it. The Background tasks guide covers the form field
by field.

**Make a background task… from the chat.** The direct route. From the conversation's
menu, the assistant proposes a task from the conversation and stages a schedule
card. **Edit** opens the name, the schedule, and the full prompt; **Approve &
schedule** (or **Approve with changes**, if you edited) creates it; **Cancel**
creates nothing. The name you confirm becomes the task's title on the board.
The card also shows the model the task will run on: the workspace's task model
(the stronger model by default), not the model this chat was using.

The trade-off, stated plainly: the prompt is generated from the conversation
rather than taken from the library, so review it in **Edit** with the same
checklist. Consider saving that reviewed prompt to the library as well, so a
later fix has somewhere to live.

Either way, the task appears on your own board on the Background tasks page.
Teammates receive its emails, but unless they are admins they do not see its row,
so the team's version of a report should be created by whoever will maintain it.

> **One rule holds on every route.** A task keeps the prompt it was created with.
> A library edit only reaches a task when the prompt is re-selected on that task.
> After any change to a library prompt, open the tasks that use it, re-insert the
> prompt, and **Run now** once to confirm.

From here, the **Background tasks guide** takes over: run states, logs, what to
do when a run needs attention.

## 11. When a turn goes wrong

Most problems announce themselves in the transcript. Match what you see to the
row below.

| What you see | What to do |
| --- | --- |
| **Retrying** | A connection or a service hiccupped, and the turn is retrying by itself with a short countdown. Wait. It usually clears on its own. |
| Nothing at all for a while | A model that reasons before it writes can be silent for a minute or more, and that is not a fault. By default the platform gives a model about a minute and a quarter to start. If it still has not started, you will see **Retrying** while the platform tries again by itself, and your deployment may try a backup model after that — which usually just answers, with nothing more for you to do. If the last attempt also never starts, a card says the model did not start responding. Retry from the card, or pick a different model. |
| **Turn failed** | The turn did not complete. The reply or the banner says why when it can. On the latest turn, or a message of yours that never reached the server, **Retry** resends it; it is not offered when that turn was a patrol run, an automatic continue, a message from an administrator or a teammate's message in a Multiplayer chat, so send a new message instead. If it fails the same way twice, change something: the model, the ask, or the attachment. |
| *"The workspace is at capacity right now"* | Every agent this workspace can run at once is busy, usually because several scheduled tasks start at the same time. The indicator above your account menu is red when this is the case, and a strip along the top of the message box says so. Wait a minute and send the message again. If it happens often, ask whoever owns the scheduled tasks to start them at different times. |
| *"The budget of … has reached its limit"* | Your administrator gave you a spending limit and it is used up. Nothing was sent, and your text is still in the message box. See [below](#when-your-budget-reaches-its-limit). |
| **Out of credits** | The deployment's API key has run out of credits or reached its spend limit. Top up the API key, or use **Contact licensing@elcanotek.com** on the card to add credits, then press **Retry**. |
| Reply seems to stop | On a phone that locked, or a laptop that slept, the screen can lose the connection while the assistant keeps working. Wait a few seconds after the connection is back: the page re-checks by itself and either resumes the live stream or drops in the finished reply. If the turn had already failed while you were away, the page says what went wrong and offers **Retry** — or **Pick a different model**, when that is what the turn needed. After a long outage those checks space themselves out, so clicking back into the tab prompts one straight away. Refresh only if it is still stuck after that. The work was never lost either way. |
| A notice at the top: **… was updated** | A newer version of the app has been released since this page loaded. Press **Reload** when it suits you, or dismiss the notice with **×**. It never reloads the page by itself. The same notice appears on every page of the app, and also when the app is added to an iPhone or iPad Home Screen, where there is no reload button of its own. |
| A reply or a message that says **internal error**, or that the turn ended unexpectedly due to an internal error | Something on the server failed — its database, its storage or a service it depends on — rather than your request. The server records the details for your administrator and shows only this short message. Try again in a moment. If it keeps happening, tell your administrator roughly when it happened, so they can find the record. |
| A page that says **Something went wrong** | The page hit an error. Press **Reload**, or **Go to the home page**. A page left open across an update usually reloads by itself once to pick up the new version. If the same page fails again right after, it waits for you instead. |
| Model unavailable | The banner offers **Pick a different model**. Choose one and resend; the conversation keeps its history. |
| File refused | An attachment over the size limit is refused when you pick it, with the limit shown. Split the file, or trim it to the columns and dates you need. |
| Upload interrupted | The connection kept dropping while a file was uploading, even after the automatic retries. Your message and attachments stay in the composer: check your connection, then send again. A file the server already has from you is not uploaded again. |
| Connector unavailable | The picker shows **Unavailable** against a connector, or the trail shows a call that returned an error. Check **Settings → Connections** for a sign-in that has lapsed; otherwise bring it to your administrator along with a **Download chat** export in **Raw data** format — that one always carries the full record, so it offers no options to tick. |
| **Microsoft 365 needs you to sign in again** | Microsoft stopped accepting your sign-in during the reply and it could not be renewed. Press **Reconnect Microsoft 365**: **Settings → Connections** opens in a new tab at that connection. Click **Sign in** there, then ask again in the chat. **Dismiss** hides the card. If the connection was shared with you, only its owner can sign it in again, so the card has no button: ask them, or connect your own account. |
| Connector or browser call refused (`[REDACTED]` or `$secret:`) | A call tried to reuse a masked placeholder from earlier in the chat, pass a chat-only credential reference into a scheduled run or saved custom connector, or run a saved custom connector whose stored definition recorded the placeholder. Ask the assistant for a new credential form and submit the secret again, or update/recreate the saved connection in **Settings → Connections** with real credentials. |
| Conversation is full | A banner reports the percentage. **Summarize earlier messages**, or start a new one if the topic has moved on. |
| The answer is wrong | Open the chips in the execution trail and read what actually came back from each source. Then ask: "show me the rows behind that number". Most wrong answers are a wrong source or a misread identifier, and both are visible in the trail. |

Anything you cannot resolve from the transcript goes to your administrator. The
fastest way to hand it over is **Download chat** from the conversation's `⋮`
menu, choosing **Raw data**: that format always carries the full record,
including what every tool returned, so nothing needs re-describing and there is
no option to forget. (**Include the agent's work** is offered on the two
readable formats, which leave it out by default; Raw data does not show the
checkbox because it never omits anything.)

### When your budget reaches its limit

An administrator can give a person a budget per day, week or month. If yours
stops everything at its limit, then until it opens again:

- A new message is not sent. It stays in the message box until you reload or
  close the page, and the line above it says whose budget it is and when it
  opens. **Edit** and **Retry** leave the chat as it was.
- A message already waiting in the queue keeps its place and says until when it
  waits. You can still remove it.
- Your patrols skip their runs, and **Recent runs** says **Skipped: the budget
  had reached its limit**. That does not count as a failure. A timer waits.
- Your scheduled tasks do not start.

A reply that is already being written is finished. You can still read, press
**Stop**, approve and decline: an approved action runs, and the assistant's next
reply waits.

When the budget opens, or an administrator raises the limit, waiting messages,
timers and patrols go on by themselves, one chat at a time. A message that was
not sent is yours to send again. You are told once per window when the limit
first holds something you are not watching: by email if your deployment sends
email, and as a browser notification if you turned those on.

In a Multiplayer chat each message counts towards the budget of the person who
sent it, so one person's limit does not stop the others.

## 12. Working conventions

Seven habits that keep a shared deployment legible and its reports trustworthy.

| Habit | Why |
| --- | --- |
| Name conversations deliberately | Rename anything you keep so it reads as a piece of work. Titles are what you search, share, and hand to a colleague when something needs a second look. |
| Pin what matters | Unpinned conversations expire. Pin, file into a project, or archive anything you would mind losing. |
| Pick the model for the job | Of the recommended models, the fast one for pulls, checks, and formatting; the stronger one for judgment and narrative. Switch mid-conversation when the ask changes. |
| Name sources and identifiers | Say which report, which sender, which deal. The trail can only show you what you asked for. |
| Read the card before you approve | A card is the platform telling you what is about to happen. Cancel is always free. |
| Give every prompt one home | Build in chat, keep in the library, run from a task. Fix in the library and re-select on the task. |
| Write learnings down in the project | A rule the team keeps repeating in chat belongs in the project's team learnings, where every conversation gets it without anyone re-typing it. |

## 13. Keyboard shortcuts

Everything here also has a mouse equivalent. Press `?` anywhere outside a text
field to see the same list in the app. `⌘` on a Mac is `Ctrl` on Windows and
Linux.

| Shortcut | Action |
| --- | --- |
| `⌘ K` | Open search |
| `⌘ ⇧ O` | Start a new conversation |
| `⇧ Esc` | Focus the composer |
| `Enter` / `Shift Enter` | Send / add a line (or the reverse, if **Send on Enter** is off) |
| `J` / `K` | Move the focus cursor down / up the conversation list |
| `Enter` | Open the focused conversation |
| `P` | Pin or unpin the focused conversation |
| `A` | Archive the focused conversation |
| `R` | Rename the focused conversation |
| `#` | Delete the focused conversation (opens the confirmation; never a silent delete) |
| `Y` | Copy the last reply |
| `E` | Edit your last message |
| `D` | Turn [dashboard view](#dashboard-view) on or off (`Esc` leaves it) |
| `?` | Show the shortcut help |
| `Esc` | Close search, the help overlay, or the sidebar |

Single-letter shortcuts never fire while you are typing in a text field, so they
cannot interrupt a message.

Three chords you might expect are deliberately left alone, so your browser keeps
them: `⌘F` stays find-in-page (the natural way to search the transcript in front
of you), `⌘N` stays new-window, and `⌘J` stays downloads. That is why new
conversation and focus-composer sit on the two chords above instead.
