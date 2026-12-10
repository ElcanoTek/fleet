# Create Task schedule controls

The Operations Center's **Create New Task** modal offers three schedule modes:
run immediately, run once at a local date and time, or repeat.

Repeat defaults to a plain-language builder for daily, weekday, and weekly
schedules. Weekly schedules accept one or more weekday chips (for example,
Monday and Wednesday). It translates the selected frequency, weekdays, and local time into
the existing five-field cron value before submission, so this UI change does
not add a new API or persistence format. **Advanced cron** exposes the raw field
for schedules the builder cannot express; the existing presets and human-readable
next-run preview remain available. Supported cron expressions round-trip into
the friendly editor, so `0 9 * * 1,4` displays Monday and Thursday selected;
more complex expressions stay in Advanced cron rather than being misrepresented.
Repeat always shows its computed next run
prominently and updates it as the schedule changes; the preview is derived from
the recurrence, so it cannot contradict the saved schedule.

The run-once date and time controls use a bounded responsive grid. They render
side by side when space permits and stack on narrow mobile viewports, avoiding
the browser-specific intrinsic widths that previously overflowed the modal.

## Repeat time zone

A recurring task's cron fires at the wall-clock time in the task's own IANA
zone (`timezone` on the task; the server falls back to
`FLEET_DEFAULT_TIMEZONE`, then UTC, when a create request names none). The
modal used to send no zone while labelling the schedule "local time", so a
"weekdays at 8:00 AM" task created from New York fired at 08:00 UTC — 4 AM
Eastern. What shipped:

- Repeat has a **Time zone** picker. A new task defaults to the browser's zone
  (`Intl…resolvedOptions().timeZone`); an edited task opens on its stored zone;
  a template's `timezone` seeds it when set. The form always sends the zone
  with a recurrence, on create and on edit.
- The schedule echo names the zone ("At 08:00, Monday through Friday ·
  America/New_York (EDT)") instead of "local time", and a hint appears when the
  selected zone is not the viewer's — which is how an older task that was
  silently saved in UTC shows up. Changing the zone and saving moves the next
  run: the edit path re-derives `scheduled_for` from the cron in the request's
  zone (pinned by `TestUpdateTask_TimezoneChangeMovesNextRun`).
- The next-run preview evaluates in the selected zone
  (`nextCronOccurrence(expr, from, timeZone)`) and formats its date there. It
  scans the zone's calendar with DST-free UTC arithmetic, so the browser's own
  DST rules never shift another zone's preview; a time the zone skips (a
  spring-forward gap) is not an occurrence, and a fall-back hour's repeated
  time can match twice — both as robfig/cron's `Next` does. A throwaway
  differential run (not committed) compared the preview with robfig's `Next`
  over ~110k samples across 13 zones and a year, and with a minute-by-minute
  brute-force search over ~174k samples every 5 minutes within ±30h of every
  2026 transition in 11 zones: it matched the brute force everywhere, and
  matched robfig everywhere except Australia/Lord_Howe (30-minute DST) and
  Pacific/Chatham, where robfig itself skipped a day around the transition
  (e.g. Lord Howe `0 3 * * *` from 2026-04-04 03:00 returned Apr 6, not Apr 5).
  The scheduler now computes every zone-aware next run through
  `internal/cron`'s `SpecSchedule.Next` (robfig's parser in-housed, its
  wall-clock walk kept only as the in-UTC step), so the preview and the
  scheduler agree there too. It walks forward one zone period at a time
  (`time.Time.ZoneBounds`, a span with a single UTC offset) and asks the
  wall-clock walk for the next match in UTC inside each one, so it needs no DST repair at all. A throwaway sweep matched a
  second-stepping brute force in all 497 IANA zones around every transition
  from 1890 to 2040 (~1.13M cases); the committed tests pin Lord Howe, Apia's
  skipped day, historical seconds-sized and beyond-UTC−12 offsets, and a
  brute-force differential around every 2026 transition. Days with no offset
  change are computed by arithmetic, and the form memoizes the preview and
  the zone list, so neither re-runs on unrelated keystrokes. The zone label's
  abbreviation is the one in effect at that next run, and the "not your own
  time zone" hint compares canonical names, so an alias such as `US/Eastern`
  counts as `America/New_York`. It is still a date-only
  preview, not the scheduler: the saved `scheduled_for` is the server's.

Not changed: existing tasks are not migrated — one saved in UTC stays in UTC
until someone edits it, because the server cannot know which zone its author
meant. **Run once** still takes the browser's local date and time (it
stores an absolute instant, so it was never affected).

**End repeat → On a date** now means 23:59:59 of that day in the repeat's
zone (`endOfDayInZone`), and an edited task reads its end date back in that
zone (`dateInZone`) instead of off the UTC timestamp, which showed the next
day for every zone west of UTC. The next-run preview re-evaluates once a
minute while the form is open, so it never keeps showing a run that has
passed.

## The zone beside a task's schedule

A repeat fires at its times in its own zone, so a schedule shown without one
reads as the viewer's time: "9:00 AM · Mon–Fri" saved in Europe/Prague is
3:00 AM in New York. Task schedules follow the rule the patrol surfaces adopted
in #2325 (`web/src/app/shared/lib/cadenceZone.ts`): a cadence at a set time of
day names the zone, also when it is the viewer's own; an interval written the
way the presets and the builder write it (every N minutes or hours, `@hourly`,
`@every`) names none: "Every 15 minutes" reads the same everywhere. Any other
cron names the zone, including an interval with a restricted field
(`*/15 9-17 * * *`) or one written another way (`0,30 * * * *`).

**Which zone.** The one the scheduler uses: the task's `timezone`, the zone
it was saved with, which the server always returns. The server fills one in at
create when the request names none (`FLEET_DEFAULT_TIMEZONE`, then UTC, for the
API, chat and tool paths; UTC for `fleet sched task batch-create` and
`import`), and the read path maps an empty column to UTC, so the browser never
needs the server default to label a task. A cron with an inline `CRON_TZ=<zone> ` / `TZ=<zone> ` prefix is
evaluated in that zone whatever the task's own is (`internal/cron`
`SpecSchedule.Next`); the form refuses the prefix, but the API and the CLI
accept it, so `cronInZone` takes the zone from the prefix and describes the cron
after it. A row from a server that sent no `timezone` names no zone rather than
guess. Not covered: a stored zone the server's tzdata no longer loads makes the
scheduler fall back to the server location (`storage.TaskLocation`), while the
board, the analytics badge, the CLI and the **Discuss this run** digest still
name the stored zone. Only the Upcoming feed reports the zone it really used.

**Where.**

- Background tasks board: the **Schedule** column puts the zone on its own line
  under the schedule (as the creator sits under the creation time), breakable
  after a slash so a long zone does not widen the column; the phone card and
  the task summary in the log viewer show it on the same line
  (`scheduleParts` / `scheduleLabel` in `taskDisplay.tsx`).
- **Upcoming** tab: the schedule chip, from the new `timezone` field of
  `GET /tasks/upcoming` ([SCHEDULER-UX.md](SCHEDULER-UX.md#upcoming-runs)).
- Analytics → Problem Chats & Friction: the cron badge of a top task
  ("0 9 * * 1-5 · Europe/Prague"); `TopTaskOutliers` returns the task's zone.
- `fleet sched task list`: the SCHEDULE column prints the cron and the zone,
  as `fleet patrol list` does for a patrol ("0 9 * * 1-5 Europe/Prague"); a
  `CRON_TZ=` cron prints as written. The CLI shows the cron itself, so it names
  the zone for an interval too.
- The digest a **Discuss this run** chat opens with:
  "- Recurrence: 0 9 * * 1-5 (time zone Europe/Prague)".
- The chat **Schedule this task?** approval card, before the task exists: the
  zone it will be saved with, which the server sends with the card
  ([APPROVAL-CARDS.md](APPROVAL-CARDS.md#the-schedule-card-names-the-tasks-time-zone)).

Unchanged: the create/edit form, which already names its zone in the schedule
echo beside a **Time zone** picker; one-off times, sleeping tasks' wake times
and every other timestamp on the board, which are moments shown in the
viewer's own zone.

## Deliberately deferred

- The simple builder covers daily, weekdays, and one or more weekdays per week. Monthly,
  interval, and multi-day schedules still use Advanced cron.
- Task records continue storing cron, not a second recurrence representation.
- A distinct first-run/start date for a recurrence remains deferred. The current
  scheduler treats recurrence as the source of truth for the next run; adding a
  separate editable date needs explicit skip/double-run and post-first-run
  semantics rather than overloading the existing one-shot field.
