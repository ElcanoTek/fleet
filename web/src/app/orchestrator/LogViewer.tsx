import { formatCredits } from "@/app/shared/lib/credits";
import { formatFixed, tCount } from "@/app/lib/i18n";
import { localizeError } from "@/app/lib/i18n/errors";
import { rich } from "@/app/lib/i18n/rich";
import { getLanguage } from "@/app/lib/i18n";
import { t as tr } from "@/app/lib/i18n";
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import type {
  LogSession,
  Task,
  TaskStreamFrame,
} from "@/app/shared/lib/orchestratorApi";
import { orchestratorApi, OrchestratorError } from "@/app/shared/lib/orchestratorApi";
import { formatTimeFirst } from "@/app/shared/lib/format";
import { labelChipStyle } from "@/app/shared/lib/labelColors";
import { CloseButton } from "@/app/shared/ui/CloseButton";
import { RunStatusChip } from "@/app/shared/ui/StatusChip";
import { trackPin, type PinAnchor } from "@/app/chat/ui/stickToBottom";
import { useDialogA11y } from "@/app/shared/ui/useDialogA11y";
import { useToast } from "@/app/shared/ui/Toast";
import {
  blockedReason,
  createdByLabel,
  scheduleLabel,
  scheduleStoppedReason,
  scheduleTitle,
  taskRunLabel,
  TaskSlaBadge,
  TaskStatusBadge,
  isLive,
  isRunnable,
  isTerminal,
} from "./taskDisplay";
import { useCancellableFetch } from "@/app/shared/hooks/useCancellableFetch";
import {
  Checklist,
  parseTaskTrackerOutput,
  type ChecklistState,
} from "./Checklist";
import { PromptCard, ToolStepCard, TranscriptTimeline } from "./LogTimeline";
import { formatDuration, unwrapDeferredCall } from "./logTimeline";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { saveBlob } from "@/app/shared/lib/downloadFile";
import { copyText } from "@/app/shared/lib/clipboard";
import { isNotRunResult } from "@/app/shared/lib/notRun";

// The transcript itself — tool steps, events, the prompt, filters — renders in
// LogTimeline.tsx; this file owns the modal around it. The ReactMarkdown
// pipeline (micromark + remark-gfm, ~43 KiB transfer) and the workspace img/a
// rewrites live in LogMarkdown, which LogTimeline lazy-loads so the initial
// /orchestrator bundle doesn't pay for them (same split as chat's
// AssistantContent, #757).

// LogViewer — the task log modal. React port of moc modals.js openLogModal().
// moc rendered logs with marked + DOMPurify + highlight.js; per the migration
// plan those are DROPPED in favor of react-markdown (the chat toolchain
// standard), which is safe-by-default (no raw HTML) so DOMPurify is unneeded.
//
// Inline images (#271): a scheduled task's agent can produce an image with the
// generate_image tool and reference it in its reply as `![alt](weekly.png)`,
// exactly as it does in interactive chat. Without rewriting, ReactMarkdown
// would emit `<img src="weekly.png">` and the browser would 404 on a sibling of
// the orchestrator page. The img/a overrides below rewrite a RELATIVE workspace
// path to the task's workspace file proxy (resolveTaskWorkspaceHref →
// /api/orchestrator/tasks/<id>/workspace/<path>), reusing chat's existing
// workspace-href safety policy:
//   - Only relative paths the agent wrote into its own workspace are rewritten.
//     Absolute http(s)/data/mailto/protocol-relative/site-root hrefs pass
//     through untouched, so a poisoned log can't make the browser fetch an
//     arbitrary remote URL (no SSRF / tracking-pixel vector).
//   - The bytes are streamed through the authenticated, task-creator-scoped
//     workspace proxy (#287's GET /tasks/{id}/workspace/*), which path-guards
//     every access with SafeWorkspaceJoin.
//   - A workspace image that fails to load (file GC'd, still running, wrong
//     type) DEGRADES to a plain download link rather than a broken image.

export type LogViewerProps = {
  task: Task | null;
  onClose: () => void;
  // canStop shows the Stop button on a live run. The server enforces the real
  // permission (admin or the task's creator); this only gates the affordance.
  canStop?: boolean;
  // readOnly hides every control that writes: Resubmit / Run now and the wake
  // event. A readonly Operations Center user is refused all
  // of them with 403, so offering them only manufactures failures. Edit,
  // Delete and Stop are gated by their own props (omit onEdit / onDelete,
  // pass canStop={false}).
  readOnly?: boolean;
  // Called after a successful Resubmit so the dashboard can refetch and show
  // the new run immediately.
  onResubmitted?: () => void;
  // Opens the edit form for this task (parent closes the log modal first).
  onEdit?: (task: Task) => void;
  // Swaps the modal to another task (the History panel's row click).
  onSelectTask?: (task: Task) => void;
  // Permanently delete this task. The parent owns the confirm + API call and
  // closes the modal, so this component stays presentational (same contract as
  // onEdit). Omitted = no affordance.
  onDelete?: (task: Task) => void;
  // Called once when a live run's stream reports that the run ended, or when
  // the stream keeps answering that no run of the task is in flight (a retry
  // waiting out its backoff, a woken task). Which view renders follows
  // task.status, so the finished record replaces the live view only once the
  // parent hands in a copy of the task that is no longer running; this is the
  // parent's cue to fetch one.
  onRunEnded?: (taskId: string) => void;
  // Which run of the task the live view watches. The parent moves it on when
  // the task it fetched after a run ended is live again (a new run under the
  // same id): the live view clears what it showed of the old run, which it
  // has stopped listening to, and attaches to the new one.
  liveRun?: number;
};

// The live view and the finished record are one dialog to the reader: when
// a run ends the one replaces the other, and the dialog keeps its place on
// the layer stack, so a toast it raised stays on screen (dialogStack.ts).
// One key for every log viewer (only one is open at a time): switching to
// another task (the History panel, keyed on the task id) draws the dialog
// again in the same way, and it keeps its number then too.
const LOG_VIEWER_LAYER = { layerKey: Symbol("task log viewer") };

export function LogViewer({ task, onClose, canStop, readOnly, onResubmitted, onEdit, onSelectTask, onDelete, onRunEnded, liveRun = 0 }: LogViewerProps) {
  if (!task) return null;
  // Key the inner body on the task id so switching tasks remounts the fetch
  // hook — that reproduces the old "reset session to null then refetch on task
  // change" behavior cleanly, without a manual reset effect.
  const live = isLive(task.status);
  if (live) {
    return (
      <LiveTaskView
        key={task.id}
        task={task}
        liveRun={liveRun}
        onClose={onClose}
        canStop={!!canStop}
        onRunEnded={onRunEnded}
      />
    );
  }
  return (
    <LogViewerBody
      key={task.id}
      task={task}
      onClose={onClose}
      readOnly={!!readOnly}
      onResubmitted={onResubmitted}
      onEdit={onEdit}
      onSelectTask={onSelectTask}
      onDelete={onDelete}
    />
  );
}

// TaskSummary mirrors the Recent Tasks row the user clicked (ID / Status /
// SLA / Schedule / Created By / Created) so the modal carries the row's
// context — which in turn lets the card view drop those columns.
//
// runStatus is the live view's state of the run, as its stream last reported
// it. The task is the copy the window opened with, which still reads "running"
// once the run has ended, so the live view's Status row shows the run's own
// state instead: the same chip as its header.
function TaskSummary({
  task,
  runStatus,
  stoppedBy,
}: {
  task: Task;
  runStatus?: string;
  stoppedBy?: string | null;
}) {
  const schedule = scheduleLabel(task);
  // The summary is where a value the row cuts short is read whole, on a
  // touch screen too, where a tooltip never shows (#2102 QA, FU-38): the
  // ID (the row shows its first characters), the creator and the tags. Each
  // breaks anywhere it has to rather than run past the strip on a phone.
  const items: Array<{ label: string; node: ReactNode }> = [
    {
      label: tr("ID"),
      node: (
        <code className="min-w-0 select-all [overflow-wrap:anywhere]" data-testid="summary-task-id">
          {task.id}
        </code>
      ),
    },
    {
      label: tr("Status"),
      node: runStatus ? (
        <RunStatusChip state={runStatus} noun="run" testId="summary-run-status" />
      ) : (
        <TaskStatusBadge task={task} />
      ),
    },
    { label: tr("SLA"), node: <TaskSlaBadge task={task} /> },
    {
      label: tr("Schedule"),
      node: (
        <span title={scheduleTitle(task)}>{schedule}</span>
      ),
    },
    {
      label: tr("Created by"),
      node: (
        <span className="min-w-0 [overflow-wrap:anywhere]" data-testid="summary-created-by">
          {createdByLabel(task)}
        </span>
      ),
    },
    { label: tr("Created"), node: <span>{formatTimeFirst(task.created_at)}</span> },
  ];
  // Every tag whole, in the colour its chip has on the board: a long one is
  // cut short there.
  if (task.tags && task.tags.length > 0) {
    items.push({
      label: tr("Tags"),
      node: (
        <ul className="task-summary-tags" data-testid="summary-tags">
          {task.tags.map((tag) => (
            <li key={tag} className="task-summary-tag" style={labelChipStyle(tag)}>
              {tag}
            </li>
          ))}
        </ul>
      ),
    });
  }
  // A stopped schedule says so, and why, in the summary itself — a tooltip
  // alone is invisible on a phone (ADR-0073).
  const stopped = scheduleStoppedReason(task);
  if (stopped) {
    items.push({
      label: tr("Schedule stopped"),
      node: <span data-testid="schedule-stopped">{stopped}</span>,
    });
  }
  // A Blocked run says why in the summary too, for the same reason.
  const blocked = blockedReason(task);
  if (blocked) {
    items.push({
      label: tr("Blocked\u0004reason"),
      node: <span data-testid="blocked-reason">{blocked}</span>,
    });
  }
  // Who stopped a live run, as a row of its own: inside the status chip, a
  // long address ran out of the header on a phone.
  if (stoppedBy) {
    items.push({
      label: tr("Stopped by"),
      node: (
        <span data-testid="stopped-by" className="min-w-0 [overflow-wrap:anywhere]">
          {stopperLabel(stoppedBy)}
        </span>
      ),
    });
  }
  if (task.status === "paused_awaiting_wake") {
    items.push({
      label: tr("Wake"),
      node: <span data-testid="wake-summary">{wakeSummary(task)}</span>,
    });
  }
  return (
    <div className="task-summary" data-testid="task-summary">
      {items.map((it) => (
        <div key={it.label} className="task-summary-item">
          <span className="task-summary-label">{it.label}</span>
          <span className="task-summary-value">{it.node}</span>
        </div>
      ))}
    </div>
  );
}

// stopperLabel names who stopped a run. The server sends a person's username
// as it is, or one of its own words (internal/sched/handlers stopLabel, and
// the runner's fallback): "admin" for the bootstrap administrator key,
// "api-key:<name>" for a scoped API key, "operator" when no one is named.
function stopperLabel(who: string): string {
  if (who === "admin") return tr("Administrator key");
  if (who === "operator") return tr("Operator");
  if (who.startsWith("api-key:")) return tr("API key {0}", [who.slice("api-key:".length)]);
  return who;
}

// wakeSummary is what a sleeping task waits for: the event it was told to
// expect, or its own timer, and the deadline it wakes by either way. Each
// shape is one whole message, so a translation keeps its own word order
// ("timer" was once left in English between two translated halves).
function wakeSummary(task: Task): string {
  const event = task.wake_event_key;
  const by = task.wake_at ? formatTimeFirst(task.wake_at) : "";
  if (event) return by ? tr("event “{0}” · by {1}", [event, by]) : tr("event “{0}”", [event]);
  return by ? tr("timer · by {0}", [by]) : tr("timer");
}

// SessionMetrics — the moc-style strip over the transcript: cumulative token
// and cost figures recorded on the captain's-log session.
function SessionMetrics({ session }: { session: LogSession }) {
  const num = (n: number | undefined) =>
    typeof n === "number" ? n.toLocaleString(getLanguage()) : undefined;
  const toolCalls = (session.messages ?? []).reduce(
    (n, m) => n + (m.tool_calls?.length ?? 0),
    0,
  );
  const span =
    session.created_at && session.updated_at && session.updated_at > session.created_at
      ? formatDuration(session.updated_at - session.created_at)
      : undefined;
  const tiles: Array<{ label: string; value: string | undefined }> = [
    { label: tr("Session"), value: session.title || undefined },
    { label: tr("Duration"), value: span },
    { label: tr("Messages"), value: num(session.messages?.length) },
    { label: tr("Tool calls"), value: toolCalls > 0 ? num(toolCalls) : undefined },
    { label: tr("Prompt tokens"), value: num(session.prompt_tokens) },
    { label: tr("Completion tokens"), value: num(session.completion_tokens) },
    { label: tr("Cached tokens"), value: num(session.cached_tokens) },
    {
      label: tr("Cost"),
      value:
        typeof session.cost === "number" && session.cost > 0
          ? formatCredits(session.cost, 4)
          : undefined,
    },
  ];
  const shown = tiles.filter((t) => t.value !== undefined);
  if (shown.length === 0) return null;
  return (
    <div className="log-metrics" data-testid="log-metrics">
      {shown.map((t) => (
        <div key={t.label} className="log-metric">
          <span className="log-metric-label">{t.label}</span>
          <span className="log-metric-value">{t.value}</span>
        </div>
      ))}
    </div>
  );
}

// RunCorrelation — the ids that join this run to the process log and to its
// trace (#2052): every log line of the run carries run_id=…, and every span of
// it (model calls, tools, sandbox, broker, DB) is in the one trace. Shown only
// when the run recorded them (runs before #2052 did not; trace_id only when
// tracing is on), each with a copy action.
function RunCorrelation({ session }: { session: LogSession }) {
  const ids: Array<{ label: string; value: string }> = [];
  if (session.run_id) ids.push({ label: tr("Run ID"), value: session.run_id });
  if (session.trace_id) ids.push({ label: tr("Trace ID"), value: session.trace_id });
  if (ids.length === 0) return null;
  return (
    <div className="log-correlation" data-testid="log-correlation">
      {ids.map((id) => (
        <CorrelationID key={id.label} label={id.label} value={id.value} />
      ))}
    </div>
  );
}

function CorrelationID({ label, value }: { label: string; value: string }) {
  const [state, setState] = useState<"idle" | "ok" | "err">("idle");
  const resetRef = useRef<number | null>(null);
  useEffect(
    () => () => {
      if (resetRef.current) window.clearTimeout(resetRef.current);
    },
    [],
  );
  const onCopy = async () => {
    setState((await copyText(value)) ? "ok" : "err");
    if (resetRef.current) window.clearTimeout(resetRef.current);
    resetRef.current = window.setTimeout(() => setState("idle"), 1500);
  };
  return (
    <div className="log-correlation-item">
      <span className="log-metric-label">{label}</span>
      <code className="log-correlation-value">{value}</code>
      <button
        type="button"
        className="btn btn-small"
        aria-label={tr("Copy {0}", [label])}
        onClick={() => void onCopy()}
      >
        {state === "idle" ? tr("Copy") : state === "ok" ? tr("Copied") : tr("Copy failed")}
      </button>
    </div>
  );
}

// ── #508 live activity view ──────────────────────────────────────────────────

type ActivityEntry = {
  key: string;
  kind: "message" | "tool";
  callId?: string;
  name?: string;
  text: string;
  result?: string;
  isError?: boolean;
  // The run ended before the call started (the frame's not_run).
  notRun?: boolean;
  pending?: boolean;
  repeats?: number;
};

// A call that was not run is not a failed attempt, so it is never folded.
function sameFailedCall(a: ActivityEntry, b: ActivityEntry) {
  return a.kind === "tool" && b.kind === "tool" && a.isError && b.isError &&
    !a.notRun && !b.notRun &&
    a.name === b.name && a.text === b.text && a.result === b.result;
}

// Keep enough tool output for real debugging without letting a pathological
// result pin an unbounded amount of browser memory. Long entries render behind
// a disclosure below; the old 600-character clamp hid the useful error tail.
const clampText = (s: string, max = 20_000) =>
  s.length > max
    ? s.slice(0, max) + tr("\n… output capped at 20,000 characters")
    : s;

// streamGoneMessage maps a stream failure that will not heal on reconnect to
// the final message shown in place of "reconnecting…"; null means transient.
// A live task can 404 for a moment during the leased → running handoff,
// before the run registers its in-memory stream (and before any log exists),
// so a 404 ends the watch only after this many in a row; 401/403 end it at
// once.
const STREAM_NOT_FOUND_GRACE = 5;

// untilVisible resolves once the tab is visible (at once if it is), or when
// signal aborts.
function untilVisible(signal: AbortSignal): Promise<void> {
  if (typeof document === "undefined" || document.visibilityState !== "hidden") {
    return Promise.resolve();
  }
  return new Promise((resolve) => {
    const done = () => {
      document.removeEventListener("visibilitychange", onChange);
      signal.removeEventListener("abort", done);
      resolve();
    };
    const onChange = () => {
      if (document.visibilityState !== "hidden") done();
    };
    document.addEventListener("visibilitychange", onChange);
    signal.addEventListener("abort", done);
  });
}

function streamGoneMessage(err: unknown): string | null {
  if (!(err instanceof OrchestratorError)) return null;
  if (err.status === 401) return tr("Sign in again to keep watching this run.");
  if (err.status === 403 || err.status === 404) return tr("This run is no longer available.");
  return null;
}

// LiveTaskView attaches to GET /tasks/{id}/stream and renders the run's
// tool-by-tool activity as it happens (#508): each tool call, its result, and
// the assistant's text, chronologically, with an optional Stop control that
// interrupts the governed run at its next checkpoint (with who-stopped-it
// attribution recorded server-side).
function LiveTaskView({
  task,
  liveRun,
  onClose,
  canStop,
  onRunEnded,
}: {
  task: Task;
  liveRun: number;
  onClose: () => void;
  canStop: boolean;
  onRunEnded?: (taskId: string) => void;
}) {
  const [entries, setEntries] = useState<ActivityEntry[]>([]);
  // Which live step cards are open, and each tool entry's 1-based step number.
  const [openEntries, setOpenEntries] = useState<Set<string>>(new Set());
  const toggleEntry = useCallback(
    (key: string) =>
      setOpenEntries((prev) => {
        const next = new Set(prev);
        if (next.has(key)) next.delete(key);
        else next.add(key);
        return next;
      }),
    [],
  );
  const toolSteps = useMemo(() => {
    const steps = new Map<string, number>();
    for (const e of entries) if (e.kind === "tool") steps.set(e.key, steps.size + 1);
    return steps;
  }, [entries]);
  // checklist holds the LATEST task_tracker plan (#518) for the live progress
  // panel; it updates each time the agent revises its plan mid-run.
  const [checklist, setChecklist] = useState<ChecklistState | null>(null);
  const [checklistOpen, setChecklistOpen] = useState(false);
  // The run's state, in the task stream's words: the task's own status until
  // the stream says otherwise (a leased run has not started yet), "running"
  // from the frame that opens the run, then how it ended (succeeded, failed,
  // stopped, sleeping, paused; internal/runner runEndWord). The
  // header chip and the summary's Status row both show it, through the one
  // run-state mapping (runStateTone / runStateLabel).
  const openingStatus = task.status === "leased" ? "leased" : "running";
  const [runStatus, setRunStatus] = useState<string>(openingStatus);
  const [stoppedBy, setStoppedBy] = useState<string | null>(null);
  const [stopping, setStopping] = useState(false);
  const [streamError, setStreamError] = useState<string | null>(null);
  // A new run of the task (liveRun moved on): what the view showed of the old
  // run goes, here in render rather than by remounting, so the dialog stays
  // as it is: focus stays where it was (a remount handed it to the first
  // control, Stop run) and a screen reader does not hear the dialog open
  // again. The stream effect below attaches to the new run.
  const [watchedRun, setWatchedRun] = useState(liveRun);
  if (watchedRun !== liveRun) {
    setWatchedRun(liveRun);
    setEntries([]);
    setOpenEntries(new Set());
    setChecklist(null);
    setChecklistOpen(false);
    setRunStatus(openingStatus);
    setStoppedBy(null);
    setStopping(false);
    setStreamError(null);
  }
  const seq = useRef(0);
  const terminalRef = useRef(false);
  // Escape closes, Tab is trapped, focus returns to the row that opened it —
  // the overlay was aria-modal in name only.
  const overlayRef = useRef<HTMLDivElement | null>(null);
  useDialogA11y(true, overlayRef, onClose, LOG_VIEWER_LAYER);
  const lastEventID = useRef<string | undefined>(undefined);
  // The body scrolls: the task's summary and prompt, then the steps. It
  // follows the newest step while the reader is at its end, and leaves a
  // reader who scrolled up (to the summary, or a prompt they opened) where
  // they are; trackPin is the chat transcript's rule for "at the end".
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const pin = useRef<{ pinned: boolean; anchor: PinAnchor | null }>({
    pinned: true,
    anchor: null,
  });
  const onBodyScroll = () => {
    const body = bodyRef.current;
    if (!body) return;
    pin.current = trackPin(
      pin.current.pinned,
      pin.current.anchor,
      body.scrollTop,
      body.scrollHeight - body.scrollTop - body.clientHeight,
    );
  };
  // Through a ref so a parent re-render does not reattach the stream.
  const onRunEndedRef = useRef(onRunEnded);
  useEffect(() => {
    onRunEndedRef.current = onRunEnded;
  });

  useEffect(() => {
    const ac = new AbortController();
    // A fresh watch, of the task's first run or of the next one (liveRun).
    terminalRef.current = false;
    pin.current = { pinned: true, anchor: null };
    lastEventID.current = undefined;
    // The parent hears of the end once, whichever way the watch ends.
    let endReported = false;
    const reportEnd = () => {
      if (endReported) return;
      endReported = true;
      onRunEndedRef.current?.(task.id);
    };
    const onFrame = (frame: TaskStreamFrame) => {
      setStreamError(null);
      if (frame._event_id) lastEventID.current = frame._event_id;
      if (frame.type === "status") {
        const status = frame.status;
        if (isLive(status)) {
          // The frame that opens the run ("running"): it has started.
          if (!terminalRef.current && status) setRunStatus(status);
        } else if (status) {
          terminalRef.current = true;
          setRunStatus(status);
          if (frame.stopped_by) setStoppedBy(frame.stopped_by);
          reportEnd();
        }
        return;
      }
      if (frame.type === "agent_message" && (frame.content || frame.replace)) {
        const content = frame.content ?? "";
        // Coalesce adjacent text deltas into one readable assistant entry.
        // replace=true is the run's authoritative final text: drop the
        // concatenated pre-audit draft instead of appending.
        setEntries((prev) => {
          if (frame.replace) {
            const kept = prev.filter((e) => e.kind !== "message");
            const entry: ActivityEntry = {
              key: `e${seq.current++}`,
              kind: "message",
              text: clampText(content),
            };
            return [...kept, entry].slice(-1000);
          }
          const last = prev[prev.length - 1];
          if (last?.kind === "message") {
            return [...prev.slice(0, -1), { ...last, text: clampText(last.text + content) }];
          }
          const entry: ActivityEntry = { key: `e${seq.current++}`, kind: "message", text: content };
          return [...prev, entry].slice(-1000);
        });
        return;
      } else if (frame.type === "tool_call") {
        // task_tracker is represented once by the dedicated progress panel.
        if (frame.name === "task_tracker") return;
        const display = unwrapDeferredCall(frame.name, frame.input);
        const entry: ActivityEntry = {
          key: `e${seq.current++}`,
          kind: "tool",
          callId: frame.call_id,
          name: display.name,
          text: clampText(display.input),
          pending: true,
          repeats: 1,
        };
        setEntries((prev) => [...prev, entry].slice(-1000));
        return;
      } else if (frame.type === "tool_result") {
        const parsedChecklist =
          frame.name === "task_tracker"
            ? parseTaskTrackerOutput(frame.output ?? "")
            : null;
        if (parsedChecklist) {
          setChecklist(parsedChecklist);
          return;
        }
        setEntries((prev) => {
          let idx = -1;
          if (frame.call_id) {
            for (let i = prev.length - 1; i >= 0; i -= 1) {
              if (prev[i].kind === "tool" && prev[i].callId === frame.call_id) {
                idx = i;
                break;
              }
            }
          }
          const result = clampText(frame.output ?? "");
          if (idx < 0) {
            const entry: ActivityEntry = {
              key: `e${seq.current++}`,
              kind: "tool",
              callId: frame.call_id,
              name: frame.name || "tool",
              text: "",
              result,
              isError: !!frame.error,
              notRun: isNotRunResult(!!frame.error, frame.not_run, frame.output),
              pending: false,
              repeats: 1,
            };
            return [...prev, entry].slice(-1000);
          }
          const updated = { ...prev[idx], result, isError: !!frame.error, notRun: isNotRunResult(!!frame.error, frame.not_run, frame.output), pending: false };
          const next = [...prev.slice(0, idx), updated, ...prev.slice(idx + 1)];
          const before = next[idx - 1];
          if (idx === next.length - 1 && before && sameFailedCall(before, updated)) {
            return [...next.slice(0, idx - 1), {
              ...before,
              repeats: (before.repeats ?? 1) + 1,
            }].slice(-1000);
          }
          return next.slice(-1000);
        });
      }
    };
    // fetch streams do not reconnect like EventSource. Keep reattaching with
    // Last-Event-ID until a terminal status arrives, so a proxy/mobile network
    // blip does not silently freeze the live Operations Center view.
    const pump = async () => {
      let failures = 0;
      let notFound = 0;
      while (!ac.signal.aborted && !terminalRef.current) {
        try {
          await orchestratorApi.streamTaskActivity(
            task.id,
            onFrame,
            ac.signal,
            lastEventID.current,
          );
          failures = 0;
          notFound = 0;
          if (!terminalRef.current)
            await new Promise((resolve) => window.setTimeout(resolve, 500));
        } catch (err) {
          if (ac.signal.aborted) return;
          // A refusal that retrying cannot change ends the watch with a final
          // message instead of reconnecting forever: the run is gone or not
          // ours (404/403), or the session lapsed (401). Network errors, 5xx,
          // 408 and 429 stay transient and keep the backoff loop, and so does
          // a 404 until STREAM_NOT_FOUND_GRACE in a row (the stream may not be
          // registered yet).
          const is404 = err instanceof OrchestratorError && err.status === 404;
          notFound = is404 ? notFound + 1 : 0;
          const gone = streamGoneMessage(err);
          if (gone && (!is404 || notFound >= STREAM_NOT_FOUND_GRACE)) {
            setStreamError(gone);
            // No run of the task is in flight (the server answers 404 for a
            // retry in backoff or a woken task, not only a missing one): the
            // task as the window opened it reads "running" when it no longer
            // is, so the parent fetches it again. Not after a 401 or 403,
            // which a fetch would meet as well. A row that stays running with
            // no run in flight (a restart, until its lease is recovered)
            // repeats this every few seconds, so it rests while the tab is
            // hidden, as the board's poll does (#2004).
            if (is404) {
              await untilVisible(ac.signal);
              if (!ac.signal.aborted) reportEnd();
            }
            return;
          }
          failures += 1;
          setStreamError(
            tr("{0}; reconnecting…", [errorMessage(err, tr("stream failed"))]),
          );
          await new Promise((resolve) =>
            window.setTimeout(
              resolve,
              Math.min(5000, 500 * 2 ** Math.min(failures, 4)),
            ),
          );
        }
      }
      if (terminalRef.current) setStreamError(null);
    };
    void pump();
    return () => ac.abort();
  }, [task.id, liveRun]);

  // Only the body scrolls, never the dialog or the page: scrollIntoView also
  // moved the dialog (overflow: hidden still scrolls), which hid its header
  // on a short phone screen.
  useEffect(() => {
    const body = bodyRef.current;
    if (body && entries.length > 0 && pin.current.pinned) body.scrollTop = body.scrollHeight;
  }, [entries.length, runStatus]);

  const stop = async () => {
    if (stopping) return;
    setStopping(true);
    try {
      await orchestratorApi.cancelTask(task.id);
      // The terminal "stopped" frame arrives on the stream; nothing else to do.
    } catch (err) {
      setStreamError(errorMessage(err, tr("stop failed")));
      setStopping(false);
    }
  };

  const terminal = !isLive(runStatus);
  return (
    <div
      ref={overlayRef}
      className="modal-overlay is-open"
      role="dialog"
      aria-modal="true"
      aria-label={tr("Live task activity")}
    >
      <div className="modal modal-log live-activity-modal">
        <div className="modal-header">
          {/* The task's prompt is a card in the body, under its summary, not
              this title's tooltip, which a touch screen never shows. */}
          <h3 className="live-activity-title">
            {tr("Live activity")}
            <RunStatusChip state={runStatus} noun="run" className="ml-2" testId="live-run-status" />
          </h3>
          <div style={{ display: "flex", gap: "0.5rem", alignItems: "center" }}>
            {canStop && !terminal ? (
              <button
                type="button"
                className="btn btn-danger"
                data-testid="stop-task-button"
                disabled={stopping}
                onClick={() => void stop()}
              >
                {stopping ? tr("Stopping…") : tr("Stop run")}
              </button>
            ) : null}
            <CloseButton label={tr("Close modal")} onClick={onClose} />
          </div>
        </div>
        {checklist ? (
          <div className="live-progress-panel" data-testid="live-progress-panel">
            <button
              type="button"
              className="live-progress-toggle"
              aria-expanded={checklistOpen}
              onClick={() => setChecklistOpen((open) => !open)}
            >
              <span className="live-progress-copy">
                <span className="live-progress-meta">
        {tCount(
          checklist.summary.done,
          "Progress · 1/{1} done",
          "Progress · {0}/{1} done",
          [checklist.summary.done, checklist.summary.total],
        )}
      </span>
                <span className="live-progress-active">
                  {checklist.activeTask || tr("Plan complete")}
                </span>
              </span>
              <span className="live-progress-chevron" aria-hidden="true">
                {checklistOpen ? "▴" : "▾"}
              </span>
            </button>
            <div className="live-progress-track" aria-hidden="true">
              <span
                style={{
                  width: `${checklist.summary.total ? (checklist.summary.done / checklist.summary.total) * 100 : 0}%`,
                }}
              />
            </div>
            {checklistOpen ? (
              <div className="live-progress-details">
                <Checklist state={checklist} live showSummary={false} />
              </div>
            ) : null}
          </div>
        ) : null}
        {/* The summary and the prompt scroll with the steps, above them: on a
            phone, a long tag, creator or prompt above the body left one step
            in view. The header keeps the run's status. What the stream says
            comes before the prompt, where it is seen. */}
        <div
          ref={bodyRef}
          className="modal-body"
          data-testid="live-activity-body"
          onScroll={onBodyScroll}
        >
          <TaskSummary
            task={task}
            runStatus={runStatus}
            stoppedBy={runStatus === "stopped" ? stoppedBy : null}
          />
          {streamError ? (
            <div className="table-error">
        {rich("Live stream error: {0}", streamError)}
      </div>
          ) : null}
          {entries.length === 0 && !streamError ? (
            terminal ? (
              <div className="table-empty" data-testid="live-no-activity">
                {tr("The run ended with no activity to show.")}
              </div>
            ) : (
              <div className="loading">
                <p>{tr("Waiting for activity…")}</p>
              </div>
            )
          ) : null}
          {task.prompt?.trim() ? (
            <div className="log-task-prompt">
              <PromptCard msg={{ content: task.prompt }} />
            </div>
          ) : null}
          {entries.length === 0 && !streamError ? null : (
            <div className="log-session" aria-live="polite">
              {entries.map((e) => e.kind === "message" ? (
                <div key={e.key} className="live-activity-message" data-testid="live-assistant-message">
                  {e.text}
                </div>
              ) : (
                // The same step card the finished transcript uses, so a live
                // run and its stored log read alike.
                <ToolStepCard
                  key={e.key}
                  testId="live-tool-entry"
                  open={openEntries.has(e.key)}
                  onToggle={toggleEntry}
                  tool={{
                    key: e.key,
                    step: toolSteps.get(e.key) ?? 0,
                    name: e.name ?? "tool",
                    argsRaw: e.text,
                    resultRaw: e.pending ? undefined : (e.result ?? ""),
                    isError: !!e.isError,
                    notRun: e.notRun,
                    // A call still open when the run ended never gets its
                    // result: it shows no state, as in the stored transcript,
                    // rather than "Running…" after the run is over.
                    pending: e.pending && !terminal,
                    repeats: e.repeats,
                  }}
                />
              ))}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

function LogViewerBody({
  task,
  onClose,
  readOnly,
  onResubmitted,
  onEdit,
  onSelectTask,
  onDelete,
}: {
  task: Task;
  onClose: () => void;
  readOnly: boolean;
  onResubmitted?: () => void;
  onEdit?: (task: Task) => void;
  onSelectTask?: (task: Task) => void;
  onDelete?: (task: Task) => void;
}) {
  // Same keyboard contract as LiveTaskView (Escape / Tab trap / focus return).
  const overlayRef = useRef<HTMLDivElement | null>(null);
  useDialogA11y(true, overlayRef, onClose, LOG_VIEWER_LAYER);
  // The shared hook owns the cancelled-ref guard and the lone setState after
  // the await, so this component no longer needs its own one-shot load-flag
  // setState-in-effect disable.
  // Per-attempt history: attemptId null = the latest transcript (logs row);
  // a number = one superseded transcript (run_logs row). Switching refetches
  // through the same cancellable hook, so loading/error handling is shared.
  const [attemptId, setAttemptId] = useState<number | null>(null);
  // The transcript endpoints answer 404 for TWO different conditions with one
  // status and one message, deliberately: the task has never run, or the
  // caller may not read its transcript (log_authz.go hides the denied case
  // behind the same 404 so it cannot leak whether the task exists). The board
  // gates nothing per row, so a user without per-task read rights CAN open
  // this modal — which means the UI must not present either condition as a
  // failure ("Failed to load logs"), and must not try to tell them apart
  // client-side (that would reveal the denied case the server hides). A 404
  // therefore resolves to null — the empty state, worded to be true in both
  // cases — and every other status still throws and renders the real error.
  const absent404 = useCallback(
    <T,>(p: Promise<T>): Promise<T | null> =>
      p.catch((e: unknown) => {
        if (e instanceof OrchestratorError && e.status === 404) return null;
        throw e;
      }),
    [],
  );
  const {
    data: session,
    loading,
    error,
  } = useCancellableFetch(
    useCallback(
      (signal: AbortSignal) =>
        absent404(
          attemptId === null
            ? orchestratorApi.taskLogs(task.id, signal)
            : orchestratorApi.taskLogHistoryEntry(task.id, attemptId, signal),
        ),
      [absent404, task.id, attemptId],
    ),
    [task.id, attemptId],
  );
  // The superseded-attempts list is metadata-only and cheap; most tasks have
  // none, in which case the picker never renders. Same 404 contract as the
  // transcript itself: never-run and not-readable are one response.
  const { data: attemptHistory } = useCancellableFetch(
    useCallback(
      (signal: AbortSignal) => absent404(orchestratorApi.taskLogHistory(task.id, signal)),
      [absent404, task.id],
    ),
    [task.id],
  );
  const attempts = attemptHistory?.entries ?? [];
  const { showToast } = useToast();
  const [resubmitting, setResubmitting] = useState(false);
  const messages = useMemo(() => session?.messages ?? [], [session]);

  // hasRun distinguishes the two shapes of the same action: a finished task is
  // RESUBMITTED, a not-yet-run one is kicked off NOW. Both post the same
  // one-off copy and leave the source (and its schedule) untouched; only the
  // wording differs, because "Resubmit" on a job that has never run reads as
  // though something went wrong.
  const hasRun = isTerminal(task.status);
  const actionLabel = hasRun ? tr("Resubmit") : tr("Run now");

  const resubmit = async () => {
    if (resubmitting) return;
    setResubmitting(true);
    try {
      const created = await orchestratorApi.rerunTask(task.id);
      showToast(
        hasRun
          ? tr("Resubmitted as task {0}… — running now", [created.id.slice(0, 8)])
          : tr("Started run {0}… — the task keeps its schedule", [created.id.slice(0, 8)]),
        "success",
      );
      onResubmitted?.();
    } catch (err) {
      showToast(
        hasRun
          ? tr("Resubmit failed: {0}", [errorMessage(err, tr("unknown error"))])
          : tr("Run now failed: {0}", [errorMessage(err, tr("unknown error"))]),
        "error",
      );
    } finally {
      setResubmitting(false);
    }
  };

  // Download the stored session (plus the task row for context) as JSON — the
  // full fidelity record, not the filtered view.
  const download = () => {
    const payload = { task, session };
    const blob = new Blob([JSON.stringify(payload, null, 2)], {
      type: "application/json",
    });
    saveBlob(blob, `fleet-task-${task.id.slice(0, 8)}-logs.json`);
  };

  const canResubmit = !readOnly && isRunnable(task.status);
  const [historyOpen, setHistoryOpen] = useState(false);
  const [wakeNote, setWakeNote] = useState("");
  const [waking, setWaking] = useState(false);
  const canFireWake =
    !readOnly &&
    task.status === "paused_awaiting_wake" &&
    Boolean(task.wake_event_key);

  const fireWake = async () => {
    if (waking || !task.wake_event_key) return;
    setWaking(true);
    try {
      await orchestratorApi.wakeTask(task.id, task.wake_event_key, wakeNote.trim());
      showToast(tr("Fired “{0}” — task is pending again", [task.wake_event_key]), "success");
      onResubmitted?.();
    } catch (err) {
      showToast(
        tr("Fire event failed: {0}", [errorMessage(err, tr("unknown error"))]),
        "error",
      );
    } finally {
      setWaking(false);
    }
  };

  // "Discuss this run" (docs/DISCUSS-RUN.md): the BFF fetches this run's
  // transcript, creates a chat conversation seeded with a digest, and we
  // navigate there. Full page navigation (not router.push) because /chat is
  // a separate app shell.
  const [discussing, setDiscussing] = useState(false);
  const discuss = async () => {
    if (discussing) return;
    setDiscussing(true);
    try {
      const res = await fetch(
        `/api/orchestrator/tasks/${encodeURIComponent(task.id)}/discuss`,
        { method: "POST" },
      );
      if (!res.ok) {
        const body = (await res.json().catch(() => null)) as { error?: string } | null;
        throw new Error(body?.error ?? tr("HTTP {0}", [res.status]));
      }
      const { conversation_id } = (await res.json()) as { conversation_id: string | null };
      if (!conversation_id) throw new Error(tr("no conversation id returned"));
      window.location.href = `/chat?c=${encodeURIComponent(conversation_id)}`;
    } catch (err) {
      showToast(
        tr("Discuss failed: {0}", [errorMessage(err, tr("unknown error"))]),
        "error",
      );
      setDiscussing(false);
    }
  };

  return (
    <div
      ref={overlayRef}
      className="modal-overlay is-open"
      role="dialog"
      aria-modal="true"
      aria-label={tr("Task Logs")}
    >
      <div className="modal modal-log">
        <div className="modal-header">
          {/* Lead with the operator's own title when the job has one, all of
              it, as it was saved (the server keeps it to 120 characters,
              maxTaskTitleChars): it wraps rather than being cut short. A
              name drawn from the prompt is cut at 120, and the prompt is the
              body's first card (on a touch screen this tooltip never shows). */}
          <h3 className="modal-log-title" title={task.prompt ?? ""}>
        {rich("Task: {0}", task.title?.trim() || taskRunLabel(task, 120))}
      </h3>
          <CloseButton label={tr("Close modal")} onClick={onClose} />
        </div>
        <TaskSummary task={task} />
        {task.expected_duration_minutes ? <SLADetail task={task} /> : null}
        <div className="modal-body" data-testid="log-modal-body">
          <div className="task-detail-bar" data-testid="task-detail-bar">
            <span className="task-detail-status">
              {tr("Status:")}{" "}<TaskStatusBadge task={task} />
            </span>
            <span className="task-detail-actions">
              {attempts.length > 0 ? (
                <select
                  className="btn btn-secondary"
                  data-testid="attempt-picker"
                  aria-label={tr("Transcript attempt")}
                  value={attemptId ?? "latest"}
                  onChange={(e) =>
                    setAttemptId(
                      e.target.value === "latest" ? null : Number(e.target.value),
                    )
                  }
                >
                  <option value="latest">{tr("Latest transcript")}</option>
                  {attempts.map((a) => (
                    <option key={a.id} value={a.id}>
                      {tr("Superseded {0}", [formatTimeFirst(a.superseded_at)])}
                    </option>
                  ))}
                </select>
              ) : null}
              {onEdit && isRunnable(task.status) ? (
                <button
                  type="button"
                  className="btn btn-secondary"
                  data-testid="edit-task-button"
                  onClick={() => onEdit(task)}
                >
                  {tr("Edit")}
                </button>
              ) : null}
              {canResubmit ? (
                <button
                  type="button"
                  className="btn btn-secondary"
                  data-testid="resubmit-task-button"
                  disabled={resubmitting}
                  onClick={() => void resubmit()}
                >
                  {resubmitting ? (hasRun ? tr("Resubmitting…") : tr("Starting…")) : actionLabel}
                </button>
              ) : null}
              {/* Deleting is the only way to free a task's NAME: cancelling
                  keeps the row, and the name carries a unique index, so a
                  broken job blocked its own replacement. This modal is where
                  someone lands when a job has gone wrong, so it is where the
                  way out belongs. */}
              {onDelete ? (
                <button
                  type="button"
                  className="btn btn-danger"
                  data-testid="delete-task-button"
                  title={tr("Permanently delete this task and its run history")}
                  onClick={() => onDelete(task)}
                >
                  {tr("Delete")}
                </button>
              ) : null}
              {canFireWake ? (
                <span className="wake-fire" data-testid="wake-fire">
                  <input
                    type="text"
                    aria-label={tr("Wake note")}
                    placeholder={tr("optional note")}
                    value={wakeNote}
                    onChange={(e) => setWakeNote(e.target.value)}
                  />
                  <button
                    type="button"
                    className="btn btn-primary"
                    data-testid="fire-event-button"
                    disabled={waking}
                    onClick={() => void fireWake()}
                  >
                    {waking ? tr("Firing…") : tr("Fire “{0}”", [task.wake_event_key])}
                  </button>
                </span>
              ) : null}
              <button
                type="button"
                className="btn btn-secondary"
                data-testid="history-button"
                aria-expanded={historyOpen}
                onClick={() => setHistoryOpen((v) => !v)}
              >
                {tr("History")}
              </button>
              {session && session.messages && session.messages.length > 0 ? (
                <button
                  type="button"
                  className="btn btn-secondary"
                  data-testid="discuss-run-button"
                  disabled={discussing}
                  onClick={() => void discuss()}
                >
                  {discussing ? tr("Opening chat…") : tr("Discuss in chat")}
                </button>
              ) : null}
              <button
                type="button"
                className="btn btn-secondary"
                data-testid="download-logs-button"
                disabled={!session}
                onClick={download}
              >
                {tr("Download logs")}
              </button>
            </span>
          </div>
          {historyOpen ? (
            <TaskRunHistory task={task} onSelectTask={onSelectTask} />
          ) : null}
          {session ? <SessionMetrics session={session} /> : null}
          {session ? <RunCorrelation session={session} /> : null}
          <TaskRunIfBanner task={task} />
          {loading ? (
            <div className="loading">
              <p>{tr("Loading logs...")}</p>
            </div>
          ) : error ? (
            <div className="table-error">
        {rich("Failed to load logs: {0}", error)}
      </div>
          ) : !session || !session.messages || session.messages.length === 0 ? (
            // Worded to be true for BOTH conditions the server's one-status
            // 404 covers (see absent404 above): a task that has never run, and
            // one whose transcript this principal may not read. Do not split
            // the cases or name a cause here — distinguishing them client-side
            // would leak the denied case the server deliberately hides. The
            // task's own prompt follows either way (it is the task's, which
            // the board already shows), so a task that has not run says what
            // it will do without the title's tooltip.
            <>
              <div className="table-empty">{tr("No transcript available for this task.")}</div>
              {task.prompt?.trim() ? (
                <div className="log-task-prompt">
                  <PromptCard msg={{ content: task.prompt }} />
                </div>
              ) : null}
            </>
          ) : (
            <TranscriptTimeline
              key={attemptId ?? "latest"}
              messages={messages}
              taskId={task.id}
            />
          )}
        </div>
      </div>
    </div>
  );
}

// TaskRunHistory lists the other runs of this task. Each recurring firing is a
// fresh row with name blanked and no source_task_id (see
// storage.scheduleNextRecurrence); the server stamps previous_occurrence_id
// for context-carry, but that is a single back-pointer, not a queryable
// chain, so runs are grouped the same way the SLA report buckets them: exact
// prompt equality. The server-side q= search narrows by prompt substring; the exact
// match is enforced client-side (ILIKE wildcards in a prompt can over-match,
// never under-match).
function TaskRunHistory({
  task,
  onSelectTask,
}: {
  task: Task;
  onSelectTask?: (task: Task) => void;
}) {
  const prompt = (task.prompt ?? "").trim();
  const {
    data,
    loading,
    error,
  } = useCancellableFetch(
    useCallback((signal: AbortSignal) => {
      const p = new URLSearchParams();
      // The first 120 chars keep the query URL sane for very long prompts;
      // the exact-equality filter below does the real matching.
      p.set("q", prompt.slice(0, 120));
      p.set("limit", "50");
      // orchestratorApi.tasks prepends the "?" itself.
      return orchestratorApi.tasks(p.toString(), signal);
    }, [prompt]),
    [prompt],
  );

  const runs = (data?.data ?? [])
    .filter((t) => (t.prompt ?? "").trim() === prompt)
    .sort(
      (a, b) =>
        new Date(b.created_at ?? 0).getTime() - new Date(a.created_at ?? 0).getTime(),
    );

  return (
    <div className="task-history" data-testid="task-history">
      <div className="task-history-title">
        {tr("Run history")}{" "}<span className="task-history-hint">{tr("(same task prompt)")}</span>
      </div>
      {loading ? (
        <div className="loading">
          <p>{tr("Loading history…")}</p>
        </div>
      ) : error ? (
        <div className="table-error">
        {rich("Failed to load history: {0}", error)}
      </div>
      ) : runs.length <= 1 ? (
        <div className="task-history-empty">{tr("No other runs of this task yet.")}</div>
      ) : (
        <ul className="task-history-list">
          {runs.map((run) => {
            const current = run.id === task.id;
            return (
              <li key={run.id}>
                <button
                  type="button"
                  className={`task-history-row${current ? " task-history-row--current" : ""}`}
                  data-testid="task-history-row"
                  disabled={current || !onSelectTask}
                  onClick={() => onSelectTask?.(run)}
                >
                  <span className="task-history-time">
                    {formatTimeFirst(run.created_at)}
                  </span>
                  <TaskStatusBadge task={run} />
                  <TaskSlaBadge task={run} />
                  <code className="task-history-id">{run.id.slice(0, 8)}</code>
                  {current ? (
                    <span className="task-history-current">{tr("viewing")}</span>
                  ) : (
                    <span className="task-history-open">{tr("view →")}</span>
                  )}
                </button>
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}

// SLADetail renders the task's actual vs. expected duration as a labeled
// progress bar (#274). Shown in the log modal header only when the task has an
// expected_duration_minutes. A breach (actual > expected * fail multiplier, or
// the latched sla_breached flag) turns the bar red; a warn crossing (actual >
// expected * warn multiplier) turns it amber; otherwise it stays green. The bar
// caps at 200% so a 10x overrun doesn't overflow the modal.
function SLADetail({ task }: { task: Task }) {
  const expected = task.expected_duration_minutes ?? 0;
  const actualSecs = task.actual_duration_seconds ?? 0;
  const actualMin = actualSecs / 60;
  const warnMul = task.sla_warn_multiplier || 1.5;
  const failMul = task.sla_fail_multiplier || 2.0;
  const warnMin = expected * warnMul;
  const failMin = expected * failMul;

  let tone = "ok";
  if (task.sla_breached || (expected > 0 && actualMin >= failMin))
    tone = "fail";
  else if (expected > 0 && actualMin >= warnMin) tone = "warn";

  // Bar width: 100% == actual === expected. Cap at 200% so a runaway task
  // doesn't blow out the modal layout; the numeric label still shows the truth.
  const pct = expected > 0 ? Math.min((actualMin / expected) * 100, 200) : 0;
  const label =
    actualSecs > 0
      ? tCount(expected, "{0}m / 1m expected", "{0}m / {1}m expected", [formatFixed(actualMin, 1), expected])
      : tCount(expected, "1m expected (not yet complete)", "{0}m expected (not yet complete)");

  return (
    <div className="sla-detail" data-testid="sla-detail" data-sla-tone={tone}>
      <div className="sla-detail-label">
        <span>{tr("SLA")}</span>
        <span>{label}</span>
      </div>
      <div
        className="sla-progress"
        role="progressbar"
        aria-valuenow={Math.round(pct)}
        aria-valuemin={0}
        aria-valuemax={200}
        aria-label={tr("Actual vs expected duration")}
      >
        <div
          className={`sla-progress-bar sla-progress-${tone}`}
          style={{ width: `${pct}%` }}
        />
        <div
          className="sla-progress-mark sla-progress-mark-warn"
          style={{ left: `${Math.min(warnMul * 100, 200)}%` }}
          title={tr("warn @ {0}×", [warnMul])}
        />
        <div
          className="sla-progress-mark sla-progress-mark-fail"
          style={{ left: `${Math.min(failMul * 100, 200)}%` }}
          title={tr("fail @ {0}×", [failMul])}
        />
      </div>
    </div>
  );
}

// TaskRunIfBanner renders the optional pre-run shell gate (#269) as a read-only
// code block + a collapsible skip badge. Shown at the top of the log modal so
// an operator sees the gate that gates this task and its recent skip history at
// a glance. Without a run_if it says why the last run did not start, when one
// was skipped (a budget at its limit, docs/BUDGETS.md), and is otherwise
// nothing.
function TaskRunIfBanner({ task }: { task: Task }) {
  const [expanded, setExpanded] = useState(false);
  if (!task.run_if) {
    if (!task.last_skip_reason) return null;
    return (
      <div className="task-run-if-banner" data-testid="task-skip-banner">
        <div>
          {rich("Last skip: {0}", task.last_skip_at ? new Date(task.last_skip_at).toLocaleString(getLanguage()) : "—")}
        </div>
        <div>{rich("Reason: {0}", localizeError(task.last_skip_reason))}</div>
      </div>
    );
  }
  const exitCode = task.run_if.exit_code_is ?? 0;
  const timeout = task.run_if.timeout_seconds ?? 30;
  const onError = task.run_if.on_error ?? "run";
  const skipped = (task.skip_count ?? 0) > 0;
  return (
    <div className="task-run-if-banner" data-testid="task-run-if-banner">
      <div className="task-run-if-banner__header">
        <span className="task-run-if-banner__title">{tr("Pre-run gate")}</span>
        <code className="task-run-if-banner__command">
          {task.run_if.command}
        </code>
        <span className="task-run-if-banner__meta">
          {tr("Exit code: {0} · Timeout: {1}s · On error: {2}", [exitCode, timeout, onError === "skip" ? tr("Skip") : tr("Run")])}
        </span>
        {skipped ? (
          <button
            type="button"
            className="task-run-if-banner__skip-toggle"
            aria-expanded={expanded}
            aria-controls="task-run-if-skip-detail"
            onClick={() => setExpanded((v) => !v)}
          >
        {rich("Skipped {0}×{1}", task.skip_count, expanded ? " ▾" : " ▸")}
      </button>
        ) : null}
      </div>
      {skipped && expanded ? (
        <div
          id="task-run-if-skip-detail"
          className="task-run-if-banner__skip-detail"
        >
          <div>
        {rich("Last skip: {0}", task.last_skip_at
              ? new Date(task.last_skip_at).toLocaleString(getLanguage())
              : "—")}
      </div>
          <div>
        {rich("Reason: {0}", task.last_skip_reason ? localizeError(task.last_skip_reason) : "—")}
      </div>
        </div>
      ) : null}
    </div>
  );
}

export default LogViewer;
