import { t as tr } from "@/app/lib/i18n";
import { useId, useMemo, useState } from "react";
import { describeCronExpression } from "@/app/shared/lib/cron";
import {
  checkPatrolSchedule,
  describePatrolScheduleProblem,
  patrolScheduleProblemTarget,
  type PatrolScheduleProblem,
} from "@/app/shared/lib/patrolScheduleRules";
import {
  buildPatrolCron,
  HOUR_INTERVAL_OPTIONS,
  MINUTE_INTERVAL_OPTIONS,
  parsePatrolCron,
  PATROL_WEEKDAYS,
  sortPatrolDays,
  type PatrolFrequency,
  type PatrolScheduleState,
} from "@/app/shared/lib/patrolSchedule";
import {
  browserTimeZone,
  formatTimeZoneLabel,
  timeZoneOptions,
} from "@/app/shared/lib/timezones";
import { Input } from "@/components/ui/input";
import {
  NativeSelect,
  NativeSelectOption,
} from "@/components/ui/native-select";

type PatrolSchedulePickerProps = {
  cron: string;
  timezone: string;
  onChangeCron: (nextCron: string) => void;
  onChangeTimezone?: (nextTimezone: string) => void;
  compact?: boolean;
  testIdPrefix?: string;
  /** The id of the line that says what is wrong with the schedule, for a
   *  caller's blocked button to point its aria-describedby at. */
  problemId?: string;
  /** The caller's own verdict on the schedule, when it has one: the problem
   *  its button is blocked on, or null when it is not blocking (a stored
   *  schedule an edit leaves alone is not re-judged). Left out, the picker
   *  checks the schedule itself. */
  problem?: PatrolScheduleProblem | null;
};

export function PatrolSchedulePicker({
  cron,
  timezone,
  onChangeCron,
  onChangeTimezone,
  compact = false,
  testIdPrefix = "patrol-schedule",
  problemId,
  problem: callerProblem,
}: PatrolSchedulePickerProps) {
  const autoProblemId = useId();
  const messageId = problemId ?? autoProblemId;
  const repeatId = useId();
  const zoneId = useId();
  const daysCaptionId = useId();
  // The server's own rules (patrolScheduleRules.ts): a schedule it would
  // refuse is named here, and every caller blocks its Save / Next / Launch on
  // the same verdict (passed in as `problem`, so the two cannot disagree).
  const ownProblem = useMemo(
    () => (callerProblem === undefined ? checkPatrolSchedule(cron, timezone) : null),
    [callerProblem, cron, timezone],
  );
  const problem = callerProblem === undefined ? ownProblem : callerProblem;
  const cronInvalid = problem !== null && patrolScheduleProblemTarget(problem) === "cron";
  const zoneInvalid = problem !== null && patrolScheduleProblemTarget(problem) === "timezone";
  const parsed = useMemo(() => parsePatrolCron(cron), [cron]);
  const [overrideForCron, setOverrideForCron] = useState<{
    cron: string;
    mode: PatrolFrequency;
  } | null>(null);
  const [customTzMode, setCustomTzMode] = useState(false);
  const frequency: PatrolFrequency =
    overrideForCron && overrideForCron.cron === cron
      ? overrideForCron.mode
      : parsed.frequency;

  const state: PatrolScheduleState = useMemo(
    () => ({
      ...parsed,
      frequency,
    }),
    [parsed, frequency],
  );

  const effectiveTz = timezone.trim() || "UTC";
  const zones = useMemo(
    () => timeZoneOptions(effectiveTz, browserTimeZone()),
    [effectiveTz],
  );

  const updateState = (patch: Partial<PatrolScheduleState>) => {
    const nextFreq = patch.frequency ?? frequency;
    const next: PatrolScheduleState = {
      ...state,
      ...patch,
      frequency: nextFreq,
    };
    const nextCron = buildPatrolCron(next);
    setOverrideForCron({ cron: nextCron, mode: nextFreq });
    onChangeCron(nextCron);
  };

  const handleFrequencyChange = (freq: PatrolFrequency) => {
    if (freq === "custom_cron") {
      const nextCron = cron.trim() || "0 */2 * * *";
      setOverrideForCron({ cron: nextCron, mode: "custom_cron" });
      onChangeCron(nextCron);
      return;
    }
    const next: PatrolScheduleState = {
      ...state,
      frequency: freq,
      days:
        freq === "weekly" && state.days.length === 0
          ? [1, 3, 5]
          : state.days,
    };
    const nextCron = buildPatrolCron(next);
    setOverrideForCron({ cron: nextCron, mode: freq });
    onChangeCron(nextCron);
  };

  const toggleDay = (dow: number) => {
    const has = state.days.includes(dow);
    // The last day on stays on (its button says so); pressing it changes
    // nothing, not even the host's "schedule edited" state.
    if (has && state.days.length === 1) return;
    const nextDays = has
      ? state.days.filter((d) => d !== dow)
      : sortPatrolDays([...state.days, dow]);
    updateState({ frequency: "weekly", days: nextDays });
  };

  const humanSummary = describeCronExpression(cron);
  // Every word in the picker is secondary text or stronger: the picker is an
  // inset well that darkens the card it sits in, and muted text this small
  // measured 4.35:1 there in light mode (the Launchpad card, the Patrols
  // forms), under the 4.5:1 small text needs.
  const labelClass = compact
    ? "grid gap-1 text-[0.68rem] font-medium text-[var(--color-text-secondary)]"
    : "grid gap-1 text-[0.75rem] font-medium text-[var(--color-text-secondary)]";
  const inputClass = compact
    ? "w-full rounded-[0.45rem] border border-[var(--color-border)] bg-[var(--color-surface-1)] px-2 py-1 text-[0.75rem] text-[var(--color-text-primary)] outline-none focus:border-[var(--color-accent)]"
    : "h-9 w-full rounded-[0.45rem] border border-[var(--color-border)] bg-[var(--color-surface-1)] px-2.5 text-[0.8125rem] text-[var(--color-text-primary)] outline-none focus:border-[var(--color-accent)]";
  const selectClass = compact
    ? "w-full rounded-[0.45rem] border border-[var(--color-border)] bg-[var(--color-surface-1)] py-1 pr-7 pl-2 text-[0.75rem] text-[var(--color-text-primary)] outline-none focus:border-[var(--color-accent)]"
    : "h-9 w-full rounded-[0.45rem] border border-[var(--color-border)] bg-[var(--color-surface-1)] pr-8 pl-2.5 text-[0.8125rem] text-[var(--color-text-primary)] outline-none focus:border-[var(--color-accent)]";

  return (
    <div
      data-testid={testIdPrefix}
      className="grid gap-2.5 rounded-[0.55rem] border border-[var(--color-border)] bg-[var(--color-surface-inset)] p-2.5"
    >
      <div
        className={`grid gap-2 ${
          frequency === "custom_cron" ? "sm:grid-cols-1" : "sm:grid-cols-2"
        }`}
      >
        {/* A div, not a label around the row: a label there also labels the
            mode button beside the word (naming it "Repeat Weekdays (Mon–Fri)")
            and a click on the word presses that button. The word labels the
            select alone, and a click on it focuses the select. The time zone
            row below is built the same way. */}
        <div className={labelClass}>
          <span className="flex items-center justify-between gap-2">
            <label htmlFor={repeatId}>{tr("Repeat")}</label>
            {frequency === "custom_cron" ? (
              <button
                type="button"
                onClick={() =>
                  handleFrequencyChange(
                    parsed.frequency !== "custom_cron"
                      ? parsed.frequency
                      : "weekdays",
                  )
                }
                data-testid={`${testIdPrefix}-cron-mode`}
                className="pill-btn h-5 px-2 text-[0.68rem]"
              >
                {tr("Use simple schedule")}
              </button>
            ) : (
              <button
                type="button"
                onClick={() => handleFrequencyChange("custom_cron")}
                data-testid={`${testIdPrefix}-cron-mode`}
                className="pill-btn h-5 px-2 text-[0.68rem]"
              >
                {tr("Advanced cron")}
              </button>
            )}
          </span>
          <NativeSelect
            id={repeatId}
            size={compact ? "sm" : "default"}
            data-testid={`${testIdPrefix}-frequency`}
            value={frequency}
            onChange={(e) =>
              handleFrequencyChange(e.target.value as PatrolFrequency)
            }
            className={selectClass}
          >
            <NativeSelectOption value="hours">{tr("Every N hours")}</NativeSelectOption>
            <NativeSelectOption value="minutes">{tr("Every N minutes")}</NativeSelectOption>
            <NativeSelectOption value="daily">{tr("Every day")}</NativeSelectOption>
            <NativeSelectOption value="weekdays">{tr("Weekdays (Mon–Fri)")}</NativeSelectOption>
            <NativeSelectOption value="weekly">{tr("Specific days of the week")}</NativeSelectOption>
            <NativeSelectOption value="custom_cron">{tr("Advanced (cron expression)")}</NativeSelectOption>
          </NativeSelect>
        </div>

        {frequency === "hours" ? (
          <label className={labelClass}>
            <span>{tr("Interval")}</span>
            <NativeSelect
              size={compact ? "sm" : "default"}
              aria-label={tr("Hour interval")}
              data-testid={`${testIdPrefix}-hours`}
              value={state.intervalHours}
              onChange={(e) =>
                updateState({ intervalHours: Number(e.target.value) })
              }
              className={selectClass}
            >
              {HOUR_INTERVAL_OPTIONS.map((hrs) => (
                <NativeSelectOption key={hrs} value={hrs}>
                  {hrs === 1 ? tr("Every hour") : tr("Every {0} hours", [hrs])}
                </NativeSelectOption>
              ))}
            </NativeSelect>
          </label>
        ) : null}

        {frequency === "minutes" ? (
          <label className={labelClass}>
            <span>{tr("Interval")}</span>
            <NativeSelect
              size={compact ? "sm" : "default"}
              aria-label={tr("Minute interval")}
              data-testid={`${testIdPrefix}-minutes`}
              value={state.intervalMinutes}
              onChange={(e) =>
                updateState({ intervalMinutes: Number(e.target.value) })
              }
              className={selectClass}
            >
              {MINUTE_INTERVAL_OPTIONS.map((mins) => (
                <NativeSelectOption key={mins} value={mins}>
                  {/* never-one: MINUTE_INTERVAL_OPTIONS are 5 to 30. */}
                  {tr("Every {0} minutes", [mins])}
                </NativeSelectOption>
              ))}
            </NativeSelect>
          </label>
        ) : null}

        {frequency === "daily" ||
        frequency === "weekdays" ||
        frequency === "weekly" ? (
          <label className={labelClass}>
            <span>{tr("At time")}</span>
            <Input
              type="time"
              aria-label={tr("At time")}
              data-testid={`${testIdPrefix}-time`}
              value={state.time}
              onChange={(e) =>
                updateState({ time: e.target.value || "09:00" })
              }
              className={inputClass}
            />
          </label>
        ) : null}
      </div>

      {frequency === "weekly" ? (
        <div className="grid gap-1">
          <span
            id={daysCaptionId}
            className={
              compact
                ? "text-[0.68rem] font-medium text-[var(--color-text-secondary)]"
                : "text-[0.75rem] font-medium text-[var(--color-text-secondary)]"
            }
          >
            {tr("On days")}
          </span>
          <div
            role="group"
            aria-labelledby={daysCaptionId}
            className="flex flex-wrap gap-1.5"
          >
            {PATROL_WEEKDAYS.map((day) => {
              const active = state.days.includes(day.dow);
              const onlyDay = active && state.days.length === 1;
              // The name is the abbreviation on the button, so a person who
              // says "Mon" to speech input reaches it; the full day name is
              // its description and tooltip. The only day on cannot be
              // turned off: aria-disabled, not native disabled, so it stays
              // in the tab order and a keyboard or screen reader user can
              // reach it and hear why (its description). It keeps the on
              // look (the shared aria-disabled pill would fade it to read as
              // the one day off) with the not-allowed cursor.
              return (
                <button
                  key={day.dow}
                  type="button"
                  title={onlyDay ? tr("{0}. At least one day is needed.", [day.long]) : day.long}
                  aria-pressed={active}
                  aria-disabled={onlyDay || undefined}
                  onClick={() => toggleDay(day.dow)}
                  className="pill-btn hit-area-touch h-7 px-2.5 text-[0.72rem] aria-disabled:cursor-not-allowed! aria-disabled:border-[var(--color-row-active-border)] aria-disabled:text-[var(--color-text-primary)]"
                >
                  {day.short}
                </button>
              );
            })}
          </div>
        </div>
      ) : null}

      {frequency === "custom_cron" ? (
        // Named by the whole label it shows, hint included, so the name holds
        // every word a person sees beside the field.
        <label className={labelClass}>
          <span>{tr("Cron expression (5 fields: min hour day month weekday)")}</span>
          <Input
            type="text"
            data-testid={`${testIdPrefix}-raw-cron`}
            aria-invalid={cronInvalid || undefined}
            aria-describedby={cronInvalid ? messageId : undefined}
            value={cron}
            onChange={(e) => {
              const val = e.target.value;
              setOverrideForCron({ cron: val, mode: "custom_cron" });
              onChangeCron(val);
            }}
            placeholder="0 9 * * 1-5"
            className={`${inputClass} font-mono`}
          />
        </label>
      ) : null}

      {onChangeTimezone ? (
        <div className={labelClass}>
          <span className="flex items-center justify-between gap-2">
            <label htmlFor={zoneId}>{tr("Time zone")}</label>
            <button
              type="button"
              onClick={() => {
                if (customTzMode && !timezone.trim()) {
                  onChangeTimezone("UTC");
                }
                setCustomTzMode((v) => !v);
              }}
              data-testid={`${testIdPrefix}-zone-mode`}
              className="pill-btn h-5 px-2 text-[0.68rem]"
            >
              {customTzMode ? tr("Pick from list") : tr("Custom zone")}
            </button>
          </span>
          {customTzMode ? (
            <Input
              id={zoneId}
              type="text"
              data-testid={`${testIdPrefix}-timezone-custom`}
              aria-invalid={zoneInvalid || undefined}
              aria-describedby={zoneInvalid ? messageId : undefined}
              value={timezone}
              onChange={(e) => onChangeTimezone(e.target.value)}
              onBlur={() => {
                if (!timezone.trim()) {
                  onChangeTimezone("UTC");
                }
              }}
              placeholder={tr("America/New_York or UTC")}
              className={`${inputClass} font-mono`}
            />
          ) : (
            <NativeSelect
              id={zoneId}
              size={compact ? "sm" : "default"}
              data-testid={`${testIdPrefix}-timezone`}
              aria-invalid={zoneInvalid || undefined}
              aria-describedby={zoneInvalid ? messageId : undefined}
              value={effectiveTz}
              onChange={(e) => onChangeTimezone(e.target.value)}
              className={selectClass}
            >
              {zones.map((z) => (
                <NativeSelectOption key={z} value={z}>
                  {formatTimeZoneLabel(z)}
                </NativeSelectOption>
              ))}
            </NativeSelect>
          )}
        </div>
      ) : null}

      {/* One line: the schedule in words, or what is wrong with it. The
          problem sits in a live region that is always present, so a screen
          reader announces it when it appears as the person types, without
          moving focus; the description of a usable schedule is not
          announced on every keystroke. A long pasted value wraps anywhere
          rather than widening the form. */}
      <div className="min-w-0 text-[0.68rem] text-[var(--color-text-secondary)] [overflow-wrap:anywhere]">
        {problem ? null : (
          <span>
            <strong className="font-medium text-[var(--color-text-primary)]">
              {tr("Schedule:")}
            </strong>{" "}
            {/* A valid schedule the describer has no words for (@daily,
                names, lists of ranges) is shown as written. The zone
                follows a middle dot, as in the task form: its label can
                carry parentheses of its own ("Europe/Prague (GMT+1)"),
                which read as nested ones inside a second pair (QA #2102). */}
            {humanSummary || <code className="font-mono">{cron.trim()}</code>} · {formatTimeZoneLabel(effectiveTz)}
          </span>
        )}
        <span aria-live="polite">
          {problem ? (
            <span id={messageId} data-testid={`${testIdPrefix}-problem`} className="text-[var(--color-danger)]">
              {describePatrolScheduleProblem(problem)}
            </span>
          ) : null}
        </span>
      </div>
    </div>
  );
}
