import { createContext } from "react";
import { t as tr, tCount } from "@/app/lib/i18n";
import { formatTimeLeft } from "@/app/shared/lib/timeLeft";
import type { ApprovalCardData, ApprovalCardItem, ChatSchedule } from "./history";
import { formatScheduleCadence } from "./PatrolBanner";

// The chat_patrol approval card in plain words (QA #2102). The assistant's
// chat_patrol create and update always wait on a card, and that card was the
// generic one: "Run "Chat patrol"?" over the call's raw arguments, so a
// person had to read `cron: 0 9 * * *` to know when their patrol would run.
// The server now sends what the call sets up or changes, read the way it will
// run (summary.patrol, approval_summary.go summarizeChatPatrolInput), and this
// module turns it into the readable card the describer cards use: a title
// that says what happens, the patrol or timer by name, its schedule in words
// with its time zone, its run limit, and its instructions. The call's own
// arguments stay under Details.

/**
 * The open chat's schedules, so a card that changes one can name it and show
 * what it was. Empty anywhere else; the card then says what it changes
 * without naming the patrol.
 */
export const ChatSchedulesContext = createContext<readonly ChatSchedule[]>([]);

/** summary.patrol of a chat_patrol card. */
export type ChatPatrolSummary = {
  action: "create" | "update";
  kind?: "patrol" | "timer";
  schedule_id?: string;
  title?: string;
  prompt?: string;
  cron?: string;
  timezone?: string;
  duration_seconds?: number;
  max_runs?: number;
  allow_multiple?: boolean;
  full_history?: boolean;
  /** The sha256 of the call's whole name and instructions: the card shows long ones cut. */
  title_sha256?: string;
  prompt_sha256?: string;
};

const SHA256_HEX = /^[0-9a-f]{64}$/;

/** parseChatPatrolSummary accepts the server's shape and nothing else (the card then stays the generic one). */
export function parseChatPatrolSummary(v: unknown): ChatPatrolSummary | null {
  if (!v || typeof v !== "object" || Array.isArray(v)) return null;
  const r = v as Record<string, unknown>;
  if (r.action !== "create" && r.action !== "update") return null;
  const str = (k: string): string | undefined => {
    const s = r[k];
    return typeof s === "string" && s.trim() ? s.trim() : undefined;
  };
  const num = (k: string): number | undefined => {
    const n = r[k];
    return typeof n === "number" && Number.isFinite(n) ? n : undefined;
  };
  const kind = r.kind === "patrol" || r.kind === "timer" ? r.kind : undefined;
  if (r.action === "create" && !kind) return null;
  const out: ChatPatrolSummary = { action: r.action };
  if (kind) out.kind = kind;
  for (const k of ["schedule_id", "title", "prompt", "cron", "timezone"] as const) {
    const s = str(k);
    if (s !== undefined) out[k] = s;
  }
  for (const k of ["duration_seconds", "max_runs"] as const) {
    const n = num(k);
    if (n !== undefined) out[k] = n;
  }
  if (r.allow_multiple === true) out.allow_multiple = true;
  if (typeof r.full_history === "boolean") out.full_history = r.full_history;
  for (const k of ["title_sha256", "prompt_sha256"] as const) {
    const s = r[k];
    if (typeof s === "string" && SHA256_HEX.test(s)) out[k] = s;
  }
  return out;
}

/**
 * Whether a value a call sets is the one the schedule has. The card shows a
 * long name or long instructions cut (approval_summary.go), and a cut copy
 * never equals the whole text: same instructions longer than the cut read as
 * "New instructions". So the server sends the sha256 of the call's whole
 * value with the card, and of the schedule's own with the schedules, and
 * those decide. Without both (a payload from before them), the text does, as
 * it did.
 */
function sameValue(after: string, afterSha: string | undefined, before: string, beforeSha: string | undefined): boolean {
  if (afterSha && beforeSha) return afterSha === beforeSha;
  return after === before;
}

/** A schedule's cadence in the Patrol bar's words, without its zone (the card names the zone on its own row). */
function cadenceWords(s: Pick<ChatSchedule, "kind" | "cron" | "cron_expr" | "duration_seconds">): string {
  return formatScheduleCadence({
    id: "",
    conversation_id: "",
    title: "",
    prompt: "",
    status: "active",
    next_run_at: 0,
    run_count: 0,
    kind: s.kind,
    cron: s.cron ?? s.cron_expr,
    duration_seconds: s.duration_seconds,
  });
}

function timerWords(seconds: number): string {
  return tr("{0} after you approve", [formatTimeLeft(seconds)]);
}

function runLimitWords(n: number): string {
  if (n <= 0) return tr("None: it runs until you stop it");
  return tCount(n, "Stops after 1 run", "Stops after {0} runs");
}

function historyWords(full: boolean): string {
  return full ? tr("Reread in full on every run") : tr("Shortened after an idle hour");
}

/** Live: armed or paused. */
const isLive = (s: ChatSchedule) => s.status === "active" || s.status === "paused";

/** The schedule an update changes: the one it names, else the chat's only one (as the server picks it). */
function updateTarget(p: ChatPatrolSummary, schedules: readonly ChatSchedule[]): ChatSchedule | undefined {
  const live = schedules.filter(isLive);
  if (p.schedule_id) return live.find((s) => s.id === p.schedule_id);
  return live.length === 1 ? live[0] : undefined;
}

/**
 * The patrol a create changes in place instead of adding one, picked as
 * CreateChatSchedule picks it: without allow_multiple, a new recurring patrol
 * replaces the name, instructions, cadence, zone and run limit of the
 * person's newest live recurring patrol in the chat (created_at, then id,
 * newest first) and resumes it. `schedules` is the same set the store looks
 * in: the page reads only the person's own schedules (ListChatSchedules), and
 * a pending card is shown only to the person whose call it is
 * (ListPendingApprovals).
 */
function replacedPatrol(p: ChatPatrolSummary, schedules: readonly ChatSchedule[]): ChatSchedule | undefined {
  if (p.kind !== "patrol" || p.allow_multiple) return undefined;
  let newest: ChatSchedule | undefined;
  for (const s of schedules) {
    if (s.kind === "timer" || !isLive(s)) continue;
    if (
      !newest ||
      (s.created_at ?? 0) > (newest.created_at ?? 0) ||
      ((s.created_at ?? 0) === (newest.created_at ?? 0) && s.id > newest.id)
    ) {
      newest = s;
    }
  }
  return newest;
}

// The name CreateChatSchedule gives a patrol created without one.
const DEFAULT_PATROL_NAME = "Chat Patrol";

export type ChatPatrolCardView = {
  card: ApprovalCardData;
  /** The instructions each run is given, shown as a block of their own. */
  instructions?: { label: string; text: string };
};

type Changes = NonNullable<ApprovalCardItem["changes"]>;

function changeList() {
  const changes: Changes = [];
  // same: whether the value stays as it is (sameValue), when known.
  const change = (label: string, after: string, before?: string, same?: boolean) => {
    if (before !== undefined && (same ?? before === after)) return;
    changes.push(before !== undefined ? { label, before, after } : { label, after });
  };
  return { changes, change };
}

/**
 * chatPatrolCard builds the readable card. `schedules` is the person's
 * schedules in the chat while the card waits for a decision; pass null once
 * it is settled, when they already show the change (a "before" would read as
 * the new value) and whether a create changed a patrol in place is no longer
 * known.
 */
export function chatPatrolCard(p: ChatPatrolSummary, schedules: readonly ChatSchedule[] | null): ChatPatrolCardView {
  if (p.action === "create") {
    const replaced = schedules ? replacedPatrol(p, schedules) : undefined;
    if (replaced) return replaceCard(p, replaced);
    const timer = p.kind === "timer";
    const settings: NonNullable<ApprovalCardItem["settings"]> = [];
    if (timer) {
      settings.push({ label: tr("Runs once"), value: timerWords(p.duration_seconds ?? 0) });
    } else {
      settings.push({ label: tr("Repeats"), value: cadenceWords({ kind: "patrol", cron: p.cron }) });
      if (p.timezone) settings.push({ label: tr("Time zone"), value: p.timezone });
      if ((p.max_runs ?? 0) > 0) settings.push({ label: tr("Run limit"), value: runLimitWords(p.max_runs ?? 0) });
    }
    if (p.full_history !== undefined) settings.push({ label: tr("Chat history"), value: historyWords(p.full_history) });
    // Settled, a create that could have changed the person's patrol in
    // place no longer says which it did: its title names the patrol only.
    const unknown = !schedules && !timer && !p.allow_multiple;
    const title = timer
      ? p.title
        ? tr("Set the timer “{0}”", [p.title])
        : tr("Set a timer in this chat")
      : unknown
        ? p.title
          ? tr("The patrol “{0}”", [p.title])
          : tr("A patrol in this chat")
        : p.title
          ? tr("Start the patrol “{0}”", [p.title])
          : tr("Start a patrol in this chat");
    return {
      card: { title, items: [{ label: p.title ?? (timer ? tr("New timer") : tr("New patrol")), settings }] },
      instructions: p.prompt ? { label: timer ? tr("Instructions") : tr("Each run"), text: p.prompt } : undefined,
    };
  }

  const target = schedules ? updateTarget(p, schedules) : undefined;
  const { changes, change } = changeList();
  const targetTimer = target?.kind === "timer";
  const toTimer = Boolean(p.duration_seconds);
  const toPatrol = !toTimer && Boolean(p.cron);
  const settings: NonNullable<ApprovalCardItem["settings"]> = [];
  if (p.title) {
    change(tr("Name"), p.title, target?.title, target ? sameValue(p.title, p.title_sha256, target.title, target.title_sha256) : undefined);
  }
  // An update never resumes a paused schedule (applyChatSchedulePatch sets no
  // status), so a paused timer's countdown starts only when it is resumed.
  // Without the target (a settled card) its status is not known, so the
  // card says both.
  const paused = target?.status === "paused";
  if (toTimer) {
    const length = formatTimeLeft(p.duration_seconds ?? 0);
    const after = !target
      ? tr("{0} after approval, or after it is resumed if it was paused", [length])
      : paused
        ? tr("{0} after you resume it", [length])
        : timerWords(p.duration_seconds ?? 0);
    change(tr("Runs once"), after, target ? cadenceWords(target) : undefined);
  } else if (toPatrol) {
    change(tr("Repeats"), cadenceWords({ kind: "patrol", cron: p.cron }), target ? cadenceWords(target) : undefined);
  }
  if (p.timezone) {
    change(tr("Time zone"), p.timezone, target?.timezone);
  } else if (toPatrol && target?.timezone) {
    // The new cadence runs in the zone the schedule already has.
    settings.push({ label: tr("Time zone"), value: target.timezone });
  }
  // A run limit applies only to a recurring schedule (applyChatSchedulePatch):
  // the update's own, or a timer turned into a patrol, which runs until
  // stopped unless the update gives one.
  const recurring = toPatrol || (!toTimer && !targetTimer);
  if (p.max_runs !== undefined && recurring) {
    change(tr("Run limit"), runLimitWords(p.max_runs), target && !targetTimer ? runLimitWords(target.max_runs ?? 0) : undefined);
  } else if (p.max_runs === undefined && toPatrol && targetTimer) {
    change(tr("Run limit"), runLimitWords(0));
  }
  if (p.full_history !== undefined) {
    change(tr("Chat history"), historyWords(p.full_history), target ? historyWords(target.full_history === true) : undefined);
  }
  const title = target
    ? target.kind === "timer"
      ? tr("Change the timer “{0}”", [target.title])
      : tr("Change the patrol “{0}”", [target.title])
    : tr("Change a patrol or timer in this chat");
  const card: ApprovalCardData = {
    title,
    items: [{ label: target?.title || tr("Patrol or timer"), changes, ...(settings.length ? { settings } : {}) }],
  };
  // A new zone recomputes a running timer's deadline from now
  // (applyChatSchedulePatch), so it goes off its full length after approval.
  if (target && targetTimer && target.status === "active" && p.timezone && !toTimer && !toPatrol && target.duration_seconds) {
    card.footer = tr("This restarts the timer: it goes off {0} after you approve.", [formatTimeLeft(target.duration_seconds)]);
  } else if (paused) {
    card.footer = tr("It stays paused after you approve.");
  }
  // The instructions: unchanged when the update gives the schedule's own
  // again (decided on the whole text, as the replace card decides it), new
  // when they differ from them. Without the schedule (an update the card
  // cannot place, or a card being applied or settled, when the schedules may
  // already show the change) neither is known, so the label is the plain one:
  // approving does not turn "unchanged" into "new". What a timer is given is
  // not "each run"; when the kind is not known either, "Instructions".
  let instructions: ChatPatrolCardView["instructions"];
  if (p.prompt) {
    let label: string;
    if (!target) {
      label = toPatrol ? tr("Each run") : tr("Instructions");
    } else if (sameValue(p.prompt, p.prompt_sha256, target.prompt, target.prompt_sha256)) {
      label = toTimer || (targetTimer && !toPatrol) ? tr("Instructions (unchanged)") : tr("Each run (unchanged)");
    } else {
      label = tr("New instructions");
    }
    instructions = { label, text: p.prompt };
  }
  return { card, instructions };
}

/** A create that changes the person's patrol in place reads as that change. */
function replaceCard(p: ChatPatrolSummary, target: ChatSchedule): ChatPatrolCardView {
  const { changes, change } = changeList();
  change(
    tr("Name"),
    p.title ?? DEFAULT_PATROL_NAME,
    target.title,
    p.title ? sameValue(p.title, p.title_sha256, target.title, target.title_sha256) : undefined,
  );
  change(tr("Repeats"), cadenceWords({ kind: "patrol", cron: p.cron }), cadenceWords(target));
  change(tr("Time zone"), p.timezone ?? "UTC", target.timezone ?? "UTC");
  change(tr("Run limit"), runLimitWords(p.max_runs ?? 0), runLimitWords(target.max_runs ?? 0));
  // Left out, the patrol keeps the setting it has.
  if (p.full_history !== undefined) change(tr("Chat history"), historyWords(p.full_history), historyWords(target.full_history === true));
  const footer = [tr("Approving changes your patrol “{0}” instead of adding a second one.", [target.title])];
  if (target.status === "paused") footer.push(tr("It is paused, and approving resumes it."));
  const prompt = p.prompt ?? "";
  return {
    card: {
      title: tr("Change the patrol “{0}”", [target.title]),
      items: [{ label: target.title, changes }],
      footer: footer.join(" "),
    },
    instructions: prompt
      ? {
          label: sameValue(prompt, p.prompt_sha256, target.prompt, target.prompt_sha256) ? tr("Each run (unchanged)") : tr("New instructions"),
          text: prompt,
        }
      : undefined,
  };
}
