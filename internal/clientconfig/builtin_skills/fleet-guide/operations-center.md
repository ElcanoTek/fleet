# Background tasks

Where your recurring work lives. This guide covers what you will see on the
screen, what a task is made of, what every run state means, and what to do when a
run needs your attention.

## 1. What background tasks are

**Background tasks** (called the Operations Center before) is the home for work
that runs on its own, headless — with no chat to talk to: the reports,
checks, and analyses your team has decided are worth repeating. This is where
that work gets set up and checked on; its results arrive in your inbox.

Everything in it follows one loop. A conversation with the assistant produces
something worth keeping. Saving it as a workflow turns that conversation into a
prompt in the prompt library. The prompt becomes a scheduled task. The task runs
on its own and emails the result to whoever should see it.

> conversation → saved prompt → scheduled task → your inbox

Everything else in this guide is detail on that loop: how to read the board, how
to shape a task, and what to do when a run goes wrong.

## 2. Reading the screen

### The top of the board

Counters summarize the moment: **Agent Slots** (how many runs can execute at
once), **Active Agents**, **Pending Tasks**, **Running Tasks**, **Completed
Today**, and **Failed Today**. Each of the four task counters is also a filter —
click one to narrow the board.

One thing about those numbers is worth knowing before you trust them: they
count the **whole deployment**, while the board below shows only your own tasks
unless you are an admin. So a non-zero counter can filter down to fewer rows
than it promised, or to none — the difference is your colleagues' work, not a
bug.

**Failed Today** counts a run that ended in either failure state, `ERROR` or
`DEAD_LETTERED` (see [Run states](#4-run-states) for the difference) — both, not
just one of them, so it no longer hides the state most failures actually end in.

Read it as a count of what is **still** failed, though, not a tally of the day.
Replaying a dead-lettered task returns that row to `PENDING` and clears its
completion time, so it leaves the count; deleting the task removes it the same
way. Replay re-runs that occurrence. If the task is recurring and the
dead-letter already queued the next run, replay does not queue another; if the
schedule is parked (two consecutive dead-letters), replay is how it continues.
A parked occurrence's schedule reads **⏹ Schedule stopped**, the task summary
says why, and the failure email usually carries the same line when failure
emails are configured.

The one exception is a prompt whose **EXECUTION REQUIREMENTS (JSON)** line is
malformed. That schedule stops on its first dead-letter, and the reason names
the bad entry. A plain replay is refused, because it would rerun the same
broken line. An administrator can replay it with a corrected prompt
(`fleet sched dlq replay --prompt-file`), which resumes the schedule. Editing
the dead-lettered task does not fix the schedule: saving an edit to a finished
task starts a one-off run, not a new schedule. Creating the task again with the
corrected prompt and its schedule also works, but it starts a new schedule
instead of resuming this one. Fleet refuses
to save such a line in the first place and names the bad entry, so this only
affects tasks saved before that check.
A zero therefore means nothing is sitting failed from today — which is what
you usually want to know, but it is not the same as nothing having gone wrong.

The clock in the corner shows **Server time** — the wall clock in the zone the
deployment runs in, which is not necessarily your own and not necessarily UTC.
Hover it: the tooltip names that zone, and when new tasks default to a different
one for scheduling, it names that too. A repeating task fires at its times in
its own zone, and its schedule names that zone whenever it runs at a set time
of day (see the task row below). The timestamps in the task rows are something else again,
rendered in your browser's own zone. So when a schedule and a row seem to
disagree, they are usually both right and reading different clocks — the zone
beside the schedule is what settles it.

When a newer version of the app is released while the board is open, a notice
at the top of the page says the app **was updated**. Press **Reload** to load
it, or dismiss the notice with **×**; it never reloads the board by itself. A
page that says **Something went wrong** offers **Reload** too. When your
operator configures a support contact in the bundle (`branding.support`), the
page header also includes that support button, which opens a dialog with the
support message, **Copy email**, and **Send email** (`mailto:`). In the
sidebar this page is **Background tasks**, under **Patrols**. The sidebar is
the same one Chat has, with your pinned chats, your projects and your chats,
so one click on a chat takes you back to it. **New task**, in the page
header (only its **+** when the header is too narrow for the words), opens
the task form, and so does **New background task** in the
sidebar's **+** menu, from any page.
Patrols are the other way to put the assistant on a schedule, and the
difference matters: a patrol is a chat that checks in on a schedule — you can
read and reply in it — while a background task runs headless, with no chat to
reply in, and emails its result to the recipients you give it (see the Chat
guide's "Patrol Launchpad" and "The Patrols page" sections). The guides
open from the account menu, beside **Settings**.

**Settings → General → Language** changes the interface to **English**,
**Español**, **Português**, **Deutsch**, **Français**, **Italiano**,
**हिन्दी**, **বাংলা**, **Українська**, **中文**, **日本語**, **한국어**,
**Русский**, **العربية**, **עברית**, **Polski**, **Nederlands**, or **Türkçe**
(**العربية** and **עברית** use right-to-left layout). These guides are in
English only; in any other language each one opens with a note, in that
language, saying so and suggesting you ask the assistant in **Chat**, which
looks through the guides and answers in your language. The choice belongs
to this browser; before a choice is saved, the first supported language
from your browser's preference list is used, otherwise English.
Changing it reloads the current page, preserving its path and section, and
writes `lang` in the URL so the choice also works without browser storage. Your
task prompts, reports, and other saved content are not translated.

### The tabs

| Tab | What it shows |
| --- | --- |
| **Recent Tasks** | The ledger. Every task, newest first, with its status and history. This is where you will spend most of your time, and the rest of this guide assumes it. |
| **Upcoming** | A forecast, not a log: the runs the scheduler is about to perform, grouped by day (Today, Tomorrow, then dates). It is computed from the current schedules, so editing a schedule updates it immediately. Each run's time is in your own zone; the schedule beside it names the task's zone when it runs at a set time of day. |
| **SLA** | Tasks measured against an expected duration. Admin-only: the tab does not appear for other roles. |

None of the tabs beyond the first two are required for daily work. Spend,
usage and adoption reporting is not on this page: it is on the **Analytics**
page, described below.

While the page stays open, **SLA** keeps the report window you chose, and
**Upcoming** the week its **Week** view shows, when you switch to another tab
and come back. Reloading the page, or leaving Background tasks and opening it
again, starts them from their defaults: the last 7 days, and this week.

Administrators assign access under **Settings → Admin → Users**, or in central
Auth when your deployment signs in through it. Background tasks
offers **None**, **Viewer** (read-only), and **Contributor** (can create and run
tasks). **Fleet Admin** grants full Chat and Background tasks permissions;
selecting it again turns it off and defaults to Chat Contributor plus Background
tasks None. These choices belong to one Fleet account: Background tasks has no
sign-in, users, or password of its own, so people reach it signed in to Fleet
(programs use an API key). Someone who had Background tasks access but no Chat
account before their Fleet was upgraded is a Chat **Viewer** now. Central Auth account
grants apply these selected roles to Fleet automatically.

### Anatomy of a task row

Each row in **Recent Tasks** shows the task's **title** in bold with the opening
of its prompt in muted text and its short **ID** beneath, a **status badge**, its
**schedule**, and **when** it was created with **who created it** underneath.
Clicking the row opens the task's full record. With the keyboard, `Tab` to
the task's name, the row's first line, and press `Enter`.

Where the list is too narrow for its table (on a phone or a tablet, in a
small window, or beside a wide sidebar), each task is a card instead, with
the same buttons. A card leaves out when the task was created and by whom;
the task's summary shows both. The table may cut a creator's name short,
and a long tag is cut short on its chip; the summary shows every tag, the
creator and the task's ID in full, and a tag you filter by shows in full in
the filter bar.

A repeating task that runs at a set time of day names the time zone it runs in
under its schedule — for example **🔄 9:00 AM · Mon–Fri** with
**Europe/Prague** beneath — on a card and in the task's summary on the
same line. That is the task's own zone (or the zone its cron's `CRON_TZ=`
prefix names), so 9:00 AM there can be another hour where you are. An
interval such as **Every 15 minutes** reads the same everywhere and names no
zone, and a one-time task's date and time are shown in your own zone.

On the right of every row sit four actions:

| Action | What it does |
| --- | --- |
| **Run now** | Queue an immediate run, on top of whatever schedule exists. Offered on a task that is waiting or finished — not on one that is in flight or paused (see below). |
| **Edit task** | Open the task for changes. See [Everyday actions](#5-everyday-actions) for what editing means on a finished task. |
| **Stop** | A one-time task that has not started yet is cancelled and never runs; one that is already running stops at its next checkpoint and keeps what it has done so far. On a repeating task, Stop ends the schedule for good: the confirmation reads **Stop this schedule for good?** and the task will not run again, so create a new task to bring it back. Either way its history stays on the board. A deliberate stop is not treated as a failure: nothing retries, nothing alerts. |
| **Delete** | Removes the task **and its run history** permanently. What its runs already spent still counts in **Spend & Budgets** and toward budgets. Prefer Stop when you simply want something to cease running; delete only what should leave the record — you never have to delete a task to reuse its title, since titles are labels and need not be unique. |

A **Viewer** (read-only) sees no row actions at all: viewers can open and read
the tasks visible to them (as for any non-admin, the tasks they created unless
their role grants viewing all logs) and those tasks' history, but cannot
create, run, edit, stop or delete tasks, so the board also hides **New task**
for them.

Two kinds of row show fewer than four. While a run is **live** it can only be
stopped: run-now, edit and delete are withheld until it finishes, so a second
copy can never race the first and a running record can never be erased
underneath itself. A **paused** run — asleep until its wake time — also has no
**Run now**, deliberately: what it needs is the wake, not a second copy started
alongside it. Stop is offered on both.

### Finding things

The board filters by **Status** and **Created by**. To see the jobs waiting to
run, pick **scheduled** under **Status**: one-off jobs set for later, the next
run of each repeating job, and jobs waiting for a webhook or a condition rather
than a time.

The search box matches each word you type on its own, in any order, so
`sales weekly` finds "Weekly sales report". A word can appear in the title,
the prompt, the task's description, one of its tags, the creator's name, or
the ID (the first few characters are enough); every word has to match
somewhere. Up to eight words are used — anything after the eighth is
ignored. Put words in double quotes, like `"daily deal"`, to match them as one
phrase in that order. Search covers the tasks the board can show you, and it
combines with the other filters, so if a task you expect is missing, check
**Status** and the tags first or press **Clear filters**.

It also filters by **tag**. A task's tags appear as small coloured chips on its
row; clicking one narrows the board to that tag, and the **Tags** dropdown in
the filter bar offers every tag on the tasks you can see (your own tasks by
default; every task if you are an admin or have the view-all grant), including
tags on tasks not on the current page. A tag just added to a task that is not on
the current page can take up to five minutes to appear in the dropdown by
default; tags on the tasks in front of you appear at once. Tags stack: each one
you add narrows the board further, to tasks carrying *all* of them. Remove a tag
by clicking its chip in the filter bar, or drop everything at once with **Clear
filters**.

### Whose tasks you see

The board shows the tasks **you created**. Workspace admins see everyone's, which
is also where the **Created by** filter earns its keep. The same rule follows the
tasks everywhere: the **Upcoming** projection, records, and logs cover your own
work unless your role is wider. Note that this governs who sees the task on the
board, not who receives its results; a task's emails go to its recipients
regardless.

> **Why the board fills up.** Every occurrence of a recurring task is its own
> row. A daily report produces a new entry each day rather than updating
> yesterday's, so the table is a true ledger of what ran and when. Filters and
> search are how you work with it, not a workaround.

### Analytics: spend, usage and budgets (admins)

Administrators open **Analytics** from the account menu; it does not appear
for other roles. The top of the page summarizes the current UTC month to date:
token usage, the share used on included (zero-cost) models, billed spend, the prompt
cache hit rate, and an advisory monthly spend limit you can set with **Set
monthly spend limit** (**Edit monthly spend limit** once one is set). The
limit is measured against billed spend, every credit the month recorded, and it
only colours this summary: nothing is refused when spend passes it. Included
models record 0 credits when they run, so they add to billed spend only for
credits they were charged before they were marked free. The line
under the included share splits the month's tokens into included and billed;
tokens on models with no price data are neither, so when there are any the line
names them too, and its parts add up to the month's total. The figures are
rounded; hover the line for the exact counts.

The tabs are **Models & Cost** (which models the spend went to), **Problem
Chats & Friction** (the costliest and most troubled chats and tasks, and signs
of people struggling), **Spend & Budgets**, **Team Adoption** (who is active,
how often, against the previous period) and **Server & Live Agents** (agents
running now and the host's resources). While the page stays open, each tab
keeps what you last chose on it (its **Range**, **Group by**, **Measure** and
**Rank by** choices, and a **New budget** you have not saved yet) when you
switch to another tab and come back. Reloading the page, or leaving
**Analytics** and opening it again, starts every tab from its defaults.
A table too wide for the window scrolls sideways, and the column that names
each row (the group, model, chat, task or user) stays at its edge, so you can
still tell the rows apart.

On **Models & Cost**, two cards compare included (zero-cost) models with billed
ones for the range you pick. Tokens on models marked **No price data** in the
table count toward neither card, so when there are any a line under the cards
says how many and what share of the volume they are. Each card shows the
credits its models recorded, so the two add up to the range's spend. A chat's
spend counts under the model the chat was set to when each message ran (or the
model that answered, when a message fell back to another one), so switching a
chat to an included model later does not turn its earlier billed spend into
included spend. A scheduled task's spend counts under the task's model, or under
the model that answered when a run fell back to another one, so a task on an
included model whose runs fall back to a billed model shows that spend as billed.

Above the table, **Model mix over time** stacks a column for each day of the
range (for each week, named by its Monday, over 90 days), so you can see which
models a spike went to, or how the mix moved after a change. Pick its
**Measure**: **Tokens** stacks the five included or billed models with the
most tokens in the range, then **Other** for the rest and, when there are any,
**No price data**;
**Cost (credits)** stacks the five models that cost the most, then
**Other**, and leaves out those with no price data; included models record 0
credits, so they appear only for credits charged before they were marked
free. A model keeps its colour on every day and in both measures, and the
legend above the chart names each colour. Point at or tap a column, or reach
the chart with `Tab` and move with the arrow keys, to see that day's or week's
models with their tokens, cost and share of the column, and the total, or
**No usage**. On **Cost (credits)**, a day that only used included models, or
models with no price data, has no column, and its details say **No billed
model spent credits**. Like the table, it counts chats and background tasks
together. If the report comes back with usage but without each day's models,
the chart says **Could not load model usage: the report is not split by
model.** instead of claiming no tokens were recorded; the table under it is a
separate report and can still show the range's usage.

**Spend & Budgets** reports usage from chats and background tasks together.
A chat turn or task run that is stopped, reaches a limit or ends in an error
partway still counts what it spent up to that point.
Pick a **Range** (last 7, 30 or 90 days), **Group by** (user, API key,
project, model, day or week) and **Measure** (what the chart shows: cost,
tokens or cache hit %). Grouped by day or week, the chart spaces the whole
range evenly, so a day or week with no usage shows as a gap. Dates run under
the chart, as many as fit its width, and a week is named by its Monday.
Point at a column or tap it to see that day or week: its date, the cost split
between tasks and chat, prompt and completion tokens, cache hit %, task
iterations and chat turns, or **No usage**. With the keyboard, `Tab` to the
chart, then move from column to column with the left and right arrow keys,
or `Home` and `End` for the first and last; `Esc` hides the details. The **Tokens per
day** and **Active users per day** charts on **Team Adoption** work the same
way and show each day's tokens and active users.
Grouped by user, API key, project or model, the chart draws one bar per group,
largest first; after the first eleven, the rest are combined into one bar,
**Other**, with how many groups it holds in brackets, such as **Other (3)**
(the table still lists every group). On cost and tokens each bar is split into
two shades of one colour, tasks then chat, which a legend above the bars
names, and the figure at its end is the group's total with its share of the
range's total, such as **12.40 credits · 38%** (cache hit % has no split and
no share). Point at a bar or tap it to see what the table does not show: how
much of the bar is tasks and how much chat, how it changed against the period
of the same length just before the range (for example **▲ 42%** against what
the same group spent then, or **▲ from zero** when it had nothing then), its rank and
how much of the total the bars up to it make together, and its cost per work
unit (for a model, its cost per million tokens) beside the same figure across
the groups with a cost. On tokens the change and the shares are in tokens; on
cache hit % the change is in percentage points and the rank counts only the
groups with cache figures. A figure with nothing to work it out from is left
out, and when the earlier period cannot be loaded or recorded nothing, the
details say so. **Other**'s details say how many groups it holds and compare
them together. With the keyboard, `Tab` to the chart, then move from bar to
bar with the up and down arrow keys, or `Home` and `End` for the first and
last; `Esc` hides the details.
The tiles show
total cost split between tasks and chat, prompt and completion tokens,
**Cache efficiency** (cached against
uncached chat prompt tokens) and work units (task iterations plus chat
turns). The table lists every group with the same numbers, including
**Cached (chat)**, **Cache miss** and **Cache hit %**. This report counts
cached tokens for chat turns only, not for background task runs (a task's
record shows its own), so where there is no chat to measure (a group only
tasks used, such as an API key, or a range with no chat at all) the cache
figures show **—** instead of 0 and the cache chart draws no 0.0% bar for
them; a note under the table and a tooltip on each **—** say why. **Models &
Cost** does the same for the **Cache Hit %** of a model only tasks used, and
the summary for the **Prompt Cache Hit Rate** of a month with no chat. Cost figures, shown in credits, cover
only models with a price; token totals are always complete, which the note
under the tiles repeats. Rows such as **(unattributed)**, **(no API key)** and
**(no project)** are real spend with nothing to group it by: for example, a
task created with an API key has no user. Grouped by API key, a row shows the
key's name before its key ID. A row whose API key or account has since been
deleted starts with **(deleted key)** or **(deleted account)**, followed by
the key ID, the account's ID or its email: what it spent still counts. A
deleted account can show twice, once for its tasks (under its ID) and once for
its chats (under its email). A row for an email with no account starts with
**(no account)** instead when Fleet cannot tell that an account under it was
deleted: for example, chats a webhook opens for an address that never signed
up, or the chats of an account deleted by an older version of Fleet that did
not yet keep track of deletions. **Team Adoption** marks these rows the
same way, and **Problem Chats & Friction** shows **(deleted account)** as the
owner of a task whose owner's account was deleted. On **Team Adoption**, spend
with no account, such as a task created with an API key, and the spend of a
deleted account or of an email with no account count in the tokens and spend
but never as an active user, on the **Active users** tile (so its adoption
percentage never passes 100%) or in **Active users per day**; their rows show
**—** under **Engagement**, and notes under the table say why. **Settings → Admin** also has a
**Prompt cache efficiency** panel by date and by user, and a **Task sweep**
page (**Settings → Admin → Task sweep**) that runs a read-only 14-day scan of
active chat patrols and recurring scheduled tasks to flag failing,
approval-blocked, duplicate, simulation/test, or high-burn unattended work.
From **Task sweep**, an administrator can pause one item or a selected batch
with an audit reason (rendered as a table on desktop and stacked cards on
mobile, each with **Inspect** and **Pause** actions); pausing a recurring task
cancels its future scheduled runs and parks the lineage, and pausing a patrol
can pin a polite credits/usage-limits note above the user's chat (preserving
any existing pinned note unless replacement is requested). A paused recurring
task no longer appears in the scan, and pausing it again changes nothing.

**Download CSV** saves the table for the range and grouping on screen, with a
TOTAL row, in a file named for the grouping and the first and last UTC day it
covers, for example `fleet-usage-model-20261012-20261111.csv`. **Team
Adoption** has its own **Download CSV**, named the same way
(`fleet-adoption-20261012-20261111.csv`).

Below the table, **Budgets** limit one person (by their account email) or one
API key (by its key ID) per **day**, **week** or **month**. Windows are UTC
calendar windows; weeks start on Monday. A budget has a soft bound, a hard
bound or both, in credits, tokens or both. A user budget counts that person's
chats and tasks; a key budget counts only the tasks created with that key,
because chat turns are not recorded against an API key. Spend keeps counting
after the task or chat that incurred it is deleted, including by the routine
cleanup of old runs and chats. Saving is refused,
with a message saying why, when no account has that email, or when the key
does not exist, is revoked or expired, or cannot create tasks. The table shows
a key budget's key name before its key ID, and marks a budget whose key or
account has since been deleted with **(deleted key)** or **(deleted account)**.
A budget naming a key that no longer exists, or an email no account has, shows
**(no such key)** or **(no account)** instead when Fleet cannot tell that it
was deleted: for example, a budget saved by an older version of Fleet before it
checked, or one whose key an older version deleted before the key had created
any task. A user budget saved by an older version of Fleet under an account's
email in different capitals applies to no account, so it shows
**(no account)** too.
There is no edit button: saving a budget for
the same person or key and window replaces the old one and re-arms its alert.

- **Soft** bound: the first time a task is created, or one is attempted, for
  that person or key after its spend has reached the bound, one alert goes
  out for the window. With a budget that stops **Everything**, any other new
  work it covers (a message, a patrol, a scheduled run) sets it off too. It is
  checked then, not the moment spending crosses the bound. The alert uses the deployment's notifications (email or webhook,
  when your operator set them up) and, for a user budget, reaches the person
  as a browser notification if they turned those on (see the Chat guide).
- At the **hard** bound, new work stops until the window ends or you raise the
  bound. **Hard limit stops** says which work:
  - **Everything** (what a new budget does unless you choose otherwise): that
    person's new chat messages, patrols, timers, scheduled and recurring runs,
    runs that a webhook or email starts, and new tasks. For an API key, the
    tasks created with it, their scheduled runs and the runs a webhook or email
    starts from them; never chats or patrols, which run on a person's account.
    A message is refused and stays in the
    composer; a queued one waits; a patrol or recurring task skips that run and
    goes on at its next time; a timer or one-time task waits and then runs.
  - **New tasks only**: creating a task, **Run now** on an existing task (it
    starts a fresh copy) and scheduling one from a chat. Tasks that already
    exist go on, and so do a person's chats and patrols. Budgets from before this choice existed
    work this way; **Stop everything** beside one changes it.

  Work that is already running is never cut off, so spending can end a little
  above the bound. Reading, stopping, approving and declining always work. By
  default the person gets one message per window when the bound first holds
  something they are not watching.
- A hard bound never goes above the deployment's per-run ceilings (**Per-run
  cost ceiling** and **Per-run token ceiling** under **Settings → Admin →
  Features**), even though those cap a single run and a budget covers a whole
  window. If you type a higher one, a warning under the field says at which
  number the budget will really stop work, and the table shows that number, then
  yours after **clamped from**. **Stop everything** on such a budget asks you to
  confirm first. An administrator who wants larger budgets raises the ceiling.

Each budget's **Status** is **ok**, **alerted** (this window's soft alert has
gone out) or **exhausted** (hard bound reached). An exhausted budget also says
until when, and, if it stops everything, what is waiting now and which patrols,
timers and scheduled tasks miss a run before then.
**Delete** removes it at once, and what it held goes on.

## 3. What a task is made of

A task is a handful of decisions: what to call it, what it should do, when it
should run, who hears about it, what it may touch, and the context that travels
with it.

| Field | What it decides |
| --- | --- |
| **Title** | The label the whole board shows. It is for people only and never enters the assistant's instructions, so name tasks the way your team talks. When you insert a prompt from the library, the task takes the prompt's name as its starting title, and a task created in conversation takes the name you confirm on its approval card. |
| **Prompt** | The instructions, pulled from the **prompt library** or pasted in. The library entry is the single source of truth: when a report needs fixing, fix the library prompt, then update the task with the corrected version. Library edits do not reach existing tasks on their own. Avoid hand-editing instructions inside a task. A prompt can be up to 250,000 bytes (about 250 KB of English text; non-English characters take more than one byte each), enough for a large batch; a longer one is refused with a message saying so. |
| **Schedule** | Three modes: **Run now**, **Run once** at a date and time, or **Repeat**. Repeat offers a plain-language builder for daily, weekday, and weekly patterns, and an advanced field for anything else. The advanced field takes a cron expression as the server reads it: five fields (minute, hour, day of month, month, day of week, where names such as MON-FRI work), or @hourly, @daily, @weekly, @monthly, @yearly, or @every with a duration such as @every 30m; there is no seconds field. A `CRON_TZ=` prefix naming a zone, which the server also takes, runs the schedule in that zone instead of the one picked under it, and when the two differ, the form says so under the picker. When you leave the field, the form checks the expression the way the server does: a sixth field, a value out of range such as minute 61, a date that never comes such as February 30, or an @every so long that its first run would be more than five years away is named under the field, and the task is not saved until the expression is fixed. A repeat fires at its time in the **Time zone** picked under it — your browser's own zone for a new task — and the preview names that zone, so "8:00 AM" means 8:00 AM there. Editing a task keeps the zone it was saved with; a task saved before the form had this picker usually shows **UTC**, and the form points out when a task's zone is not your own. Switch the picker and save to move it. A repeat can also end on its own, under **End repeat**: never, on a date (the end of that day in the repeat's time zone), or after a set number of runs. The form previews the date of the next run for a schedule written in numbers, and says **Schedule ready** for any other schedule it accepts; read it before you submit. The submit button names what will happen: **Run task now**, **Schedule task** (Run once), or **Start schedule** (Repeat). |
| **Recipients** | The email addresses that receive each run's result. You set them here rather than in the library prompt, so the same prompt can serve different audiences, and the form keeps them across an edit — including when you re-insert a different prompt from the library. The field remembers addresses for you. When you click into it, it lists the addresses your tasks already send to, most used first. Typing narrows the list. Pick one with a click, or with the arrow keys and Enter. It draws on tasks created in the last six months that you can see: an administrator sees every task's recipients, and anyone else sees only their own. (They are delivered as an instruction the form writes into the task's prompt for you. That only matters if you drive the API directly: a client that replaces a task's prompt wholesale replaces that instruction too.) |
| **Tools & files** | What the task may reach: mailboxes, connectors, files. Some connections are always on for every run; the rest are selected per task, so new tasks start with your deployment's recommended set and an existing task never silently gains new connections. Files can also be attached directly to the task, for work that runs against a fixed reference like a template or a lookup table. An attached file is kept while the task can still run (pending, scheduled, running, paused, dead-lettered, or a recurring task's next occurrence) and, by default, for 14 days after it last finished, so a failed run can be fixed and rerun; after that, a rerun or a copy of the task may find the file gone and need it attached again. The form lists a connector's full set of tools, which can be more than the chat **Tools** menu shows: a deployment can reserve some tools (or every tool of a connector) for scheduled tasks and keep them out of Chat, and a task can still use them. At most eight of the owner's third-party connections (their own and any shared with them) mount in one run, the ones the task names first; a run that leaves some out is told which (the first ten by name, then a count), so its result can say so. |
| **Context** | Notes that travel with the task for the people who operate it: why it exists, who owns it, what to do if it fails. These are shown to operators and never enter the assistant's instructions. Alongside them sit **tags** and the task's **persona**, which is left blank for the workspace default unless the task genuinely needs a different one. Tags are how you group related tasks: they show as chips on the board and it filters by them (see [Finding things](#finding-things)), so a tag you give a task here is a way back to the whole group later. |
| **Advanced** | Further settings, including the model the task runs on and an option for a recurring task to carry a short summary of its previous run into the next one. **Private emails** keeps every email the task sends out of the team Outbox. A new task is pre-filled with your workspace's task model, which is the default frontier model by default (**Gemini Helium** unless your admin has changed it in Settings), and, by default, **Gemini 4 Neon** as its fallback; it keeps both unless you change them here or your admin rolls out a model tier update across existing tasks, even if you never open Advanced. Both Chat and scheduled tasks start on this frontier tier by default, with automatic failover to the fallback frontier model when needed. You can still pick a cheaper or free model here when you want to optimize spend on a routine job. |

The model picker includes the deployment's configured **Workspace** models and
filters public-catalog suggestions against the active provider routes once they
load. Choose the provider-prefixed workspace entry when using a direct provider.
If a direct provider takes precedence over OpenRouter, the picker also offers
confirmed public-catalog models through explicit OpenRouter routes such as
`router/openai/gpt-4o`, where `router` is the deployment's configured provider
name. Pick that labeled **Workspace** row to deliberately use OpenRouter.
Its known catalog price remains available to **Estimate Cost**, including the
cost-ceiling warning. An unavailable custom default is not converted into an
OpenRouter model; choose an available model instead.
Saved task model values are not rewritten when provider configuration changes;
review the model in **Advanced** if a run reports that no provider serves it.

Some generated prompts include an **EXECUTION REQUIREMENTS (JSON)** block.
Keep it when copying the prompt. Fleet checks it when the run starts, before
model execution, and reports missing tools or sandbox network access. It does
not enable connections or permissions for you. A block that marks its tool list
as the run's whole roster limits the task to exactly those connector tools, and
a call to any other connector tool is refused. For file uploads, select
**Allow network egress** in Advanced; the administrator's network policy still
applies. The same setting decides whether a scheduled run can read web pages
with `web_fetch` or use the built-in browser (`playwright_browser`): without
it, the run's tools include neither, and `download_url` downloads only files
a connection hands it (a Fast.io download link, say). Your saved browser
connectors follow the same setting: without it they do not run. When the
administrator limits network access to a list of sites, all of these reach
only those sites.
An administrator can also switch
`create_task`, `web_fetch`, `download_url` and `playwright_browser` off for every scheduled run. Working mailbox or connector calls do not prove that shell uploads can
reach the destination. A required source must still be fetched and checked by
the running task. The block may also name the tools whose success means the
run is done. When one of them succeeds, the run finishes without the completion
verifier, and its log says which tool satisfied it. The self-audit still
applies.

**Estimate Cost**, beneath the form, produces a **cost forecast** on demand: the
token breakdown for the run you are describing and, where the model's pricing is
known, an estimate in credits with a range, plus a warning when the estimate would
exceed the deployment's cost ceiling. Nothing appears until you press it, and it
never blocks the submit — but pressing it is the cheapest moment to notice that
a daily job is about to be an expensive one.

## 4. Run states

Every status badge means one of eleven things. What each one means, and what to do:

| Status | What it means, and what to do |
| --- | --- |
| `SCHEDULED` | Waiting for its time. Nothing to do. |
| `PENDING` | Due and queued for a free agent slot. Nothing to do; it will start on its own. |
| `LEASED` | An agent has claimed it and is starting it now. A brief, normal step between pending and running. |
| `RUNNING` | Executing now. Open it to watch live if you are curious. |
| `SUCCESS` | The run completed. Its result is in the logs, and in the recipients' inboxes if the task has any — a task with no recipients succeeds quietly, so a green badge is not by itself proof that anyone was emailed. |
| `BLOCKED` | An amber badge on a run that completed but decided not to publish — for example a dashboard refresh whose source was unreachable. It appears only when the task's prompt declares which recordings mean blocked (an EXECUTION REQUIREMENTS `completion.blocked_when` clause); the task summary's **Blocked** row says why. The run itself is a success and the schedule keeps going, but the thing it maintains did not change: fix the cause if it keeps happening. Where your deployment sends task notifications, a blocked run sends one marked **Blocked** with the reason, also to people who only get failure notifications; the third blocked run in a row of the same schedule says so. |
| `ERROR` | A failure the scheduler could not route anywhere else — the uncommon one. Treat it like the row below: read it, fix the cause, rerun. A run that failed and is going to be retried does not sit here; it goes back to `SCHEDULED` until its next attempt. |
| `DEAD_LETTERED` | Failed and set aside for review — the badge most failures end on. It means one of two things, and the row says which: retries were exhausted, or the failure was deterministic and was quarantined on its first attempt without retrying. Rarely, the row says the outcome was not recorded instead: the run finished, but its result could not be saved (the database was unreachable, or the server stopped first), so it was set aside rather than run again, because its emails and other actions may already have happened — read its log before you replay it. This occurrence is done: read the failure, fix the cause, and replay it if you want this run again; see [When a run goes wrong](#6-when-a-run-goes-wrong). A recurring schedule still continues on its own — the next occurrence is queued unless the schedule has reached its configured end (its run count or end date). Two exceptions resume only on replay: chains parked by two consecutive dead-letters, and rows dead-lettered before that continuation shipped. A parked occurrence's schedule reads **⏹ Schedule stopped**, with the reason in its task summary. A chain whose prompt has a malformed EXECUTION REQUIREMENTS line stops on its first dead-letter; a plain replay is refused, so an administrator replays it with a corrected prompt (`fleet sched dlq replay --prompt-file`). Editing the finished task only starts a one-off run. |
| `CANCELLED` | A person stopped it. The record notes who. Deliberate stops never retry or alert. |
| `PAUSED_AWAITING_INPUT` | Older tasks only: the run stopped to ask a question with a tool fleet no longer has, so no new run enters this state. It holds no resources while it waits, and nothing in Background tasks answers it: stop it, and run the task again if you still need it. An operator may have set an expiry after which an unanswered run fails on its own. |
| `PAUSED_AWAITING_WAKE` | The run put itself to sleep until a set time or an expected event, for example to check back on something later. It wakes on its own; every sleep has a deadline. Sleeping runs also get their own short list on the dashboard, so parked work stays visible without a status filter. |

Routine server updates, restarts, and stops (`fleet update`, `fleet restart`, `fleet stop`) refuse by default while a scheduled task holds a live `LEASED` or `RUNNING` lease (or a chat turn or approved action is running), and pause new task claims while draining when `--wait` is passed (`--wait-timeout` sets the limit, 90 minutes by default; `--force` bypasses the check).

> **The retry rule in one line.** Transient failures retry themselves — quietly,
> by going back to the queue with a growing delay. Deterministic ones do not:
> they go straight to `DEAD_LETTERED` on the first attempt, because a rerun
> would fail the same way until something changes. So a failure sitting in
> `DEAD_LETTERED` has not necessarily burned through retries; it may never have
> been retried at all, on purpose.
>
> One case sits in between: a run that could not start because a connector its
> prompt requires was briefly unreachable goes back to `SCHEDULED` and runs
> again a few minutes later, twice at most, without using up the task's own
> retries. If the connector is still down after that it is dead-lettered, but
> that dead-letter does not count toward stopping a recurring schedule — unless
> it happens three runs in a row, which stops the schedule with a reason that
> names the connector, because a connector that is down that long needs
> fixing.

## 5. Everyday actions

### Run a task on demand

**Run now** queues an immediate run. Use it after fixing a prompt, or when
someone needs today's report ahead of schedule. It does not disturb the task's
regular schedule. It is offered on a task that is waiting or finished, not on
one that is already in flight or paused — those rows want a stop or their wake
time instead.

### Open a task's record

Click any row to open the task's record: the full transcript of what the run did,
its tool calls and results, token and cost figures, and the final output. A task
that has not run yet has none of that — its record opens on its details and
**No transcript available for this task**, and the actions that read a
transcript (**Discuss in chat**, **Download logs**) wait until there is one.
The same line appears when a transcript exists but your permissions do not
cover reading it, so it says "available" rather than claiming none was ever
written. The
record carries its own action strip, so **Edit**, **Resubmit**, **Delete**,
**History**, **Discuss in chat**, and **Download logs** are all reachable from
here without returning to the board. A Viewer sees only the read-only actions
(**History**, **Discuss in chat**, **Download logs**); edit, resubmit, delete,
stop and wake are hidden.

A `LOOP_GUARD` entry means Fleet stopped a repeated call. Six matching
failures block that tool until another tool succeeds or a new run begins.
The fourth identical call in the last 12 also triggers the guard, even if
the task alternates between requests. Checks on jobs still in progress
have their own limit. Check the preceding errors before resubmitting.

A large MCP result in the transcript may be a preview. Dense numeric data
can reach 12,000 estimated tokens before the 64 KiB ceiling. Look for the
row count, column names and sample rows, plus a workspace path if Fleet
saved the full result. The file reader (`view_file`) also defaults to a
64 KiB page including metadata.

Under the token and cost figures, a run recorded since this release shows its
**Run ID**, and its **Trace ID** when your deployment has tracing turned on,
each with a **Copy** button. Your administrator can use them to find that run's
lines in the server log and its timeline in the tracing tool, so copy them into
anything you report about the run. An older run, or one on a deployment
without tracing, shows only what it recorded.

When your deployment puts a link in task notifications, by email or in the
browser, the link opens the same record: the board loads with that task open.
Clicking a browser notification about a task opens the record in the board's tab
if you have one open, or in a new tab. The board's tab reloads, so anything
unsaved in it, such as a half-written new task, is lost. Safari on a Mac does
not open new tabs from notifications, so there, after a moment, the record opens
in the Fleet tab you used last instead, which reloads the same way; with no
Fleet tab open, the click opens nothing, so open Fleet yourself. If the task has
been deleted, or your account cannot see it, a message says so instead. Signed
out, you sign in first and the link then opens the record, as long as you sign
in within 30 minutes in the same browser; after that you land on your usual
start page, so open the task from the board from there.

The transcript reads as a timeline. Each tool call is one row with its result
folded in. The row shows a step number, an icon and colour for the kind of tool
(Python, shell, files, email, outbound send, audit, plan, other connectors),
a one-line summary, and Done or Failed. A call that had not started when the
run ended (it was stopped, hit its time limit or the server restarted while an
earlier call of the same step ran, or an earlier call put it to sleep) shows
Not run instead: it did nothing, and it does not count as a failure. Click a
row to open it; an open row shows the tool's whole name and summary. Python and
shell steps show their code highlighted and their output as terminal text.
Other tools show their arguments as labelled rows and their result as
formatted JSON. A failed step shows its error line even when it is closed. Long code
and output show their first lines with **Show all**. The task prompt is clipped
behind **Show full prompt**; a task that has not run yet has no transcript and
shows its prompt the same way. The runtime's own notes appear as slim rows between
steps: a context checkpoint, history compacted, older tool results trimmed
(their long output shortened to a preview so the run resends less), or context
budget raised (the run fetched data again that was trimmed or summarized
away, so it may resend more before compacting). Where the
run recorded it, the summary the run continued from after a compaction appears
too. A run that aborted ends with a red banner saying why. Above the
timeline, a strip with one tick per step shows the whole run at a glance, with
failures in red. Click a tick to jump to that step. The search box and the
filter chips (**Errors**, each tool, each model) narrow the timeline, and
**Expand all** / **Collapse all** open or close every step.

For a **running** task the same view attaches live, streaming each step as it
happens, in the same step rows, under the task's summary and prompt, and
keeps the newest step in view unless you have scrolled up. When the run maintains a plan,
the live view shows it as a checklist ticking from to-do to done. A **Stop run**
button is there if a live run needs halting; the record will note who stopped it.
When the run ends, the status beside the view's title and in the task's summary
changes to how it ended: **succeeded**, **failed**, **stopped**, or **sleeping**
for a run that put itself to sleep, which keeps the calm colour of its status
badge rather than the red of a failure. The finished record replaces the live
view as soon as it loads, and shows the task's own status from
[Run states](#4-run-states): `SUCCESS` (or `BLOCKED`), `CANCELLED` or
`PAUSED_AWAITING_WAKE`, and for a failure `DEAD_LETTERED`, `ERROR`, or
`SCHEDULED` when it will be retried. If a retry has already started by then, the
view stays live and follows the new run.

### Edit a task

Editing a task that has not started yet simply changes it. Editing a task that
has already finished works differently, and the form says so: its button
reads **Run again with changes**, which **resubmits a new copy** with your
changes rather than rewriting history. The
original row stays exactly as it ran. This is deliberate: the ledger records what
actually happened, and changes create new entries.

Creating a task, resubmitting a copy, or changing a task's connections is
refused, with the reason, when the task would name a connection that the
deployment does not provide and its owner has not connected (for a new task or
a resubmitted copy, the owner is you): a task like that could not run, so it is
stopped at the form rather than failing on every run.

## 6. When a run goes wrong

Work down this list. Most problems resolve at the first or second step.

**1 · Read the report.** Well-built reports flag what they could not do rather
than guessing around it. A missing source or a skipped section is usually named
plainly in the output itself, along with what the run did instead.

**2 · Read the analysis.** A failed task usually carries an automatic diagnosis:
a classification of what went wrong and a suggested fix, attached to the failed
row. It is a convenience, not a guarantee — a deployment can switch it off, and
generating it is best-effort — so if the row has no analysis, move straight on
to the transcript rather than hunting for it.

**3 · Read the transcript.** The log shows every step the run took. Start
with the **Errors** chip or the red ticks in the overview strip, then read the
step before each failure. If the task
retried, the record keeps each attempt; a picker in the log view switches between
the latest transcript and superseded ones, so an earlier failure is never papered
over by a later retry.

A failed run may already have completed an external action. Check the tool
results before rerunning it. Provider recovery can continue after a completed
tool step while retaining its results; it stops if a tool began in the failed
step and its outcome cannot safely be replayed. The completion verifier, when a
fallback model is configured, checks repairs up to three times. Unresolved
verification does not count as success: after the third check that still finds
something missing, Fleet stops with a “completion verification unresolved”
error. The transcript retains completed actions and partial work; it does not
mean a successful publish or send was undone. If the verifier itself cannot be
reached (a timeout, a provider failure), Fleet retries it once. When the run's
self-audit passed and its critical actions went through, with no failed
attempt left unresolved, the run then succeeds, and its message starts with
`[completion_unverified_verifier_error]`. A failed attempt that was then redone
successfully does not count against it, so the transcript of such a run can
still show that earlier failure.
That flag means nobody double-checked the result, so review it before relying
on it. A verifier that answers with something that is not a verdict, or with
nothing at all, still counts as an unsuccessful check, as does an outage on a
run that performed no critical action.

**4 · Ask about it.** **Discuss in chat** opens a conversation seeded with the
run's record, so you can ask questions in plain language: why a figure moved, why
a section is empty, what a step did. Interrogating the run beats re-reading it.

**5 · Escalate.** If the cause is outside the task — a feed that stopped
arriving, a connection that needs attention — bring it to your administrator
with the task title, the run's date, the run's downloaded logs
(**Download logs** in the task's record), and its **Run ID** and **Trace ID**
(the **Copy** buttons under the run's figures). The logs are the most helpful
thing you can attach: they carry everything needed to trace it, and the two ids
take your administrator straight to the run in the server log and the tracing
tool.

## 7. Working conventions

Four habits keep a shared board legible as it grows.

| Habit | Why |
| --- | --- |
| **Title everything** | A good title says what the job is in your team's words. A task without one falls back to showing its prompt's first line, which is rarely what you want scanning a board. |
| **One team version** | Each recurring report should exist as one scheduled task with a recipient list, not one task per person. Duplicates mean duplicate emails every morning and split run histories. And since a task's row lives on its creator's board, the team version belongs to whoever will maintain it: teammates receive its results either way, but they cannot see or rerun a row they do not own. |
| **Fix in the library** | When a report needs a change, change the library prompt, update the task to the corrected version, then **Run now** to confirm. The task is where a prompt runs; the library is where it lives. |
| **Keep the ledger** | Stop tasks that should no longer run; reserve deletion for things that should leave the record entirely — the history of what ran and how it went is the most useful thing on this screen. Do not expect it to last forever, though: deployments prune old run logs on a schedule (by default, terminal runs older than 90 days once a task has more than its ten most recent), so anything you need as a permanent record should be exported rather than left on the board. |
