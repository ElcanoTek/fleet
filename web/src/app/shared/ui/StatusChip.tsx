import type { ComponentProps, HTMLAttributes, ReactNode } from "react";
import { t } from "@/app/lib/i18n";
import { Badge } from "@/components/ui/badge";
import { cn } from "@/lib/utils";

// The things a lifecycle state is shown for. Spanish and Portuguese make a
// state agree with its thing ("tarea programada", "ejecución detenida",
// "patrulla activa"), so each has its own words, its noun named after
// lib/i18n's "\u0004" context mark. One map for all three once showed a
// patrol as "ACTIVO" (QA #2102).
export type StateNoun = "task" | "run" | "patrol";
const STATE_LABELS = {
  // A task's status (internal/sched/models TaskStatus), the board's
  // "blocked" outcome chip, and "unknown" for a task with no status.
  task: {
    pending: t("pending"), scheduled: t("scheduled\u0004task"), leased: t("leased\u0004task"),
    running: t("running"), success: t("success"), error: t("error"),
    cancelled: t("cancelled\u0004task"), dead_lettered: t("dead_lettered\u0004task"),
    paused_awaiting_wake: t("paused_awaiting_wake"), paused_awaiting_input: t("paused_awaiting_input"),
    blocked: t("blocked\u0004task"), unknown: t("unknown\u0004task"),
  },
  // A run as the live task stream names it: "leased" before it starts,
  // "running", then how it ended (internal/runner runEndWord: succeeded,
  // failed, stopped, sleeping for a run that put itself to sleep, paused).
  run: {
    leased: t("leased\u0004run"), running: t("running"), succeeded: t("succeeded\u0004run"),
    failed: t("failed\u0004run"), stopped: t("stopped\u0004run"), sleeping: t("sleeping"), paused: t("paused"),
  },
  // A patrol's status (sched.chat_schedules).
  patrol: {
    active: t("active\u0004patrol"), paused: t("paused"),
    completed: t("completed\u0004patrol"), cancelled: t("cancelled\u0004patrol"),
  },
} satisfies Record<StateNoun, Readonly<Record<string, string>>>;

/** Display a known lifecycle state of a task, a run or a patrol in words
 * that agree with it, without changing IDs or custom labels. */
export function runStateLabel(state: string, noun: StateNoun): string {
  const labels: Readonly<Record<string, string>> = STATE_LABELS[noun];
  return Object.hasOwn(labels, state) ? labels[state] : state;
}

// StatusChip — the one pill/badge recipe for small status-tinted labels
// ("Connected", "Bundled", "Third-party", health pills, task run states, SLA
// and log badges, …), backed by Flag's @flag/badge primitive while preserving
// Fleet's general card-safe -strong/-soft tints and run-blocked lifecycle state.
export type GeneralTone = "success" | "warning" | "danger" | "neutral" | "accent";
export type RunTone =
  | "run-pending"
  | "run-scheduled"
  | "run-assigned"
  | "run-leased"
  | "run-running"
  | "run-proposed"
  | "run-success"
  | "run-warning"
  | "run-error"
  | "run-blocked"
  | "run-cancelled";
export type StatusTone = GeneralTone | RunTone;

type BadgeVariant = NonNullable<ComponentProps<typeof Badge>["variant"]>;

const BADGE_VARIANT_BY_TONE: Partial<Record<StatusTone, BadgeVariant>> = {
  "run-pending": "pending",
  "run-scheduled": "scheduled",
  "run-assigned": "assigned",
  "run-leased": "leased",
  "run-running": "running",
  "run-proposed": "analyzing",
  "run-success": "success",
  "run-warning": "warning",
  "run-error": "error",
  "run-cancelled": "cancelled",
};

// Spelled out, not built from a template string, so Tailwind's source scan
// sees every arbitrary class literally.
const TONE_CLASS: Record<StatusTone, string> = {
  success:
    "border-[var(--color-success-strong)] bg-[color-mix(in_srgb,var(--color-success-strong)_15%,transparent)] text-[var(--color-success-soft)]",
  warning:
    "border-[var(--color-warning-strong)] bg-[color-mix(in_srgb,var(--color-warning-strong)_15%,transparent)] text-[var(--color-warning-soft)]",
  danger:
    "border-[var(--color-danger-strong)] bg-[color-mix(in_srgb,var(--color-danger-strong)_15%,transparent)] text-[var(--color-danger-soft)]",
  neutral:
    "border-[var(--color-border-strong)] bg-[var(--color-overlay-soft)] text-[var(--color-text-secondary)]",
  accent:
    "border-[color-mix(in_srgb,var(--color-accent)_50%,transparent)] bg-[color-mix(in_srgb,var(--color-accent)_12%,transparent)] text-[var(--color-accent)]",
  "run-pending":
    "border-[var(--color-status-pending-border)] bg-[var(--color-status-pending-bg)] text-[var(--color-status-pending-fg)]",
  "run-scheduled":
    "border-[var(--color-status-scheduled-border)] bg-[var(--color-status-scheduled-bg)] text-[var(--color-status-scheduled-fg)]",
  "run-assigned":
    "border-[var(--color-status-assigned-border)] bg-[var(--color-status-assigned-bg)] text-[var(--color-status-assigned-fg)]",
  "run-leased":
    "border-[var(--color-status-leased-border)] bg-[var(--color-status-leased-bg)] text-[var(--color-status-leased-fg)]",
  "run-running":
    "border-[var(--color-status-running-border)] bg-[var(--color-status-running-bg)] text-[var(--color-status-running-fg)]",
  "run-proposed":
    "border-[var(--color-status-proposed-border)] bg-[var(--color-status-proposed-bg)] text-[var(--color-status-proposed-fg)]",
  "run-success":
    "border-[var(--color-status-success-border)] bg-[var(--color-status-success-bg)] text-[var(--color-status-success-fg)]",
  "run-warning":
    "border-[var(--color-status-warning-border)] bg-[var(--color-status-warning-bg)] text-[var(--color-status-warning-fg)]",
  "run-error":
    "border-[var(--color-status-error-border)] bg-[var(--color-status-error-bg)] text-[var(--color-status-error-fg)]",
  "run-blocked":
    "border-[var(--color-status-blocked-border)] bg-[var(--color-status-blocked-bg)] text-[var(--color-status-blocked-fg)]",
  "run-cancelled":
    "border-[var(--color-status-cancelled-border)] bg-[var(--color-status-cancelled-bg)] text-[var(--color-status-cancelled-fg)]",
};

// statusToneClass exposes just the color trio for the rare surface that needs
// the tone on different base markup (e.g. a non-pill badge).
export function statusToneClass(tone: StatusTone): string {
  return TONE_CLASS[tone];
}

// runStateTone maps a task/run lifecycle value to its color family — the
// mapping the old `.status-<state>` CSS rules encoded.
export function runStateTone(state: string): RunTone {
  switch (state) {
    case "success":
    case "succeeded":
    case "active":
    case "idle":
      return "run-success";
    case "error":
    case "failed":
      return "run-error";
    case "running":
      return "run-running";
    case "proposed":
      return "run-proposed";
    case "scheduled":
      return "run-scheduled";
    case "assigned":
      return "run-assigned";
    // A sleeping self-wake task is calm, not a warning: it re-queues itself
    // (docs/SELF-WAKE.md), unlike paused_awaiting_input which needs a human.
    // "sleeping" and "paused" are the live task stream's words for those two
    // ends of a run (internal/runner runEndWord), so the live view's
    // chip reads in the same colour as the task's badge.
    case "leased":
    case "paused_awaiting_wake":
    case "sleeping":
      return "run-leased";
    case "dead_lettered":
    case "paused_awaiting_input":
    case "paused":
      return "run-warning";
    // A success whose completion clause recorded a blocked outcome: it did its
    // job and decided not to publish, which must not read as the same green.
    case "blocked":
      return "run-blocked";
    case "cancelled":
    case "stopped":
      return "run-cancelled";
    default:
      return "run-pending";
  }
}

export function StatusChip({
  tone,
  caps = false,
  children,
  className,
  title,
  testId,
  ...rest
}: {
  tone: StatusTone;
  /** Uppercase + tracked, for run/lifecycle states (system values scanned
   *  down a table column). Descriptive badges keep normal case. */
  caps?: boolean;
  children: ReactNode;
  className?: string;
  title?: string;
  testId?: string;
} & Omit<HTMLAttributes<HTMLSpanElement>, "className" | "children" | "title">) {
  const mappedVariant = BADGE_VARIANT_BY_TONE[tone];
  return (
    <Badge
      {...rest}
      variant={mappedVariant ?? "outline"}
      title={title}
      data-testid={testId}
      className={cn(
        "px-2 py-0.5 text-[0.6875rem]",
        caps && "font-semibold uppercase tracking-[0.06em]",
        !mappedVariant && TONE_CLASS[tone],
        className,
      )}
    >
      {children}
    </Badge>
  );
}

// RunStatusChip is a lifecycle state on the shared chip. The `status-badge
// status-<state>` classes stay as the stable hooks tests and e2e selectors use.
// `noun` is what the state belongs to: a task's badge, or a run's live chip.
export function RunStatusChip({
  state,
  noun,
  children,
  title,
  testId,
  className,
}: {
  state: string;
  noun: StateNoun;
  children?: ReactNode;
  title?: string;
  testId?: string;
  className?: string;
}) {
  return (
    <StatusChip
      tone={runStateTone(state)}
      caps
      title={title}
      testId={testId}
      className={`status-badge status-${state}${className ? ` ${className}` : ""}`}
    >
      {children == null || children === state ? runStateLabel(state, noun) : children}
    </StatusChip>
  );
}
