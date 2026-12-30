import { getLanguage, t as tr } from "@/app/lib/i18n";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { ChatEmailGrants } from "./EmailGrants";
import { Icon } from "./Icon";
import type { ChatSchedule, ConversationApprovalMode } from "./history";
import {
  APPROVAL_MODE_OPTIONS,
  approvalModeLabel,
  attentionScheduleId,
  formatScheduleCadence,
  pendingApprovalText,
  ScheduleMetaLine,
  scheduleMetaParts,
} from "./PatrolBanner";
import { CloseButton } from "@/app/shared/ui/CloseButton";
import { StatusChip } from "@/app/shared/ui/StatusChip";
import { useDialogA11y } from "@/app/shared/ui/useDialogA11y";
import { describeCronExpression } from "@/app/shared/lib/cron";
import { browserTimeZone, formatTimeZoneLabel } from "@/app/shared/lib/timezones";
import { checkPatrolSchedule, describePatrolScheduleProblem } from "@/app/shared/lib/patrolScheduleRules";
import { PatrolSchedulePicker } from "@/app/shared/ui/PatrolSchedulePicker";
import { RADIO_MANUAL, onRadioGroupKeyDown, radioTabIndex } from "@/app/shared/ui/radioGroupKeys";
import type { UpdateScheduleBody } from "@/app/shared/lib/patrolApi";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  NativeSelect,
  NativeSelectOption,
} from "@/components/ui/native-select";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { openedByTouch } from "./toolsPicker";

export type CreatePatrolInput = {
  title: string;
  prompt: string;
  cron?: string;
  timezone?: string;
  durationSeconds?: number;
  /** Both left out when the viewer can't set the chat's approval mode (not
   *  its owner): the server keeps the owner's mode either way, and an
   *  Autonomous request would still ask this viewer to accept the risk. */
  autoApprove?: boolean;
  approvalMode?: ConversationApprovalMode;
  /** Add alongside the chat's existing patrols; without it the server
   *  updates the latest recurring patrol in place. */
  allowMultiple?: boolean;
};

type Outcome = boolean | void | Promise<boolean | void>;

// ── PatrolForm: one form for "New patrol or timer" and "Edit patrol" ───────

const REPEAT_PRESETS = [
  { id: "1h", label: tr("Every 1h"), cron: "0 * * * *" },
  { id: "2h", label: tr("Every 2h"), cron: "0 */2 * * *" },
  { id: "4h", label: tr("Every 4h"), cron: "0 */4 * * *" },
  { id: "6h", label: tr("Every 6h"), cron: "0 */6 * * *" },
  { id: "weekdays", label: tr("Weekdays 9am"), cron: "0 9 * * 1-5" },
  { id: "daily", label: tr("Daily 9am"), cron: "0 9 * * *" },
  { id: "custom", label: tr("Custom\u0004schedule"), cron: "" },
] as const;

const ONCE_PRESETS = [
  { id: "t30m", label: tr("In 30m"), seconds: 1800 },
  { id: "t2h", label: tr("In 2h"), seconds: 7200 },
  { id: "tcustom", label: tr("Custom\u0004schedule"), seconds: 0 },
] as const;

type PresetId =
  | (typeof REPEAT_PRESETS)[number]["id"]
  | (typeof ONCE_PRESETS)[number]["id"];

const CUSTOM_TIMER_PRESETS = [
  { label: tr("15m"), value: 15, unit: "minutes" as const },
  { label: tr("45m"), value: 45, unit: "minutes" as const },
  { label: tr("1h"), value: 1, unit: "hours" as const },
  { label: tr("3h"), value: 3, unit: "hours" as const },
  { label: tr("4h"), value: 4, unit: "hours" as const },
  { label: tr("8h"), value: 8, unit: "hours" as const },
];

const DEFAULT_TASK = tr("Check for new updates, verify key metrics, and summarize anything that needs attention.");
const DEFAULT_CUSTOM_CRON = "0 9 * * 1-5";

const LABEL_CLASS =
  "font-[family-name:var(--font-code)] text-[0.6875rem] font-medium uppercase tracking-[0.1em] text-[var(--color-text-subtle)]";

type FormStart = {
  presetId: PresetId;
  customCron: string;
  customTz: string;
  timerAmount: number;
  timerUnit: "minutes" | "hours";
};

// Where an existing schedule sits in the form: a preset when its cron (in
// the browser's zone, which is what presets use) or duration matches one,
// else Custom with its own cron/zone or duration.
function formStartFor(sc: ChatSchedule | undefined): FormStart {
  const base: FormStart = {
    presetId: "2h",
    customCron: DEFAULT_CUSTOM_CRON,
    customTz: browserTimeZone(),
    timerAmount: 45,
    timerUnit: "minutes",
  };
  if (!sc) return base;
  if (sc.kind === "timer") {
    const secs = sc.duration_seconds ?? 0;
    const once = ONCE_PRESETS.find((p) => p.seconds > 0 && p.seconds === secs);
    if (once) return { ...base, presetId: once.id };
    const hours = secs >= 3600 && secs % 3600 === 0;
    return {
      ...base,
      presetId: "tcustom",
      timerAmount: Math.max(1, hours ? secs / 3600 : Math.round(secs / 60)),
      timerUnit: hours ? "hours" : "minutes",
    };
  }
  const cron = (sc.cron ?? sc.cron_expr ?? "").trim();
  const tz = sc.timezone || base.customTz;
  const repeat = REPEAT_PRESETS.find((p) => p.cron && p.cron === cron);
  if (repeat && tz === base.customTz) return { ...base, presetId: repeat.id };
  return { ...base, presetId: "custom", customCron: cron || DEFAULT_CUSTOM_CRON, customTz: tz };
}

// `deadlineSec`: a running timer's own next_run_at, when the edit keeps it.
// In the interface language, like the rest of the line ("Se ejecuta una vez ·
// lun, 9:05": the weekday continues the line, so it stays lower case there).
export function formatRunOnce(seconds: number, deadlineSec?: number): string {
  const at = new Date(deadlineSec ? deadlineSec * 1000 : Date.now() + seconds * 1000);
  const time = at.toLocaleTimeString(getLanguage(), { hour: "numeric", minute: "2-digit" });
  const sameDay = at.toDateString() === new Date().toDateString();
  // One o'clock takes the singular article in Spanish and Portuguese ("hoy a
  // la 1:05", "hoje à 1:05"), every other hour the plural ("a las 13:05").
  // English reads the same either way, and the catalog keys messages by
  // their English, so one o'clock's message shows the time as {1}.
  if (sameDay && at.getHours() === 1) return tr("Runs once · today at {1}", ["", time]);
  return sameDay
    ? tr("Runs once · today at {0}", [time])
    : tr("Runs once · {0}", [
        at.toLocaleString(getLanguage(), { weekday: "short", hour: "numeric", minute: "2-digit" }),
      ]);
}

export type PatrolFormValues = {
  title: string;
  /** Whether a label was typed. Without one, `title` is the form's
   *  placeholder name, which a chat made for the patrol does not keep. */
  labelled?: boolean;
  prompt: string;
  kind: "patrol" | "timer";
  cron?: string;
  timezone?: string;
  durationSeconds?: number;
  approvalMode: ConversationApprovalMode;
  /** Whether any schedule control was touched. An edit that did not touch
   *  them keeps the schedule exactly as it was (the form cannot show every
   *  duration the assistant can set, e.g. 90 seconds). */
  scheduleChanged: boolean;
  /** Whether the form's approval mode differs from the chat's as it is now.
   *  An edit's mode left alone follows the chat's (see PatrolForm), so a
   *  save does not put back a mode changed elsewhere meanwhile. */
  approvalModeChanged: boolean;
  /** An edit's "Reread the whole chat on every run". */
  fullHistory?: boolean;
};

// The extra ask before a chat with a running patrol goes Autonomous: its
// next run then takes live platform actions without stopping for cards.
// The Patrol bar's dropdown asks the same; every path that can switch the
// mode (the dialog's mode control and both forms) goes through this.
export function AutonomousConfirm({
  onKeep,
  onConfirm,
}: {
  onKeep: () => void;
  onConfirm: () => void;
}) {
  return (
    <div
      role="alert"
      data-testid="patrols-autonomous-confirm"
      className="grid gap-2.5 rounded-[var(--radius-md)] border border-[var(--color-warning-border)] bg-[var(--color-warning-tint)] p-2.5 pl-3"
    >
      <span className="text-[0.78rem] leading-[1.45] text-[var(--color-warning-text)]">
        {tr("Switch this running patrol to Autonomous? Its next run takes live platform actions without stopping for approval cards.")}
      </span>
      <div className="flex flex-wrap justify-end gap-2">
        <button
          type="button"
          onClick={onKeep}
          className="h-8 rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-2.5 text-[0.8125rem] font-medium whitespace-nowrap text-[var(--color-text-primary)]"
        >
          {tr("Keep current")}
        </button>
        <button
          type="button"
          onClick={onConfirm}
          className="h-8 rounded-[var(--radius-md)] border border-[var(--color-warning-border)] bg-[color-mix(in_srgb,var(--color-warning)_28%,transparent)] px-2.5 text-[0.8125rem] font-semibold whitespace-nowrap text-[var(--color-warning-text)]"
        >
          {tr("Switch to Autonomous")}
        </button>
      </div>
    </div>
  );
}

export function PatrolForm({
  mode,
  schedule,
  initialPrompt,
  approvalMode,
  showApprovalMode = true,
  onRequireAutonomousAccept,
  canCancel,
  onCancel,
  onSubmit,
  confirmAutonomous = false,
  patrolOnly = false,
  headingAction,
  intro,
  ready = true,
  headingLevel = 3,
}: {
  mode: "new" | "edit";
  /** The form's heading level where it sits: 3 under this dialog's title,
   *  2 on the Patrols page, straight under the page's h1. */
  headingLevel?: 2 | 3;
  /** The Patrols page's form: a recurring patrol only (no one-shot timers),
   *  starting from an empty task. */
  patrolOnly?: boolean;
  /** Beside the heading (the page's "Use guided setup"). */
  headingAction?: ReactNode;
  /** Above the task field (the page's "Runs in" choice). */
  intro?: ReactNode;
  /** False while something outside the form is still to be chosen (the
   *  page's existing chat): Start stays disabled. */
  ready?: boolean;
  /** A patrol in this chat is running: picking Autonomous asks once more. */
  confirmAutonomous?: boolean;
  /** The schedule being edited (edit mode). */
  schedule?: ChatSchedule;
  initialPrompt?: string;
  approvalMode: ConversationApprovalMode;
  showApprovalMode?: boolean;
  onRequireAutonomousAccept?: (onAccepted: () => void) => void;
  canCancel: boolean;
  onCancel?: () => void;
  onSubmit: (values: PatrolFormValues) => Outcome;
}) {
  const isEdit = mode === "edit";
  const Heading = headingLevel === 2 ? "h2" : "h3";
  // An edit shows the patrol as it is now in every part the person has not
  // touched: the task, the label, the schedule and the approval mode each
  // follow the patrol (and the chat's mode) until changed here. An edit can
  // stay open, hidden, while other patrols are looked at, and a part changed
  // meanwhile (by the assistant, in another tab, or the chat's mode on
  // another card) shows as it is and is not sent back. A part touched shows,
  // and saves, what was put in it. A new patrol starts from its defaults.
  const [start] = useState(() => formStartFor(schedule));
  const live = isEdit ? formStartFor(schedule) : start;
  const [scheduleSet, setScheduleSet] = useState<FormStart | null>(isEdit ? null : start);
  const { presetId, customCron, customTz, timerAmount, timerUnit } = scheduleSet ?? live;
  const editSchedule = (change: (cur: FormStart) => Partial<FormStart>) =>
    setScheduleSet((cur) => {
      const base = cur ?? live;
      return { ...base, ...change(base) };
    });
  const setPresetId = (id: PresetId) => editSchedule(() => ({ presetId: id }));
  const setCustomCron = (cron: string) => editSchedule(() => ({ customCron: cron }));
  const setCustomTz = (tz: string) => editSchedule(() => ({ customTz: tz }));
  const setTimerAmount = (n: number | ((prev: number) => number)) =>
    editSchedule((cur) => ({ timerAmount: typeof n === "function" ? n(cur.timerAmount) : n }));
  const setTimerUnit = (unit: "minutes" | "hours") => editSchedule(() => ({ timerUnit: unit }));
  const newTask = (initialPrompt ?? "").trim() || (patrolOnly ? "" : DEFAULT_TASK);
  const [taskTyped, setTask] = useState<string | null>(isEdit ? null : newTask);
  const task = taskTyped ?? schedule?.prompt ?? newTask;
  const [labelTyped, setLabel] = useState<string | null>(isEdit ? null : "");
  const label = labelTyped ?? schedule?.title ?? "";
  const [approvalPicked, setApproval] = useState<ConversationApprovalMode | null>(
    isEdit ? null : approvalMode === "manual" ? "auto" : approvalMode,
  );
  const approval = approvalPicked ?? approvalMode;
  const [historyPicked, setFullHistory] = useState<boolean | null>(null);
  const fullHistory = historyPicked ?? schedule?.full_history === true;
  const [submitting, setSubmitting] = useState(false);
  const [scheduleChanged, setScheduleChanged] = useState(false);
  const [confirmingAutonomous, setConfirmingAutonomous] = useState(false);
  const touch = () => setScheduleChanged(true);
  const idPrefix = `patrol-form-${mode}-${schedule?.id ?? "new"}`;

  const repeat = REPEAT_PRESETS.find((p) => p.id === presetId);
  const once = ONCE_PRESETS.find((p) => p.id === presetId);
  const kind: "patrol" | "timer" = once ? "timer" : "patrol";
  const maxTimerAmount = timerUnit === "hours" ? 168 : 1440;
  const clampedTimer = Math.min(maxTimerAmount, Math.max(1, Math.round(timerAmount || 1)));
  const durationSeconds = once
    ? once.id === "tcustom"
      ? clampedTimer * (timerUnit === "hours" ? 3600 : 60)
      : once.seconds
    : undefined;
  const cron = repeat ? (repeat.id === "custom" ? customCron.trim() : repeat.cron) : undefined;
  const timezone = repeat?.id === "custom" ? customTz.trim() || "UTC" : browserTimeZone();
  // The server's rules for a recurring patrol (patrolScheduleRules.ts),
  // checked whenever the request will carry a schedule: a new patrol, or an
  // edit that touched the schedule controls (editBody sends none otherwise,
  // so a stored schedule an edit leaves alone is neither re-judged nor shown
  // as wrong). The custom builder shows the problem under its fields; the
  // summary repeats it only when the builder is not on screen.
  const scheduleProblem = useMemo(
    () =>
      kind === "patrol" && cron !== undefined && (!isEdit || scheduleChanged)
        ? checkPatrolSchedule(cron, timezone)
        : null,
    [kind, cron, timezone, isEdit, scheduleChanged],
  );
  const scheduleProblemId = `${idPrefix}-schedule-problem`;
  const problemInBuilder = scheduleProblem !== null && presetId === "custom";
  const labelPlaceholder = isEdit
    ? schedule?.title || tr("Recurring Patrol")
    : kind === "timer"
      ? tr("Reminder")
      : tr("Recurring Patrol");
  const canSubmit =
    ready && task.trim().length > 0 && (kind === "timer" || Boolean(cron)) && !scheduleProblem && !submitting;
  // A paused timer has no clock time to show: resuming starts its delay
  // over from then, so it reads as the bar does (Paused · One-shot (2h)).
  const pausedTimer = isEdit && schedule?.status === "paused";
  const summary =
    kind === "timer"
      ? pausedTimer
        ? [tr("Paused"), formatScheduleCadence({ kind: "timer", duration_seconds: durationSeconds } as ChatSchedule)]
            .filter(Boolean)
            .join(" · ")
        : // An edit that leaves the schedule alone keeps the timer's own
          // deadline (editBody sends no duration), so show that one.
          formatRunOnce(
            durationSeconds ?? 0,
            isEdit && !scheduleChanged && schedule?.kind === "timer" ? schedule.next_run_at : undefined,
          )
      : scheduleProblem
        ? problemInBuilder
          ? tr("Choose when it should run")
          : describePatrolScheduleProblem(scheduleProblem)
        : cron
          ? formatScheduleCadence({ kind: "patrol", cron } as ChatSchedule) ||
            describeCronExpression(cron)
          : tr("Choose when it should run");
  const approvalDesc = APPROVAL_MODE_OPTIONS.find((o) => o.id === approval)?.desc ?? "";

  // Repeats and Once (timer) are one choice, so one radio group (Schedule)
  // with the two as labelled lists inside it: one Tab stop, and the arrow keys
  // move the choice through both. The Patrols page shows Repeats only.
  const shownPresets: readonly { id: PresetId }[] = patrolOnly ? REPEAT_PRESETS : [...REPEAT_PRESETS, ...ONCE_PRESETS];
  const checkedPreset = shownPresets.findIndex((p) => p.id === presetId);
  const chip = (id: PresetId, text: string, i: number) => {
    const selected = id === presetId;
    return (
      <button
        key={id}
        type="button"
        role="radio"
        aria-checked={selected}
        tabIndex={radioTabIndex(i, checkedPreset)}
        onKeyDown={onRadioGroupKeyDown}
        onClick={() => {
          touch();
          setPresetId(id);
        }}
        className="pill-btn hit-area-touch h-[34px] px-3.5 text-[0.8125rem]"
      >
        {text}
      </button>
    );
  };

  return (
    <form
      data-testid={isEdit ? "patrol-form-edit" : "patrol-form-new"}
      className="grid gap-5 rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-surface-2)] p-4"
      onSubmit={async (e) => {
        e.preventDefault();
        if (!canSubmit) return;
        setSubmitting(true);
        try {
          await onSubmit({
            title: label.trim() || labelPlaceholder,
            labelled: label.trim() !== "",
            prompt: task.trim(),
            kind,
            cron,
            timezone: kind === "patrol" ? timezone : undefined,
            durationSeconds,
            approvalMode: approval,
            scheduleChanged,
            approvalModeChanged: approval !== approvalMode,
            fullHistory,
          });
        } finally {
          setSubmitting(false);
        }
      }}
    >
      {/* A heading row (docs/WEB-UI-RULES.md, "Heading rows"): the heading
          is never narrower than its longest word, so where that word and
          the action beside it do not fit on one line the action drops to
          the next ("Nueva patrulla" broke as "patrull/a" at 390px). */}
      <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1.5">
        <span aria-hidden="true" className="picker-icon-tile size-7 shrink-0">
          <Icon name={isEdit ? "edit" : "plus"} className="size-3.5" />
        </span>
        <Heading className="m-0 flex-1 text-[0.9375rem] font-semibold text-[var(--color-text-primary)]">
          {isEdit ? tr("Edit patrol") : patrolOnly ? tr("New patrol") : tr("New patrol or timer")}
        </Heading>
        {headingAction}
      </div>

      {intro}

      <label className="grid gap-2">
        <span className={LABEL_CLASS}>{tr("What to check & do each run")}</span>
        <Textarea
          id={`${idPrefix}-task`}
          rows={3}
          value={task}
          onChange={(e) => setTask(e.target.value)}
          placeholder={patrolOnly ? DEFAULT_TASK : tr("e.g. Check pacing on active deals and flag anything under 90%")}
          className="min-h-[5.25rem] resize-y bg-[var(--color-surface-1)] px-3 py-2.5 text-[0.875rem] leading-[1.5]"
        />
      </label>

      <fieldset className="m-0 grid min-w-0 gap-3 border-0 p-0">
        <legend id={`${idPrefix}-schedule`} className={`${LABEL_CLASS} mb-2.5 p-0`}>{tr("Schedule")}</legend>
        <div className="grid gap-3" role="radiogroup" aria-labelledby={`${idPrefix}-schedule`}>
          <div className="grid gap-2">
            {patrolOnly ? null : (
              <span className="text-[0.75rem] text-[var(--color-text-muted)]">{tr("Repeats")}</span>
            )}
            <div className="flex flex-wrap gap-2" role="group" aria-label={tr("Repeats")}>
              {REPEAT_PRESETS.map((p, i) => chip(p.id, p.label, i))}
            </div>
          </div>
          {patrolOnly ? null : (
            <div className="grid gap-2">
              <span className="text-[0.75rem] text-[var(--color-text-muted)]">{tr("Once (timer)")}</span>
              <div className="flex flex-wrap gap-2" role="group" aria-label={tr("Once (timer)")}>
                {ONCE_PRESETS.map((p, i) => chip(p.id, p.label, REPEAT_PRESETS.length + i))}
              </div>
            </div>
          )}
        </div>
        {presetId === "custom" ? (
          <div data-testid="patrol-custom-builder">
            <PatrolSchedulePicker
              compact
              cron={customCron}
              timezone={customTz}
              onChangeCron={(c) => {
                touch();
                setCustomCron(c);
              }}
              onChangeTimezone={(z) => {
                touch();
                setCustomTz(z);
              }}
              testIdPrefix="patrol-popover-schedule"
              problem={scheduleProblem}
              problemId={scheduleProblemId}
            />
          </div>
        ) : null}
        {presetId === "tcustom" ? (
          <div
            data-testid="patrol-custom-timer"
            className="grid gap-2.5 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-surface-inset)] p-3"
          >
            {/* A radio group too: the delay is one of these, or a number of
                the person's own below (then none is checked). */}
            <div className="flex flex-wrap gap-1.5" role="radiogroup" aria-label={tr("Run once in")}>
              {CUSTOM_TIMER_PRESETS.map((tp, i) => (
                <button
                  key={tp.label}
                  type="button"
                  role="radio"
                  aria-checked={timerAmount === tp.value && timerUnit === tp.unit}
                  tabIndex={radioTabIndex(i, CUSTOM_TIMER_PRESETS.findIndex((c) => timerAmount === c.value && timerUnit === c.unit))}
                  onKeyDown={onRadioGroupKeyDown}
                  onClick={() => {
                    touch();
                    setTimerAmount(tp.value);
                    setTimerUnit(tp.unit);
                  }}
                  className="pill-btn hit-area-touch h-6 px-2.5 text-[0.72rem]"
                >
                  {tr("In {0}", [tp.label])}
                </button>
              ))}
            </div>
            <div className="grid grid-cols-2 gap-2">
              <label className="grid gap-1 text-[0.72rem] font-medium text-[var(--color-text-secondary)]">
                <span>{tr("Run once in")}</span>
                <Input
                  type="number"
                  min={1}
                  max={maxTimerAmount}
                  aria-label={tr("Timer duration")}
                  value={timerAmount}
                  onChange={(e) => {
                    touch();
                    setTimerAmount(
                      Math.min(maxTimerAmount, Math.max(1, Math.round(Number(e.target.value) || 1))),
                    );
                  }}
                  className="h-9 bg-[var(--color-surface-1)] px-2.5 text-[0.8125rem]"
                />
              </label>
              <label className="grid gap-1 text-[0.72rem] font-medium text-[var(--color-text-secondary)]">
                <span>{tr("Unit")}</span>
                <NativeSelect
                  aria-label={tr("Timer unit")}
                  value={timerUnit}
                  onChange={(e) => {
                    const nextUnit = e.target.value as "minutes" | "hours";
                    const nextMax = nextUnit === "hours" ? 168 : 1440;
                    touch();
                    setTimerUnit(nextUnit);
                    setTimerAmount((prev) => Math.min(nextMax, Math.max(1, Math.round(prev || 1))));
                  }}
                  className="h-9 bg-[var(--color-surface-1)] pr-8 pl-2.5 text-[0.8125rem]"
                >
                  <NativeSelectOption value="minutes">{tr("Minutes")}</NativeSelectOption>
                  <NativeSelectOption value="hours">{tr("Hours")}</NativeSelectOption>
                </NativeSelect>
              </label>
            </div>
          </div>
        ) : null}
      </fieldset>

      {showApprovalMode ? (
        <div className="grid gap-2">
          <span id={`${idPrefix}-approval`} className={`${LABEL_CLASS} flex items-center gap-1.5`}>
            <Icon name="zap" className="size-3 text-[var(--color-accent)]" />
            {tr("Approval mode while patrolling")}
          </span>
          <ApprovalSegmented
            labelledBy={`${idPrefix}-approval`}
            activation="automatic"
            value={approval}
            onChange={(next) => {
              setConfirmingAutonomous(false);
              if (next === "autonomous" && approval !== "autonomous" && confirmAutonomous) {
                setConfirmingAutonomous(true);
                return;
              }
              if (next === "autonomous" && onRequireAutonomousAccept) {
                onRequireAutonomousAccept(() => setApproval("autonomous"));
                return;
              }
              setApproval(next);
            }}
          />
          {confirmingAutonomous ? (
            <AutonomousConfirm
              onKeep={() => setConfirmingAutonomous(false)}
              onConfirm={() => {
                setConfirmingAutonomous(false);
                if (onRequireAutonomousAccept) {
                  onRequireAutonomousAccept(() => setApproval("autonomous"));
                  return;
                }
                setApproval("autonomous");
              }}
            />
          ) : null}
          <p className="m-0 text-[0.78rem] leading-[1.45] text-[var(--color-text-muted)]">{approvalDesc}</p>
        </div>
      ) : null}

      <label className="grid gap-2">
        <span className={LABEL_CLASS}>
          {tr("Label")}{" "}
          <span className="tracking-normal normal-case text-[var(--color-text-subtle)]">{tr("(optional)")}</span>
        </span>
        <Input
          type="text"
          value={label}
          onChange={(e) => setLabel(e.target.value)}
          placeholder={labelPlaceholder}
          className="h-[42px] bg-[var(--color-surface-1)] px-3 text-[0.875rem]"
        />
      </label>

      {isEdit ? (
        <div className="flex items-start gap-3">
          <Switch
            id={`${idPrefix}-full-history`}
            checked={fullHistory}
            onCheckedChange={setFullHistory}
            aria-describedby={`${idPrefix}-full-history-hint`}
            className="mt-0.5 shrink-0"
          />
          <div className="grid gap-0.5">
            <label htmlFor={`${idPrefix}-full-history`} className="text-[0.8125rem] text-[var(--color-text-primary)]">
              {tr("Reread the whole chat on every run")}
            </label>
            <p id={`${idPrefix}-full-history-hint`} className="m-0 text-[0.78rem] leading-[1.45] text-[var(--color-text-muted)]">
              {tr("When off, a run that starts more than an hour after the last turn reads notes the last run saved instead of the whole chat, which costs less.")}
            </p>
          </div>
        </div>
      ) : null}

      <div className="flex flex-wrap items-center gap-2.5 border-t border-[var(--color-divider)] pt-4">
        <div className="flex min-w-[12.5rem] flex-1 items-start gap-2">
          <Icon name="clock" className="mt-px size-4 shrink-0 text-[var(--color-accent)]" />
          <div className="grid gap-0.5">
            <span
              data-testid="patrol-form-summary"
              id={scheduleProblem && !problemInBuilder ? scheduleProblemId : undefined}
              className={`text-[0.8125rem] [overflow-wrap:anywhere] ${scheduleProblem && !problemInBuilder ? "text-[var(--color-danger)]" : "text-[var(--color-text-primary)]"}`}
            >
              {summary}
            </span>
            {kind === "patrol" ? (
              <span className="text-[0.75rem] text-[var(--color-text-subtle)]">
                {tr("Times in {0}", [formatTimeZoneLabel(timezone)])}
              </span>
            ) : null}
          </div>
        </div>
        {canCancel ? (
          <Button type="button" variant="outline" onClick={onCancel}>
            {tr("Cancel")}
          </Button>
        ) : null}
        <Button
          type="submit"
          disabled={!canSubmit}
          aria-describedby={scheduleProblem ? scheduleProblemId : undefined}
        >
          {submitting
            ? isEdit
              ? tr("Saving…")
              : tr("Starting…")
            : isEdit
              ? tr("Save changes")
              : kind === "timer"
                ? tr("Set timer")
                : tr("Start patrol")}
        </Button>
      </div>
    </form>
  );
}

export function ApprovalSegmented({
  value,
  onChange,
  activation,
  labelledBy,
  label,
  testIdPrefix,
}: {
  value: ConversationApprovalMode;
  onChange: (mode: ConversationApprovalMode) => void;
  /** "manual" where a change is applied at once (a patrol's own mode): the
   * arrow keys then only move the focus, and Space or Enter picks, so moving
   * through the options never switches the mode or opens the Autonomous
   * confirmation. "automatic" in a form, saved on submit. */
  activation: "automatic" | "manual";
  labelledBy?: string;
  label?: string;
  testIdPrefix?: string;
}) {
  return (
    <div
      role="radiogroup"
      aria-labelledby={labelledBy}
      aria-label={label}
      {...(activation === "manual" ? RADIO_MANUAL : {})}
      className="grid grid-cols-3 gap-1 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-surface-1)] p-1"
    >
      {APPROVAL_MODE_OPTIONS.map((opt, i) => {
        const selected = opt.id === value;
        return (
          <button
            key={opt.id}
            type="button"
            role="radio"
            aria-checked={selected}
            tabIndex={radioTabIndex(i, APPROVAL_MODE_OPTIONS.findIndex((o) => o.id === value))}
            onKeyDown={onRadioGroupKeyDown}
            data-testid={testIdPrefix ? `${testIdPrefix}-${opt.id}` : undefined}
            onClick={() => onChange(opt.id)}
            className={`h-9 rounded-[calc(var(--radius-md)-2px)] text-[0.8125rem] font-medium transition ${
              selected
                ? opt.id === "autonomous"
                  ? "bg-[var(--color-warning-tint)] text-[var(--color-warning-text)] shadow-[inset_0_0_0_1px_var(--color-warning-border)]"
                  : "bg-[var(--color-selected-bg)] text-[var(--color-text-primary)] shadow-[inset_0_0_0_1px_var(--color-selected-border)]"
                : "text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)]"
            }`}
          >
            {opt.label}
          </button>
        );
      })}
    </div>
  );
}

// ── PatrolsDialog: the clock's "Patrols & timers" manager ───────────────────

export function PatrolsDialog({
  conversationId,
  schedules,
  approvalMode,
  canChangeApprovalMode,
  onRequireAutonomousAccept,
  onChangeApprovalMode,
  barShown,
  onSetBarShown,
  canCreate = true,
  pendingApprovals = 0,
  onReview,
  isStreaming,
  initialPrompt,
  onRunNow,
  onTogglePause,
  onRemove,
  onSave,
  onStart,
  error = null,
  onDismissError,
  onClose,
}: {
  /** The open chat, whose email grants are listed (docs/EMAIL-GRANTS.md). */
  conversationId?: string | null;
  /** The conversation's armed or paused patrols and timers. */
  schedules: ChatSchedule[];
  approvalMode: ConversationApprovalMode;
  canChangeApprovalMode: boolean;
  onRequireAutonomousAccept?: (onAccepted: () => void) => void;
  onChangeApprovalMode?: (mode: ConversationApprovalMode) => void;
  barShown: boolean;
  onSetBarShown: (shown: boolean) => void;
  /** False in a sealed (lockdown) chat: existing patrols can be managed,
   *  new ones cannot be started from here. */
  canCreate?: boolean;
  pendingApprovals?: number;
  onReview?: () => void;
  isStreaming?: boolean;
  initialPrompt?: string;
  onRunNow: (scheduleId: string) => unknown;
  onTogglePause: (scheduleId: string, status: ChatSchedule["status"]) => unknown;
  onRemove: (scheduleId: string) => unknown;
  onSave: (
    scheduleId: string,
    body: UpdateScheduleBody,
    approvalMode: ConversationApprovalMode,
  ) => Outcome;
  onStart: (input: CreatePatrolInput) => Outcome;
  /** The last patrol action's failure (the rail toast is under the scrim). */
  error?: string | null;
  onDismissError?: () => void;
  onClose: () => void;
}) {
  const hasPatrols = schedules.length > 0;
  const [expandedId, setExpandedId] = useState<string | null>(null);
  // The cards take turns being open, but an edit is not lost to that: each
  // card's editor stays mounted, only hidden, while another card or the new
  // form is shown, and opening the card again finds what was typed. Closing
  // the card itself, Cancel or a save ends its edit (docs/WEB-UI-RULES.md,
  // "Tabs").
  const [editingIds, setEditingIds] = useState<ReadonlySet<string>>(() => new Set());
  const endEdit = (id: string) =>
    setEditingIds((prev) => {
      if (!prev.has(id)) return prev;
      const next = new Set(prev);
      next.delete(id);
      return next;
    });
  const [adding, setAdding] = useState(false);
  const [confirmRemoveId, setConfirmRemoveId] = useState<string | null>(null);
  // Every schedule with a request in flight: actions on another card can
  // start meanwhile, and one finishing must not free the other's controls.
  const [busyIds, setBusyIds] = useState<ReadonlySet<string>>(() => new Set());
  const [justAddedId, setJustAddedId] = useState<string | null>(null);
  const [confirmAutonomousId, setConfirmAutonomousId] = useState<string | null>(null);
  const anyArmed = schedules.some((s) => s.status === "active");
  const [nowSec, setNowSec] = useState(() => Math.floor(Date.now() / 1000));
  const knownIdsRef = useRef<Set<string> | null>(null);
  const panelRef = useRef<HTMLDivElement | null>(null);
  const firstFieldRef = useRef<HTMLButtonElement | null>(null);
  const showForm = canCreate && (!hasPatrols || adding);
  // One form is shown at a time: an open card's edit hides the new form
  // (kept, like the edits), and "New patrol or timer" brings it back. A card
  // that went away (a timer that ended, a patrol removed elsewhere) hides
  // nothing.
  const editShown =
    expandedId !== null && editingIds.has(expandedId) && schedules.some((s) => s.id === expandedId);

  useDialogA11y(true, panelRef, onClose, {
    initialFocusRef: openedByTouch() || !hasPatrols ? panelRef : firstFieldRef,
  });

  useEffect(() => {
    const id = window.setInterval(() => setNowSec(Math.floor(Date.now() / 1000)), 10_000);
    return () => window.clearInterval(id);
  }, []);

  // Outline the card a start just added, so the new patrol is easy to find.
  useEffect(() => {
    const ids = new Set(schedules.map((s) => s.id));
    const known = knownIdsRef.current;
    if (known) {
      const added = schedules.find((s) => !known.has(s.id));
      if (added) setJustAddedId(added.id);
    }
    knownIdsRef.current = ids;
  }, [schedules]);

  const attentionId = pendingApprovals > 0 ? attentionScheduleId(schedules) : null;

  // The ref refuses a second action on a schedule already in flight (the
  // state alone lags a render); a refused one reports false.
  const busyRef = useRef<Set<string>>(new Set());
  const runBusy = async (id: string, fn: () => unknown): Promise<unknown> => {
    if (busyRef.current.has(id)) return false;
    busyRef.current.add(id);
    setBusyIds((prev) => new Set(prev).add(id));
    try {
      return await fn();
    } finally {
      busyRef.current.delete(id);
      setBusyIds((prev) => {
        const next = new Set(prev);
        next.delete(id);
        return next;
      });
    }
  };

  const content = (
    <div className="scrim fixed inset-0 z-[1200] flex items-stretch justify-center p-0 sm:items-center sm:p-4">
      <button
        type="button"
        tabIndex={-1}
        aria-hidden="true"
        onClick={onClose}
        className="absolute inset-0 cursor-default"
      />
      <div
        ref={panelRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-labelledby="patrols-dialog-title"
        data-testid="patrols-dialog"
        className="picker-modal relative z-10 outline-none sm:max-w-[37.5rem] sm:[max-height:min(52rem,calc(100dvh-4rem))]"
      >
        <div className="picker-modal__head items-start gap-3.5 border-b border-[var(--color-divider)] !pb-4 sm:!pl-6">
          <span aria-hidden="true" className="picker-icon-tile size-10 shrink-0">
            <Icon name="clock" className="size-5" />
          </span>
          <div className="grid min-w-0 flex-1 gap-1">
            <h2 id="patrols-dialog-title" className="picker-modal__title">
              {tr("Patrols & timers")}
            </h2>
            <p className="m-0 text-[0.8125rem] leading-[1.45] text-[var(--color-text-muted)]">
              {tr("Wake this conversation on your cadence with its history, workspace files, and enabled connectors.")}
            </p>
          </div>
          <CloseButton label={tr("Close patrols")} onClick={onClose} className="any-pointer-coarse:size-11" />
        </div>

        <div className="picker-modal__body grid content-start gap-5 sm:!px-6 sm:!pt-5 sm:!pb-6">
          {error ? (
            <div
              role="alert"
              data-testid="patrols-error"
              className="flex items-start gap-2 rounded-[var(--radius-md)] border border-[var(--color-danger-border)] px-2.5 py-1.5 text-[0.78rem] leading-[1.55] text-[var(--color-danger)]"
            >
              <p className="m-0 min-w-0 flex-1">{error}</p>
              {onDismissError ? (
                <CloseButton label={tr("Dismiss error")} onClick={onDismissError} className="-my-1 -mr-1.5 shrink-0" />
              ) : null}
            </div>
          ) : null}
          {hasPatrols ? (
            <section aria-labelledby="patrols-dialog-active" className="grid gap-2.5">
              <div className="flex flex-wrap items-center gap-2">
                <h3 id="patrols-dialog-active" className={`${LABEL_CLASS} m-0`}>
                  {tr("Active in this chat")}
                </h3>
                <span className="rounded-[var(--radius-pill)] bg-[var(--color-selected-bg)] px-[7px] py-0.5 font-[family-name:var(--font-code)] text-[0.6875rem] text-[var(--color-accent)]">
                  {schedules.length}
                </span>
                <span className="flex-1" />
                <label className="inline-flex cursor-pointer items-center gap-2.5 text-[0.78rem] text-[var(--color-text-secondary)]">
                  {tr("Show bar above composer")}
                  <Switch
                    data-testid="patrols-show-bar"
                    checked={barShown}
                    onCheckedChange={(v) => onSetBarShown(Boolean(v))}
                  />
                </label>
              </div>

              <ul className="m-0 grid list-none gap-2 p-0">
                {schedules.map((sc, idx) => {
                  const isPaused = sc.status === "paused";
                  const isExpanded = expandedId === sc.id;
                  const isEditing = editingIds.has(sc.id);
                  const attention = sc.id === attentionId;
                  const isConfirm = confirmRemoveId === sc.id;
                  const busy = busyIds.has(sc.id) || Boolean(isStreaming);
                  const meta = [...scheduleMetaParts(sc, nowSec), approvalModeLabel(approvalMode)];
                  return (
                    <li
                      key={sc.id}
                      data-testid="patrols-card"
                      className={`overflow-hidden rounded-[var(--radius-lg)] border bg-[var(--color-surface-2)] ${
                        justAddedId === sc.id
                          ? "border-[var(--color-accent)]"
                          : isExpanded
                            ? "border-[var(--color-selected-border)]"
                            : "border-[var(--color-border)]"
                      }`}
                    >
                      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 py-1.5 pr-2.5 pl-1">
                        <button
                          ref={idx === 0 ? firstFieldRef : undefined}
                          type="button"
                          aria-expanded={isExpanded}
                          onClick={() => {
                            if (isExpanded) endEdit(sc.id);
                            setExpandedId(isExpanded ? null : sc.id);
                            setConfirmAutonomousId(null);
                            setConfirmRemoveId(null);
                            setJustAddedId(null);
                          }}
                          className="flex min-h-[52px] min-w-0 flex-[1_1_15rem] items-center gap-2.5 rounded-[var(--radius-md)] px-2 py-1.5 text-left transition hover:bg-[var(--color-overlay-soft)]"
                        >
                          <Icon
                            name="chevron-down"
                            className={`size-4 shrink-0 text-[var(--color-text-subtle)] transition-transform ${
                              isExpanded ? "" : "-rotate-90"
                            }`}
                          />
                          <span
                            aria-hidden="true"
                            className={`inline-block size-2 shrink-0 rounded-full ${
                              isPaused
                                ? "border-2 border-[var(--color-text-muted)]"
                                : attention
                                  ? "bg-[var(--color-warning)] shadow-[0_0_0_3px_var(--color-warning-tint)]"
                                  : "bg-[var(--color-status-success-fg,#10b981)]"
                            }`}
                          />
                          <span className="grid min-w-0 flex-1 gap-[3px]">
                            <span className="flex min-w-0 items-center gap-2">
                              <StatusChip tone={sc.kind === "timer" ? "neutral" : "accent"} caps className="shrink-0">
                                {sc.kind === "timer" ? tr("timer") : tr("patrol")}
                              </StatusChip>
                              <span className="min-w-0 truncate text-[0.875rem] font-semibold text-[var(--color-text-primary)]">
                                {sc.title}
                              </span>
                            </span>
                            <ScheduleMetaLine
                              testId="patrols-card-meta"
                              className="min-w-0 text-[0.78rem] text-[var(--color-text-muted)]"
                              parts={meta}
                            />
                          </span>
                        </button>
                        <div className="ml-auto flex shrink-0 items-center gap-2 pb-1 pl-8 sm:pb-0 sm:pl-0">
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => void runBusy(sc.id, () => onRunNow(sc.id))}
                          className="pill-btn inline-flex h-9 shrink-0 items-center gap-1.5 font-medium disabled:opacity-40"
                        >
                          <Icon name="play" className="size-3" />
                          {tr("Run now")}
                        </button>
                        <button
                          type="button"
                          disabled={busy}
                          aria-label={isPaused ? tr("Resume {0}", [sc.title]) : tr("Pause {0}", [sc.title])}
                          title={isPaused ? tr("Resume {0}", [sc.title]) : tr("Pause {0}", [sc.title])}
                          onClick={() => void runBusy(sc.id, () => onTogglePause(sc.id, sc.status))}
                          className="hit-area inline-flex size-9 shrink-0 items-center justify-center rounded-[var(--radius-md)] border border-[var(--color-border-strong)] text-[var(--color-text-secondary)] transition hover:bg-[var(--color-overlay-soft)] hover:text-[var(--color-text-primary)] disabled:opacity-40"
                        >
                          <Icon name={isPaused ? "play" : "pause"} className="size-3.5" />
                        </button>
                        </div>
                      </div>

                      {attention ? (
                        <div className="mx-3 mb-3 flex items-center gap-2.5 rounded-[var(--radius-md)] border border-[var(--color-warning-border)] bg-[var(--color-warning-tint)] py-1.5 pr-1.5 pl-3">
                          <Icon name="alert-circle" className="size-4 shrink-0 text-[var(--color-warning-icon)]" />
                          <span className="min-w-0 flex-1 text-[0.8125rem] text-[var(--color-warning-text)]">
                            {pendingApprovalText(pendingApprovals)}
                          </span>
                          {onReview ? (
                            <button
                              type="button"
                              onClick={onReview}
                              className="h-8 shrink-0 rounded-[var(--radius-md)] border border-[var(--color-warning-border)] px-3 text-[0.8125rem] font-medium text-[var(--color-warning-text)] transition hover:bg-[var(--color-warning-tint)]"
                            >
                              {tr("Review in chat")}
                            </button>
                          ) : null}
                        </div>
                      ) : null}

                      {isExpanded && !isEditing ? (
                        <div className="grid gap-4 border-t border-[var(--color-divider)] px-4 pt-3.5 pb-4">
                          {canChangeApprovalMode && onChangeApprovalMode ? (
                            <div className="grid gap-2">
                              <span className={LABEL_CLASS}>{tr("Approval mode")}</span>
                              <ApprovalSegmented
                                label={tr("Approval mode")}
                                activation="manual"
                                testIdPrefix="patrols-mode"
                                value={approvalMode}
                                onChange={(next) => {
                                  setConfirmAutonomousId(null);
                                  if (next === approvalMode) return;
                                  if (next === "autonomous" && anyArmed) {
                                    setConfirmAutonomousId(sc.id);
                                    return;
                                  }
                                  onChangeApprovalMode(next);
                                }}
                              />
                              {confirmAutonomousId === sc.id ? (
                                <AutonomousConfirm
                                  onKeep={() => setConfirmAutonomousId(null)}
                                  onConfirm={() => {
                                    setConfirmAutonomousId(null);
                                    onChangeApprovalMode("autonomous");
                                  }}
                                />
                              ) : null}
                              <p className="m-0 text-[0.78rem] leading-[1.45] text-[var(--color-text-muted)]">
                                {APPROVAL_MODE_OPTIONS.find((o) => o.id === approvalMode)?.desc}
                                {schedules.length > 1 ? ` ${tr("Applies to every patrol in this chat.")}` : ""}
                              </p>
                            </div>
                          ) : null}
                          <div className="grid gap-1.5">
                            <span className={LABEL_CLASS}>{tr("Each run")}</span>
                            <p className="m-0 text-[0.84rem] leading-[1.5] whitespace-pre-wrap text-[var(--color-text-secondary)]">
                              {sc.prompt}
                            </p>
                          </div>
                          <div className="flex flex-wrap items-center gap-2">
                            <button
                              type="button"
                              disabled={busyIds.has(sc.id)}
                              onClick={() => {
                                setEditingIds((prev) => new Set(prev).add(sc.id));
                                setConfirmRemoveId(null);
                              }}
                              className="pill-btn inline-flex h-9 items-center gap-2 px-3.5 font-medium disabled:opacity-40"
                            >
                              <Icon name="edit" className="size-3.5" />
                              {tr("Edit schedule & task")}
                            </button>
                            <span className="flex-1" />
                            <button
                              type="button"
                              data-testid="patrols-remove"
                              disabled={busy && isConfirm}
                              onClick={async () => {
                                if (!isConfirm) {
                                  setConfirmRemoveId(sc.id);
                                  return;
                                }
                                // A refused or unreachable DELETE leaves the
                                // confirm armed so one click retries it.
                                const ok = await runBusy(sc.id, () => onRemove(sc.id));
                                if (ok === false) return;
                                setConfirmRemoveId(null);
                                setExpandedId(null);
                              }}
                              className={`h-9 rounded-[var(--radius-md)] border px-3 text-[0.8125rem] font-medium transition ${
                                isConfirm
                                  ? "border-[var(--color-status-error-border)] bg-[var(--color-status-error-bg)] text-[var(--color-status-error-fg)]"
                                  : "border-transparent text-[var(--color-status-error-fg)] hover:bg-[var(--color-status-error-bg)]"
                              }`}
                            >
                              {isConfirm
                                ? sc.kind === "timer"
                                  ? tr("Confirm cancel timer")
                                  : tr("Confirm remove")
                                : sc.kind === "timer"
                                  ? tr("Cancel timer")
                                  : tr("Remove patrol")}
                            </button>
                            {isConfirm ? (
                              <span role="status" className="w-full text-right text-[0.75rem] text-[var(--color-text-muted)]">
                                {sc.kind === "timer"
                                  ? tr("The timer won't fire. Click again to confirm.")
                                  : tr("The patrol stops for good. Click again to confirm.")}
                              </span>
                            ) : null}
                          </div>
                        </div>
                      ) : null}

                      {isEditing ? (
                        <div hidden={!isExpanded} className="border-t border-[var(--color-divider)] p-3">
                          <PatrolForm
                            mode="edit"
                            schedule={sc}
                            approvalMode={approvalMode}
                            showApprovalMode={canChangeApprovalMode}
                            onRequireAutonomousAccept={onRequireAutonomousAccept}
                            confirmAutonomous={anyArmed}
                            canCancel
                            onCancel={() => endEdit(sc.id)}
                            onSubmit={async (v) => {
                              // Busy like the card's other actions: Run now
                              // or Pause during the save would race it.
                              const ok = (await runBusy(sc.id, () =>
                                onSave(sc.id, editBody(sc, v), v.approvalModeChanged ? v.approvalMode : approvalMode),
                              )) as boolean | void;
                              if (ok !== false) endEdit(sc.id);
                              return ok;
                            }}
                          />
                        </div>
                      ) : null}
                    </li>
                  );
                })}
              </ul>
            </section>
          ) : null}

          {conversationId ? <ChatEmailGrants conversationId={conversationId} labelClass={LABEL_CLASS} /> : null}

          {!hasPatrols && !canCreate ? (
            <p className="m-0 text-[0.84rem] text-[var(--color-text-muted)]">
              {tr("No patrols or timers in this chat.")}
            </p>
          ) : null}

          {canCreate && hasPatrols && (!adding || editShown) ? (
            <button
              type="button"
              data-testid="patrols-add"
              onClick={() => {
                setAdding(true);
                setExpandedId(null);
                setJustAddedId(null);
              }}
              className="flex min-h-14 w-full items-center justify-center gap-2.5 rounded-[var(--radius-lg)] border border-dashed border-[var(--color-border-strong)] text-[0.875rem] font-medium text-[var(--color-accent)] transition hover:bg-[var(--color-overlay-soft)]"
            >
              <Icon name="plus" className="size-4" />
              {tr("New patrol or timer")}
            </button>
          ) : null}

          {showForm ? (
            <div hidden={editShown}>
              <PatrolForm
                mode="new"
                initialPrompt={initialPrompt}
                approvalMode={approvalMode}
                showApprovalMode={canChangeApprovalMode}
                onRequireAutonomousAccept={onRequireAutonomousAccept}
                confirmAutonomous={anyArmed}
                canCancel={hasPatrols}
                onCancel={() => setAdding(false)}
                onSubmit={async (v) => {
                  const ok = await onStart({
                    title: v.title,
                    prompt: v.prompt,
                    cron: v.cron,
                    timezone: v.timezone,
                    durationSeconds: v.durationSeconds,
                    ...(canChangeApprovalMode
                      ? { autoApprove: v.approvalMode !== "manual", approvalMode: v.approvalMode }
                      : {}),
                    // "New patrol or timer" next to existing patrols adds one;
                    // it must never overwrite the patrol already running.
                    allowMultiple: hasPatrols || undefined,
                  });
                  if (ok !== false) setAdding(false);
                  return ok;
                }}
              />
            </div>
          ) : null}
        </div>
      </div>
    </div>
  );

  if (typeof document === "undefined") return content;
  return createPortal(content, document.body);
}

// The PATCH body for an edit: only what changed, so saving a new label or
// task never re-arms the schedule (a new cron or duration recomputes its
// next run, and a timer's duration counts from now). A part of an edit left
// alone shows the patrol as it is (PatrolForm), so it equals `sc` and is not
// sent: a change made elsewhere meanwhile is not put back.
export function editBody(sc: ChatSchedule, v: PatrolFormValues): UpdateScheduleBody {
  const body: UpdateScheduleBody = {};
  if (v.title !== sc.title) body.title = v.title;
  if (v.prompt !== sc.prompt) body.prompt = v.prompt;
  if (v.fullHistory !== undefined && v.fullHistory !== (sc.full_history === true)) body.full_history = v.fullHistory;
  if (!v.scheduleChanged) return body;
  if (v.kind === "patrol") {
    const cur = (sc.cron ?? sc.cron_expr ?? "").trim();
    if (sc.kind === "timer" || v.cron !== cur || (v.timezone && v.timezone !== sc.timezone)) {
      body.cron = v.cron;
      body.timezone = v.timezone;
    }
  } else if (sc.kind !== "timer" || v.durationSeconds !== sc.duration_seconds) {
    body.duration_seconds = v.durationSeconds;
  }
  return body;
}
