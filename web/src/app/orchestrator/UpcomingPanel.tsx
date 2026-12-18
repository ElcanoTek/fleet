import { rich } from "@/app/lib/i18n/rich";
import { formatNumber, t as tr, tCount } from "@/app/lib/i18n";
import { getLanguage, sentenceStart } from "@/app/lib/i18n";
import { useCallback, useEffect, useState } from "react";
import { orchestratorApi, type UpcomingRun } from "@/app/shared/lib/orchestratorApi";
import { useCancellableFetch } from "@/app/shared/hooks/useCancellableFetch";
import { usePageMemory, usePageMemoryObject } from "@/app/shared/hooks/usePageMemory";
import { describeCronExpression } from "@/app/shared/lib/cron";
import { cadenceZone, cronInZone } from "@/app/shared/lib/cadenceZone";
import { ZoneName } from "@/app/shared/ui/ZoneName";
import { StatusChip } from "@/app/shared/ui/StatusChip";
import { onRadioGroupKeyDown, radioTabIndex } from "@/app/shared/ui/radioGroupKeys";
import { readPref, writePref } from "@/app/shared/lib/storage";
import { Button } from "@/components/ui/button";

// UpcomingPanel — the Operations Center "Upcoming" tab (Scheduler UX 2.0, #504):
// a forward-looking timeline of the next scheduled runs, grouped by calendar
// day. Each recurring task contributes its cron occurrences in the next
// HORIZON_DAYS days (GET /tasks/upcoming?until=; the server stops a task at
// 366 and the feed at the limit asked for, docs/RECURRENCE-END.md) and each
// one-shot its single scheduled time, computed server-side by
// GET /tasks/upcoming (cron.Next in the task's timezone). Read-only: it answers
// "what is fleet about to do?" without opening each task.

// dayKey/dayLabel bucket runs into local calendar days for the grouped headers.
function dayKey(d: Date): string {
  return `${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`;
}

export function dayLabel(d: Date): string {
  const today = new Date();
  const tomorrow = new Date(today);
  tomorrow.setDate(today.getDate() + 1);
  if (dayKey(d) === dayKey(today)) return tr("Today");
  if (dayKey(d) === dayKey(tomorrow)) return tr("Tomorrow");
  // A heading, so its weekday takes a capital in every language ("Lunes, 14
  // dic"): CSS shows it in capitals, but a screen reader and a copy get this.
  return sentenceStart(
    d.toLocaleDateString(getLanguage(), {
      weekday: "long",
      month: "short",
      day: "numeric",
    }),
  );
}

// weekDayName is a week board column's weekday ("Lun", "Seg."): it heads its
// column, so it takes a capital like the list's day heading.
export function weekDayName(d: Date): string {
  return sentenceStart(d.toLocaleDateString(getLanguage(), { weekday: "short" }));
}

function timeLabel(d: Date): string {
  return d.toLocaleTimeString(getLanguage(), { hour: "numeric", minute: "2-digit" });
}

// RunCadence is a recurring run's schedule chip. The run's time beside it is
// in the viewer's own zone, and the cadence is read in the task's
// (cronInZone: the zone the server read it in, or its cron's CRON_TZ=
// prefix), so a cadence at a clock time names that zone by the rule every
// schedule follows (shared/lib/cadenceZone.ts): "3:00 AM" next to "At 09:00
// · Europe/Prague" reads right in New York. A cron the describer cannot word
// shows as written rather than as an empty chip. On a phone, where the chip
// wraps, a long zone breaks after a slash (one span: the chip is a flex box,
// which would lay each piece out as an item of its own).
function RunCadence({ run }: { run: UpcomingRun }) {
  const { cron, timezone } = cronInZone(run.recurrence, run.timezone);
  const zone = cadenceZone(cron, timezone);
  return (
    <span>
      {describeCronExpression(cron) || cron}
      {zone ? (
        <>
          {" · "}
          <ZoneName zone={zone} />
        </>
      ) : null}
    </span>
  );
}

type UpcomingView = "list" | "week";

// How far ahead the panel asks the server to project. The week board's
// Next-week arrow stops at this edge: a week past it is not "empty", it is
// simply not projected, and paging into it forever suggested otherwise.
export const HORIZON_DAYS = 14;

const VIEW_STORAGE_KEY = "fleet-upcoming-view";

const VIEWS: Array<{ id: UpcomingView; label: string }> = [
  { id: "list", label: tr("List") },
  { id: "week", label: tr("Week") },
];

export function UpcomingPanel() {
  // One clock for the panel: the week board anchors on it, and the projection
  // is re-requested when it rolls over, so after midnight the board never
  // pages into days the last fetch did not cover.
  const today = useLocalToday();
  const todayKey = dayKey(today);
  const {
    data,
    loading,
    error,
    reload,
  } = useCancellableFetch(
    // Horizon-based projection: ask for everything in the next two weeks so
    // the week board is truthful for the whole visible range (the server used
    // to cap recurring tasks at their next 5 occurrences, which made a weekly
    // task look like it "ended" after five weeks).
    useCallback(
      (signal: AbortSignal) =>
        orchestratorApi.upcomingRuns(
          500,
          new Date(Date.now() + HORIZON_DAYS * 24 * 60 * 60 * 1000).toISOString(),
          signal,
        ),
      [],
    ),
    [todayKey],
  );
  // View toggle: the chronological list (default) or a week board. Designed
  // so a month grid can slot in as a third view later. The choice persists
  // per browser; lazy init is safe from hydration mismatch because this
  // panel only mounts on a post-hydration tab click.
  const [saved] = useState<UpcomingView>(() => {
    if (typeof window === "undefined") return "list";
    // readPref never throws: the accessor itself throws where site data is
    // blocked (Safari private mode, a locked-down browser), and an
    // initializer that throws unmounts the whole tab.
    return readPref(VIEW_STORAGE_KEY) === "week" ? "week" : "list";
  });
  // The choice made on this page is also kept in its memory, so it outlives
  // a switch to another tab where browser storage is full or blocked ("" =
  // none made yet: the saved preference).
  const [picked, setPicked] = usePageMemory<string>("upcoming.view", "");
  const view: UpcomingView = picked === "week" || picked === "list" ? picked : saved;
  const changeView = (v: UpcomingView) => {
    setPicked(v);
    // Storage full/blocked: the toggle still works for this session.
    writePref(VIEW_STORAGE_KEY, v);
  };

  const runs = data?.upcoming ?? [];

  return (
    <div className="section" role="region" aria-labelledby="upcomingHeading">
      <div className="section-header">
        <h2 id="upcomingHeading">{tr("Upcoming Runs")}</h2>
        {/* This tab does not auto-refresh (only the task list does), so the
            projection is as old as the last click here. */}
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="btn btn-secondary btn-small"
          aria-label={tr("Refresh upcoming runs")}
          data-testid="upcoming-refresh"
          disabled={loading}
          onClick={() => void reload()}
        >
          {tr("Refresh")}
        </Button>
        <div className="seg seg--md" role="radiogroup" aria-label={tr("Upcoming view")}>
          {VIEWS.map((v, i) => (
            <button
              key={v.id}
              type="button"
              role="radio"
              aria-checked={view === v.id}
              tabIndex={radioTabIndex(i, VIEWS.findIndex((x) => x.id === view))}
              onKeyDown={onRadioGroupKeyDown}
              className="seg-option"
              data-testid={`upcoming-view-${v.id}`}
              onClick={() => changeView(v.id)}
            >
              {v.label}
            </button>
          ))}
        </div>
      </div>

      {loading ? (
        <div className="loading">
          <p>{tr("Loading upcoming runs…")}</p>
        </div>
      ) : error ? (
        <div className="table-error">
        {rich("Failed to load upcoming runs: {0}", error)}
      </div>
      ) : runs.length === 0 ? (
        <div className="table-empty">
          {tr("No upcoming runs. Recurring tasks and future one-shot schedules appear here.")}
        </div>
      ) : view === "week" ? (
        <UpcomingWeek runs={runs} today={today} />
      ) : (
        <UpcomingTimeline runs={runs} />
      )}
    </div>
  );
}

// useLocalToday — "now", re-read only when the local date changes. A bare
// `new Date()` in a render body is impure (react purity lint, oxlint 1.86+)
// and re-reading the clock on every week-arrow click could re-anchor the board
// mid-session, so the value is a state snapshot. It is not frozen at mount,
// though: the Operations Center is left open for days, so a timer fires just
// after local midnight and advances the snapshot — otherwise Saturday's board
// would keep calling the previous week "This week" on Sunday morning, and
// UpcomingPanel re-requests the projection on the same tick.
function useLocalToday(): Date {
  const [today, setToday] = useState(() => new Date());
  useEffect(() => {
    const midnight = new Date(today.getFullYear(), today.getMonth(), today.getDate() + 1);
    // +1s so a timer that fires a hair early still lands on the new day.
    const id = setTimeout(() => setToday(new Date()), Math.max(0, midnight.getTime() - Date.now()) + 1000);
    return () => clearTimeout(id);
  }, [today]);
  return today;
}

// UpcomingWeek — the current calendar week as fixed Sun…Sat columns with
// today highlighted, each day listing its runs in order. Fixed columns keep
// the board's shape stable day to day (Wednesday is always the fourth
// column); days already behind us render dimmed. Runs beyond Saturday are
// summarized under the board.
function UpcomingWeek({ runs, today }: { runs: UpcomingRun[]; today: Date }) {
  // weekOffset pages whole weeks: 0 = this week, 1 = next, … The upcoming
  // feed only projects forward, so past weeks aren't offered.
  // The offset is remembered together with the week it was chosen in, and
  // reads as 0 once `today` rolls into a new week: a board paged ahead on
  // Saturday would otherwise jump a further week at midnight, past the
  // refreshed projection. Derived at render, so no effect resets it.
  // It is kept in the page's memory, so the board is still on the week the
  // user paged to after a switch to the list or to another tab of the page.
  const thisWeek = dayKey(
    new Date(today.getFullYear(), today.getMonth(), today.getDate() - today.getDay()),
  );
  const [paged, setPaged] = usePageMemoryObject<{ week: string; offset: number }>("upcoming.weekPage");
  const weekOffset = paged?.week === thisWeek ? paged.offset : 0;
  const setWeekOffset = (next: (w: number) => number) =>
    setPaged({ week: thisWeek, offset: next(weekOffset) });
  const sunday = new Date(
    today.getFullYear(),
    today.getMonth(),
    today.getDate() - today.getDay() + weekOffset * 7,
  );
  const todayKey = dayKey(today);
  const days: Array<{ key: string; date: Date; runs: UpcomingRun[] }> = [];
  for (let i = 0; i < 7; i++) {
    const d = new Date(sunday.getFullYear(), sunday.getMonth(), sunday.getDate() + i);
    days.push({ key: dayKey(d), date: d, runs: [] });
  }
  const byKey = new Map(days.map((d) => [d.key, d]));
  // Runs after this week's Saturday: they justify the Next-week arrow (and
  // the footnote count). Runs before Sunday can't exist in an upcoming feed.
  let beyond = 0;
  for (const run of runs) {
    const bucket = byKey.get(dayKey(new Date(run.next_run)));
    if (bucket) bucket.runs.push(run);
    else if (new Date(run.next_run) > days[6].date) beyond++;
  }
  const saturdayEnd = new Date(
    sunday.getFullYear(),
    sunday.getMonth(),
    sunday.getDate() + 7,
  );
  // The following week starts at saturdayEnd. Once that is past the projection
  // horizon there is nothing the feed could show there, so the arrow stops —
  // an empty board past the edge reads as "nothing scheduled", which is not
  // what it means.
  const horizon = new Date(today.getTime() + HORIZON_DAYS * 24 * 60 * 60 * 1000);
  const nextWeekBeyondHorizon = saturdayEnd > horizon;
  const weekLabel =
    weekOffset === 0
      ? tr("This week")
      : weekOffset === 1
        ? tr("Next week")
        : `${sunday.toLocaleDateString(getLanguage(), { month: "short", day: "numeric" })} – ${new Date(saturdayEnd.getTime() - 1).toLocaleDateString(getLanguage(), { month: "short", day: "numeric" })}`;

  return (
    <div className="upcoming-week-wrapper" data-testid="upcoming-week">
      <div className="upcoming-week-nav">
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="btn btn-secondary btn-small"
          aria-label={tr("Previous week")}
          data-tip-top={tr("Previous week")}
          data-testid="week-prev"
          disabled={weekOffset === 0}
          onClick={() => setWeekOffset((w) => Math.max(0, w - 1))}
        >
          ‹
        </Button>
        <span className="upcoming-week-label" data-testid="week-label">
          {weekLabel}
        </span>
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="btn btn-secondary btn-small"
          aria-label={tr("Next week")}
          data-tip-top={nextWeekBeyondHorizon ? undefined : tr("Next week")}
          data-testid="week-next"
          disabled={nextWeekBeyondHorizon}
          title={
            nextWeekBeyondHorizon
              // never-one: HORIZON_DAYS is 14.
              ? tr("Runs are projected {0} days ahead — the next week is past that window.", [HORIZON_DAYS])
              : undefined
          }
          onClick={() => setWeekOffset((w) => w + 1)}
        >
          ›
        </Button>
      </div>
      <div className="upcoming-week">
        {days.map((day, i) => (
          <div
            key={day.key}
            className={`upcoming-week-day${
              day.key === todayKey
                ? " upcoming-week-day--today"
                : weekOffset === 0 && i < today.getDay()
                  ? " upcoming-week-day--past"
                  : ""
            }`}
          >
            <div className="upcoming-week-day-header">
              <span className="upcoming-week-day-name">{weekDayName(day.date)}</span>
              <span className="upcoming-week-day-date">
                {day.date.toLocaleDateString(getLanguage(), { month: "numeric", day: "numeric" })}
              </span>
            </div>
            {day.runs.length === 0 ? (
              <div className="upcoming-week-empty">—</div>
            ) : (
              <ul className="upcoming-week-list">
                {day.runs.map((run, j) => {
                  const when = new Date(run.next_run);
                  return (
                    <li
                      key={`${run.task_id}-${j}`}
                      className={`upcoming-week-run upcoming-week-run--${run.recurring ? "recurring" : "oneshot"}`}
                      title={run.prompt}
                      data-testid="upcoming-week-run"
                    >
                      <span className="upcoming-week-run-time">{timeLabel(when)}</span>
                      <span className="upcoming-week-run-name">
                        {run.title || run.name || run.prompt.slice(0, 60) || tr("(untitled task)")}
                      </span>
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
        ))}
      </div>
      <p className="refresh-note">
        {beyond > 0
          ? tCount(
            beyond,
            "{0} · 1 more scheduled run after this week",
            "{0} · {1} more scheduled runs after this week",
            [weekLabel, formatNumber(beyond)],
          )
          : weekLabel}
      </p>
    </div>
  );
}

function UpcomingTimeline({ runs }: { runs: UpcomingRun[] }) {
  // The API already returns runs sorted by next_run ascending; group them into
  // consecutive calendar-day buckets, preserving that order.
  const groups: { label: string; key: string; runs: UpcomingRun[] }[] = [];
  for (const run of runs) {
    const when = new Date(run.next_run);
    const key = dayKey(when);
    const last = groups[groups.length - 1];
    if (last && last.key === key) {
      last.runs.push(run);
    } else {
      groups.push({ key, label: dayLabel(when), runs: [run] });
    }
  }

  return (
    <div className="table-wrapper" data-testid="upcoming-timeline">
      {groups.map((group) => (
        <div key={group.key} className="upcoming-day-group">
          <h3 className="upcoming-day-header">{group.label}</h3>
          <ul className="upcoming-run-list">
            {group.runs.map((run, i) => {
              const when = new Date(run.next_run);
              return (
                <li key={`${run.task_id}-${i}`} className="upcoming-run-row" data-testid="upcoming-run-row">
                  <span className="upcoming-run-time">{timeLabel(when)}</span>
                  <span className="upcoming-run-name" title={run.prompt}>
                    {run.title || run.name || run.prompt.slice(0, 80) || tr("(untitled task)")}
                  </span>
                  <StatusChip
                    tone={run.recurring ? "run-assigned" : "run-scheduled"}
                    className={`upcoming-run-kind upcoming-run-kind-${run.recurring ? "recurring" : "oneshot"}`}
                  >
                    {run.recurring ? <RunCadence run={run} /> : tr("One-time")}
                  </StatusChip>
                </li>
              );
            })}
          </ul>
        </div>
      ))}
      <p className="refresh-note">
        {tCount(runs.length, "Next 1 scheduled run", "Next {0} scheduled runs", [formatNumber(runs.length)])}
      </p>
    </div>
  );
}

export default UpcomingPanel;
