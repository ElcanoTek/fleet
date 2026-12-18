import { formatCredits } from "@/app/shared/lib/credits";
import { rich } from "@/app/lib/i18n/rich";
import { formatList, formatNumber, t as tr, tCount } from "@/app/lib/i18n";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type {
  CostForecast,
  McpServer,
  MCPChoice,
  Task,
  TaskCreate,
  TaskTemplate,
} from "@/app/shared/lib/orchestratorApi";
import { orchestratorApi } from "@/app/shared/lib/orchestratorApi";
import { applyTemplateVars, humanizeVarName, promptableVars } from "@/app/shared/lib/taskTemplates";
import { validateTaskForm, validateCronExpression } from "@/app/shared/lib/validation";
import { cronInZone } from "@/app/shared/lib/cadenceZone";
import { buildPromptWithRecipients, splitPromptRecipients } from "./taskEmailBlock";
import { RecipientsField, type RecipientsFieldHandle } from "./RecipientsField";
import { isTerminal } from "./taskDisplay";
import { describeCronExpression } from "@/app/shared/lib/cron";
import { Icon } from "@/app/shared/ui/Icon";
import { onRadioGroupKeyDown, radioTabIndex } from "@/app/shared/ui/radioGroupKeys";
import { dateInZone, endOfDayInZone, nextCronOccurrence, formatNextRun } from "@/app/shared/lib/cronNext";
import {
  browserTimeZone,
  formatTimeZoneLabel,
  isValidTimeZone,
  sameTimeZone,
  timeZoneOptions,
} from "@/app/shared/lib/timezones";
import { CloseButton } from "@/app/shared/ui/CloseButton";
import { useToast } from "@/app/shared/ui/Toast";
import { useDialogA11y } from "@/app/shared/ui/useDialogA11y";
import { ModelPicker } from "@/app/shared/ui/ModelPicker";
import {
  currentTaskFallbackModel,
  currentTaskModel,
} from "@/app/lib/modelAliases";
import { useClientConfig } from "@/app/lib/useClientConfig";
import { McpServerPicker } from "@/app/shared/ui/McpServerPicker";
import { FileUpload, type FileUploadHandle, type FileEntry } from "@/app/shared/ui/FileUpload";
import { CostForecastPanel } from "./CostForecastPanel";
import { PromptLibrary } from "@/app/shared/ui/PromptLibrary";
import { readPref, writePref } from "@/app/shared/lib/storage";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";

// TaskCreateModal — the create-task form, matching the elevated New Task design
// (states: default · filled · advanced · validation · submitting · scrolled ·
// dirty-close; dark + light). Every live capability survives the redesign:
// prompt, context (documentation · tags · persona), the schedule (now a
// segmented Run now · Run once · Repeat mode — the old both-fields-filled state
// is unrepresentable in the UI; the API still accepts both), email recipients
// (chip input), the full MCP roster with credential accounts, attachments,
// templates, and the Advanced cluster (model · limits · behavior · gate).
//
// Lifecycle contracts:
//  - Esc / ✕ / Cancel / outside-click run requestClose(): clean forms close
//    instantly; dirty forms get the in-modal "Discard this task?" guard; while
//    submitting, close is deferred entirely.
//  - Discard and a successful create RESET the form (the guard's "will be lost"
//    copy is only honest because they do).
//  - Validation runs on blur and on submit; errors render adjacent to their
//    field; Launch is disabled ONLY while the prompt is empty (visible reason
//    in the footer) — with field errors it stays enabled and the footer counts
//    what's blocking.

// TITLE_MAX_LENGTH mirrors the server's maxTaskTitleChars, so an over-long
// title is caught in the form instead of coming back as a 400.
const TITLE_MAX_LENGTH = 120;

// PROMPT_AUTOGROW_MAX_PX caps how tall the prompt field grows on its OWN. It is
// deliberately modest — the schedule, tools and Launch button live below it, and
// an auto-grown field that swallows the form makes them unreachable. Deliberate
// enlargement (the drag grip, the Expand toggle) is bounded far higher by the
// stylesheet's max-height instead.
const PROMPT_AUTOGROW_MAX_PX = 240;

// The expanded-editor preference is per browser: an operator who edits long
// protocol prompts wants the tall pane every time, not once per modal.
const PROMPT_EXPANDED_STORAGE_KEY = "fleet-task-prompt-expanded";

// The form's pre-filled model pair is LIVE, not compiled in: the primary is the
// workspace task tier (Settings → Model tiers → Task model, which follows the
// advanced model unless overridden — a task is a long unattended run, unlike a
// chat) and the fallback is the operator's scheduler fallback when one is set. Both arrive with /api/client-config, which
// the Operations Center shell fetches on mount; before it lands the compiled-in
// pair (modelAliases.ts) stands in.
const defaultPrimaryModel = () => currentTaskModel();
const defaultFallbackModel = () => currentTaskFallbackModel();

const SCHEDULE_PRESETS = [
  { label: tr("Weekdays 9am"), cron: "0 9 * * 1-5" },
  { label: tr("Weekly Mon"), cron: "0 9 * * 1" },
  { label: tr("Mon & Thu 1pm"), cron: "0 13 * * 1,4" },
  { label: tr("Wed 5am"), cron: "0 5 * * 3" },
];

type ScheduleMode = "now" | "once" | "repeat";
type RepeatEditor = "simple" | "cron";
// When the repeat chain stops: never, at the end of a calendar date, or after
// a total number of runs.
type RepeatEndMode = "never" | "date" | "count";
type SimpleFrequency = "daily" | "weekdays" | "weekly";

// `short` is the day's own abbreviation in each language (the same words as
// the patrol schedule picker's day buttons), not a slice of the long name.
const WEEKDAYS = [
  { value: "1", short: tr("Mon"), label: tr("Monday") },
  { value: "2", short: tr("Tue"), label: tr("Tuesday") },
  { value: "3", short: tr("Wed"), label: tr("Wednesday") },
  { value: "4", short: tr("Thu"), label: tr("Thursday") },
  { value: "5", short: tr("Fri"), label: tr("Friday") },
  { value: "6", short: tr("Sat"), label: tr("Saturday") },
  { value: "0", short: tr("Sun"), label: tr("Sunday") },
];

type SimpleSchedule = { frequency: SimpleFrequency; time: string; weekdays: string[] };

function simpleScheduleCron(frequency: SimpleFrequency, time: string, weekdays: string[]): string {
  const [hour = "9", minute = "0"] = (time || "09:00").split(":");
  const day = frequency === "weekdays" ? "1-5" : frequency === "weekly" ? weekdays.join(",") : "*";
  return `${Number(minute)} ${Number(hour)} * * ${day}`;
}

// parseSimpleSchedule hydrates the friendly editor from the subset it can
// represent. Anything more complex stays in Advanced cron rather than being
// shown inaccurately by simpler controls.
function parseSimpleSchedule(raw: string): SimpleSchedule | null {
  const [minuteRaw, hourRaw, monthDay, month, weekDay, ...rest] = raw.trim().split(/\s+/);
  const minute = Number(minuteRaw);
  const hour = Number(hourRaw);
  if (
    rest.length > 0 ||
    !Number.isInteger(minute) ||
    minute < 0 ||
    minute > 59 ||
    !Number.isInteger(hour) ||
    hour < 0 ||
    hour > 23 ||
    monthDay !== "*" ||
    month !== "*"
  ) {
    return null;
  }
  const time = `${String(hour).padStart(2, "0")}:${String(minute).padStart(2, "0")}`;
  if (weekDay === "*") return { frequency: "daily", time, weekdays: ["1"] };
  if (weekDay === "1-5") return { frequency: "weekdays", time, weekdays: ["1"] };
  if (!weekDay) return null;
  const requested = weekDay.split(",");
  if (requested.length === 0 || requested.some((day) => !/^[0-6]$/.test(day))) return null;
  const weekdays = WEEKDAYS.map((day) => day.value).filter((day) => requested.includes(day));
  if (weekdays.length !== new Set(requested).size) return null;
  return { frequency: "weekly", time, weekdays };
}

const SCHEDULE_MODES: Array<{ id: ScheduleMode; label: string }> = [
  { id: "now", label: tr("Run now") },
  { id: "once", label: tr("Run once") },
  { id: "repeat", label: tr("Repeat") },
];

export type TaskCreateModalProps = {
  open: boolean;
  servers: McpServer[];
  serversLoading?: boolean;
  onClose: () => void;
  onCreated: () => void;
  // Edit mode: when set, the form opens prefilled from this task and Save
  // updates it instead of creating. Pending/scheduled tasks edit in place
  // (PUT — the definition, i.e. every future run, with a run-once escape
  // hatch for recurring tasks); terminal tasks resubmit as a new one-off run
  // with the changes as overrides.
  editTask?: Task | null;
  onUpdated?: () => void;
};

// taskToFormValues maps a task (or null for create mode) onto the form's
// initial state. Pure: the modal remounts per edit target (parent keys the
// component on the task id), so useState initializers read these once.
// Pre-run gate timeout bounds (#269): the server accepts 1..300s; a blank or
// unparseable field falls back to the default rather than to 0.
const RUN_IF_TIMEOUT_DEFAULT = 30;
const RUN_IF_TIMEOUT_MIN = 1;
const RUN_IF_TIMEOUT_MAX = 300;

// normalizeRunIfTimeout turns the raw timeout input into the integer the API
// gets: blank/NaN/zero/negative → the default, otherwise clamped into the
// accepted range. Zero is the API's own "use the default 30" spelling (an
// omitted timeout_seconds), so a task created by an API client with no timeout
// arrives here as 0 and must round-trip as 30 — clamping it to the minimum
// silently turned a 30s gate into a 1s one on any unrelated edit.
export function normalizeRunIfTimeout(raw: string): number {
  const n = Number.parseInt(raw, 10);
  if (!Number.isFinite(n) || n <= 0) return RUN_IF_TIMEOUT_DEFAULT;
  return Math.min(RUN_IF_TIMEOUT_MAX, Math.max(RUN_IF_TIMEOUT_MIN, n));
}

function taskToFormValues(task: Task | null) {
  const rec = task?.recurrence ?? "";
  const parsed = parseSimpleSchedule(rec);
  let scheduleMode: ScheduleMode = "now";
  let scheduledDate = "";
  let scheduledTime = "09:00";
  if (rec) {
    scheduleMode = "repeat";
  } else if (task?.scheduled_for) {
    const d = new Date(task.scheduled_for);
    if (!Number.isNaN(d.getTime())) {
      const pad = (n: number) => String(n).padStart(2, "0");
      scheduleMode = "once";
      scheduledDate = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
      scheduledTime = `${pad(d.getHours())}:${pad(d.getMinutes())}`;
    }
  }
  // Recipients live inside the stored prompt (see taskEmailBlock.ts). Splitting
  // them back out here is what lets the form treat them as their own field: the
  // textarea shows the author's text, and replacing it — which is exactly what
  // inserting a library prompt does — can no longer take the recipients with it.
  const { basePrompt, recipients } = splitPromptRecipients(task?.prompt ?? "");
  return {
    title: task?.title ?? "",
    prompt: basePrompt,
    emails: recipients,
    description: task?.description ?? "",
    tagsInput: (task?.tags ?? []).join(", "),
    persona: task?.persona ?? "",
    scheduleMode,
    scheduledDate,
    scheduledTime,
    recurrence: rec,
    // The zone the repeat fires in: an edited task keeps its stored zone (a
    // task created before the form sent one is on the server default, usually
    // UTC, and the picker says so); a new task starts in the author's own.
    timezone: task?.timezone?.trim() || browserTimeZone(),
    repeatEditor: (rec && !parsed ? "cron" : "simple") as RepeatEditor,
    endMode: (task?.recurrence_until
      ? "date"
      : typeof task?.recurrence_remaining === "number"
        ? "count"
        : "never") as RepeatEndMode,
    // The end date is a calendar day in the task's zone (see buildTaskData),
    // so read it back there — not off the UTC timestamp, which is already the
    // next day for any zone west of UTC.
    endDate: task?.recurrence_until
      ? (dateInZone(new Date(task.recurrence_until), task.timezone?.trim() || browserTimeZone()) ??
        String(task.recurrence_until).slice(0, 10))
      : "",
    endCount:
      typeof task?.recurrence_remaining === "number" ? String(task.recurrence_remaining) : "",
    simpleFrequency: parsed?.frequency ?? ("weekdays" as SimpleFrequency),
    simpleTime: parsed?.time ?? "09:00",
    simpleWeekdays: parsed?.weekdays ?? ["1"],
    model: task?.model || defaultPrimaryModel(),
    fallbackModel: task?.fallback_model || defaultFallbackModel(),
    maxIterations:
      typeof task?.max_iterations === "number" ? String(task.max_iterations) : "",
    maxCostUSD: typeof task?.max_cost_usd === "number" ? String(task.max_cost_usd) : "",
    allowNetwork: Boolean(task?.allow_network),
    carryContext: Boolean(task?.carry_context),
    privateEmails: Boolean(task?.private_emails),
    mcpSelection: task?.mcp_selection ?? [],
    runIfCommand: task?.run_if?.command ?? "",
    runIfOnError: (task?.run_if?.on_error ?? "run") as "run" | "skip",
    // Held as the RAW input string (not a number) so the field can be emptied
    // while retyping: a number-typed state had to drop the NaN a cleared
    // <input type=number> reports, which made backspacing to blank impossible.
    // Parsed and clamped by normalizeRunIfTimeout on blur and on submit. A
    // stored 0 means "the default" (see normalizeRunIfTimeout), so show 30.
    runIfTimeout: String(task?.run_if?.timeout_seconds || RUN_IF_TIMEOUT_DEFAULT),
    // The form has no exit-code field; carried so an edit echoes the stored
    // gate faithfully (a lossy echo reads as a run_if change server-side and
    // 403s non-admin edits of unrelated fields).
    runIfExitCode: task?.run_if?.exit_code_is ?? 0,
    expectedDuration:
      typeof task?.expected_duration_minutes === "number" &&
      task.expected_duration_minutes > 0
        ? String(task.expected_duration_minutes)
        : "",
    // The form has no multiplier fields; carried so an edit echoes API-set
    // SLA thresholds faithfully (PUT is full-replace server-side, so a lossy
    // echo would reset them to the defaults).
    slaWarnMultiplier: task?.sla_warn_multiplier ?? 0,
    slaFailMultiplier: task?.sla_fail_multiplier ?? 0,
    thinkingBudget:
      typeof task?.thinking_budget_tokens === "number" ? String(task.thinking_budget_tokens) : "",
    sandboxMemory:
      typeof task?.sandbox_limits?.memory_mb === "number" && task.sandbox_limits.memory_mb > 0
        ? String(task.sandbox_limits.memory_mb)
        : "",
    sandboxCpus:
      typeof task?.sandbox_limits?.cpus === "number" && task.sandbox_limits.cpus > 0
        ? String(task.sandbox_limits.cpus)
        : "",
    sandboxPids:
      typeof task?.sandbox_limits?.pids === "number" && task.sandbox_limits.pids > 0
        ? String(task.sandbox_limits.pids)
        : "",
    contextOpen: Boolean(task?.description || task?.tags?.length || task?.persona),
    toolsOpen: Boolean(task?.mcp_selection?.length),
  };
}

// Reveal — the one disclosure anatomy every collapsible group shares (chevron +
// label + muted contents hint + a right-aligned live slot). The body stays
// mounted and animates via the 0fr→1fr grid trick (140ms height + fade; the
// global reduced-motion block snaps it); `inert` keeps collapsed content out of
// the tab order.
function Reveal({
  id,
  label,
  hint,
  right,
  open,
  onToggle,
  children,
}: {
  id: string;
  label: string;
  hint: string;
  right?: React.ReactNode;
  open: boolean;
  onToggle: () => void;
  children: React.ReactNode;
}) {
  return (
    <div className={`task-reveal${open ? " is-open" : ""}`}>
      <button
        type="button"
        className="task-reveal-header"
        aria-expanded={open}
        aria-controls={id}
        onClick={onToggle}
      >
        <Icon name="chevron-down" className="task-reveal-chevron size-3" />
        <span className="task-reveal-label">{label}</span>
        <span className="task-reveal-hint">{hint}</span>
        <span className="task-reveal-spacer" />
        {right}
      </button>
      <div className="task-reveal-body" id={id} inert={open ? undefined : true}>
        <div className="task-reveal-inner">
          <div className="task-reveal-content">{children}</div>
        </div>
      </div>
    </div>
  );
}

function Spinner() {
  return (
    <svg
      className="task-spinner"
      width="13"
      height="13"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2.5"
      strokeLinecap="round"
      aria-hidden="true"
    >
      <path d="M21 12a9 9 0 1 1-9-9" />
    </svg>
  );
}

export function TaskCreateModal({
  open,
  servers,
  serversLoading,
  onClose,
  onCreated,
  editTask,
  onUpdated,
}: TaskCreateModalProps) {
  const { showToast } = useToast();
  const editing = !!editTask;
  const editTerminal = editing && isTerminal(editTask?.status);
  // Which scope a recurring edit applies to: asked via an in-modal chooser.
  const [scopeOpen, setScopeOpen] = useState(false);
  // Mount-time form values (blank for create, prefilled for edit). The parent
  // keys this component on the edit target, so a different task remounts with
  // fresh state — no prefill effects needed.
  const [init] = useState(() => taskToFormValues(editTask ?? null));

  const [title, setTitle] = useState(init.title);
  const [prompt, setPrompt] = useState(init.prompt);
  const [description, setDescription] = useState(init.description);
  const [tagsInput, setTagsInput] = useState(init.tagsInput);
  const [persona, setPersona] = useState(init.persona);

  const [emails, setEmails] = useState<string[]>(init.emails);
  const [emailInput, setEmailInput] = useState("");
  const [emailError, setEmailError] = useState("");

  const [scheduleMode, setScheduleMode] = useState<ScheduleMode>(init.scheduleMode);
  const [scheduledDate, setScheduledDate] = useState(init.scheduledDate);
  const [scheduledTime, setScheduledTime] = useState(init.scheduledTime);
  const [recurrence, setRecurrence] = useState(init.recurrence);
  const [timezone, setTimezone] = useState(init.timezone);
  const [viewerTimeZone] = useState(browserTimeZone);
  const zoneIsViewers = sameTimeZone(timezone, viewerTimeZone);
  // The full zone list (~400 entries) is built and labelled only when the
  // selected zone changes, not on every keystroke elsewhere in the form.
  const timeZoneChoices = useMemo(
    () =>
      timeZoneOptions(viewerTimeZone, timezone).map((zone) => ({
        zone,
        label: sameTimeZone(zone, viewerTimeZone) ? tr("{0} (your time zone)", [zone]) : zone,
      })),
    [viewerTimeZone, timezone],
  );
  const [repeatEditor, setRepeatEditor] = useState<RepeatEditor>(init.repeatEditor);
  const [simpleFrequency, setSimpleFrequency] = useState<SimpleFrequency>(init.simpleFrequency);
  const [simpleTime, setSimpleTime] = useState(init.simpleTime);
  const [simpleWeekdays, setSimpleWeekdays] = useState<string[]>(init.simpleWeekdays);
  const [endMode, setEndMode] = useState<RepeatEndMode>(init.endMode);
  const [endDate, setEndDate] = useState(init.endDate);
  const [endCount, setEndCount] = useState(init.endCount);

  const [contextOpen, setContextOpen] = useState(init.contextOpen);
  const [toolsOpen, setToolsOpen] = useState(init.toolsOpen);
  const [advancedOpen, setAdvancedOpen] = useState(false);

  const [model, setModel] = useState(init.model);
  const [fallbackModel, setFallbackModel] = useState(init.fallbackModel);
  // The modal mounts (closed) with the Operations Center page, usually before
  // /api/client-config has resolved, so `init` captured the compiled-in pair.
  // When the live pair lands, adopt it into a form the user has not touched:
  // a create form still on the compiled-in slugs. An edited/cloned task pins
  // its own pair; a slug the user picked stays because the values differ.
  // Deferred to a microtask, mirroring the chat shell, so the adoption lands
  // outside the effect's synchronous phase.
  // "Touched" is explicit state, not a comparison against the compiled-in
  // constants: the module cache may already hold an OLDER admin slug from a
  // previous mount, and a comparison against the constants would leave a
  // pristine form on that stale value when the refresh brings a newer one.
  const modelTouched = useRef(false);
  const fallbackTouched = useRef(false);
  const { models: liveModelTiers } = useClientConfig();
  useEffect(() => {
    if (!liveModelTiers || editTask) return;
    let cancelled = false;
    queueMicrotask(() => {
      if (cancelled) return;
      if (!modelTouched.current) setModel(currentTaskModel());
      if (!fallbackTouched.current) setFallbackModel(currentTaskFallbackModel());
    });
    return () => {
      cancelled = true;
    };
  }, [liveModelTiers, editTask]);
  const [maxIterations, setMaxIterations] = useState(init.maxIterations);
  const [maxCostUSD, setMaxCostUSD] = useState(init.maxCostUSD);
  const [allowNetwork, setAllowNetwork] = useState(init.allowNetwork);
  const [carryContext, setCarryContext] = useState(init.carryContext);
  // Keep every email this task's runs send out of the team Outbox.
  const [privateEmails, setPrivateEmails] = useState(init.privateEmails);
  // Pre-run shell gate (#269): empty = no gate (unconditional promotion).
  const [runIfCommand, setRunIfCommand] = useState(init.runIfCommand);
  const [runIfOnError, setRunIfOnError] = useState<"run" | "skip">(init.runIfOnError);
  const [runIfTimeout, setRunIfTimeout] = useState(init.runIfTimeout);
  // SLA expected duration (#274): blank = no SLA. Stored as a string so the
  // empty/typing states round-trip cleanly; parsed to int on submit.
  const [expectedDuration, setExpectedDuration] = useState(init.expectedDuration);
  // Per-task extended-thinking override (#220): "" = inherit the deployment
  // default, "0" = off, a positive value = this task's budget in tokens.
  const [thinkingBudget, setThinkingBudget] = useState(init.thinkingBudget);
  const [sandboxMemory, setSandboxMemory] = useState(init.sandboxMemory);
  const [sandboxCpus, setSandboxCpus] = useState(init.sandboxCpus);
  const [sandboxPids, setSandboxPids] = useState(init.sandboxPids);

  // The per-task MCP selection (replaces the legacy target_node_name). New
  // tasks inherit the operator's enabled-by-default catalog until the user
  // touches the picker. Keeping the override nullable lets asynchronously
  // loaded catalog defaults appear without an effect that could overwrite a
  // choice the user already made. Edits always use the task's persisted list.
  const defaultMcpSelection = servers
    .filter((server) => !server.remote && !server.always_on && server.enabled)
    .map((server) => ({ server: server.name }));
  const [mcpSelectionOverride, setMcpSelectionOverride] = useState<MCPChoice[] | null>(
    editing ? init.mcpSelection : null,
  );
  const mcpSelection = mcpSelectionOverride ?? defaultMcpSelection;
  const setMcpSelection = (next: MCPChoice[]) => setMcpSelectionOverride(next);
  const [fileCount, setFileCount] = useState(0);

  const [errors, setErrors] = useState<Record<string, string>>({});
  const [submitting, setSubmitting] = useState(false);

  // Cost-estimate state (#233): advisory, never gates Launch. The result lives
  // inline in the footer; `estimateKey` remembers the schedule+model snapshot it
  // was computed against so the figure dims once those change (stale until
  // re-run). estimateNote is the no-forecast inline slot (empty prompt/failure).
  const [estimating, setEstimating] = useState(false);
  const [forecast, setForecast] = useState<CostForecast | null>(null);
  const [estimateKey, setEstimateKey] = useState("");
  const [estimateNote, setEstimateNote] = useState("");

  // Dirty-close guard state (+ where to send focus back on "Keep editing").
  const [discardOpen, setDiscardOpen] = useState(false);
  const keepEditingRef = useRef<HTMLButtonElement | null>(null);
  const resumeFocusRef = useRef<HTMLElement | null>(null);

  // Scrolled chrome: header/footer cast a shadow only while body content passes
  // under them.
  const [scrolledTop, setScrolledTop] = useState(false);
  const [scrolledBottom, setScrolledBottom] = useState(false);

  const fileHandle = useRef<FileUploadHandle | null>(null);
  const modalRef = useRef<HTMLDivElement | null>(null);
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const promptRef = useRef<HTMLTextAreaElement | null>(null);
  // Prompt sizing. `expanded` is the tall-pane toggle (persisted); manualHeight
  // records that the operator dragged the grip, after which auto-grow must stop
  // — otherwise the next keystroke would snap their chosen height away. lastAuto
  // is how a drag is TOLD APART from our own writes: any height we did not set
  // came from the user.
  // Lazily seeded from storage, matching UpcomingPanel's view toggle. It is read
  // at MOUNT: the parent keys this modal per edit target, so each Edit picks the
  // preference up, while the long-lived create instance adopts a change made
  // elsewhere on the next page load.
  const [promptExpanded, setPromptExpanded] = useState(() => {
    return readPref(PROMPT_EXPANDED_STORAGE_KEY) === "1";
  });
  const promptManualHeight = useRef(false);
  const promptLastAutoHeight = useRef<string | null>(null);
  const recipientsRef = useRef<RecipientsFieldHandle | null>(null);
  // Outside-click close: only when both mousedown AND click land on the overlay
  // itself (a drag from inside the form that ends on the overlay must not
  // close).
  const overlayMouseDownOnSelf = useRef(false);

  // Task templates (#262): the bundle's read-only catalog of pre-filled task
  // shapes. Fetched once when the modal opens; an empty catalog (or a fetch
  // failure) suppresses the section — the blank form is always available.
  const [templates, setTemplates] = useState<TaskTemplate[]>([]);
  // Template variable fill: the template the user picked that still has
  // unresolved {variables} (built-ins like {date} never land here — they
  // substitute silently). Non-null swaps the card grid for the inline fill
  // form; templateVarValues carries the per-variable input state.
  const [pendingTemplate, setPendingTemplate] = useState<TaskTemplate | null>(null);
  const [templateVarValues, setTemplateVarValues] = useState<Record<string, string>>({});

  useEffect(() => {
    if (!open) return;
    let cancelled = false;
    orchestratorApi
      .taskTemplates()
      .then((list) => {
        if (!cancelled) setTemplates(Array.isArray(list) ? list : []);
      })
      .catch(() => {
        if (!cancelled) setTemplates([]);
      });
    return () => {
      cancelled = true;
    };
  }, [open]);

  const scheduledFor = scheduledDate ? `${scheduledDate}T${scheduledTime || "09:00"}` : "";

  const createDirty =
    title.trim() !== "" ||
    prompt.trim() !== "" ||
    description.trim() !== "" ||
    tagsInput.trim() !== "" ||
    persona.trim() !== "" ||
    emails.length > 0 ||
    emailInput.trim() !== "" ||
    scheduleMode !== "now" ||
    recurrence.trim() !== "" ||
    endMode !== "never" ||
    scheduledDate !== "" ||
    (mcpSelectionOverride !== null &&
      JSON.stringify(mcpSelectionOverride) !== JSON.stringify(defaultMcpSelection)) ||
    fileCount > 0 ||
    model !== defaultPrimaryModel() ||
    fallbackModel !== defaultFallbackModel() ||
    maxIterations.trim() !== "" ||
    maxCostUSD.trim() !== "" ||
    expectedDuration.trim() !== "" ||
    thinkingBudget.trim() !== "" ||
    sandboxMemory.trim() !== "" ||
    sandboxCpus.trim() !== "" ||
    sandboxPids.trim() !== "" ||
    allowNetwork ||
    carryContext ||
    privateEmails ||
    runIfCommand.trim() !== "";

  // Edit mode compares the live form against the prefilled values (the
  // component remounts per edit target via the parent's key, so `init` is the
  // mount-time truth); create mode keeps its semantic any-field-set check.
  // Recipients are in the snapshot too. They are stored inside the prompt but
  // round-trip into their own field (taskEmailBlock.ts), so an edit opens with
  // the task's real list and `init.emails` is the baseline — comparing against
  // an empty one would open every recipient-carrying task pre-dirtied. A chip
  // added or an address half-typed is still a change worth guarding.
  const formSnapshot = JSON.stringify([
    title,
    prompt,
    description,
    tagsInput,
    persona,
    emails,
    emailInput,
    scheduleMode,
    scheduledDate,
    scheduledTime,
    recurrence,
    timezone,
    endMode,
    endDate,
    endCount,
    model,
    fallbackModel,
    maxIterations,
    maxCostUSD,
    allowNetwork,
    carryContext,
    privateEmails,
    runIfCommand,
    runIfOnError,
    runIfTimeout,
    expectedDuration,
    thinkingBudget,
    sandboxMemory,
    sandboxCpus,
    sandboxPids,
    mcpSelection,
  ]);
  const initSnapshot = JSON.stringify([
    init.title,
    init.prompt,
    init.description,
    init.tagsInput,
    init.persona,
    init.emails,
    "",
    init.scheduleMode,
    init.scheduledDate,
    init.scheduledTime,
    init.recurrence,
    init.timezone,
    init.endMode,
    init.endDate,
    init.endCount,
    init.model,
    init.fallbackModel,
    init.maxIterations,
    init.maxCostUSD,
    init.allowNetwork,
    init.carryContext,
    init.privateEmails,
    init.runIfCommand,
    init.runIfOnError,
    init.runIfTimeout,
    init.expectedDuration,
    init.thinkingBudget,
    init.sandboxMemory,
    init.sandboxCpus,
    init.sandboxPids,
    init.mcpSelection,
  ]);
  const dirty = editing ? formSnapshot !== initSnapshot || fileCount > 0 : createDirty;

  // Every field createDirty inspects must be reset here: the parent keys the
  // create instance "create" for its whole life, so anything left behind is
  // what the next New Task opens with — and it re-raises the discard guard on
  // an untouched form (title and repeat-end used to slip through).
  const resetForm = useCallback(() => {
    setTitle("");
    setPrompt("");
    setDescription("");
    setTagsInput("");
    setPersona("");
    setEmails([]);
    setEmailInput("");
    setEmailError("");
    setScheduleMode("now");
    setScheduledDate("");
    setScheduledTime("09:00");
    setRecurrence("");
    setTimezone(browserTimeZone());
    setEndMode("never");
    setEndDate("");
    setEndCount("");
    setRepeatEditor("simple");
    setSimpleFrequency("weekdays");
    setSimpleTime("09:00");
    setSimpleWeekdays(["1"]);
    setContextOpen(false);
    setToolsOpen(false);
    setAdvancedOpen(false);
    setModel(defaultPrimaryModel());
    setFallbackModel(defaultFallbackModel());
    modelTouched.current = false;
    fallbackTouched.current = false;
    setMaxIterations("");
    setMaxCostUSD("");
    setAllowNetwork(false);
    setCarryContext(false);
    setPrivateEmails(false);
    setRunIfCommand("");
    setRunIfOnError("run");
    setRunIfTimeout(String(RUN_IF_TIMEOUT_DEFAULT));
    setExpectedDuration("");
    setThinkingBudget("");
    setSandboxMemory("");
    setSandboxCpus("");
    setSandboxPids("");
    setMcpSelectionOverride(null);
    setPendingTemplate(null);
    setTemplateVarValues({});
    setErrors({});
    setForecast(null);
    setEstimateKey("");
    setEstimateNote("");
    setDiscardOpen(false);
    fileHandle.current?.reset();
    setFileCount(0);
    // Setters are stable. These are listed because oxlint's React Compiler
    // port (react/preserve-manual-memoization) does not infer them as stable
    // here and would otherwise report the memo as not preserved.
  }, [
    setMcpSelectionOverride,
    setPendingTemplate,
    setTemplateVarValues,
    setErrors,
    setForecast,
    setEstimateKey,
    setEstimateNote,
    setDiscardOpen,
    setFileCount,
  ]);

  // requestClose is the ONE close path (Esc via useDialogA11y, ✕, Cancel,
  // outside-click). Submitting defers; an open guard treats Esc as "Keep
  // editing"; a dirty form gets the guard; a clean form closes instantly.
  const requestClose = useCallback(() => {
    if (submitting) return;
    if (discardOpen) {
      setDiscardOpen(false);
      resumeFocusRef.current?.focus();
      return;
    }
    if (dirty) {
      resumeFocusRef.current =
        (document.activeElement as HTMLElement | null) ?? promptRef.current;
      setDiscardOpen(true);
      return;
    }
    onClose();
  }, [submitting, discardOpen, dirty, onClose, setDiscardOpen]);

  useDialogA11y(open, modalRef, requestClose, { initialFocusRef: promptRef });

  // Focus the guard's safe action when it opens.
  useEffect(() => {
    if (discardOpen) keepEditingRef.current?.focus();
  }, [discardOpen]);

  const updateScrollShadows = useCallback(() => {
    const el = bodyRef.current;
    if (!el) return;
    setScrolledTop(el.scrollTop > 1);
    setScrolledBottom(el.scrollHeight - el.scrollTop - el.clientHeight > 1);
  }, [setScrolledTop, setScrolledBottom]);

  useEffect(() => {
    if (!open) return;
    updateScrollShadows();
  }, [open, contextOpen, toolsOpen, advancedOpen, templates, updateScrollShadows]);

  // applyTemplate picks a template card. Built-in variables ({date},
  // fillFormFromTemplate seeds every form field from the template payload.
  // Built-in variables ({date}, {user_name}) substitute automatically; values
  // the user left blank keep their {token} placeholder in the prompt, visible
  // rather than silently dropped (applyTemplateVars contract). Every field
  // stays editable afterward — this only seeds the form. The task is still
  // created through the ordinary submit/createTask path.
  const fillFormFromTemplate = (tpl: TaskTemplate, userValues: Record<string, string>) => {
    const ctx = { userName: undefined as string | undefined };
    const t = tpl.task ?? {};
    setPrompt(t.prompt ? applyTemplateVars(t.prompt, userValues, ctx) : "");
    // Seed the title from the template's own name — that is what the operator
    // just picked the task by. Editable afterwards like every seeded field.
    setTitle(t.title ?? tpl.name ?? "");
    setDescription(t.description ?? "");
    setTagsInput((t.tags ?? []).join(", "));
    setPersona(t.persona ?? "");
    const templateRecurrence = t.recurrence ?? "";
    const parsedSchedule = parseSimpleSchedule(templateRecurrence);
    setRecurrence(templateRecurrence);
    // A template may pin the zone its schedule is written for; otherwise the
    // author's own zone, same as a blank form.
    setTimezone(t.timezone && isValidTimeZone(t.timezone) ? t.timezone : browserTimeZone());
    setRepeatEditor(templateRecurrence && !parsedSchedule ? "cron" : "simple");
    if (parsedSchedule) {
      setSimpleFrequency(parsedSchedule.frequency);
      setSimpleTime(parsedSchedule.time);
      setSimpleWeekdays(parsedSchedule.weekdays);
    }
    setScheduleMode(t.recurrence ? "repeat" : "now");
    setScheduledDate("");
    setModel(t.model ?? defaultPrimaryModel());
    setFallbackModel(t.fallback_model ?? defaultFallbackModel());
    // A template that pins a model is a deliberate choice the live pair must
    // not overwrite; one that leaves it blank stays on the live default.
    modelTouched.current = !!t.model;
    fallbackTouched.current = !!t.fallback_model;
    setAllowNetwork(Boolean(t.allow_network));
    setCarryContext(Boolean(t.carry_context));
    setPrivateEmails(Boolean(t.private_emails));
    setExpectedDuration(
      typeof t.expected_duration_minutes === "number" && t.expected_duration_minutes > 0
        ? String(t.expected_duration_minutes)
        : "",
    );
    setThinkingBudget(
      typeof t.thinking_budget_tokens === "number" ? String(t.thinking_budget_tokens) : "",
    );
    setSandboxMemory(
      typeof t.sandbox_limits?.memory_mb === "number" && t.sandbox_limits.memory_mb > 0
        ? String(t.sandbox_limits.memory_mb)
        : "",
    );
    setSandboxCpus(
      typeof t.sandbox_limits?.cpus === "number" && t.sandbox_limits.cpus > 0
        ? String(t.sandbox_limits.cpus)
        : "",
    );
    setSandboxPids(
      typeof t.sandbox_limits?.pids === "number" && t.sandbox_limits.pids > 0
        ? String(t.sandbox_limits.pids)
        : "",
    );
    setMaxIterations(typeof t.max_iterations === "number" ? String(t.max_iterations) : "");
    setMaxCostUSD(typeof t.max_cost_usd === "number" ? String(t.max_cost_usd) : "");
    if (t.description || t.tags?.length || t.persona) setContextOpen(true);
    if (
      t.persona ||
      t.allow_network ||
      t.carry_context ||
      t.private_emails ||
      t.sandbox_limits
    ) {
      setAdvancedOpen(true);
    }
  };

  // applyTemplate picks a template card. A template whose {variables} are all
  // built-ins fills immediately; anything still unresolved swaps the card grid
  // for the inline fill form (no native dialogs).
  const applyTemplate = (tpl: TaskTemplate) => {
    if (promptableVars(tpl.variables ?? [], {}).length === 0) {
      fillFormFromTemplate(tpl, {});
      return;
    }
    setTemplateVarValues({});
    setPendingTemplate(tpl);
  };

  const confirmTemplateVars = () => {
    if (!pendingTemplate) return;
    fillFormFromTemplate(pendingTemplate, templateVarValues);
    setPendingTemplate(null);
  };

  // autoGrowPrompt sizes the field to its content, but yields to the operator:
  // once they expand it or drag it, their height stands until they reset it.
  const autoGrowPrompt = (el: HTMLTextAreaElement) => {
    if (promptExpanded) {
      // The .is-expanded rule owns the height; an inline value would beat it.
      el.style.height = "";
      promptLastAutoHeight.current = null;
      return;
    }
    if (promptManualHeight.current) return;
    el.style.height = "auto";
    const next = `${Math.min(el.scrollHeight, PROMPT_AUTOGROW_MAX_PX)}px`;
    el.style.height = next;
    promptLastAutoHeight.current = next;
  };

  // Size the field for content the operator did NOT type: the prefill when
  // editing an existing task, a template, a prompt-library insert. Without this
  // the edit form opened a 200-line protocol into a three-row box — the whole
  // reason this field needed to become adjustable.
  useEffect(() => {
    const el = promptRef.current;
    if (!el || !open) return;
    autoGrowPrompt(el);
    // autoGrowPrompt is recreated per render; the sizing inputs are what matter.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [prompt, promptExpanded, open]);

  // Tell a drag of the native grip apart from our own height writes. jsdom has
  // no ResizeObserver (unit tests) — there the drag simply is not detectable,
  // which costs those tests nothing.
  useEffect(() => {
    const el = promptRef.current;
    if (!el || !open || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => {
      const current = el.style.height;
      if (!current || current === promptLastAutoHeight.current) return;
      promptManualHeight.current = true;
    });
    ro.observe(el);
    return () => ro.disconnect();
  }, [open]);

  // togglePromptExpanded doubles as the reset for a dragged height: clearing the
  // inline value hands sizing back to the class rule (expanded) or to auto-grow
  // (collapsed), so an operator who dragged themselves into a bad size has one
  // obvious way out.
  const togglePromptExpanded = () => {
    const next = !promptExpanded;
    setPromptExpanded(next);
    promptManualHeight.current = false;
    promptLastAutoHeight.current = null;
    if (promptRef.current) promptRef.current.style.height = "";
    // Storage blocked: the toggle still works for this session.
    writePref(PROMPT_EXPANDED_STORAGE_KEY, next ? "1" : "0");
  };

  // Recomputed when the schedule or zone changes, not on every render (a
  // hook, so it sits above the closed-modal early return). The echo below
  // says "Schedule ready" for every schedule the server would take, and only
  // for those: a sixth (seconds) field or February 30 used to read as ready
  // until it refused it, and @daily, @every 30m or a CRON_TZ= prefix as not
  // chosen at all.
  const recurrenceAccepted = useMemo(
    () => recurrence.trim() !== "" && validateCronExpression(recurrence, timezone).valid,
    [recurrence, timezone],
  );
  const cronDescription = recurrenceAccepted ? describeCronExpression(recurrence) : "";
  // A CRON_TZ= prefix runs the schedule in its own zone, whatever the picker
  // says (cronInZone, as the board reads it): the hint under the picker
  // names that zone instead.
  const prefixZone = recurrenceAccepted ? cronInZone(recurrence, timezone).timezone : timezone;
  const prefixOverridesZone = !sameTimeZone(prefixZone, timezone);
  // A minute tick keeps it honest while the modal sits open: without it, a
  // preview computed at 23:59 would still show a run that has since passed.
  const [previewTick, setPreviewTick] = useState(0);
  useEffect(() => {
    if (!open || scheduleMode !== "repeat") return;
    const id = window.setInterval(() => setPreviewTick((n) => n + 1), 60_000);
    return () => window.clearInterval(id);
  }, [open, scheduleMode]);
  const cronNext = useMemo(
    // Reading the clock here is the point: previewTick (below) re-runs the
    // memo once a minute, and an edit re-runs it against the time it is made.
    // oxlint-disable-next-line react/purity
    () => (cronDescription ? nextCronOccurrence(recurrence, new Date(), timezone) : null),
    // previewTick is the clock input: it re-runs the memo once a minute.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [cronDescription, recurrence, timezone, previewTick],
  );

  if (!open) return null;

  // ── Derived display state ─────────────────────────────────────────────────


  // The {variables} the picked template still needs from the user (built-ins
  // never appear — they substitute silently at apply time).
  const templatePendingVars = pendingTemplate
    ? promptableVars(pendingTemplate.variables ?? [], {})
    : [];

  const contextCount = [description, tagsInput, persona].filter((v) => v.trim() !== "").length;

  const advancedCount = [
    model !== defaultPrimaryModel(),
    fallbackModel !== defaultFallbackModel(),
    maxIterations.trim() !== "",
    maxCostUSD.trim() !== "",
    expectedDuration.trim() !== "",
    thinkingBudget.trim() !== "",
    sandboxMemory.trim() !== "",
    sandboxCpus.trim() !== "",
    sandboxPids.trim() !== "",
    allowNetwork,
    carryContext,
    privateEmails,
    runIfCommand.trim() !== "",
  ].filter(Boolean).length;

  const selectedBundleNames = new Set(
    servers.filter((server) => !server.remote && !server.always_on).map((server) => server.name),
  );
  const enabledServers = mcpSelection.filter((choice) =>
    selectedBundleNames.has(choice.server),
  ).length;
  const alwaysOnServers = servers.filter((server) => server.always_on && server.enabled).length;
  const unavailableAlwaysOnServers = servers.filter(
    (server) => server.always_on && !server.enabled,
  ).length;
  const remoteServers = servers.filter((server) => server.remote).length;
  const toolsSummary = serversLoading
    ? tr("Loading servers…")
    : enabledServers === 0 &&
        alwaysOnServers === 0 &&
        remoteServers === 0 &&
        unavailableAlwaysOnServers === 0 &&
        fileCount === 0
      ? tr("Sandbox only — no tools")
      : [
          // Each count is its own label: the participle agrees with it.
          alwaysOnServers > 0 ? tCount(alwaysOnServers, "1 always on", "{0} always on") : "",
          remoteServers > 0 ? tCount(remoteServers, "1 connected", "{0} connected") : "",
          enabledServers > 0 ? tCount(enabledServers, "1 selected", "{0} selected") : "",
          unavailableAlwaysOnServers > 0
            ? tCount(unavailableAlwaysOnServers, "1 unavailable", "{0} unavailable")
            : "",
          fileCount > 0 ? tCount(fileCount, "{0} file", "{0} files", [formatNumber(fileCount)]) : "",
        ]
          .filter(Boolean)
          .join(" · ");

  const errorCount = Object.keys(errors).length + (emailError ? 1 : 0);
  const promptEmpty = prompt.trim() === "";

  // The dirty-close guard names what would be lost.
  const dirtyParts: string[] = [];
  if (prompt.trim()) dirtyParts.push(tr("the prompt"));
  if (contextCount > 0) dirtyParts.push(tr("the context notes"));
  if (scheduleMode !== "now" || recurrence.trim() || scheduledDate) dirtyParts.push(tr("the schedule"));
  if (emails.length > 0)
    dirtyParts.push(tCount(emails.length, "{0} email recipient", "{0} email recipients", [formatNumber(emails.length)]));
  if (enabledServers > 0)
    dirtyParts.push(tCount(enabledServers, "{0} enabled server", "{0} enabled servers", [formatNumber(enabledServers)]));
  if (fileCount > 0) dirtyParts.push(tCount(fileCount, "{0} attachment", "{0} attachments", [formatNumber(fileCount)]));
  if (advancedCount > 0) dirtyParts.push(tr("the advanced settings"));
  const dirtyList = dirtyParts.length > 0 ? formatList(dirtyParts) : tr("your changes");

  // ── Field helpers ─────────────────────────────────────────────────────────

  const setFieldError = (field: string, message: string) => {
    setErrors((prev) => {
      const next = { ...prev };
      if (message) next[field] = message;
      else delete next[field];
      return next;
    });
  };

  const blurValidateCron = () => {
    if (scheduleMode !== "repeat") return;
    if (!recurrence.trim()) {
      setFieldError("recurrence", "");
      return;
    }
    const v = validateCronExpression(recurrence, timezone);
    setFieldError("recurrence", v.valid ? "" : v.message);
  };

  const blurValidateScheduled = () => {
    if (scheduleMode !== "once") return;
    setFieldError("scheduled_for", scheduledDate ? "" : tr("Pick a date and time."));
  };

  const buildFinalPrompt = (recipients: string[]): string =>
    buildPromptWithRecipients(prompt, recipients);

  // buildTaskData assembles the TaskCreate body shared by submit and the cost
  // estimate. Only the active schedule mode's field is sent — Run now sends
  // neither. Files are handled separately by submit (the estimate does not need
  // them).
  const buildTaskData = (finalPrompt: string): TaskCreate => {
    const taskData: TaskCreate = { prompt: finalPrompt };
    if (title.trim()) taskData.title = title.trim();
    if (description.trim()) taskData.description = description;
    const tags = tagsInput
      .split(",")
      .map((t) => t.trim().toLowerCase())
      .filter(Boolean);
    if (tags.length > 0) taskData.tags = tags;
    if (persona.trim()) taskData.persona = persona.trim();
    if (model) taskData.model = model;
    if (fallbackModel) taskData.fallback_model = fallbackModel;
    if (maxIterations.trim()) taskData.max_iterations = Number.parseInt(maxIterations, 10);
    if (maxCostUSD.trim()) taskData.max_cost_usd = Number.parseFloat(maxCostUSD);
    if (allowNetwork) taskData.allow_network = true;
    if (carryContext) taskData.carry_context = true;
    if (privateEmails) taskData.private_emails = true;
    if (mcpSelection.length > 0) taskData.mcp_selection = mcpSelection;
    if (scheduleMode === "once" && scheduledFor) {
      taskData.scheduled_for = new Date(scheduledFor).toISOString();
    }
    if (scheduleMode === "repeat" && recurrence.trim()) {
      taskData.recurrence = recurrence.trim();
      // Always explicit: omitted, the server would evaluate the cron in its
      // default zone (usually UTC), not the one the echo shows the author.
      if (timezone) taskData.timezone = timezone;
      // End of that day in the repeat's own zone, so "ends on July 31"
      // includes July 31's run there, whatever the viewer's zone.
      if (endMode === "date" && endDate) {
        const until = endOfDayInZone(endDate, timezone) ?? new Date(`${endDate}T23:59:59`);
        taskData.recurrence_until = until.toISOString();
      }
      if (endMode === "count" && endCount.trim()) {
        const n = Number.parseInt(endCount, 10);
        if (Number.isFinite(n) && n >= 1) taskData.recurrence_remaining = n;
      }
    }
    // Pre-run shell gate (#269): only attach when a command is set so the
    // default (no gate) round-trips as run_if: null.
    if (runIfCommand.trim()) {
      taskData.run_if = {
        command: runIfCommand.trim(),
        on_error: runIfOnError,
        timeout_seconds: normalizeRunIfTimeout(runIfTimeout),
      };
      if (init.runIfExitCode !== 0) {
        taskData.run_if.exit_code_is = init.runIfExitCode;
      }
    }
    if (expectedDuration.trim()) {
      const mins = Number.parseInt(expectedDuration, 10);
      if (Number.isFinite(mins) && mins > 0) taskData.expected_duration_minutes = mins;
    }
    if (init.slaWarnMultiplier > 0) taskData.sla_warn_multiplier = init.slaWarnMultiplier;
    if (init.slaFailMultiplier > 0) taskData.sla_fail_multiplier = init.slaFailMultiplier;
    if (thinkingBudget.trim()) {
      const budget = Number.parseInt(thinkingBudget, 10);
      if (Number.isFinite(budget) && budget >= 0) taskData.thinking_budget_tokens = budget;
    }
    const memoryMb = Number.parseInt(sandboxMemory, 10);
    const cpus = Number.parseFloat(sandboxCpus);
    const pids = Number.parseInt(sandboxPids, 10);
    const limits: { memory_mb?: number; cpus?: number; pids?: number } = {};
    if (sandboxMemory.trim() && Number.isFinite(memoryMb) && memoryMb > 0) limits.memory_mb = memoryMb;
    if (sandboxCpus.trim() && Number.isFinite(cpus) && cpus > 0) limits.cpus = cpus;
    if (sandboxPids.trim() && Number.isFinite(pids) && pids > 0) limits.pids = pids;
    if (limits.memory_mb || limits.cpus || limits.pids) taskData.sandbox_limits = limits;
    return taskData;
  };

  const validateAll = (): Record<string, string> => {
    // Validate the TYPED prompt (the email block appended later must not mask
    // an empty prompt).
    const validation = validateTaskForm({
      prompt,
      model,
      fallback_model: fallbackModel,
      max_iterations: maxIterations,
      max_cost_usd: maxCostUSD,
      recurrence: scheduleMode === "repeat" ? recurrence : "",
      timezone,
      scheduled_for: scheduleMode === "once" ? scheduledFor : "",
    });
    const next: Record<string, string> = { ...(validation.errors as Record<string, string>) };
    if (title.trim().length > TITLE_MAX_LENGTH)
      // never-one: TITLE_MAX_LENGTH is 120.
      next.title = tr("Title cannot exceed {0} characters.", [TITLE_MAX_LENGTH]);
    if (scheduleMode === "once" && !scheduledDate) next.scheduled_for = tr("Pick a date and time.");
    if (scheduleMode === "repeat" && !recurrence.trim())
      next.recurrence = tr("Type a cron expression or pick a preset below.");
    if (scheduleMode === "repeat" && endMode === "date" && !endDate)
      next.recurrence_end = tr("Pick the date the repeat ends.");
    if (scheduleMode === "repeat" && endMode === "count") {
      const n = Number.parseInt(endCount, 10);
      if (!Number.isFinite(n) || n < 1) next.recurrence_end = tr("Enter how many runs (at least 1).");
    }
    return next;
  };

  const ERROR_FOCUS_TARGETS: Record<string, string> = {
    title: "titleInput",
    prompt: "promptTextarea",
    scheduled_for: "scheduledForDate",
    recurrence: "recurrenceInput",
    model: "taskModelInput",
    fallback_model: "taskFallbackModelInput",
    max_iterations: "taskMaxIterations",
    max_cost_usd: "taskMaxCostUSD",
    run_if: "runIfCommandInput",
  };

  const focusFirstError = (errs: Record<string, string>) => {
    for (const field of Object.keys(ERROR_FOCUS_TARGETS)) {
      if (errs[field]) {
        if (field === "model" || field === "fallback_model" || field === "max_iterations") {
          setAdvancedOpen(true);
        }
        // Defer so a just-opened reveal has rendered its content.
        requestAnimationFrame(() => document.getElementById(ERROR_FOCUS_TARGETS[field])?.focus());
        return;
      }
    }
  };

  // The schedule+model snapshot an estimate belongs to (the design dims a
  // result computed against different values until re-run).
  const currentEstimateKey = JSON.stringify([
    scheduleMode,
    scheduledFor,
    recurrence,
    model,
    fallbackModel,
    maxIterations,
    maxCostUSD,
  ]);
  const estimateStale = forecast != null && estimateKey !== currentEstimateKey;

  // estimate fetches a pre-submission cost forecast (#233) for the current form
  // values and shows it inline in the footer. Advisory only — never blocks
  // Launch. Failures render inline (no toast).
  const estimate = async () => {
    if (promptEmpty) {
      setForecast(null);
      setEstimateNote(tr("Add a prompt first."));
      return;
    }
    const taskData = buildTaskData(buildFinalPrompt(emails));
    setEstimating(true);
    setForecast(null);
    setEstimateNote("");
    try {
      const fc = await orchestratorApi.estimateTask(taskData);
      setForecast(fc);
      setEstimateKey(currentEstimateKey);
    } catch (err) {
      // Surface the server's reason inline: a validation rejection ("prompt
      // cannot exceed 250000 bytes", "persona X is not in the loaded
      // client bundle", …) is actionable, and hiding it behind a generic
      // "try again" sent operators bug-hunting for what was a clear 400.
      const detail = errorMessage(err, "");
      setEstimateNote(detail ? tr("Estimate failed: {0}", [detail]) : tr("Estimate failed — try again."));
      setForecast(null);
      console.warn("estimate failed:", detail);
    } finally {
      setEstimating(false);
    }
  };

  // submit handles all three save paths. scope applies only to a recurring
  // in-place edit: undefined asks (opens the chooser), "definition" PUTs the
  // task (every future run), "once" resubmits a one-off with the changes and
  // leaves the schedule untouched. Terminal tasks always resubmit.
  const submit = async (scope?: "definition" | "once") => {
    if (submitting) return;
    // Commit a half-typed email first so it isn't silently dropped — but keep
    // validating the rest either way, so one Launch surfaces EVERY problem and
    // focus lands on the first of them.
    // commit() returns the list WITH the draft: `emails` would still be the
    // list from before that setState, which is how a typed address submitted
    // without leaving the field used to be dropped.
    const recipients = recipientsRef.current ? recipientsRef.current.commit() : emails;
    const errs = validateAll();
    setErrors(errs);
    if (Object.keys(errs).length > 0 || recipients === null) {
      if (Object.keys(errs).length > 0) focusFirstError(errs);
      else recipientsRef.current?.focus();
      return;
    }

    // A recurring task edited in place needs a scope decision first.
    if (editing && !editTerminal && editTask?.recurrence && !scope) {
      setScopeOpen(true);
      return;
    }

    const taskData = buildTaskData(buildFinalPrompt(recipients));
    setSubmitting(true);
    try {
      if (fileHandle.current?.hasFiles()) {
        const filenames = await fileHandle.current.uploadAll((file) =>
          orchestratorApi.uploadFile(file),
        );
        taskData.files = filenames;
      }
      if (editing && editTask) {
        if (editTerminal || scope === "once") {
          // POST /rerun with overrides: a fresh one-off copy, source untouched.
          // Every field the form shows editable is echoed — the button says
          // "Resubmit with changes", so a change to the SLA, sandbox limits,
          // pre-run gate or the carry-context switch must reach the
          // copy rather than being silently inherited from the source. Where
          // buildTaskData omits an unset key, the explicit "clear" value goes
          // instead (0 / null / false — the server's override semantics), the
          // same way mcp_selection and tags echo their complete visible value.
          const created = await orchestratorApi.rerunTask(editTask.id, {
            prompt: taskData.prompt,
            title: taskData.title ?? "",
            description: taskData.description ?? "",
            model: taskData.model,
            fallback_model: taskData.fallback_model,
            ...(taskData.max_iterations != null
              ? { max_iterations: taskData.max_iterations }
              : {}),
            allow_network: Boolean(taskData.allow_network),
            tags: taskData.tags ?? [],
            persona: taskData.persona ?? "",
            // A terminal edit is a resubmit, but the connector picker is still
            // editable. Echo its complete visible value so the fresh one-off
            // run does not silently inherit the source task's stale selection.
            mcp_selection: mcpSelection,
            ...(taskData.files ? { files: taskData.files } : {}),
            ...(taskData.thinking_budget_tokens != null
              ? { thinking_budget_tokens: taskData.thinking_budget_tokens }
              : { thinking_budget_tokens: -1 }),
            expected_duration_minutes: taskData.expected_duration_minutes ?? 0,
            sla_warn_multiplier: taskData.sla_warn_multiplier ?? 0,
            sla_fail_multiplier: taskData.sla_fail_multiplier ?? 0,
            sandbox_limits: taskData.sandbox_limits ?? null,
            run_if: taskData.run_if ?? null,
            carry_context: Boolean(taskData.carry_context),
            private_emails: Boolean(taskData.private_emails),
          });
          showToast(
            tr("Resubmitted as task {0}… — running now", [created.id.slice(0, 8)]),
            "success",
          );
        } else {
          // PUT rewrites the definition. mcp_selection/tags must ALWAYS be
          // present on an edit: the server only applies them when non-nil, so
          // an empty array is how "cleared" round-trips (omitting would
          // silently keep the old value).
          taskData.mcp_selection = mcpSelection;
          taskData.tags = taskData.tags ?? [];
          await orchestratorApi.updateTask(editTask.id, taskData);
          showToast(
            editTask.recurrence
              ? tr("Task updated — applies to all future runs.")
              : tr("Task updated."),
            "success",
          );
        }
        onUpdated?.();
      } else {
        await orchestratorApi.createTask(taskData);
        showToast(tr("Task created successfully!"), "success");
        onCreated();
      }
      resetForm();
      onClose();
    } catch (err) {
      const msg = errorMessage(err, tr("unknown error"));
      // The one server-side validation surface the form can't pre-check fully.
      if (/run_if/i.test(msg)) {
        setFieldError("run_if", msg);
        setAdvancedOpen(true);
      }
      showToast(tr("Error: {0}", [msg]), "error");
    } finally {
      setSubmitting(false);
    }
  };

  const changeScheduleMode = (mode: ScheduleMode) => {
    setScheduleMode(mode);
    if (mode === "repeat" && !recurrence.trim()) {
      setRecurrence(simpleScheduleCron(simpleFrequency, simpleTime, simpleWeekdays));
    }
    setErrors((prev) => {
      const next = { ...prev };
      delete next.recurrence;
      delete next.scheduled_for;
      return next;
    });
  };

  const showSimpleRepeatEditor = () => {
    const parsed = parseSimpleSchedule(recurrence);
    if (!parsed) return;
    setSimpleFrequency(parsed.frequency);
    setSimpleTime(parsed.time);
    setSimpleWeekdays(parsed.weekdays);
    setRepeatEditor("simple");
  };

  const footerStatus = submitting
    ? null
    : errorCount > 0
      ? {
          className: "task-footer-status task-footer-status--error",
          text: tCount(errorCount, "Fix 1 field above", "Fix {0} fields above", [formatNumber(errorCount)]),
        }
      : promptEmpty
        ? { className: "task-footer-status", text: tr("Add a prompt to launch") }
        : null;

  return (
    <div
      // The scrim is presentational: it carries no semantics of its own (the
      // panel below is the role="dialog"), and every behavior hung on it is a
      // pointer convenience with a full keyboard equivalent — Escape closes
      // via useDialogA11y, and the header ✕ / footer Cancel are the real close
      // controls. role="presentation" states that, rather than pretending the
      // backdrop is a widget a keyboard user could operate.
      className="modal-overlay is-open"
      role="presentation"
      onMouseDown={(e) => {
        overlayMouseDownOnSelf.current = e.target === e.currentTarget;
      }}
      onClick={(e) => {
        if (overlayMouseDownOnSelf.current && e.target === e.currentTarget) requestClose();
      }}
      // Attachment drag/drop is delegated here rather than sitting on the
      // role="dialog" panel (a dialog is not a mouse/keyboard target). The
      // containment test keeps the effective drop zone exactly what it was —
      // the dialog panel — because drag events bubble up from it. Drag-drop is
      // pointer-only by nature; the keyboard path to the same action is the
      // Tools section's file picker.
      onDragOver={(e) => {
        if (!modalRef.current?.contains(e.target as Node)) return;
        if (e.dataTransfer?.types?.includes("Files")) e.preventDefault();
      }}
      onDrop={(e) => {
        if (!modalRef.current?.contains(e.target as Node)) return;
        if (e.dataTransfer?.files?.length) {
          e.preventDefault();
          setToolsOpen(true);
          fileHandle.current?.addFiles(e.dataTransfer.files);
        }
      }}
    >
      <div
        className="modal modal-lg task-modal"
        role="dialog"
        aria-modal="true"
        aria-label={editing ? tr("Edit Task") : tr("Create New Task")}
        ref={modalRef}
        tabIndex={-1}
      >
        <div
          className={`modal-header${scrolledTop ? " is-scrolled" : ""}${submitting ? " is-dimmed" : ""}`}
          inert={discardOpen || scopeOpen ? true : undefined}
        >
          <div className="modal-header-text">
            <h3>{editing ? tr("Edit Task") : tr("Create New Task")}</h3>
            <p className="modal-subtitle">
              {editing
                ? editTerminal
                  ? tr("This task already ran — saving resubmits it as a new one-off run with your changes.")
                  : editTask?.recurrence
                    ? tr("Editing the schedule definition — you'll choose the scope when you save.")
                    : tr("Editing a task that hasn't started yet.")
                : tr("Define what runs, when it runs, and what it may touch.")}
            </p>
          </div>
          <CloseButton label={tr("Close modal")} onClick={requestClose} />
        </div>

        <div
          className={`modal-body${submitting ? " is-dimmed" : ""}`}
          ref={bodyRef}
          onScroll={updateScrollShadows}
          inert={discardOpen || scopeOpen ? true : undefined}
        >
          <form
            id="createTaskForm"
            noValidate
            onSubmit={(e) => {
              e.preventDefault();
              void submit();
            }}
          >
            <fieldset className="task-form" disabled={submitting}>
              {/* Task templates (#262) — pre-filled starting points. Suppressed
                  entirely when the bundle ships none. A card whose prompt still
                  has unresolved {variables} swaps the grid for an inline fill
                  form — no native prompt() dialogs. */}
              {!editing && pendingTemplate ? (
                <section className="task-group" data-testid="template-var-fill">
                  <div className="task-group-label">
        {rich("Fill in: {0}", pendingTemplate.name)}
      </div>
                  <div className="field-grid">
                    {templatePendingVars.map((name, i) => (
                      <div className="form-group" key={name}>
                        <label className="task-field-label" htmlFor={`templateVar-${name}`}>
                          {humanizeVarName(name)}
                        </label>
                        <input
                          id={`templateVar-${name}`}
                          name={`templateVar-${name}`}
                          type="text"
                          placeholder={`{${name}}`}
                          autoFocus={i === 0}
                          data-testid={`template-var-input-${name}`}
                          value={templateVarValues[name] ?? ""}
                          onChange={(e) =>
                            setTemplateVarValues((v) => ({ ...v, [name]: e.target.value }))
                          }
                          onKeyDown={(e) => {
                            if (e.key === "Enter") {
                              e.preventDefault();
                              confirmTemplateVars();
                            }
                          }}
                        />
                      </div>
                    ))}
                  </div>
                  <div className="template-var-actions">
                    <button
                      type="button"
                      className="btn btn-secondary"
                      data-testid="template-var-back"
                      onClick={() => setPendingTemplate(null)}
                    >
                      {tr("Back")}
                    </button>
                    <button
                      type="button"
                      className="btn btn-primary"
                      data-testid="template-var-apply"
                      onClick={confirmTemplateVars}
                    >
                      {tr("Apply template")}
                    </button>
                  </div>
                </section>
              ) : !editing && templates.length > 0 ? (
                <section className="task-group" data-testid="task-template-section">
                  <div className="task-group-label">{tr("Start from a template")}</div>
                  <div className="template-card-grid" role="group" aria-label={tr("Task templates")}>
                    {templates.map((tpl) => (
                      <button
                        key={tpl.name}
                        type="button"
                        className="template-card"
                        data-testid="template-card"
                        onClick={() => applyTemplate(tpl)}
                      >
                        {tpl.icon ? (
                          <span className="template-card-icon" aria-hidden="true">
                            {tpl.icon}
                          </span>
                        ) : null}
                        <span className="template-card-text">
                          <span className="template-card-name">{tpl.name}</span>
                          {tpl.description ? (
                            <span className="template-card-desc">{tpl.description}</span>
                          ) : null}
                        </span>
                      </button>
                    ))}
                  </div>
                </section>
              ) : null}

              {/* ── Title ──────────────────────────────────────────────
                  Sits ABOVE the prompt on purpose: it is the field that
                  replaces writing a title line at the top of the prompt, so
                  it has to be the thing you meet first. Optional — an
                  untitled task still lists by its prompt's first line. */}
              <section className="task-group">
                <div className="task-label-row">
                  <label className="task-label" htmlFor="titleInput">
                    {tr("Title")}
                  </label>
                  <span className="task-optional-badge">{tr("Optional")}</span>
                </div>
                <Input
                  id="titleInput"
                  name="title"
                  type="text"
                  className={`task-title-input${errors.title ? " has-error" : ""}`}
                  maxLength={TITLE_MAX_LENGTH}
                  placeholder={tr("Daily pacing summary")}
                  aria-describedby={errors.title ? "title-error title-help" : "title-help"}
                  value={title}
                  onChange={(e) => {
                    setTitle(e.target.value);
                    if (errors.title) setFieldError("title", "");
                  }}
                />
                {errors.title ? (
                  <div className="validation-error" id="title-error" data-testid="error-title">
                    {errors.title}
                  </div>
                ) : null}
                <p className="field-hint" id="title-help">
                  {tr("How this task is listed in Background tasks. Every run of it — including future scheduled ones — carries the same title. Left empty, the list falls back to the first line of the prompt.")}
                </p>
              </section>

              {/* ── Prompt ─────────────────────────────────────────────── */}
              <section className="task-group">
                <div className="task-label-row">
                  <label className="task-label" htmlFor="promptTextarea">
                    {tr("Prompt")}
                  </label>
                  {/* Wraps: in Spanish the library button, the expand toggle
                      and "OBLIGATORIO" are together wider than a phone. */}
                  <span className="flex min-w-0 flex-wrap items-center justify-end gap-2">
                    <PromptLibrary
                      currentText={prompt}
                      // Seed the title from the library entry's name — for a
                      // bundle prompt that name IS the `name:` header operators
                      // were reading off the top of the prompt to identify the
                      // job. Only when the title is still empty: an operator who
                      // already titled the task keeps their wording.
                      onInsert={(content, name) => {
                        setPrompt(content);
                        if (name && !title.trim()) setTitle(name.slice(0, TITLE_MAX_LENGTH));
                      }}
                    />
                    <button
                      type="button"
                      className="task-prompt-resize-btn"
                      data-testid="prompt-expand-toggle"
                      aria-pressed={promptExpanded}
                      aria-controls="promptTextarea"
                      aria-label={promptExpanded ? tr("Collapse prompt editor") : tr("Expand prompt editor")}
                      data-tip-top={promptExpanded ? tr("Collapse the editor") : tr("Expand the editor")}
                      // The button sits near the dialog's right edge; a centred
                      // label would hang past it and make the form scroll
                      // sideways on a small phone.
                      data-tip-align="end"
                      onClick={togglePromptExpanded}
                    >
                      {promptExpanded ? (
                        <Icon name="compress" className="size-4" />
                      ) : (
                        <Icon name="expand" className="size-4" />
                      )}
                    </button>
                    <span className="task-required-badge">{tr("Required")}</span>
                  </span>
                </div>
                <Textarea
                  id="promptTextarea"
                  name="prompt"
                  ref={promptRef}
                  className={`task-prompt-input${errors.prompt ? " has-error" : ""}${
                    promptExpanded ? " is-expanded" : ""
                  }`}
                  required
                  rows={3}
                  placeholder={tr("Pull yesterday's sales report, compare it to the plan, and email a pacing summary…")}
                  aria-describedby={errors.prompt ? "prompt-error prompt-help" : "prompt-help"}
                  value={prompt}
                  onChange={(e) => {
                    setPrompt(e.target.value);
                    autoGrowPrompt(e.target);
                    if (errors.prompt && e.target.value.trim().length >= 3) {
                      setFieldError("prompt", "");
                    }
                  }}
                  onBlur={() => {
                    if (prompt.trim() && prompt.trim().length < 3) {
                      setFieldError("prompt", tr("Prompt must be at least 3 characters"));
                    }
                  }}
                />
                {errors.prompt ? (
                  <div className="validation-error" id="prompt-error" data-testid="error-prompt">
                    {errors.prompt}
                  </div>
                ) : null}
                <p className="field-hint" id="prompt-help">
                  {tr("What should this task do each run? Be concrete — sources, checks, and the output you expect.")}
                </p>
              </section>

              {/* ── Context reveal (documentation · tags · persona, #281) ── */}
              <Reveal
                id="task-context-body"
                label={tr("Context")}
                hint={tr("documentation · tags · persona")}
                open={contextOpen}
                onToggle={() => setContextOpen((o) => !o)}
                right={
                  contextCount > 0 ? (
                    <span className="task-count-chip">
        {tCount(contextCount, "1 set", "{0} set")}
      </span>
                  ) : undefined
                }
              >
                <div className="form-group">
                  <label className="task-field-label" htmlFor="descriptionTextarea">
                    {tr("Documentation")}
                  </label>
                  <Textarea
                    id="descriptionTextarea"
                    name="description"
                    className="task-doc-input"
                    rows={3}
                    maxLength={10000}
                    placeholder={tr("Notes for operators… (Markdown)")}
                    aria-describedby="description-help"
                    value={description}
                    onChange={(e) => setDescription(e.target.value)}
                  />
                  <p className="field-hint" id="description-help">
                    {tr("Why this task exists, what it costs, side effects, the runbook if it fails, who owns it. Shown to operators — never injected into the agent's prompt.")}
                  </p>
                </div>
                <div className="field-grid">
                  <div className="form-group">
                    <label className="task-field-label" htmlFor="tagsInput">
                      {tr("Tags")}
                    </label>
                    <Input
                      id="tagsInput"
                      name="tags"
                      type="text"
                      placeholder={tr("nightly, prod, data-pipeline")}
                      aria-describedby="tags-help"
                      value={tagsInput}
                      onChange={(e) => setTagsInput(e.target.value)}
                    />
                    <p className="field-hint" id="tags-help">
                      {tr("Comma-separated; used for filtering.")}
                    </p>
                  </div>
                  <div className="form-group">
                    <label className="task-field-label" htmlFor="personaInput">
                      {tr("Persona")}
                    </label>
                    <Input
                      id="personaInput"
                      name="persona"
                      type="text"
                      placeholder="security-auditor"
                      // An example of a persona's short name: an identifier.
                      translate="no"
                      aria-describedby="persona-help"
                      value={persona}
                      onChange={(e) => setPersona(e.target.value)}
                    />
                    <p className="field-hint" id="persona-help">
                      {tr("Persona name from your workspace; blank = default.")}
                    </p>
                  </div>
                </div>
              </Reveal>

              {/* ── Schedule ───────────────────────────────────────────── */}
              <section className="task-group">
                <div className="task-label-row">
                  <span className="task-label" id="schedule-label">
                    {tr("Schedule")}
                  </span>
                </div>
                <div className="seg seg--md" role="radiogroup" aria-labelledby="schedule-label">
                  {SCHEDULE_MODES.map((m, i) => (
                    <button
                      key={m.id}
                      type="button"
                      role="radio"
                      aria-checked={scheduleMode === m.id}
                      tabIndex={radioTabIndex(i, SCHEDULE_MODES.findIndex((x) => x.id === scheduleMode))}
                      className="seg-option"
                      onClick={() => changeScheduleMode(m.id)}
                      onKeyDown={onRadioGroupKeyDown}
                    >
                      {m.label}
                    </button>
                  ))}
                </div>

                {scheduleMode === "now" ? (
                  <p className="task-schedule-caption">{tr("Runs immediately after launch.")}</p>
                ) : null}

                {scheduleMode === "once" ? (
                  <div className="task-schedule-once">
                    <div className="schedule-datetime-group">
                      <label className="task-schedule-field" htmlFor="scheduledForDate">
                        <span>{tr("Date")}</span>
                        <Input
                          id="scheduledForDate"
                          type="date"
                          aria-label={tr("Schedule date")}
                          className={errors.scheduled_for ? "has-error" : ""}
                          value={scheduledDate}
                          onChange={(e) => {
                            setScheduledDate(e.target.value);
                            if (e.target.value) setFieldError("scheduled_for", "");
                          }}
                          onBlur={blurValidateScheduled}
                        />
                      </label>
                      <label className="task-schedule-field" htmlFor="scheduledForTime">
                        <span>{tr("Time")}</span>
                        <Input
                          id="scheduledForTime"
                          type="time"
                          aria-label={tr("Schedule time")}
                          value={scheduledTime}
                          onChange={(e) => setScheduledTime(e.target.value)}
                          onBlur={blurValidateScheduled}
                        />
                      </label>
                    </div>
                    {errors.scheduled_for ? (
                      <div className="task-inline-error" data-testid="error-scheduled">
                        <Icon name="alert-circle" className="size-[13px]" />
                        {errors.scheduled_for}
                      </div>
                    ) : (
                      <p className="task-schedule-caption">
        {rich("Runs once at the chosen time, in your time zone ({0}).", viewerTimeZone)}
      </p>
                    )}
                  </div>
                ) : null}

                {scheduleMode === "repeat" ? (
                  <div className="task-schedule-repeat">
                    <Tabs
                      className="gap-0"
                      value={repeatEditor}
                      onValueChange={(v) => {
                        if (v === "simple") showSimpleRepeatEditor();
                        else setRepeatEditor("cron");
                      }}
                    >
                      <TabsList className="seg seg--md repeat-editor-tabs" aria-label={tr("Repeat input method")}>
                        <TabsTrigger
                          value="simple"
                          className="seg-option group-data-[variant=default]/tabs-list:px-4 group-data-[variant=default]/tabs-list:py-1.5 group-data-[variant=default]/tabs-list:text-[0.78rem]"
                          disabled={repeatEditor === "cron" && parseSimpleSchedule(recurrence) === null}
                          title={
                            repeatEditor === "cron" && parseSimpleSchedule(recurrence) === null
                              ? tr("This cron schedule is too complex for the simple editor")
                              : undefined
                          }
                        >
                          {tr("Simple schedule")}
                        </TabsTrigger>
                        <TabsTrigger
                          value="cron"
                          className="seg-option group-data-[variant=default]/tabs-list:px-4 group-data-[variant=default]/tabs-list:py-1.5 group-data-[variant=default]/tabs-list:text-[0.78rem]"
                        >
                          {tr("Advanced cron")}
                        </TabsTrigger>
                      </TabsList>
                      <TabsContent value="simple" asChild>
                        <div className="simple-schedule-grid">
                          {/* Each field here is named by the words shown beside
                              it (WCAG 2.5.3): a name such as "Repeat time"
                              under the word "At" is one that speech input
                              cannot reach, and in es and pt "Repeat
                              frequency" did not even contain "Repeat". */}
                          <label className="task-schedule-field">
                            <span>{tr("Repeat")}</span>
                            <NativeSelect
                              value={simpleFrequency}
                              onChange={(e) => {
                                const frequency = e.target.value as SimpleFrequency;
                                setSimpleFrequency(frequency);
                                setRecurrence(simpleScheduleCron(frequency, simpleTime, simpleWeekdays));
                                setFieldError("recurrence", "");
                              }}
                            >
                              <NativeSelectOption value="daily">{tr("Every day")}</NativeSelectOption>
                              <NativeSelectOption value="weekdays">{tr("Every weekday")}</NativeSelectOption>
                              <NativeSelectOption value="weekly">{tr("Every week")}</NativeSelectOption>
                            </NativeSelect>
                          </label>
                          {simpleFrequency === "weekly" ? (
                            // Named by its visible caption, the legend. "On"
                            // read "Activado" in es and "Ativado" in pt (the
                            // switch sense of the word), so it says "On days",
                            // as the patrol schedule picker does.
                            <fieldset className="weekly-days">
                              <legend>{tr("On days")}</legend>
                              <div>
                                {WEEKDAYS.map((day) => {
                                  const selected = simpleWeekdays.includes(day.value);
                                  // The only day on cannot be turned off. It
                                  // is aria-disabled, not native disabled, so
                                  // it stays in the tab order and says why
                                  // (its description), as in the patrol
                                  // schedule picker.
                                  const onlyDay = selected && simpleWeekdays.length === 1;
                                  return (
                                    <button
                                      key={day.value}
                                      type="button"
                                      title={onlyDay ? tr("{0}. At least one day is needed.", [day.label]) : day.label}
                                      aria-pressed={selected}
                                      aria-disabled={onlyDay || undefined}
                                      className={selected ? "is-selected" : ""}
                                      onClick={() => {
                                        if (onlyDay) return;
                                        const weekdays = selected
                                          ? simpleWeekdays.filter((value) => value !== day.value)
                                          : WEEKDAYS.map((item) => item.value).filter(
                                              (value) => value === day.value || simpleWeekdays.includes(value),
                                            );
                                        setSimpleWeekdays(weekdays);
                                        setRecurrence(simpleScheduleCron(simpleFrequency, simpleTime, weekdays));
                                        setFieldError("recurrence", "");
                                      }}
                                    >
                                      {day.short}
                                    </button>
                                  );
                                })}
                              </div>
                            </fieldset>
                          ) : null}
                          <label className="task-schedule-field">
                            <span>{tr("At")}</span>
                            <Input
                              type="time"
                              value={simpleTime}
                              onChange={(e) => {
                                setSimpleTime(e.target.value);
                                setRecurrence(
                                  simpleScheduleCron(simpleFrequency, e.target.value, simpleWeekdays),
                                );
                                setFieldError("recurrence", "");
                              }}
                            />
                          </label>
                        </div>
                      </TabsContent>
                      <TabsContent value="cron" asChild>
                        <label className="task-schedule-field task-cron-field" htmlFor="recurrenceInput">
                          <span>{tr("Cron expression")}</span>
                          <Input
                            id="recurrenceInput"
                            type="text"
                            name="recurrence"
                            className={`task-cron-input${errors.recurrence ? " has-error" : ""}`}
                            maxLength={100}
                            placeholder="0 9 * * 1-5"
                            aria-label={tr("Cron expression")}
                            aria-describedby={errors.recurrence ? "recurrence-error" : "recurrence-echo"}
                            value={recurrence}
                            onChange={(e) => {
                              setRecurrence(e.target.value);
                              if (errors.recurrence) {
                                const v = validateCronExpression(e.target.value, timezone);
                                if (v.valid && e.target.value.trim()) setFieldError("recurrence", "");
                              }
                            }}
                            onBlur={blurValidateCron}
                          />
                        </label>
                      </TabsContent>
                    </Tabs>
                    {errors.recurrence ? (
                      <div
                        className="task-inline-error"
                        id="recurrence-error"
                        data-testid="error-recurrence"
                      >
                        <Icon name="alert-circle" className="size-[13px]" />
                        {errors.recurrence}
                      </div>
                    ) : null}
                    {repeatEditor === "cron" ? (
                      <div className="schedule-presets" role="group" aria-label={tr("Schedule presets")}>
                        {SCHEDULE_PRESETS.map((p) => (
                          <button
                            key={p.cron}
                            type="button"
                            className={`preset-btn${recurrence === p.cron ? " active" : ""}`}
                            aria-pressed={recurrence === p.cron}
                            data-cron={p.cron}
                            onClick={() => {
                              setRecurrence(recurrence === p.cron ? "" : p.cron);
                              setFieldError("recurrence", "");
                            }}
                          >
                            <span className="preset-label">{p.label}</span>
                            <span className="preset-cron">{p.cron}</span>
                          </button>
                        ))}
                      </div>
                    ) : null}
                    <div className="simple-schedule-grid" data-testid="repeat-timezone">
                      <label className="task-schedule-field">
                        <span>{tr("Time zone")}</span>
                        <NativeSelect
                          aria-label={tr("Repeat time zone")}
                          aria-describedby={zoneIsViewers && !prefixOverridesZone ? undefined : "repeat-timezone-hint"}
                          value={timezone}
                          onChange={(e) => setTimezone(e.target.value)}
                        >
                          {timeZoneChoices.map(({ zone, label }) => (
                            <NativeSelectOption key={zone} value={zone}>
                              {label}
                            </NativeSelectOption>
                          ))}
                        </NativeSelect>
                      </label>
                    </div>
                    {prefixOverridesZone ? (
                      <p className="field-hint" id="repeat-timezone-hint" data-testid="repeat-timezone-hint">
                        {rich("This schedule runs in {0}, the time zone its CRON_TZ= prefix names, not in the one picked above.", prefixZone)}
                      </p>
                    ) : !zoneIsViewers ? (
                      <p className="field-hint" id="repeat-timezone-hint" data-testid="repeat-timezone-hint">
        {rich("Times above are in {0}, not your own time zone ({1}).", timezone, viewerTimeZone)}
      </p>
                    ) : null}
                    {!errors.recurrence && recurrenceAccepted ? (
                      <div className="task-cron-echo" id="recurrence-echo" aria-live="polite">
                        <Icon name="check" className="size-[13px]" />
                        <span>
                          <strong>{cronNext ? tr("Next run {0}", [formatNextRun(cronNext, timezone)]) : tr("Schedule ready")}</strong>
                          {cronDescription ? (
                            <span>
                              {cronDescription} · {formatTimeZoneLabel(timezone, cronNext ?? undefined)}
                            </span>
                          ) : null}
                        </span>
                      </div>
                    ) : null}
                    {!errors.recurrence && !recurrenceAccepted ? (
                      <p className="field-hint" id="recurrence-echo">
                        {tr("Choose a schedule above or enter an advanced cron expression.")}
                      </p>
                    ) : null}
                    <div className="simple-schedule-grid" data-testid="repeat-end">
                      <label className="task-schedule-field">
                        <span>{tr("End repeat")}</span>
                        <NativeSelect
                          aria-label={tr("End repeat")}
                          value={endMode}
                          onChange={(e) => {
                            setEndMode(e.target.value as RepeatEndMode);
                            setFieldError("recurrence_end", "");
                          }}
                        >
                          <NativeSelectOption value="never">{tr("Never")}</NativeSelectOption>
                          <NativeSelectOption value="date">{tr("On a date")}</NativeSelectOption>
                          <NativeSelectOption value="count">{tr("After a number of runs")}</NativeSelectOption>
                        </NativeSelect>
                      </label>
                      {endMode === "date" ? (
                        <label className="task-schedule-field">
                          <span>{tr("Ends on")}</span>
                          <Input
                            type="date"
                            value={endDate}
                            onChange={(e) => {
                              setEndDate(e.target.value);
                              setFieldError("recurrence_end", "");
                            }}
                          />
                        </label>
                      ) : null}
                      {endMode === "count" ? (
                        <label className="task-schedule-field">
                          <span>{tr("Total runs")}</span>
                          <Input
                            type="number"
                            min={1}
                            max={10000}
                            aria-label={tr("Total runs before the repeat ends")}
                            value={endCount}
                            onChange={(e) => {
                              setEndCount(e.target.value);
                              setFieldError("recurrence_end", "");
                            }}
                          />
                        </label>
                      ) : null}
                    </div>
                    {errors.recurrence_end ? (
                      <div className="task-inline-error" data-testid="error-recurrence-end">
                        {errors.recurrence_end}
                      </div>
                    ) : null}
                  </div>
                ) : null}
              </section>

              {/* ── Email results ──────────────────────────────────────── */}
              <RecipientsField
                ref={recipientsRef}
                value={emails}
                onChange={setEmails}
                draft={emailInput}
                onDraftChange={setEmailInput}
                error={emailError}
                onErrorChange={setEmailError}
              />

              {/* ── Tools & files reveal ───────────────────────────────── */}
              <Reveal
                id="task-tools-body"
                label={tr("Tools & files")}
                hint={tr("Connections · attachments")}
                open={toolsOpen}
                onToggle={() => setToolsOpen((o) => !o)}
                right={<span className="task-reveal-summary">{toolsSummary}</span>}
              >
                <div className="form-group" data-testid="task-mcp-section">
                  <span className="task-field-label">{tr("Connections")}</span>
                  <p className="field-hint task-hint-tight">
                    {tr("Always-on connections are part of every run. Pick any others this task needs. Locked rows show whether a connection is available right now.")}
                  </p>
                  <McpServerPicker
                    mode="task"
                    servers={servers}
                    selection={mcpSelection}
                    onChange={setMcpSelection}
                  />
                </div>
                <div className="form-group">
                  <span className="task-field-label">{tr("Attachments")}</span>
                  {editing && editTask?.files && editTask.files.length > 0 ? (
                    <p className="field-hint task-hint-tight">
                      {tCount(
                        editTask.files.length,
                        "This task has {0} existing attachment. Attach new files to replace it, or leave this empty to keep it.",
                        "This task has {0} existing attachments. Attach new files to replace them, or leave this empty to keep them.",
                      )}
                    </p>
                  ) : null}
                  <FileUpload
                    registerHandle={(h) => (fileHandle.current = h)}
                    onEntriesChange={(entries: FileEntry[]) =>
                      setFileCount(entries.filter((e) => e.status !== "invalid").length)
                    }
                  />
                </div>
              </Reveal>

              {/* ── Advanced reveal ────────────────────────────────────── */}
              <Reveal
                id="task-advanced-body"
                label={tr("Advanced")}
                hint={tr("model · limits · behavior · gate")}
                open={advancedOpen}
                onToggle={() => setAdvancedOpen((o) => !o)}
                right={
                  advancedCount > 0 ? (
                    <span className="task-count-chip">
        {tCount(advancedCount, "1 set", "{0} set")}
      </span>
                  ) : undefined
                }
              >
                <div data-testid="advanced-section" className="task-advanced">
                  <div className="task-subcluster">
                    <div className="task-eyebrow">{tr("Model")}</div>
                    <div className="field-grid">
                      <div className="form-group">
                        <label className="task-field-label" htmlFor="taskModelInput">
                          {tr("Primary")}
                        </label>
                        <ModelPicker
                          id="taskModelInput"
                          value={model}
                          onChange={(v) => {
                            modelTouched.current = true;
                            setModel(v);
                          }}
                          placeholder={currentTaskModel()}
                        />
                        {errors.model ? (
                          <div className="validation-error" data-testid="error-model">
                            {errors.model}
                          </div>
                        ) : null}
                      </div>
                      <div className="form-group">
                        <label className="task-field-label" htmlFor="taskFallbackModelInput">
                          {tr("Fallback")}
                        </label>
                        <ModelPicker
                          id="taskFallbackModelInput"
                          value={fallbackModel}
                          onChange={(v) => {
                            fallbackTouched.current = true;
                            setFallbackModel(v);
                          }}
                          placeholder="moonshotai/kimi-k2.6"
                        />
                        {errors.fallback_model ? (
                          <div className="validation-error" data-testid="error-fallback-model">
                            {errors.fallback_model}
                          </div>
                        ) : null}
                      </div>
                    </div>
                    <p className="field-hint">
                      {tr("From your workspace's providers — type to use an unlisted slug.")}
                    </p>
                  </div>

                  <div className="task-subcluster">
                    <div className="task-eyebrow">{tr("Limits")}</div>
                    <div className="task-limits-grid">
                      <label className="task-limit-label" htmlFor="taskMaxIterations">
                        {tr("Max iterations")}
                      </label>
                      <Input
                        id="taskMaxIterations"
                        type="number"
                        min={1}
                        max={10000}
                        step={1}
                        inputMode="numeric"
                        placeholder={tr("default\u0004value")}
                        aria-describedby="max-iterations-help"
                        value={maxIterations}
                        onChange={(e) => setMaxIterations(e.target.value)}
                      />
                      <span className="task-limit-help" id="max-iterations-help">
                        {tr("Blank = server default")}
                      </span>
                      {errors.max_iterations ? (
                        <div
                          className="validation-error task-limits-error"
                          data-testid="error-max-iterations"
                        >
                          {errors.max_iterations}
                        </div>
                      ) : null}
                      <label className="task-limit-label" htmlFor="taskMaxCostUSD">
                        {tr("Max cost (credits)")}
                      </label>
                      <Input
                        id="taskMaxCostUSD"
                        type="number"
                        min={0.01}
                        max={100000}
                        step={0.01}
                        inputMode="decimal"
                        placeholder={tr("deployment ceiling")}
                        aria-describedby="max-cost-help"
                        value={maxCostUSD}
                        onChange={(e) => setMaxCostUSD(e.target.value)}
                      />
                      <span className="task-limit-help" id="max-cost-help">
                        {tr("This task's own per-run ceiling. Blank = the deployment ceiling; above it needs admin.")}
                      </span>
                      {errors.max_cost_usd ? (
                        <div
                          className="validation-error task-limits-error"
                          data-testid="error-max-cost-usd"
                        >
                          {errors.max_cost_usd}
                        </div>
                      ) : null}
                      <label className="task-limit-label" htmlFor="taskExpectedDuration">
                        {tr("Expected duration")}
                      </label>
                      <Input
                        id="taskExpectedDuration"
                        type="number"
                        min={1}
                        step={1}
                        inputMode="numeric"
                        placeholder={tr("none\u0004duration")}
                        aria-describedby="duration-help"
                        value={expectedDuration}
                        onChange={(e) => setExpectedDuration(e.target.value)}
                      />
                      <span className="task-limit-help" id="duration-help">
                        {tr("Minutes. Warns past 1.5×, breach at 2×. Blank = no SLA.")}
                      </span>
                      <label className="task-limit-label" htmlFor="taskThinkingBudget">
                        {tr("Thinking budget")}
                      </label>
                      <Input
                        id="taskThinkingBudget"
                        type="number"
                        min={0}
                        step={1024}
                        inputMode="numeric"
                        placeholder={tr("inherit")}
                        aria-describedby="thinking-help"
                        value={thinkingBudget}
                        onChange={(e) => setThinkingBudget(e.target.value)}
                      />
                      <span className="task-limit-help" id="thinking-help">
                        {tr("Tokens, Claude models. Blank = inherit · 0 = off.")}
                      </span>
                      <label className="task-limit-label" htmlFor="taskSandboxMemory">
                        {tr("Sandbox memory")}
                      </label>
                      <Input
                        id="taskSandboxMemory"
                        type="number"
                        min={128}
                        step={128}
                        inputMode="numeric"
                        placeholder={tr("default\u0004value")}
                        aria-describedby="sandbox-memory-help"
                        value={sandboxMemory}
                        onChange={(e) => setSandboxMemory(e.target.value)}
                      />
                      <span className="task-limit-help" id="sandbox-memory-help">
                        {tr("MiB. Blank = global default. Floor 128.")}
                      </span>
                      <label className="task-limit-label" htmlFor="taskSandboxCpus">
                        {tr("Sandbox CPUs")}
                      </label>
                      <Input
                        id="taskSandboxCpus"
                        type="number"
                        min={0.1}
                        step={0.5}
                        inputMode="decimal"
                        placeholder={tr("default\u0004value")}
                        aria-describedby="sandbox-cpus-help"
                        value={sandboxCpus}
                        onChange={(e) => setSandboxCpus(e.target.value)}
                      />
                      <span className="task-limit-help" id="sandbox-cpus-help">
                        {tr("Fractional CPUs. Blank = global default.")}
                      </span>
                      <label className="task-limit-label" htmlFor="taskSandboxPids">
                        {tr("Sandbox PIDs")}
                      </label>
                      <Input
                        id="taskSandboxPids"
                        type="number"
                        min={16}
                        step={16}
                        inputMode="numeric"
                        placeholder={tr("default\u0004value")}
                        aria-describedby="sandbox-pids-help"
                        value={sandboxPids}
                        onChange={(e) => setSandboxPids(e.target.value)}
                      />
                      <span className="task-limit-help" id="sandbox-pids-help">
                        {tr("Max processes. Blank = global default. Floor 16.")}
                      </span>
                    </div>
                  </div>

                  <div className="task-subcluster">
                    <div className="task-eyebrow">{tr("Behavior")}</div>
                    {/* Each switch names itself from its TITLE line and takes the
                        paragraph under it as a description. Without that split the
                        wrapping <label> hands the checkbox one accessible name made
                        of the title AND the whole explanation run together, so a
                        screen-reader user has to sit through a paragraph before
                        learning what the switch is called. htmlFor/id makes the
                        association explicit rather than relying on the wrapper. */}
                    <div className="task-switch-list">
                      <div className="switch-row">
                        <Checkbox
                          id="taskAllowNetwork"
                          className="mt-0.5"
                          aria-labelledby="taskAllowNetwork-title"
                          aria-describedby="taskAllowNetwork-desc"
                          checked={allowNetwork}
                          onCheckedChange={(v) => setAllowNetwork(v === true)}
                        />
                        <Label htmlFor="taskAllowNetwork" className="switch-row-text cursor-pointer font-normal">
                          <span className="switch-row-title" id="taskAllowNetwork-title">
                            {tr("Allow network egress")}
                          </span>
                          <span className="switch-row-desc" id="taskAllowNetwork-desc">
                            {tr("Off = sealed — the sandbox has no internet access.")}
                          </span>
                        </Label>
                      </div>
                      <div className="switch-row">
                        <Checkbox
                          id="taskCarryContext"
                          className="mt-0.5"
                          aria-labelledby="taskCarryContext-title"
                          aria-describedby="taskCarryContext-desc"
                          checked={carryContext}
                          onCheckedChange={(v) => setCarryContext(v === true)}
                        />
                        <Label htmlFor="taskCarryContext" className="switch-row-text cursor-pointer font-normal">
                          <span className="switch-row-title" id="taskCarryContext-title">
                            {tr("Carry context across runs")}
                          </span>
                          <span className="switch-row-desc" id="taskCarryContext-desc">
                            {tr("Each run starts with a bounded summary of the previous run's output. Recurring tasks only.")}
                          </span>
                        </Label>
                      </div>
                      <div className="switch-row">
                        <Checkbox
                          id="taskPrivateEmails"
                          className="mt-0.5"
                          aria-labelledby="taskPrivateEmails-title"
                          aria-describedby="taskPrivateEmails-desc"
                          checked={privateEmails}
                          onCheckedChange={(v) => setPrivateEmails(v === true)}
                        />
                        <Label htmlFor="taskPrivateEmails" className="switch-row-text cursor-pointer font-normal">
                          <span className="switch-row-title" id="taskPrivateEmails-title">
                            {tr("Private emails")}
                          </span>
                          <span className="switch-row-desc" id="taskPrivateEmails-desc">
                            {tr("Emails this task sends are not saved to the team Outbox.")}
                          </span>
                        </Label>
                      </div>
                    </div>
                  </div>

                  <div className="task-gate">
                    <div className="task-gate-head">
                      <span className="task-gate-title">{tr("Pre-run gate")}</span>
                      <span className="task-gate-chip">run_if</span>
                      <span className="task-reveal-spacer" />
                    </div>
                    <p className="task-gate-warning">
                      {tr("Runs on the host as the fleet process user — treat the command as trusted.")}
                    </p>
                    <Input
                      id="runIfCommandInput"
                      type="text"
                      name="run_if_command"
                      className="task-gate-command"
                      maxLength={2000}
                      placeholder='git -C /workspace log --since="24 hours ago" --oneline | grep -q .'
                      value={runIfCommand}
                      onChange={(e) => setRunIfCommand(e.target.value)}
                      aria-label={tr("Pre-run shell command")}
                      aria-describedby="run-if-help"
                    />
                    <div className="task-gate-options">
                      <label htmlFor="runIfTimeoutInput" className="task-gate-option-label">
                        {tr("Timeout")}
                      </label>
                      <Input
                        id="runIfTimeoutInput"
                        type="number"
                        min={1}
                        max={300}
                        step={1}
                        value={runIfTimeout}
                        onChange={(e) => setRunIfTimeout(e.target.value)}
                        // Clamp on blur, not per keystroke: the field must be
                        // clearable while retyping, so the raw string stands
                        // until focus leaves (and submit normalizes again).
                        onBlur={() => setRunIfTimeout((t) => String(normalizeRunIfTimeout(t)))}
                        aria-label={tr("Pre-run gate timeout seconds")}
                      />
                      <span className="task-gate-option-label">{tr("s")}</span>
                      <span className="task-gate-option-gap" />
                      <label htmlFor="runIfOnErrorSelect" className="task-gate-option-label">
                        {tr("On error")}
                      </label>
                      <NativeSelect
                        id="runIfOnErrorSelect"
                        size="sm"
                        className="w-auto"
                        value={runIfOnError}
                        onChange={(e) => setRunIfOnError(e.target.value as "run" | "skip")}
                      >
                        <NativeSelectOption value="run">{tr("run anyway")}</NativeSelectOption>
                        <NativeSelectOption value="skip">{tr("skip")}</NativeSelectOption>
                      </NativeSelect>
                    </div>
                    {errors.run_if ? (
                      <div className="validation-error" data-testid="error-run-if">
                        {errors.run_if}
                      </div>
                    ) : null}
                    <p className="field-hint task-hint-tight" id="run-if-help">
                      {tr("The occurrence runs only when this exits 0 — otherwise it's skipped.")}
                    </p>
                  </div>
                </div>
              </Reveal>
            </fieldset>
          </form>
        </div>

        {/* Fixed footer — estimate hugged left, actions hugged right; the
            submit button stays wired to the form via the `form` attribute. */}
        <div
          className={`modal-footer task-footer${scrolledBottom ? " is-scrolled" : ""}`}
          inert={discardOpen || scopeOpen ? true : undefined}
        >
          <Button
            type="button"
            variant="outline"
            className="btn btn-secondary task-estimate-btn"
            aria-label={tr("Estimate cost")}
            disabled={estimating || submitting}
            onClick={() => void estimate()}
          >
            {tr("Estimate Cost")}
          </Button>
          <span className="task-estimate-slot" role="status" aria-live="polite">
            {estimating ? (
              <span className="task-estimate-value">
                <Spinner /> {tr("Estimating…")}
              </span>
            ) : forecast ? (
              <span className={`task-estimate-result${estimateStale ? " is-stale" : ""}`}>
                {/* The inline figure reveals the full forecast on hover AND
                    on focus (:focus-within), so it has always needed to be
                    focusable — but a bare tabIndex on a <span> puts a stop in
                    the tab order that announces as nothing. It is a real
                    control (its whole job is "show me the breakdown"), so it
                    is a real <button>; aria-describedby then hands that
                    breakdown to a screen reader directly, which the CSS-only
                    reveal never could. type="button" is explicit even though
                    the footer sits outside #createTaskForm. */}
                <button
                  type="button"
                  className="task-estimate-value"
                  aria-describedby="task-estimate-detail"
                >
                  {forecast.pricing_known && forecast.estimated_total_cost_usd != null
                    ? tr("≈ {0} per run", [formatCredits(forecast.estimated_total_cost_usd, 2)])
                    : tr("Cost unknown for this model")}
                  {forecast.would_hit_ceiling ? (
                    <span className="task-estimate-ceiling">
        {rich("· may hit the {0} ceiling", formatCredits(forecast.max_cost_ceiling_usd, 2))}
      </span>
                  ) : null}
                </button>
                <span className="task-estimate-popover" id="task-estimate-detail">
                  <CostForecastPanel forecast={forecast} />
                  {estimateStale ? (
                    <p className="task-estimate-stale-note">
                      {tr("The form changed since this estimate — run it again.")}
                    </p>
                  ) : null}
                </span>
              </span>
            ) : estimateNote ? (
              <span className="task-estimate-note">{estimateNote}</span>
            ) : null}
          </span>
          <span className="task-footer-spacer" />
          {footerStatus ? (
            <span className={footerStatus.className} id="task-footer-status">
              {footerStatus.text}
            </span>
          ) : null}
          <Button
            type="button"
            variant="outline"
            className="btn btn-secondary"
            aria-label={tr("Cancel")}
            disabled={submitting}
            onClick={requestClose}
          >
            {tr("Cancel")}
          </Button>
          <Button
            type="submit"
            form="createTaskForm"
            className="btn btn-primary task-launch-btn"
            aria-describedby={footerStatus ? "task-footer-status" : undefined}
            disabled={promptEmpty || submitting}
          >
            {/* The label says what the click does: start now, schedule for
                later, or start a repeating schedule. No aria-label, so a
                screen reader hears the same words. */}
            {submitting ? (
              <>
                <Spinner /> {editing ? tr("Saving…") : scheduleMode === "now" ? tr("Starting…") : tr("Scheduling…")}
              </>
            ) : editing ? (
              editTerminal ? (
                tr("Run again with changes")
              ) : (
                tr("Save changes")
              )
            ) : scheduleMode === "now" ? (
              tr("Run task now")
            ) : scheduleMode === "once" ? (
              tr("Schedule task")
            ) : (
              tr("Start schedule")
            )}
          </Button>
        </div>

        {/* Recurring-edit scope chooser: PUT rewrites every future run; the
            run-once path resubmits a one-off copy and leaves the schedule
            untouched. Asked at save time so the user decides with the final
            values in front of them. */}
        {scopeOpen ? (
          <div className="task-discard-overlay">
            <div
              className="task-discard-card task-scope-card"
              role="alertdialog"
              aria-modal="true"
              aria-labelledby="edit-scope-title"
              aria-describedby="edit-scope-message"
              data-testid="edit-scope-chooser"
            >
              <div className="task-discard-title" id="edit-scope-title">
                {tr("Apply changes to…")}
              </div>
              <div className="task-discard-message" id="edit-scope-message">
                {tr("This task repeats on a schedule. Save the changes for every future run, or run once now with these changes and leave the schedule as it is?")}
              </div>
              <div className="task-discard-actions">
                <Button
                  type="button"
                  variant="outline"
                  className="btn btn-secondary"
                  onClick={() => setScopeOpen(false)}
                >
                  {tr("Back")}
                </Button>
                <Button
                  type="button"
                  variant="outline"
                  className="btn btn-secondary"
                  data-testid="edit-scope-once"
                  onClick={() => {
                    setScopeOpen(false);
                    void submit("once");
                  }}
                >
                  {tr("Run once now")}
                </Button>
                <Button
                  type="button"
                  className="btn btn-primary"
                  data-testid="edit-scope-definition"
                  onClick={() => {
                    setScopeOpen(false);
                    void submit("definition");
                  }}
                >
                  {tr("All future runs")}
                </Button>
              </div>
            </div>
          </div>
        ) : null}

        {/* Dirty-close guard — an in-modal confirm naming what would be lost.
            "Keep editing" returns focus to where the close was requested from. */}
        {discardOpen ? (
          <div className="task-discard-overlay">
            <div
              className="task-discard-card"
              role="alertdialog"
              aria-modal="true"
              aria-labelledby="discard-title"
              aria-describedby="discard-message"
            >
              <div className="task-discard-title" id="discard-title">
                {tr("Discard this task?")}
              </div>
              <div className="task-discard-message" id="discard-message">
        {rich("You have unsaved changes — {0} will be lost if you close.", dirtyList)}
      </div>
              <div className="task-discard-actions">
                <Button
                  type="button"
                  variant="outline"
                  ref={keepEditingRef}
                  className="btn btn-secondary"
                  onClick={() => {
                    setDiscardOpen(false);
                    resumeFocusRef.current?.focus();
                  }}
                >
                  {tr("Keep editing")}
                </Button>
                <Button
                  type="button"
                  variant="destructive"
                  className="btn task-discard-confirm"
                  onClick={() => {
                    resetForm();
                    onClose();
                  }}
                >
                  {tr("Discard")}
                </Button>
              </div>
            </div>
          </div>
        ) : null}
      </div>
    </div>
  );
}

export default TaskCreateModal;
