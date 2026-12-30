import type { PatrolHealth } from "@/app/shared/lib/patrolHealth";
import { localizeError } from "@/app/lib/i18n/errors";
import { formatFixed, formatNumber } from "@/app/lib/i18n";
import { t as tr } from "@/app/lib/i18n";
import { type EmailEdit, type EmailEditable, parseEmailEdit } from "./emailEdit";
import { type EmailGrantOffer, parseUsedEmailGrants, type UsedEmailGrant } from "./emailGrant";
import { joinTextSegments } from "./textSegments";
import { isNotRunResult, isUnwrittenRecord } from "@/app/shared/lib/notRun";

// Pure functions shared with chat-experience.tsx — extracted so they can be
// unit-tested under vitest without pulling in React.
//
// Keep this file side-effect-free. If you're tempted to add a DOM ref, a
// fetch, or a component, that belongs in chat-experience.tsx instead.

export type ToolCallState = "pending" | "done" | "error";

export type ConversationApprovalMode = "manual" | "auto" | "autonomous";

export function resolveApprovalMode(
  mode?: string | null,
  autoApprove?: boolean | null,
): ConversationApprovalMode {
  const normalized = (mode ?? "").trim().toLowerCase();
  if (normalized === "autonomous") return "autonomous";
  if (normalized === "auto") return "auto";
  if (normalized === "manual") return autoApprove === true ? "auto" : "manual";
  return autoApprove === true ? "auto" : "manual";
}

export type ToolCall = {
  id: string;
  name: string;
  input: string;
  resultText?: string;
  /**
   * A show_ui card drawn by reference to a tool's result (`from_result`,
   * docs/GENERATIVE-UI.md): the spec fleet loaded from that result and
   * validated, as JSON text. It rides the show_ui result (the `card` field of
   * the tool.result event and of the persisted tool_result row), so a reload
   * and a second tab draw the same card. Absent for an inline card, whose
   * spec is `input`.
   */
  card?: string;
  /**
   * The call was not run: its turn ended before it started (a Stop, a limit,
   * a server restart), so it did nothing. It rides the result (`not_run` on
   * the tool.result event and the persisted tool_result row); the chip shows
   * it as not run rather than failed (isNotRun, ToolChips.tsx).
   */
  notRun?: boolean;
  state: ToolCallState;
};

export type PythonStream = {
  /** Parsed stdout from the run_python bridge, or the raw tool text when parsing fails. */
  stdout: string;
  /** Captured stderr. Rendered distinctly (red) when present. */
  stderr?: string;
  /** Non-zero when the bridge returned an `error` field. */
  error?: string;
  /** Kernel execution time in ms. Surfaced in the footer chip. */
  executionMs?: number;
  /**
   * Workspace-relative paths to figures the kernel produced (matplotlib etc.),
   * saved by the bridge so the UI can render them inline without the agent
   * calling plt.savefig() (#213). Resolved to a workspace URL at render time.
   */
  imageFiles?: string[];
};

/**
 * parsePythonStream extracts the human-readable parts of a run_python
 * tool result. The bridge script wraps output in a JSON envelope — we
 * don't want to splat that at the user. Fall back to the raw text if
 * the envelope isn't parsable for any reason.
 */
export function parsePythonStream(raw: string): PythonStream {
  try {
    const parsed = JSON.parse(raw) as {
      stdout?: string;
      stderr?: string;
      output?: string;
      error?: string;
      execution_time_ms?: number;
      image_files?: unknown;
    };
    const imageFiles = Array.isArray(parsed.image_files)
      ? parsed.image_files.filter((p): p is string => typeof p === "string" && p.length > 0)
      : undefined;
    return {
      stdout: String(parsed.stdout ?? parsed.output ?? ""),
      stderr: parsed.stderr ? String(parsed.stderr) : undefined,
      error: parsed.error ? String(parsed.error) : undefined,
      executionMs: typeof parsed.execution_time_ms === "number" ? parsed.execution_time_ms : undefined,
      imageFiles: imageFiles && imageFiles.length > 0 ? imageFiles : undefined,
    };
  } catch {
    return { stdout: raw };
  }
}

export type MessageState = "thinking" | "streaming" | "done";

export type ApprovalStatus = "pending" | "approved" | "rejected" | "failed" | "execution_unknown";

export type MemoryProposalStatus = "pending" | "saved" | "dismissed";

export type MemoryProposal = {
  id: string;
  content: string;
  kind?: string;
  // supersedesContent is the CURRENT text of the saved memory this proposal
  // claims to replace (#515 stage 2) — display-only; the server resolves the
  // claim by stable id and re-checks every guard on accept.
  supersedesContent?: string;
  status: MemoryProposalStatus;
  // resolutionNote surfaces what happened to the older fact after Save
  // ("Replaced the older fact." / "The older fact is pinned and was kept." …).
  resolutionNote?: string;
  // savedTo names the PROJECT a saved proposal landed in, when the user chose
  // "Team learnings" over "My memory" (Item D1). Undefined = personal memory,
  // the historical behavior.
  savedTo?: string;
  // teamChats: used in chats shared with the user's team as well (ADR-0129).
  // While pending, what the card preselects; once saved, what was chosen.
  teamChats?: boolean;
};

/** A memory saved without a click (memory.auto_saved, ADR-0128). */
/**
 * A connector.reauth_required card (docs/MS365-MCP.md). The server writes every
 * field; reconnectPath is set only when this user owns the connection.
 */
export type ConnectorReauth = { id: string; connector: string; shared?: boolean; reconnectPath?: string; dismissed?: boolean };
export type AutoSavedMemory = { id: string; content: string; kind?: string; teamChats?: boolean; undone?: boolean };

/** One record on a readable approval card (docs/APPROVAL-CARD-DESCRIBERS.md). */
export type ApprovalCardItem = {
  /**
   * The staged value of the tool's narrowable list argument this row stands
   * for (docs/APPROVAL-NARROWING.md). A row whose key is one of the card's
   * `narrowable.values` gets a checkbox; unticking it leaves that value out.
   */
  key?: string;
  label: string;
  /** Buyer-facing id, shown in monospace. */
  id?: string;
  /** Absolute https link to the record, opened in a new tab. */
  link?: string;
  /** The link's name, e.g. "Open in Index Exchange"; "Open ↗" without it. */
  linkLabel?: string;
  /** before → after; no `before` means the field had no previous value. */
  changes?: Array<{ label: string; before?: string; after: string }>;
  settings?: Array<{ label: string; value: string }>;
  /** Short warnings shown as badges, e.g. {code: "deal_active", label: "Deal is Active"}. */
  flags?: Array<{ code: string; label: string }>;
};

/**
 * The readable card a bundle-declared describer produced when the call was
 * staged. Absent = render the generic arguments card.
 */
export type ApprovalCardData = {
  title: string;
  subtitle?: string;
  items: ApprovalCardItem[];
  footer?: string;
};

function isString(v: unknown): v is string {
  return typeof v === "string";
}

function optString(v: unknown): string | undefined | null {
  if (v === undefined) return undefined;
  return isString(v) ? v : null; // null = present but not a string: refuse
}

function httpsLink(v: string): string | null {
  try {
    const u = new URL(v);
    return u.protocol === "https:" && u.host !== "" && !u.username && !u.password ? u.toString() : null;
  } catch {
    return null;
  }
}

type CardRows = Pick<ApprovalCardItem, "changes" | "settings" | "flags">;

// parseCardRows reads an item's changes, settings and flags, or returns null
// when any of them is off-schema (the caller then refuses the whole card).
function parseCardRows(it: Record<string, unknown>): CardRows | null {
  const out: CardRows = {};
  if (it.changes !== undefined) {
    if (!Array.isArray(it.changes)) return null;
    out.changes = [];
    for (const c of it.changes as unknown[]) {
      const ch = c as Record<string, unknown> | null;
      if (!ch || !isString(ch.label) || !isString(ch.after)) return null;
      const before = optString(ch.before);
      if (before === null) return null;
      out.changes.push(before === undefined ? { label: ch.label, after: ch.after } : { label: ch.label, before, after: ch.after });
    }
  }
  if (it.settings !== undefined) {
    if (!Array.isArray(it.settings)) return null;
    out.settings = [];
    for (const s of it.settings as unknown[]) {
      const st = s as Record<string, unknown> | null;
      if (!st || !isString(st.label) || !isString(st.value)) return null;
      out.settings.push({ label: st.label, value: st.value });
    }
  }
  if (it.flags !== undefined) {
    if (!Array.isArray(it.flags)) return null;
    out.flags = [];
    for (const f of it.flags as unknown[]) {
      const fl = f as Record<string, unknown> | null;
      if (!fl || !isString(fl.code) || !isString(fl.label)) return null;
      out.flags.push({ code: fl.code, label: fl.label });
    }
  }
  return out;
}

// parseCardLink reads an item's link and link label: undefined when absent,
// null when off-schema (a non-https link, or a label without a link).
function parseCardLink(it: Record<string, unknown>): { link?: string; linkLabel?: string } | null {
  const link = optString(it.link);
  const linkLabel = optString(it.link_label);
  if (link === null || linkLabel === null) return null;
  if (!link) return linkLabel ? null : {};
  const safe = httpsLink(link);
  if (!safe) return null;
  return linkLabel ? { link: safe, linkLabel } : { link: safe };
}

// parseApprovalCardData accepts exactly the server's card schema and returns
// undefined for anything else, so the card falls back to the generic layout.
// Every string stays text; a link survives only as an absolute https URL.
// parseApprovalCardSha256 accepts only the 64-hex digest fleet sends beside a card.
export function parseApprovalCardSha256(value: unknown): string | undefined {
  return typeof value === "string" && /^[0-9a-f]{64}$/.test(value) ? value : undefined;
}

export function parseApprovalCardData(value: unknown): ApprovalCardData | undefined {
  if (!value || typeof value !== "object" || Array.isArray(value)) return undefined;
  const v = value as Record<string, unknown>;
  if (!isString(v.title) || v.title.trim() === "" || !Array.isArray(v.items)) return undefined;
  const subtitle = optString(v.subtitle);
  const footer = optString(v.footer);
  if (subtitle === null || footer === null) return undefined;
  const items: ApprovalCardItem[] = [];
  const keys = new Set<string>();
  for (const raw of v.items) {
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) return undefined;
    const it = raw as Record<string, unknown>;
    if (!isString(it.label)) return undefined;
    const id = optString(it.id);
    if (id === null) return undefined;
    const key = optString(it.key);
    if (key === null || (key && keys.has(key))) return undefined;
    const link = parseCardLink(it);
    const rows = parseCardRows(it);
    if (!link || !rows) return undefined;
    const item: ApprovalCardItem = { label: it.label };
    if (key) {
      keys.add(key);
      item.key = key;
    }
    if (id) item.id = id;
    Object.assign(item, link, rows);
    items.push(item);
  }
  const card: ApprovalCardData = { title: v.title, items };
  if (subtitle) card.subtitle = subtitle;
  if (footer) card.footer = footer;
  return card;
}

/** How a record ended, on a result card (docs/APPROVAL-RESULT-CARDS.md). */
export type ApprovalResultItemStatus = "done" | "failed" | "mismatch" | "needs_check" | "unclear" | "skipped" | "not_run";
/** The card's overall outcome; it sets the tone. */
export type ApprovalResultOutcome = "done" | "partial" | "failed" | "mismatch" | "unclear";

/** One record on a result card. */
export type ApprovalResultCardItem = CardRows & {
  /** The record's key in the call: what a retry names. */
  key?: string;
  label: string;
  /** Buyer-facing id, monospace. */
  id?: string;
  /** The system's own id, for later updates. */
  internalId?: string;
  link?: string;
  linkLabel?: string;
  status: ApprovalResultItemStatus;
  note?: string;
};

/**
 * The outcome card the approved call's own result carried, for a tool the
 * bundle lists in agent_policy.critical_tool_result_cards. Absent = the
 * settled card renders as before.
 */
export type ApprovalResultCardData = {
  outcome: ApprovalResultOutcome;
  title: string;
  subtitle?: string;
  items: ApprovalResultCardItem[];
  footer?: string;
  /** Keys of failed / never-run records a retry may name ("Retry failed (N)"). */
  retryKeys?: string[];
};

const RESULT_OUTCOMES = new Set<string>(["done", "partial", "failed", "mismatch", "unclear"]);
const RESULT_ITEM_STATUSES = new Set<string>(["done", "failed", "mismatch", "needs_check", "unclear", "skipped", "not_run"]);

// parseApprovalResultCardData accepts exactly the server's result-card schema
// (approval_result_card.go) and returns undefined for anything else, so the
// settled card falls back to today's layout. It re-checks the rules that
// decide what the card claims: the outcome may not contradict the rows, and
// a retry may only name failed or never-run records of the card.
export function parseApprovalResultCardData(value: unknown): ApprovalResultCardData | undefined {
  if (!value || typeof value !== "object" || Array.isArray(value)) return undefined;
  const v = value as Record<string, unknown>;
  if (!isString(v.outcome) || !RESULT_OUTCOMES.has(v.outcome)) return undefined;
  if (!isString(v.title) || v.title.trim() === "" || !Array.isArray(v.items)) return undefined;
  const subtitle = optString(v.subtitle);
  const footer = optString(v.footer);
  if (subtitle === null || footer === null) return undefined;
  const items: ApprovalResultCardItem[] = [];
  const keys = new Map<string, string>();
  for (const raw of v.items) {
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) return undefined;
    const it = raw as Record<string, unknown>;
    if (!isString(it.label) || !isString(it.status) || !RESULT_ITEM_STATUSES.has(it.status)) return undefined;
    const strs = [optString(it.key), optString(it.id), optString(it.internal_id), optString(it.note)];
    if (strs.some((x) => x === null)) return undefined;
    const [key, id, internalId, note] = strs as Array<string | undefined>;
    // A needs_check row says what needs checking (the server requires it too).
    if (it.status === "needs_check" && !note?.trim()) return undefined;
    const link = parseCardLink(it);
    const rows = parseCardRows(it);
    if (!link || !rows) return undefined;
    const item: ApprovalResultCardItem = { label: it.label, status: it.status as ApprovalResultItemStatus };
    if (key) {
      if (keys.has(key)) return undefined;
      keys.set(key, it.status);
      item.key = key;
    }
    if (id) item.id = id;
    if (internalId) item.internalId = internalId;
    if (note) item.note = note;
    Object.assign(item, link, rows);
    items.push(item);
  }
  const count = (s: string) => items.filter((it) => it.status === s).length;
  if (v.outcome === "done" && count("failed") + count("mismatch") + count("needs_check") + count("unclear") > 0) return undefined;
  if (v.outcome === "failed" && count("done") + count("mismatch") + count("needs_check") > 0) return undefined;
  // A needs_check row is known to be applied: an unclear card carries one only beside an unclear row.
  if (v.outcome === "unclear" && count("needs_check") > 0 && count("unclear") === 0) return undefined;
  const card: ApprovalResultCardData = { outcome: v.outcome as ApprovalResultOutcome, title: v.title, items };
  if (subtitle) card.subtitle = subtitle;
  if (footer) card.footer = footer;
  if (v.retry !== undefined) {
    const r = v.retry as Record<string, unknown> | null;
    if (!r || typeof r !== "object" || !Array.isArray(r.keys) || r.keys.length === 0) return undefined;
    const seen = new Set<string>();
    for (const k of r.keys as unknown[]) {
      if (!isString(k) || seen.has(k)) return undefined;
      const status = keys.get(k);
      if (status !== "failed" && status !== "not_run") return undefined;
      seen.add(k);
    }
    card.retryKeys = [...seen];
  }
  return card;
}

/** A card that only shows a draft: nothing runs or is sent whatever its
 * button does, so it is never an approval that waits for someone. */
export function isPreviewCard(approval: Pick<Approval, "tool">): boolean {
  return approval.tool === "preview_email";
}

/** Whether the card waits for a person's decision: what every count, badge
 * and "review" jump means by a pending approval (the server's counts leave
 * previews out too, store.notDisplayOnlyCardSQL). */
export function awaitsDecision(approval: Pick<Approval, "tool" | "status">): boolean {
  return approval.status === "pending" && !isPreviewCard(approval);
}

export type Approval = {
  id: string;
  tool: string;
  summary: {
    /** The staged tool's name; every server summarizer echoes it. */
    tool?: string;

    // email
    to?: string | string[];
    cc?: string | string[];
    bcc?: string | string[];
    subject?: string;
    from?: string;
    /** Truncated plain-string snippet for lightweight inline display. */
    preview?: string;
    /** Full (capped at 1 MiB server-side) body used for the rendered preview. */
    content?: string;
    /** "text/html" or "text/plain" — drives the preview render path. */
    content_type?: string;
    /** true when the server truncated `content` because the payload exceeded the preview cap. */
    content_overflow?: boolean;
    /** Frozen send_email attachments arg: bare paths or `{path, filename?}` objects. */
    attachments?: unknown;
    /** Inline cid attachments (`{path, cid}`); listed on the card tagged "inline". */
    inline_attachments?: unknown;
    /** Recipients or text the call carries a second time: `{name, text}[]`. */
    copies?: unknown;
    /** true when the model asked to keep the email out of the team Outbox. */
    private?: boolean;

    // bash
    command?: string;
    working_dir?: string;
    timeout_seconds?: number;

    // suggest_advanced_model
    /** One-line agent-supplied rationale rendered on the suggestion card. */
    reason?: string;
    /** Server-authoritative slug the conversation will be pinned to on accept. */
    recommend_model?: string;

    // enable_mcp_connectors (docs/ENABLE-MCP-CONNECTORS.md)
    /** Each connector to turn on, as the card names it. */
    labels?: string[];
    /** The access level of the connector at the same place in `labels`. */
    access?: string[];
    /** Where they are turned on: "conversation". */
    scope?: string;
    /** Requested connectors that were on already. */
    already_enabled_labels?: string[];

    // schedule_task (#239)
    /** Human-readable task label. */
    name?: string;
    /** First 200 chars of the task prompt. */
    prompt_preview?: string;
    // Full staged prompt (schedule_task): the card's edit mode starts from
    // this, since prompt_preview is rune-truncated for display.
    prompt?: string;
    /** True for a cron task, false for one-time / run-immediately. */
    recurring?: boolean;
    /** Cron expression for a recurring task. */
    cron?: string;
    /**
     * schedule_task: the zone the task will be saved with, which its cron is
     * read in unless the cron has a CRON_TZ= prefix. Absent on a card staged
     * before the server sent it.
     */
    timezone?: string;
    /** Estimated firings over the next 30 days (capped at 1000 → shown as "1000+"). */
    runs_per_month?: number;
    /** ISO-8601 instant for a one-time task. */
    run_at?: string;
    /** True when neither cron nor run_at is set (runs as soon as a worker is free). */
    run_immediately?: boolean;
    /** Model slug override for the scheduled task. */
    model?: string;
    /** Whether the task's sandbox keeps outbound network egress. */
    allow_network?: boolean;
    /** schedule_task: the task keeps its sent email out of the team Outbox. */
    private_emails?: boolean;
    /** Task tags. */
    tags?: string[];
    /**
     * Connectors the task inherits from this conversation (ADR-0068), as
     * "server" / "server (account)" labels. Empty when none were enabled.
     */
    connectors?: string[];
    /** Bundle connectors every scheduled run binds regardless of selection. */
    always_on_connectors?: string[];
    /**
     * True when connectors and always_on_connectors are both empty: approving
     * as-is schedules a task that can reach no connector at all.
     */
    no_connectors?: boolean;

    // chat_patrol: what a create or update sets up or changes, read as the
    // server will run it (approval_summary.go summarizeChatPatrolInput);
    // chatPatrolCard.ts checks its shape before the card reads it.
    patrol?: unknown;

    // generic critical tools (anything without a tailored card, e.g. a
    // bundle-declared pages deploy): top-level arguments as display rows,
    // pre-truncated server-side. `raw` is the unparseable-args fallback.
    args?: Array<{ key: string; value: string }>;
    /**
     * The call's own arguments, for a card whose args rows describe it in
     * words (the browser tools): shown under Details, with the same values
     * hidden as in the rows.
     */
    raw_args?: Array<{ key: string; value: string }>;
    raw?: string;
  };
  status: ApprovalStatus;
  resultText?: string;
  /**
   * True for a notify-mode record (#1153): the tool runs without asking and
   * this card records that fact (plus the bundle-authored undo hint in
   * resultText) — it never asked and nothing was approved by a human.
   */
  recorded?: boolean;
  /**
   * True while a record's call has not returned (the server's
   * `record_running`): the record is written before its call runs, so it
   * says the call is running, not that it ran, until the call's result
   * settles it. Its status is "execution_unknown" meanwhile, the outcome not
   * recorded yet, so a reader that does not know the flag never reads it as
   * a success.
   */
  recordRunning?: boolean;
  /**
   * True when the call this card records was not run: the gates let it through
   * (a notify-mode record, or Autonomous mode's receipt), and then its turn
   * ended before it started (status "failed", the not-run text as
   * resultText), or its record could not be written and fleet declined the
   * row (status "rejected"). The card says "not run" instead of "failed" or
   * "cancelled". The server flags it (`not_run`); notRun.ts's text fallbacks
   * cover a payload without the flag.
   */
  notRun?: boolean;
  /**
   * The staged tool_call's id. Reload uses it to re-attach the card to the
   * message holding that call, so the transcript keeps its live shape.
   */
  toolCallId?: string;
  /** The chat app the card was answered in ("slack"), absent for fleet itself. */
  decidedVia?: string;
  /**
   * Unix-seconds default-deny deadline (#225). When > 0 the card renders a
   * countdown and transitions to a timed-out state at this instant; the
   * server-side sweep auto-denies it. 0 / undefined = no expiry (no countdown).
   */
  expiresAt?: number;
  /**
   * Public credential seat the approved call will execute on (#167). The
   * approval reopens this {server, account} pair rather than running on the
   * connector's default seat, so a card staged during a named-account turn
   * says which account it will send as. Empty account = the default seat,
   * which renders no badge.
   */
  mcpServer?: string;
  mcpAccount?: string;
  /**
   * True while a claimed approval is still running. Status stays pending so
   * "Check result" can retrieve the outcome, but the card is not a new
   * consent: no deny/edit/apply-all, and the expiry countdown is suppressed
   * (the claim already won; default-deny must not fire on the waiting UI).
   */
  executing?: boolean;
  /**
   * True when the bundle lists this tool in
   * agent_policy.critical_tool_no_session_approval: every call needs its own
   * decision, so the card offers no "apply my choice to all calls" checkbox
   * and always posts scope "once" (the server refuses any other scope).
   */
  noSessionApproval?: boolean;
  /**
   * True when the bundle lists this tool in agent_policy.critical_tool_resume:
   * once the card is settled fleet starts a turn on its own
   * (docs/RESUME-AFTER-APPROVAL.md), so the client follows the conversation
   * for it.
   */
  resumeAfterApproval?: boolean;
  /** The describer's readable card, when the bundle declares one for the tool. */
  card?: ApprovalCardData;
  /**
   * The sha256 fleet sent with `card`. The generic action card, which renders
   * `card`, echoes it on Approve to attest which card the person approved
   * (docs/APPROVAL-CARD-DESCRIBERS.md, "Back to the server").
   */
  cardSha256?: string;
  /**
   * The outcome card the call's own result carried, on a settled success of
   * a tool in agent_policy.critical_tool_result_cards
   * (docs/APPROVAL-RESULT-CARDS.md). Absent for every other card.
   */
  resultCard?: ApprovalResultCardData;
  /**
   * The approval group the card joined at staging: the staging turn's id, for
   * a tool the bundle lists in agent_policy.critical_tool_group_approval. Two
   * or more pending cards that share it render as one grouped card
   * (docs/GROUPED-APPROVALS.md). Absent for every other card.
   */
  groupId?: string;
  /**
   * True for a tool the bundle lists in agent_policy.critical_tool_progress:
   * once approved and running, the card polls for the call's progress and
   * outcome (docs/APPROVAL-PROGRESS.md).
   */
  progressUpdates?: boolean;
  /** The latest progress the running call reported, when it reported any. */
  progress?: ApprovalProgress;
  /**
   * The list argument a person may narrow on this pending card and its staged
   * values, for a tool the bundle lists in
   * agent_policy.critical_tool_narrowable_args (docs/APPROVAL-NARROWING.md).
   * The readable card's rows whose key is one of the values get a checkbox.
   */
  narrowable?: ApprovalNarrowable;
  /** What the person approved, on a card they approved narrowed. */
  narrowed?: ApprovalNarrowed;
  /**
   * True on an outbound email card: it offers a Private box that keeps the
   * email out of the team Outbox. Ticked to start when the model passed
   * `private` (`summary.private`).
   */
  privateOption?: boolean;
  /** The Private box as the person approved it, on a settled email card. */
  privateChoice?: boolean;
  /** What a person may change on this pending email card (docs/APPROVAL-EMAIL-EDIT.md). */
  emailEditable?: EmailEditable;
  /** The fields the person changed, as sent. `summary` stays the staged email. */
  emailEdit?: EmailEdit;
  /** Who "Don't ask again" could name on this pending email card (docs/EMAIL-GRANTS.md). */
  emailGrantOffer?: EmailGrantOffer;
  /** This card is shown although the chat's grants cover it: the day's limit was reached. */
  emailGrantHeld?: boolean;
  /** On an email that went without a card: the grants that let it. */
  emailGrants?: UsedEmailGrant[];
  /**
   * True for a tool the bundle lists in agent_policy.critical_tool_stop: once
   * approved and running, the card offers Stop (docs/APPROVAL-STOP.md).
   */
  stoppable?: boolean;
  /** The person pressed Stop and the call is still finishing its current item. */
  stopping?: boolean;
  /** The settled call was stopped by the person part way. */
  stopped?: boolean;
  /**
   * Why a grouped decision could not decide this card (the group endpoint's
   * per-card error). The card stays pending; its own card shows this once the
   * group no longer holds it. Client-side only.
   */
  decisionError?: string;
  /**
   * The card as it was before a supersede that named only its tool cancelled
   * it (an older server's tool.approval_superseded, with no approval_ids).
   * That cancel is a guess: when the card's own announcement arrives after
   * it, the supersede came before the card existed, and placeApproval puts
   * this copy back. Client-side only.
   */
  beforeToolSupersede?: Approval;
};

/** The narrowable list argument of a pending card and its staged values. */
export type ApprovalNarrowable = { arg: string; values: string[] };

/** A narrowed approval: every staged value and the subset approved, in staged order. */
export type ApprovalNarrowed = { arg: string; staged: string[]; approved: string[] };

function stringList(v: unknown): string[] | null {
  if (!Array.isArray(v) || v.length === 0) return null;
  const out: string[] = [];
  const seen = new Set<string>();
  for (const e of v) {
    if (typeof e !== "string" || e === "" || seen.has(e)) return null;
    seen.add(e);
    out.push(e);
  }
  return out;
}

/** Re-checks a pending card's `narrowable`: an argument name and two or more distinct values. */
export function parseApprovalNarrowable(value: unknown): ApprovalNarrowable | undefined {
  if (!value || typeof value !== "object" || Array.isArray(value)) return undefined;
  const v = value as Record<string, unknown>;
  const values = stringList(v.values);
  if (typeof v.arg !== "string" || v.arg === "" || !values || values.length < 2) return undefined;
  return { arg: v.arg, values };
}

/** An email card's recorded Private choice: a boolean, or undefined. */
export function parsePrivateChoice(value: unknown): boolean | undefined {
  return typeof value === "boolean" ? value : undefined;
}

/** Re-checks a settled card's `narrowed`: approved is a strict, non-empty subset of staged. */
export function parseApprovalNarrowed(value: unknown): ApprovalNarrowed | undefined {
  if (!value || typeof value !== "object" || Array.isArray(value)) return undefined;
  const v = value as Record<string, unknown>;
  const staged = stringList(v.staged);
  const approved = stringList(v.approved);
  if (typeof v.arg !== "string" || v.arg === "" || !staged || !approved || approved.length >= staged.length) return undefined;
  const inStaged = new Set(staged);
  if (!approved.every((a) => inStaged.has(a))) return undefined;
  return { arg: v.arg, staged, approved };
}

/** One MCP progress update of a running approved call. */
export type ApprovalProgress = {
  progress: number;
  /** 0 / absent when the server does not know the amount of work. */
  total?: number;
  message?: string;
  /** When fleet recorded it, unix seconds. */
  updatedAt?: number;
};

/**
 * Re-checks a progress payload: finite, non-negative numbers and a string
 * message. Anything else is dropped, so the card shows no progress rather
 * than a wrong one.
 */
export function parseApprovalProgress(value: unknown): ApprovalProgress | undefined {
  if (!value || typeof value !== "object") return undefined;
  const v = value as Record<string, unknown>;
  const ok = (n: unknown): n is number => typeof n === "number" && Number.isFinite(n) && n >= 0;
  if (!ok(v.progress)) return undefined;
  if (v.total !== undefined && !ok(v.total)) return undefined;
  if (v.message !== undefined && typeof v.message !== "string") return undefined;
  return {
    progress: v.progress,
    total: typeof v.total === "number" && v.total > 0 ? v.total : undefined,
    message: typeof v.message === "string" && v.message ? v.message : undefined,
    updatedAt: ok(v.updated_at) ? v.updated_at : undefined,
  };
}

function formatProgressNumber(n: number): string {
  return Number.isInteger(n) ? String(n) : formatFixed(n, 1);
}

/** "12 of 24 · creating deal 12", "12 · step", or just the message. */
export function approvalProgressText(p: ApprovalProgress): string {
  const count = p.total ? tr("{0} of {1}", [formatProgressNumber(p.progress), formatProgressNumber(p.total)]) : formatProgressNumber(p.progress);
  return p.message ? `${count} · ${p.message}` : count;
}

// How the server's text of an approved call that may have taken effect starts
// (store.ApprovalOutcomeUnknownPrefix, which a Go test holds equal to this).
// What the call itself said follows it.
export const OUTCOME_UNKNOWN_PREFIX =
  "The outcome is unknown: this action may have taken effect. First look up whether it did. Do not run it again unless that check shows it did not happen, or the user asks for it.";

/**
 * Server fields on the approval POST body and on GET resolved_approvals.
 * status is consent (pending|approved|rejected). Execution outcome is
 * is_err / executing / execution_unknown — never inferred from result_text.
 */
export type ApprovalOutcomePayload = {
  status: ApprovalStatus;
  result_text?: string;
  is_err?: boolean;
  executing?: boolean;
  execution_unknown?: boolean;
  /** A record whose call has not returned yet (no is_err: not a success). */
  record_running?: boolean;
  /** The result's outcome card (critical_tool_result_cards); success only. */
  result_card?: unknown;
  /** What a narrowed approval approved (docs/APPROVAL-NARROWING.md). */
  narrowed?: unknown;
  /** An email card's Private box as the person approved it. */
  private_choice?: unknown;
  /** The fields of an email the person edited, as sent (docs/APPROVAL-EMAIL-EDIT.md). */
  email_edit?: unknown;
  /** Stop fields (docs/APPROVAL-STOP.md). */
  stoppable?: boolean;
  stopping?: boolean;
  stopped?: boolean;
};

/**
 * The outcome card of a settled answer, or undefined: only an answer that
 * maps to a recorded success (approvalStatusFromOutcome → "approved") carries
 * one the card may show.
 */
export function resultCardFromOutcome(data: ApprovalOutcomePayload): ApprovalResultCardData | undefined {
  return approvalStatusFromOutcome(data) === "approved" ? parseApprovalResultCardData(data.result_card) : undefined;
}

/**
 * Maps those fields to a card status. null means in-flight: the caller
 * must keep the card pending WITH executing=true so a later "Check result"
 * can fetch the outcome without looking like new consent.
 *
 * Approved is success only when is_err is explicitly false. A missing
 * boolean is execution_unknown so a legacy row cannot render as
 * "Email sent ✓". Do not use this helper for suggest_advanced_model: the
 * winning pin response omits is_err (the pin IS the outcome) and must
 * stay status=approved.
 */
export function approvalStatusFromOutcome(
  data: ApprovalOutcomePayload,
): ApprovalStatus | null {
  if (data.executing) return null;
  if (data.status === "approved") {
    if (data.is_err === true) return "failed";
    if (data.is_err === false) return "approved";
    return "execution_unknown";
  }
  return data.status;
}

export function approvalIsExecuting(a: Pick<Approval, "status" | "executing">): boolean {
  return a.status === "pending" && a.executing === true;
}

/**
 * approvalMayHaveChangedSchedules: a settled chat_patrol card that was
 * approved. Create and update stage a card (checkChatPatrolSafety; pause,
 * resume and cancel run in the turn), and the server runs the approved
 * action outside any turn, so the patrol.updated it publishes reaches only a
 * tab following a turn in flight (docs/CHAT-PATROLS.md); the page re-reads
 * the chat's schedules itself. "failed" and "execution_unknown" were approved
 * too: the output check after the call can mark a create or update that
 * already ran as an error, and an outcome the server could not record may
 * have run. A declined or timed-out card ("rejected") ran nothing, and one
 * still running has not finished.
 */
export function approvalMayHaveChangedSchedules(a: Pick<Approval, "tool" | "status" | "executing">): boolean {
  if (a.tool !== "chat_patrol" || a.executing === true) return false;
  return a.status === "approved" || a.status === "failed" || a.status === "execution_unknown";
}

/** Hydrate a GET resolved_approvals row. executing stays pending with the flag. */
export function hydrateResolvedApproval(p: {
  approval_id: string;
  tool: string;
  summary: Approval["summary"];
  status: ApprovalStatus;
  result_text?: string;
  is_err?: boolean;
  executing?: boolean;
  execution_unknown?: boolean;
  mcp_server?: string;
  mcp_account?: string;
  tool_call_id?: string;
  decided_via?: string;
  recorded?: boolean;
  record_running?: boolean;
  not_run?: boolean;
  card?: unknown;
  card_sha256?: unknown;
  result_card?: unknown;
  resume_after_approval?: boolean;
  group_id?: string;
  progress_updates?: boolean;
  progress?: unknown;
  narrowed?: unknown;
  private_choice?: unknown;
  email_edit?: unknown;
  email_grants?: unknown;
  stoppable?: boolean;
  stopping?: boolean;
  stopped?: boolean;
}): Approval {
  const executing = p.executing === true;
  const status: ApprovalStatus = executing ? "pending" : (approvalStatusFromOutcome(p) ?? "pending");
  return {
    narrowed: parseApprovalNarrowed(p.narrowed),
    privateChoice: parsePrivateChoice(p.private_choice),
    emailEdit: parseEmailEdit(p.email_edit),
    emailGrants: parseUsedEmailGrants(p.email_grants),
    stoppable: p.stoppable === true || undefined,
    stopping: (executing && p.stopping === true) || undefined,
    stopped: (!executing && p.stopped === true) || undefined,
    groupId: p.group_id || undefined,
    progressUpdates: p.progress_updates === true || undefined,
    progress: executing ? parseApprovalProgress(p.progress) : undefined,
    resumeAfterApproval: p.resume_after_approval === true || undefined,
    card: parseApprovalCardData(p.card),
    cardSha256: parseApprovalCardSha256(p.card_sha256),
    resultCard: executing ? undefined : resultCardFromOutcome(p),
    id: p.approval_id,
    tool: p.tool,
    summary: p.summary,
    status,
    resultText: p.result_text,
    recorded: p.recorded,
    recordRunning: (p.recorded === true && p.record_running === true && status === "execution_unknown") || undefined,
    notRun:
      isNotRunResult(status === "failed", p.not_run, p.result_text) ||
      isUnwrittenRecord(status, p.not_run, p.result_text) ||
      undefined,
    mcpServer: p.mcp_server,
    mcpAccount: p.mcp_account,
    toolCallId: p.tool_call_id,
    decidedVia: p.decided_via || undefined,
    executing: executing || undefined,
  };
}

/** Per-turn cost + tokens + duration for the inline chip under assistant messages. */
export type TurnSummary = {
  costUsd: number;
  /**
   * Sum of `usage.InputTokens` across every model call (step) within this
   * turn. Load-bearing for cost telemetry (OpenRouter bills per-step input
   * tokens) and for the cached-percentage chip (cachedTokens / promptTokens).
   *
   * NOT the right denominator for "how full is the model's context window."
   * A 9-step agentic turn easily reports 800k+ here even though no single
   * step ever sent more than ~200k. Use `promptTokensLastStep` for the
   * context-usage indicator.
   */
  promptTokens: number;
  /**
   * Input-token count for the FINAL step of this turn — the most honest
   * "fraction of context window used" signal. Added after a production
   * incident where the indicator divided the (summed) `promptTokens` by
   * context_length and reported impossible >100% fractions on tool-heavy
   * turns. Optional because older persisted summaries don't have it; UI
   * falls back to `promptTokens` with a defensive 100% clamp in that case.
   */
  promptTokensLastStep?: number;
  completionTokens: number;
  cachedTokens: number;
  cacheCreationTokens: number;
  durationMs: number;
  cancelled?: boolean;
  /** OpenRouter slug that actually ran this turn, e.g. "anthropic/claude-sonnet-4.6". */
  model?: string;
};

/**
 * cachedPercent returns the cache-hit rate for a turn as an integer percent
 * [0, 100]. OpenRouter's `prompt_tokens` already includes `cached_tokens`
 * and `cache_write_tokens` — it's the full input size, not a complement —
 * so the denominator is `promptTokens` alone. Adding cachedTokens back in
 * would double-count and always understate the hit rate.
 *
 * Uses Math.floor, not Math.round: the latest user message is never cached,
 * so a real warm turn tops out around 99.x% and rounding that to "100%
 * cached" looks like a bug. Floor keeps 100% reserved for the defensive
 * cached>=prompt case.
 *
 * Returns null when there are no prompt tokens yet (e.g. a cancelled turn
 * that never reached the model) so callers can hide the chip.
 */
export function cachedPercent(summary: Pick<TurnSummary, "promptTokens" | "cachedTokens">): number | null {
  if (summary.promptTokens <= 0) return null;
  const capped = Math.min(summary.cachedTokens, summary.promptTokens);
  return Math.floor((capped / summary.promptTokens) * 100);
}

/** Aggregate cost + token-weighted cache-hit rate across a conversation. */
export type ConversationTotals = {
  costUsd: number;
  promptTokens: number;
  cachedTokens: number;
  turns: number;
  cachedPercent: number | null;
};

/**
 * conversationTotals sums cost/tokens across every persisted turn summary.
 * Cache-hit % is token-weighted (sum(cached) / sum(prompt)) rather than a
 * mean-of-percents — a single 17k-token turn should dwarf a 40-token one in
 * the conversation-level signal.
 */
export function conversationTotals(summaries: readonly TurnSummary[]): ConversationTotals {
  let costUsd = 0;
  let promptTokens = 0;
  let cachedTokens = 0;
  let turns = 0;
  for (const s of summaries) {
    costUsd += s.costUsd;
    promptTokens += s.promptTokens;
    cachedTokens += Math.min(s.cachedTokens, s.promptTokens);
    turns += 1;
  }
  const pct = promptTokens > 0 ? Math.floor((cachedTokens / promptTokens) * 100) : null;
  return { costUsd, promptTokens, cachedTokens, turns, cachedPercent: pct };
}

/**
 * shortModelName trims the provider prefix from an OpenRouter slug so the
 * chip stays scannable on mobile ("claude-sonnet-4.6" vs.
 * "anthropic/claude-sonnet-4.6"). Returns the input unchanged if it has no
 * provider segment.
 */
export function shortModelName(slug: string | undefined): string {
  if (!slug) return "";
  const slash = slug.indexOf("/");
  return slash >= 0 ? slug.slice(slash + 1) : slug;
}

/**
 * RetryNotice accompanies a message whose provider call is currently being
 * retried by the server-side fantasy SDK. Non-terminal: the turn may still
 * succeed, fail, or end up asking the user to pick a different model.
 * Cleared as soon as forward progress resumes (text.delta / tool.call) or
 * a terminal event arrives.
 */
export type RetryNotice = {
  /** HTTP status the provider returned on the attempt that prompted the retry. */
  statusCode: number;
  /** Short title from the provider error ("too many requests", "overloaded"). */
  title: string;
  /** Longer message from the provider, suitable for a tooltip. */
  message: string;
  /** Server-computed delay before the next attempt, in milliseconds. */
  delayMs: number;
};

/**
 * ModelSelectionReason is the server-classified cause of a
 * `turn.model_required` event. Kept in sync with the Go
 * `ModelSelectionReason` constants in
 * server/internal/agent/resilience.go.
 */
export type ModelSelectionReason =
  | "context_too_large"
  | "retry_exhausted"
  | "credits_exhausted"
  | "fatal";

/**
 * ModelRequired is set on an assistant message when the server decided the
 * current model cannot complete this turn and the user needs to pick a
 * different one. Terminal: the turn is done, but the UI surfaces a
 * model-picker affordance instead of a generic error.
 */
export type ModelRequired = {
  reason: ModelSelectionReason;
  /** The OpenRouter slug that failed (e.g. "anthropic/claude-sonnet-4.6"). */
  failedModel: string;
  /** HTTP status code that drove the classification; 0 for non-provider errors. */
  statusCode: number;
  /** Human-readable explanation from the server, ready to display. */
  message: string;
};

/**
 * SummaryMeta is attached to messages with `kind === "summary"` — the
 * compaction markers inserted by the user-initiated "summarize and
 * continue" flow. The chip surfaces who summarized + how much it cost.
 */
export type SummaryMeta = {
  model?: string;
  promptTokens?: number;
  completionTokens?: number;
  costUsd?: number;
};

/**
 * ContextPressureNotice is set on the in-flight assistant message when the
 * prompt is approaching the model's context window (the server's
 * `fleet.context_pressure` event, #209). Non-terminal and informational — the
 * turn keeps streaming; the UI just surfaces a warning banner.
 */
export type ContextPressureNotice = {
  usedTokens: number;
  windowSize: number;
  /** Fraction of the window used, 0–1. */
  pct: number;
};

/**
 * ContextCompactedNotice is set when the server proactively summarized the
 * oldest history to make room (`fleet.context_compacted`, #209).
 */
export type ContextCompactedNotice = {
  removedTurns: number;
  summaryTokens: number;
  /**
   * Skills whose full instructions the summary kept (`kept_skills` on the
   * event, `skills` on a persisted compaction record), by name. Absent when
   * the summarized part read no skill.
   */
  keptSkills?: string[];
};

/** JSON shape of a `fleet.context_pressure` SSE event. */
export type ContextPressureEventPayload = {
  used_tokens?: number;
  window_size?: number;
  pct?: number;
};

/** JSON shape of a `fleet.context_compacted` SSE event. */
export type ContextCompactedEventPayload = {
  removed_turns?: number;
  summary_tokens?: number;
  /** Workspace paths of the skill files whose text the summary kept. */
  kept_skills?: string[];
  /** Why it fired; "elision" trims old tool results and writes no summary. */
  trigger?: string;
};

/** One persisted compaction record on a `turn_summary` entry (agentcore.CompactionRecord). */
type PersistedCompaction = {
  removed?: number;
  skills?: string[];
};

/**
 * skillNamesFromPaths turns kept skill file paths
 * (`user-skills/deal-quality-check/SKILL.md`) into skill names
 * (`deal-quality-check`), each once, in order.
 */
export function skillNamesFromPaths(paths: readonly unknown[] | undefined): string[] {
  const names: string[] = [];
  for (const p of paths ?? []) {
    if (typeof p !== "string") continue;
    const parts = p.split("/");
    const name = parts.length >= 2 ? parts[parts.length - 2] : "";
    if (name && !names.includes(name)) names.push(name);
  }
  return names;
}

/**
 * contextCompactedFromRecords rebuilds the compaction notice a turn showed
 * live from the compaction records its `turn_summary` persisted, so the note
 * is still there after a reload. Undefined when the turn did not compact.
 */
export function contextCompactedFromRecords(records: unknown): ContextCompactedNotice | undefined {
  if (!Array.isArray(records) || records.length === 0) return undefined;
  let removedTurns = 0;
  let paths: unknown[] = [];
  for (const r of records as PersistedCompaction[]) {
    if (!r || typeof r !== "object") continue;
    // The latest summary is what the live note showed (applyContextCompacted
    // replaces the note on each compaction), so reload shows the same.
    removedTurns = typeof r.removed === "number" && r.removed > 0 ? r.removed : 0;
    paths = Array.isArray(r.skills) ? r.skills : [];
  }
  const keptSkills = skillNamesFromPaths(paths);
  return { removedTurns, summaryTokens: 0, ...(keptSkills.length > 0 ? { keptSkills } : {}) };
}

/** NoticeContent.kind when an operator rolls out a model upgrade to existing chats. */
export const MODEL_UPGRADED_NOTICE_KIND = "model_upgraded";
/** NoticeContent.kind when an administrator's edit ended the chat's email grants (store.NoticeEmailGrantsEnded). */
export const EMAIL_GRANTS_ENDED_NOTICE_KIND = "email_grants_ended";

/** Structured form of an agent.EntryTypeNotice entry attached to a message. */
export type NoticeItem = {
  kind?: string;
  text: string;
  fromModel?: string;
  toModel?: string;
};

export type Message = {
  id: number;
  /**
   * The persisted DB messages.id this rendered message ends at — the MAX id of
   * the history entries grouped into it (#454). Only set for messages loaded
   * from server history; in-flight streamed messages have no DB id yet. It is
   * the branch point a "branch from here" action sends to the server. Undefined
   * = not yet persisted (cannot be a branch point).
   */
  dbId?: number;
  /**
   * When this message was stored, in milliseconds since the epoch: when a user
   * message was sent, when a reply was finished. From HistoryEntry.created_at
   * for loaded history (the newest entry grouped into the message); a turn
   * that just streamed sets it when its rows are persisted. Undefined when
   * unknown, and then no time is shown.
   */
  createdAt?: number;
  role: "assistant" | "user";
  /**
   * Optional discriminator. Absent (or "text") means a normal turn.
   * "summary" means the message is a compaction marker — the renderer
   * draws a distinct banner and pre-summary messages collapse behind
   * a "+ N earlier turns" expander. "approval_resume" is a user-role row
   * fleet wrote itself: the input of a turn it started after an approval
   * card was settled (docs/RESUME-AFTER-APPROVAL.md). "chat_patrol" is a
   * user-role row triggered automatically by an in-chat recurring patrol or
   * one-shot timer. Both render as notices, never as the user's bubble, and
   * offer no Edit.
   */
  kind?: "text" | "summary" | "approval_resume" | "chat_patrol" | "admin_message";
  /**
   * Notices fleet wrote into the conversation that are not a turn — e.g. an
   * automatic continue that was skipped or dropped by a restart, or an
   * operator model upgrade (history entries of type "notice"). Attached to the
   * assistant message they follow and rendered under it.
   */
  notices?: string[];
  noticeItems?: NoticeItem[];
  content: string;
  /**
   * Email of the user who sent this turn in a multiplayer chat. Present only
   * when recorded on the persisted or streamed user entry.
   */
  senderEmail?: string;
  /**
   * True when this user message was steered mid-turn into an already running
   * turn (#785). Tool traces and summaries stay scoped to the user who started
   * the turn (historyForParticipant).
   */
  steered?: boolean;
  /**
   * Server-injected context for a user turn — everything fleet appended to the
   * message before the model saw it (see HistoryEntry.injected_context). Never
   * part of `content`, which is what the user typed. The transcript renders it
   * as a collapsed note *outside* the user's bubble, because presenting it
   * inside reads as words the user wrote (QA finding #6).
   *
   * Empty/undefined for: assistant messages, legacy rows (pre-056, where the
   * blocks are still inside `content`), and turns with nothing injected.
   */
  injectedContext?: string;
  /**
   * Client-only: this user message's POST was refused (or never arrived), so
   * the server never took it. Never set on a history row — a refused message
   * is not persisted. Lets a generative-UI card tell a refused answer (stays
   * editable) from an accepted one whose turn then failed (stays answered).
   */
  notSent?: boolean;
  /**
   * Client-only: this tab sent the message, under this input_id. What the
   * server is asked by while its stored row is not known (tabOnly.ts).
   */
  sentAs?: string;
  /**
   * Client-only: this tab wrote the message while following a turn (a reply,
   * or a message steered into it); no load made it. Until its stored row is
   * known (dbId) only this tab has it, and a reload keeps it (tabOnly.ts).
   */
  madeHere?: boolean;
  state: MessageState;
  reasoning?: string;
  /**
   * Client-only: the text a live turn streamed in its earlier steps — the
   * model's narration ahead of each tool call — moved out of `content` when
   * the call arrived (turnNarration.ts). Rendered only under "Show details".
   * Never set on a history row: the server persists the final answer alone.
   */
  narration?: string;
  /**
   * Client-only: text.replace delivered the turn's authoritative answer, so
   * `content` is that answer rather than an in-progress step (turnNarration.ts).
   */
  finalAnswer?: boolean;
  toolCalls?: ToolCall[];
  pythonStreams?: PythonStream[];
  approvals?: Approval[];
  memoryProposals?: MemoryProposal[];
  /** Live only: the server's history does not hold these (keepLiveNotes). */
  autoSavedMemories?: AutoSavedMemory[];
  /** Live only, like autoSavedMemories. */
  connectorReauths?: ConnectorReauth[];
  summary?: TurnSummary;
  /** Populated when kind === "summary" — drives the summary banner chip. */
  summaryMeta?: SummaryMeta;
  /** true when the user stopped the turn mid-stream. */
  cancelled?: boolean;
  /** true when the turn ended with a server error. Distinct from cancelled. */
  failed?: boolean;
  /** Set while the server is retrying a transient failure; cleared on forward progress. */
  retrying?: RetryNotice;
  /** Set when the server asks the user to pick a different model. Terminal. */
  modelRequired?: ModelRequired;
  /** Set when the prompt is nearing the model's context window (#209). Non-terminal. */
  contextPressure?: ContextPressureNotice;
  /** Set when older context was proactively summarized to make room (#209). Informational. */
  contextCompacted?: ContextCompactedNotice;
  /** This patrol run saved notes the next one can start from. */
  carryForward?: boolean;
  /**
   * true for the empty reply a reload made to hold cards when the
   * conversation had no reply yet (attachTranscriptCards). It is not a reply:
   * once its last card moves to the turn's own reply (placeApproval,
   * placeMemoryProposal) it goes. Client-side only.
   */
  cardHolder?: boolean;
};

/**
 * RetryEventPayload is the JSON shape of a `turn.retry` SSE event. The
 * server emits these from fantasy's OnRetry callback — they are
 * informational, not terminal.
 */
export type RetryEventPayload = {
  status_code?: number;
  title?: string;
  message?: string;
  delay_ms?: number;
};

/**
 * ModelRequiredEventPayload is the JSON shape of a `turn.model_required`
 * SSE event. Terminal: the turn is done and the UI should reopen its
 * model picker.
 */
export type ModelRequiredEventPayload = {
  reason?: string;
  failed_model?: string;
  status_code?: number;
  message?: string;
  raw?: string;
};

const modelSelectionReasons: readonly ModelSelectionReason[] = [
  "context_too_large",
  "retry_exhausted",
  "credits_exhausted",
  "fatal",
];

function normaliseReason(raw: unknown): ModelSelectionReason {
  if (typeof raw === "string" && (modelSelectionReasons as readonly string[]).includes(raw)) {
    return raw as ModelSelectionReason;
  }
  return "fatal";
}

/**
 * applyRetryNotice marks a message as currently retrying. Pure so it can
 * be unit-tested without the component tree. The caller is responsible
 * for resetting the notice on the next forward-progress event.
 */
export function applyRetryNotice(message: Message, payload: RetryEventPayload): Message {
  return {
    ...message,
    retrying: {
      statusCode: typeof payload.status_code === "number" ? payload.status_code : 0,
      title: typeof payload.title === "string" ? payload.title : "",
      message: typeof payload.message === "string" ? payload.message : "",
      delayMs: typeof payload.delay_ms === "number" ? payload.delay_ms : 0,
    },
  };
}

/**
 * clearRetryNotice removes the retrying flag when forward progress resumes.
 * Safe to call on messages without a prior retry; returns the original
 * reference in that case to keep React reconciliation cheap.
 */
export function clearRetryNotice(message: Message): Message {
  if (!message.retrying) return message;
  const { retrying: _retrying, ...rest } = message;
  return rest;
}

/**
 * applyContextPressure attaches a context-window pressure warning to a message.
 * Pure so it can be unit-tested without the component tree.
 */
export function applyContextPressure(
  message: Message,
  payload: ContextPressureEventPayload,
): Message {
  return {
    ...message,
    contextPressure: {
      usedTokens: typeof payload.used_tokens === "number" ? payload.used_tokens : 0,
      windowSize: typeof payload.window_size === "number" ? payload.window_size : 0,
      pct: typeof payload.pct === "number" ? payload.pct : 0,
    },
  };
}

/**
 * applyContextCompacted records that older history was summarized to make room.
 * A compaction relieves the pressure, so any prior pressure warning is cleared.
 */
export function applyContextCompacted(
  message: Message,
  payload: ContextCompactedEventPayload,
): Message {
  const { contextPressure: _cleared, ...rest } = message;
  // An elision writes no summary: after a summary, the note stays the one that
  // summary showed (what a reload rebuilds from its record).
  if (payload.trigger === "elision" && message.contextCompacted) {
    return { ...rest, contextCompacted: message.contextCompacted };
  }
  // Each summary carries the skills it keeps, so the latest summary is the
  // current state: a later one may have had to drop a copy.
  const keptSkills = skillNamesFromPaths(Array.isArray(payload.kept_skills) ? payload.kept_skills : []);
  return {
    ...rest,
    contextCompacted: {
      removedTurns: typeof payload.removed_turns === "number" ? payload.removed_turns : 0,
      summaryTokens: typeof payload.summary_tokens === "number" ? payload.summary_tokens : 0,
      ...(keptSkills.length > 0 ? { keptSkills } : {}),
    },
  };
}

/**
 * applyModelRequired resolves a `turn.model_required` event onto the
 * assistant message: marks the turn done, flags it failed so existing
 * rendering stays consistent, and stashes the server's reason + human
 * copy for the model-picker banner.
 *
 * Also clears the retrying notice: turn.model_required supersedes any
 * in-flight retry (we've given up on this model).
 */
export const CREDITS_EXHAUSTED_MESSAGE =
  tr("You're out of included credits. Top up your API key, or contact licensing@elcanotek.com to add more credits and keep going.");

export function applyModelRequired(message: Message, payload: ModelRequiredEventPayload): Message {
  const statusCode = typeof payload.status_code === "number" ? payload.status_code : 0;
  let reason = normaliseReason(payload.reason);
  const remappedLegacy402 = reason === "fatal" && statusCode === 402;
  if (remappedLegacy402) {
    reason = "credits_exhausted";
  }
  const defaultMessage =
    reason === "credits_exhausted"
      ? CREDITS_EXHAUSTED_MESSAGE
      : tr("Pick a different model to continue.");
  const reported = typeof payload.message === "string" ? payload.message : "";
  const humanMessage = !remappedLegacy402 && reported ? localizeError(reported) : defaultMessage;
  // The server stores its sentence as the reply's text when nothing streamed.
  // Show the same words there as on the card, so the card does not repeat them
  // in a second language.
  const isServerSentence = reported.trim() !== "" && message.content.trim() === reported.trim();
  const { retrying: _retrying, ...rest } = message;
  return {
    ...rest,
    // Keep any streamed content so the user can still read whatever
    // the model produced before it gave up; fall back to the human
    // message when nothing came through.
    content: isServerSentence ? humanMessage : message.content || humanMessage,
    state: "done",
    failed: true,
    modelRequired: {
      reason,
      failedModel: typeof payload.failed_model === "string" ? payload.failed_model : "",
      statusCode,
      message: humanMessage,
    },
  };
}

/**
 * TurnOutcome is the body of `GET /api/conversations/:id/turns/:turnId`
 * (#1593): what the SERVER recorded about one turn, so the client can read an
 * outcome instead of inferring one from a liveness probe plus a transcript.
 *
 * `detail` is the terminal SSE frame's payload verbatim — the same JSON the
 * live stream carried — which is why applyTurnOutcome can hand a
 * `model_required` outcome straight to applyModelRequired.
 */
export type TurnOutcome = {
  state: "running" | "completed" | "failed" | "cancelled";
  /** "model_required" | "error" | "cancelled"; empty when the record does not say. */
  reason?: string;
  detail?: Record<string, unknown>;
  /** False on a running turn means the transcript does not hold its prompt yet. */
  user_committed?: boolean;
};

/**
 * applyTurnOutcome resolves a SERVER-REPORTED terminal outcome onto the
 * assistant slot a dead socket left open.
 *
 * The client reaches here having established that Postgres holds no answer for
 * the slot, which is ambiguous by construction: a turn that FAILED before it
 * could reply leaves exactly the transcript a turn that merely produced
 * nothing leaves. The outcome disambiguates it, and the slot must then say so
 * — a failure with no Retry is the wrong affordance, and a guessed
 * "the connection dropped" is the wrong cause.
 *
 * Only `failed` and `cancelled` reach here; `running` and `completed` are not
 * verdicts this helper's callers may stamp.
 */
export function applyTurnOutcome(
  message: Message,
  outcome: TurnOutcome,
): Message {
  if (outcome.reason === "model_required") {
    // The server gave up on the model and the user can fix it by picking
    // another — the same banner the live stream would have shown, recovered.
    return applyModelRequired(
      message,
      (outcome.detail ?? {}) as ModelRequiredEventPayload,
    );
  }
  const detail = outcome.detail ?? {};
  // turn.error carries `message`, turn.cancelled carries `reason`.
  const reported =
    typeof detail.message === "string" && detail.message.trim()
      ? localizeError(detail.message)
      : "";
  if (outcome.state === "cancelled") {
    return {
      ...clearRetryNotice(message),
      // Whatever streamed before the stop is still the best thing to show.
      content: message.content,
      state: "done",
      cancelled: true,
    };
  }
  return {
    ...clearRetryNotice(message),
    content:
      message.content ||
      reported ||
      tr("The turn ended before it could answer."),
    state: "done",
    failed: true,
  };
}

/**
 * SUMMARY_BOUNDARY is the history type of the CONTENT-FREE marker the server
 * puts where a compaction summary was, for a reader not allowed to see the
 * summary (the team view, a teammate's branch, a public link). A summary
 * starts a new rendered message, so the marker must too — otherwise the
 * replies either side would merge into one Markdown document and render (and
 * be parsed for outputs) differently than the owner's chat. Mirrors
 * agent.EntryTypeSummaryBoundary.
 */
export const SUMMARY_BOUNDARY = "summary_boundary";

export type HistoryEntry = {
  /**
   * Persisted messages.id, present on entries loaded from server history (#454).
   * Omitted (zero) on the write path. Threaded onto Message.dbId so a message can
   * be named as a branch point.
   */
  id?: number;
  role: "user" | "assistant" | "tool" | "system";
  type:
    | "text"
    | "reasoning"
    | "tool_call"
    | "tool_result"
    | "turn_summary"
    | "summary"
    | typeof NOTICE_ENTRY_TYPE
    | typeof SUMMARY_BOUNDARY;
  content: Record<string, unknown>;
  /**
   * The server-derived suffix for this turn, kept OUT of `content.text`
   * (migration 056; docs/ATTACHMENT-SCOPING.md, ADR-0058): the attachment
   * manifest, the workspace inventory, the shared file library announcement,
   * expanded `@file`/`@url` handles, the skill note, connector hints.
   *
   * Owner-facing `GET /conversations/{id}` only — omitted when empty, and
   * present only on user `text` entries. It is context fleet added, not words
   * the user wrote, so the transcript renders it outside the user's bubble.
   *
   * Rows written before migration 056 carry it empty with the blocks still
   * inside `content.text`. Those render exactly as they always did: we do NOT
   * try to parse the markers back out of legacy text (a half-parsed bubble is
   * worse than an honest historical one, and the server deliberately did not
   * rewrite history).
   */
  injected_context?: string;
  /**
   * messages.created_at, Unix seconds: a turn's user entry is written when the
   * turn starts and the rest when it ends. `GET /conversations/{id}` only.
   */
  created_at?: number;
};

/** HistoryEntry.created_at as Message.createdAt (ms), or undefined when absent. */
const entryTime = (e: HistoryEntry): number | undefined =>
  typeof e.created_at === "number" && e.created_at > 0 ? e.created_at * 1000 : undefined;

/**
 * stampEntry records on an assistant message one more history entry grouped
 * into it: dbId is the MAX entry id it spans, createdAt the newest entry's time.
 *
 * A tool_result does not move the time (`time: false`). Inside a turn it is
 * written in the same batch as the entries around it, so it adds nothing; the
 * one that differs is an approval settled after its turn ended, appended
 * out-of-band at the time of the click, which would otherwise make a reply
 * read as finished hours later, or restamp whichever reply is open.
 */
const stampEntry = (m: Message, e: HistoryEntry, opts: { time?: boolean } = {}): void => {
  m.dbId = Math.max(m.dbId ?? 0, e.id ?? 0) || undefined;
  if (opts.time === false) return;
  m.createdAt = Math.max(m.createdAt ?? 0, entryTime(e) ?? 0) || undefined;
};

/**
 * historyToMessages replays a chat-server history (flat list of event rows)
 * into the UI's grouped Message shape.
 *
 * Invariants:
 *   - A user `text` row always opens a new Message.
 *   - Assistant `text`, `reasoning`, `tool_call`, and `tool_result` rows are
 *     coalesced into the current assistant Message; if none is open we start
 *     one so orphan rows still render.
 *   - Tool results match back to their Tool call by id; a missing tool call
 *     does NOT create one retroactively (keeps parity with the live stream).
 *   - run_python results additionally become a pythonStreams entry so the
 *     UI renders them in a monospace block.
 *   - A `turn_summary` with `cancelled` marks its Message cancelled, exactly
 *     as the live `turn.cancelled` event does, so a stopped turn reads as
 *     stopped after a reload.
 */
/** TextContent.kind of a turn fleet started after an approval card was settled. */
export const APPROVAL_RESUME_KIND = "approval_resume";
/** TextContent.kind of a turn fleet started from an in-chat patrol or timer. */
export const CHAT_PATROL_KIND = "chat_patrol";
/**
 * TextContent.kind of a message an administrator sent into the chat with the
 * admin tools (ADR-0115): the turn ran as the chat's owner, and admin_email
 * names the administrator.
 */
export const ADMIN_MESSAGE_KIND = "admin_message";

/**
 * adminMessageBody returns the administrator's own words from an admin
 * message's turn input, without the header and footer fleet wraps them in for
 * the model (store.AdminMessageInputText).
 */
export function adminMessageBody(text: string): string {
  let body = text.trim();
  if (body.startsWith("[Message from an administrator:")) {
    const nl = body.indexOf("\n");
    body = nl >= 0 ? body.slice(nl + 1) : "";
  }
  const footer = body.lastIndexOf("\n\n(Sent by a Fleet administrator of this workspace");
  if (footer >= 0) body = body.slice(0, footer);
  return body.trim();
}

/**
 * isResendablePrompt answers: may Retry or Edit re-send this user-role row as
 * a new prompt from the chat's owner?
 *
 * Both delete the turn (`/truncate?mode=edit_last`) and post the row's text to
 * /api/chat as an ordinary turn, which carries no kind. That is honest only
 * for words a person typed or sent from a card. A turn fleet started itself
 * (approval_resume, chat_patrol) or a message an administrator sent
 * (admin_message, ADR-0115) would lose its kind on the way: fleet's wrapper
 * text would come back as the owner's own bubble, the administrator's
 * provenance would be deleted with the row, and the turn would run without the
 * limits the server keys on its kind (an admin message's Manual approvals and
 * no session pre-approvals; no optional connectors on an unattended turn).
 * So only a plain turn qualifies, and a kind added later is refused until it
 * is listed here.
 *
 * It must also be the viewer's own turn. The re-send runs as whoever presses
 * the button, so a teammate's turn in a Multiplayer chat would come back
 * under the owner's name and run with the owner's connections, memories,
 * session pre-approvals and approval mode, where the teammate's own turn ran
 * with theirs and always in Manual (prepareTurnExecutionContext and
 * newTurnStager in internal/httpapi/chat.go). A Multiplayer chat stamps every
 * user turn with its sender, the owner's included, so the test is "no sender,
 * or the viewer", never "no sender"; with no viewer known, a turn that names
 * a sender is refused.
 */
export function isResendablePrompt(message: Message, viewerEmail: string | undefined): boolean {
  if (message.role !== "user" || (message.kind !== undefined && message.kind !== "text")) return false;
  const sender = (message.senderEmail ?? "").trim().toLowerCase();
  return sender === "" || sender === (viewerEmail ?? "").trim().toLowerCase();
}

/**
 * turnOpeningIndex answers, for a message steered into a running turn
 * (Message.steered), where the turn it was steered into starts: the index of
 * the nearest earlier user message that was not itself steered, or -1 when
 * the transcript does not hold it. Edit and Retry of a steered message keep
 * that opening prompt and replace the rest of its turn (resendPlan in
 * useTurnStream).
 */
export function turnOpeningIndex(messages: readonly Message[], idx: number): number {
  for (let i = idx - 1; i >= 0; i--) {
    if (messages[i].role === "user" && !messages[i].steered) return i;
  }
  return -1;
}

/**
 * isResendableAt answers isResendablePrompt for messages[idx] in its place in
 * the transcript. A steered message's re-send also replaces the rest of the
 * turn it was steered into, so that turn must be the viewer's own prompt too:
 * a turn fleet started (a patrol run, an approval resume), an administrator's
 * message or a teammate's turn would lose its reply and be left unanswered
 * ahead of an ordinary owner turn, without the limits its kind carries. A
 * steered message whose turn is not in the transcript is refused.
 */
export function isResendableAt(messages: readonly Message[], idx: number, viewerEmail: string | undefined): boolean {
  const message = messages[idx];
  if (!message || !isResendablePrompt(message, viewerEmail)) return false;
  if (!message.steered) return true;
  const opening = turnOpeningIndex(messages, idx);
  return opening >= 0 && isResendablePrompt(messages[opening], viewerEmail);
}
/** agent.EntryTypeNotice: a UI-only note fleet wrote into the conversation. */
export const NOTICE_ENTRY_TYPE = "notice";

/** One in-chat recurring patrol or one-shot timer schedule attached to a conversation. */
export type ChatSchedule = {
  id: string;
  conversation_id: string;
  user_email?: string;
  title: string;
  prompt: string;
  kind: "patrol" | "timer";
  cron?: string;
  cron_expr?: string;
  timezone?: string;
  duration_seconds?: number;
  status: "active" | "paused" | "completed" | "cancelled";
  next_run_at: number;
  last_run_at?: number;
  run_count: number;
  max_runs?: number;
  /** Every run is sent the whole chat; left out when it is not. */
  full_history?: boolean;
  created_at?: number;
  updated_at?: number;
  /**
   * The sha256 of the whole name and instructions (browserChatSchedule,
   * chat_schedules.go). A chat_patrol card compares a call's values with
   * these by digest, since it shows long ones cut.
   */
  title_sha256?: string;
  prompt_sha256?: string;
} & PatrolHealth;

/** When this copy of a schedule was last changed, as far as it says. */
function scheduleStamp(s: ChatSchedule): number {
  return Math.max(s.updated_at ?? 0, s.last_run_at ?? 0, s.last_result_at ?? 0);
}

/**
 * isStaleScheduleList: `incoming` holds an older copy of a schedule than
 * `shown` does, or one of the same second that says something else, so it
 * cannot replace it. Opening a chat replays its last turn, whose
 * patrol.updated has the list from when the run was delivered: active still,
 * though the run's end may have paused it since.
 */
export function isStaleScheduleList(incoming: ChatSchedule[], shown: ChatSchedule[]): boolean {
  return incoming.some((s) => {
    const have = shown.find((x) => x.id === s.id);
    if (!have) return false;
    const [a, b] = [scheduleStamp(s), scheduleStamp(have)];
    return a < b || (a === b && a > 0 && (s.status !== have.status || (s.last_result ?? "") !== (have.last_result ?? "")));
  });
}

export function historyToMessages(entries: HistoryEntry[]): Message[] {
  const messages: Message[] = [];
  let current: Message | null = null;
  let nextId = 1;

  // Tool results whose id matched no tool_call in the message that was open
  // when we processed them. Most are genuine orphans (dropped — see the
  // "no retroactive creation" invariant). But an approval resolution
  // (send_email / bash) is appended out-of-band with the ORIGINAL tool_call
  // id when the user clicks Send: if they click before the turn that issued
  // the call has been persisted, that resolution row lands BEFORE its own
  // tool_call in id order. A single forward pass would drop it and the chip
  // would stay stuck on "APPROVAL_REQUIRED" even though the send succeeded
  // ("looks like nothing happened"). We re-apply these against tool_calls in
  // ANY message in a post-pass below.
  const orphanResults: Array<{ id: string; name: string; text: string; is_err: boolean; card?: unknown; not_run?: unknown }> = [];

  const flush = () => {
    if (current) {
      messages.push(current);
      current = null;
    }
  };

  for (const e of entries) {
    if (e.type === "text" && e.role === "user") {
      flush();
      // `injected_context` is omitted when empty, so normalise absent/blank to
      // undefined: the renderer's "is there a note to show?" test is then a
      // plain truthiness check, and a whitespace-only column value (nothing a
      // reader could learn from) never draws an empty disclosure.
      const injected = String(e.injected_context ?? "");
      const userContent = e.content as {
        text?: string;
        kind?: string;
        sender_email?: string;
        admin_email?: string;
        steered?: boolean;
      };
      // An admin message names its administrator in admin_email (the turn
      // itself is the owner's, so it carries no sender_email).
      const senderEmail =
        typeof userContent.admin_email === "string" && userContent.admin_email.trim()
          ? userContent.admin_email.trim()
          : typeof userContent.sender_email === "string" &&
        userContent.sender_email.trim()
          ? userContent.sender_email.trim()
          : undefined;
      messages.push({
        id: nextId++,
        dbId: e.id,
        // A steered message is stored with the rest of its turn, when the turn
        // ends, so its row's time is not when it was sent: it shows none.
        createdAt: userContent.steered === true ? undefined : entryTime(e),
        role: "user",
        content: String(userContent.text ?? ""),
        ...(senderEmail ? { senderEmail } : {}),
        ...(userContent.steered === true ? { steered: true } : {}),
        injectedContext: injected.trim() ? injected : undefined,
        // A turn fleet started itself after an approval card was settled or
        // when an in-chat patrol/timer fired: the row is fleet's notice, not
        // the user's words.
        ...(userContent.kind === APPROVAL_RESUME_KIND
          ? { kind: APPROVAL_RESUME_KIND }
          : userContent.kind === CHAT_PATROL_KIND
            ? { kind: CHAT_PATROL_KIND }
            : userContent.kind === ADMIN_MESSAGE_KIND
              ? { kind: ADMIN_MESSAGE_KIND }
              : {}),
        state: "done",
      });
      continue;
    }
    if (e.type === NOTICE_ENTRY_TYPE) {
      // A UI-only note fleet wrote (agent.EntryTypeNotice), e.g. an automatic
      // continue that was skipped or a model upgrade rollout. It is not a turn
      // and not the user's words, so it never opens a user row: it rides on the
      // assistant message it follows, which keeps every user-turn count unchanged.
      const noticeContent = e.content as {
        kind?: string;
        text?: string;
        from_model?: string;
        to_model?: string;
      };
      const text = String(noticeContent.text ?? "").trim();
      if (!text) continue;
      if (!current) {
        current = { id: nextId++, role: "assistant", content: "", state: "done" };
      }
      const kind = typeof noticeContent.kind === "string" && noticeContent.kind.trim()
        ? noticeContent.kind.trim()
        : undefined;
      const fromModel = typeof noticeContent.from_model === "string" && noticeContent.from_model.trim()
        ? noticeContent.from_model.trim()
        : undefined;
      const toModel = typeof noticeContent.to_model === "string" && noticeContent.to_model.trim()
        ? noticeContent.to_model.trim()
        : undefined;
      current.notices = [...(current.notices ?? []), text];
      current.noticeItems = [
        ...(current.noticeItems ?? []),
        {
          ...(kind ? { kind } : {}),
          text,
          ...(fromModel ? { fromModel } : {}),
          ...(toModel ? { toModel } : {}),
        },
      ];
      continue;
    }
    if (e.type === "text" && e.role === "assistant") {
      if (!current) {
        current = { id: nextId++, role: "assistant", content: "", state: "done" };
      }
      // Track the highest persisted messages.id in this assistant group as its
      // branch point (#454); undefined until a persisted entry contributes one.
      stampEntry(current, e);
      // Separate rows are separately written text (journal recovery flushes
      // one per step), so they join as paragraphs, never "deal.Found it."
      current.content = joinTextSegments(
        current.content,
        String((e.content as { text?: string }).text ?? ""),
      );
      continue;
    }
    if (e.type === "reasoning") {
      if (!current) {
        current = { id: nextId++, role: "assistant", content: "", state: "done" };
      }
      // Track the highest persisted messages.id in this assistant group as its
      // branch point (#454); undefined until a persisted entry contributes one.
      stampEntry(current, e);
      const txt = String((e.content as { text?: string }).text ?? "");
      current.reasoning = joinTextSegments(current.reasoning ?? "", txt);
      continue;
    }
    if (e.type === "tool_call") {
      if (!current) {
        current = { id: nextId++, role: "assistant", content: "", state: "done" };
      }
      // Track the highest persisted messages.id in this assistant group as its
      // branch point (#454); undefined until a persisted entry contributes one.
      stampEntry(current, e);
      const c = e.content as { id: string; name: string; input: string };
      const tc: ToolCall = { id: c.id, name: c.name, input: c.input, state: "done" };
      current.toolCalls = [...(current.toolCalls ?? []), tc];
      continue;
    }
    if (e.type === SUMMARY_BOUNDARY) {
      // A content-free stand-in for a summary the reader may not see (a
      // teammate's branch, agent.EntryTypeSummaryBoundary). It renders as
      // nothing — it only ends the assistant message in flight, exactly
      // where the owner's chat ends it at the summary banner.
      flush();
      continue;
    }
    if (e.type === "summary") {
      // Compaction marker — flush whatever assistant turn was in
      // flight and emit the summary as its own banner-style message
      // so the UI can render a distinct chrome (and collapse the
      // pre-summary scroll behind a "+ N earlier turns" expander).
      flush();
      const c = e.content as {
        text?: string;
        model?: string;
        prompt_tokens?: number;
        completion_tokens?: number;
        cost_usd?: number;
      };
      messages.push({
        id: nextId++,
        dbId: e.id,
        createdAt: entryTime(e),
        role: "assistant",
        kind: "summary",
        content: String(c.text ?? ""),
        state: "done",
        summaryMeta: {
          model: c.model,
          promptTokens: c.prompt_tokens,
          completionTokens: c.completion_tokens,
          costUsd: c.cost_usd,
        },
      });
      continue;
    }
    if (e.type === "turn_summary") {
      if (!current) {
        current = { id: nextId++, role: "assistant", content: "", state: "done" };
      }
      // Track the highest persisted messages.id in this assistant group as its
      // branch point (#454); undefined until a persisted entry contributes one.
      stampEntry(current, e);
      const c = e.content as {
        cost_usd?: number;
        prompt_tokens?: number;
        prompt_tokens_last_step?: number;
        completion_tokens?: number;
        cached_tokens?: number;
        cache_creation_tokens?: number;
        duration_ms?: number;
        cancelled?: boolean;
        failure?: ModelRequiredEventPayload;
        model?: string;
        compactions?: unknown;
        carry_forward?: unknown;
      };
      current.summary = {
        costUsd: c.cost_usd ?? 0,
        promptTokens: c.prompt_tokens ?? 0,
        promptTokensLastStep: c.prompt_tokens_last_step,
        completionTokens: c.completion_tokens ?? 0,
        cachedTokens: c.cached_tokens ?? 0,
        cacheCreationTokens: c.cache_creation_tokens ?? 0,
        durationMs: c.duration_ms ?? 0,
        cancelled: c.cancelled,
        model: c.model,
      };
      // The summary's flag is the only durable record that the turn was
      // stopped: nothing else in history marks a stop (no error row, often no
      // text at all), and turn_events is not part of history. The live
      // `turn.cancelled` handler marks BOTH the summary and the message, so
      // replay must too. Marking only the summary left the message looking
      // like a completed turn, and the transcript then said "The assistant
      // finished without a written reply." about a turn the user had stopped.
      // Text that streamed before the stop is kept, as it is live. The same
      // summary is written for a turn the platform ended early — the per-turn
      // time or cost/token limit — and those read "Turn stopped." live too.
      // Startup recovery also writes one under a turn a server restart
      // interrupted (recorded server-side as an error): it reads as stopped
      // here, and its "interrupted" note above says why.
      if (c.cancelled === true) current.cancelled = true;
      // The live "Older context was summarized" note comes from an event that
      // is not part of history; the turn's compaction records are, so the note
      // (and the skills it kept) survive a reload.
      const compacted = contextCompactedFromRecords(c.compactions);
      if (compacted) current.contextCompacted = compacted;
      if (c.carry_forward) current.carryForward = true;
      // A turn whose provider failed after a tool ran keeps those tool records
      // and closes with the turn.model_required card it showed live. Without
      // this the reload read as a finished turn with no reply.
      if (c.failure && typeof c.failure === "object") {
        current = applyModelRequired(current, c.failure);
      }
      continue;
    }

    if (e.type === "tool_result") {
      if (!current) {
        current = { id: nextId++, role: "assistant", content: "", state: "done" };
      }
      // Track the highest persisted messages.id in this assistant group as its
      // branch point (#454); undefined until a persisted entry contributes one.
      stampEntry(current, e, { time: false });
      const c = e.content as { id: string; name: string; text: string; is_err: boolean; card?: unknown; not_run?: unknown };
      if ((current.toolCalls ?? []).some((t) => t.id === c.id)) {
        current.toolCalls = applyToolResult(current.toolCalls ?? [], c.id, (t) => withResult(t, c));
      } else {
        // No matching call in the open message — defer to the post-pass,
        // which resolves it against tool_calls in any message (or drops it
        // if there's genuinely no matching call anywhere).
        orphanResults.push(c);
      }
      if (c.name === "run_python" && c.text) {
        current.pythonStreams = [
          ...(current.pythonStreams ?? []),
          parsePythonStream(c.text),
        ];
      }
      continue;
    }
  }
  flush();

  // Resolve out-of-order tool results (see orphanResults above). Scan every
  // message's tool calls for the matching id and overwrite its result —
  // an appended approval resolution is the authoritative final outcome, so
  // it wins over the inline "APPROVAL_REQUIRED" placeholder the call landed
  // with. Results that match no call anywhere stay dropped, preserving the
  // "no retroactive creation" invariant.
  for (const c of orphanResults) {
    for (const m of messages) {
      if (!m.toolCalls?.some((t) => t.id === c.id)) continue;
      m.toolCalls = applyToolResult(m.toolCalls, c.id, (t) => withResult(t, c));
      break;
    }
  }

  return messages;
}

/**
 * Applies one result to the call it answers. A provider may reuse a call id
 * within a turn, so a result goes to the FIRST call with that id that has no
 * result yet: each occurrence keeps its own result (and, for a by-reference
 * show_ui card, its own spec). When every call with the id already has one,
 * the result replaces them all, as before: an appended approval resolution is
 * the authoritative outcome over the placeholder the call landed with.
 */
export function applyToolResult(calls: ToolCall[], id: string, apply: (t: ToolCall) => ToolCall): ToolCall[] {
  const open = calls.findIndex((t) => t.id === id && t.resultText === undefined);
  return calls.map((t, i) => ((open >= 0 ? i === open : t.id === id) ? apply(t) : t));
}

/**
 * The calls a live tool.result applies to. A result that carries its call's
 * `input` is a card another participant's turn showed: that turn's tool.call
 * frames never reach this viewer, so when no call is waiting for the result
 * the call is added here, pending, for applyToolResult to settle.
 */
export function cardCallFromResult(
  calls: ToolCall[],
  p: { id: string; name: string; input?: string },
): ToolCall[] {
  if (typeof p.input !== "string") return calls;
  if (calls.some((t) => t.id === p.id && t.resultText === undefined)) return calls;
  return [...calls, { id: p.id, name: p.name, input: p.input, state: "pending" }];
}

/**
 * A tool call with its persisted result applied: the text, the state, and a
 * by-reference show_ui card's validated spec when the row carries one.
 */
function withResult(t: ToolCall, c: { text: string; is_err: boolean; card?: unknown; not_run?: unknown }): ToolCall {
  const next: ToolCall = { ...t, resultText: c.text, state: c.is_err ? "error" : "done" };
  if (typeof c.card === "string" && c.card) next.card = c.card;
  // The flag belongs to this result: one that replaces it says afresh.
  delete next.notRun;
  if (c.not_run === true) next.notRun = true;
  return next;
}

/** Map an MCP tool name like `mcp_explorer_search_emails` or `mcp_email_search_emails` to a display string. */
export function prettyToolName(name: string): string {
  if (name.startsWith("mcp_explorer_")) return name.replace("mcp_explorer_", "explorer: ");
  if (name.startsWith("mcp_email_")) return name.replace("mcp_email_", "email: ");
  if (name.startsWith("mcp_sendgrid_")) return name.replace("mcp_sendgrid_", "sendgrid: ");
  if (name.startsWith("mcp_")) return name.replace(/^mcp_/, "");
  return name;
}

function humanize(token: string): string {
  const spaced = token.replace(/_/g, " ").trim();
  if (!spaced) return spaced;
  return spaced.charAt(0).toUpperCase() + spaced.slice(1);
}

// SSP MCPs follow a `mcp_<server>_<short_prefix>_<rest>` pattern where
// the short prefix duplicates the server name (e.g.
// `mcp_pubmatic_pm_run_standard_report`,
// `mcp_indexexchange_ix_list_report_files`). Stripping both prefixes
// and prepending a clean display name keeps the indicator readable —
// without this we get "Pubmatic pm run standard report" which is
// triple-redundant.
//
// These are the ONLY tool-name prefixes fleet strips: a prefix is removed
// only for a known SSP, never inferred, because a bundle's own connector can
// have an action that merely starts with a short word (spacelift's
// `set_variable` is not "Variable"). Each list is the prefixes the SSP's
// tools actually use, checked against elcano-config main (296f705c,
// mcp/*_mcp.py): xandr's few unprefixed tools (create_…, get_…) keep their
// names whole.
const sspPrefixes: Array<{ match: string; tools: string[]; display: string }> = [
  { match: "mcp_pubmatic_", tools: ["pm_"], display: "PubMatic" },
  { match: "mcp_indexexchange_", tools: ["ix_"], display: "Index Exchange" },
  { match: "mcp_magnite_", tools: ["magnite_"], display: "Magnite" },
  { match: "mcp_xandr_", tools: ["xandr_"], display: "Xandr" },
  { match: "mcp_medianet_", tools: ["mn_", "medianet_"], display: "Media.net" },
  { match: "mcp_openx_", tools: ["ox_"], display: "OpenX" },
  { match: "mcp_triplelift_", tools: ["tl_"], display: "TripleLift" },
  { match: "mcp_equativ_", tools: ["eq_"], display: "Equativ" },
  { match: "mcp_nexxen_", tools: ["nx_"], display: "Nexxen" },
];

/**
 * Fleet's known SSP connector: its display name and the short prefix its
 * tools repeat. A bundle's server id may carry the conventional `_mcp`
 * suffix (`magnite_mcp`): it names the same SSP.
 */
export function sspConnector(server: string): { display: string; toolPrefixes: string[] } | undefined {
  const base = server.endsWith("_mcp") ? server.slice(0, -"_mcp".length) : server;
  const hit = sspPrefixes.find((p) => p.match === `mcp_${base}_`);
  return hit ? { display: hit.display, toolPrefixes: [...hit.tools] } : undefined;
}

type NamedCall = { name: string; input?: string };

function jsonRecord(value: unknown): Record<string, unknown> | null {
  return value !== null && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : null;
}

function parseRecord(raw: string | undefined): Record<string, unknown> | null {
  if (!raw) return null;
  try {
    return jsonRecord(JSON.parse(raw));
  } catch {
    return null;
  }
}

// The tool a call runs and the arguments it gets. A connector tool loaded on
// demand is dispatched through the `tool_call` bridge, with both in its input
// (the arguments sometimes in a one-element array, which the server repairs).
function resolveCall(tc: NamedCall): { name: string; args: Record<string, unknown> | null } {
  const input = parseRecord(tc.input);
  if (tc.name !== "tool_call") return { name: tc.name, args: input };
  const inner = typeof input?.name === "string" ? input.name.trim() : "";
  if (!inner) return { name: tc.name, args: null };
  const args = input?.arguments;
  return { name: inner, args: jsonRecord(Array.isArray(args) && args.length === 1 ? args[0] : args) };
}

/**
 * The tool a call runs: the one behind the `tool_call` bridge, since "Tool
 * call" tells a person nothing. Mirrors agentcore's bridgedToolName.
 */
export function effectiveToolName(tc: NamedCall): string {
  return tc.name === "tool_call" ? resolveCall(tc).name : tc.name;
}

const MAX_QUERY_CHARS = 28;
const MAX_FILE_CHARS = 40;

// One short line of model-written text: no line breaks or invisible control
// characters (a bidi override would reorder the label), cut on a whole
// character.
function snippet(value: unknown, max: number): string {
  if (typeof value !== "string") return "";
  const chars = Array.from(value.replace(/[\p{C}\s]+/gu, " ").trim());
  return chars.length <= max ? chars.join("") : `${chars.slice(0, max - 1).join("").trimEnd()}…`;
}

const fileName = (args: Record<string, unknown>) =>
  typeof args.path === "string" ? snippet(args.path.split(/[\\/]/).filter(Boolean).pop(), MAX_FILE_CHARS) : "";

// The host alone: a path or a query string can carry a token, and so can the
// user part of an address.
function webHost(value: unknown): string {
  if (typeof value !== "string") return "";
  try {
    const url = new URL(value);
    return url.protocol === "https:" || url.protocol === "http:" ? snippet(url.hostname, MAX_FILE_CHARS) : "";
  } catch {
    return "";
  }
}

/**
 * What one call is on, from its input: a file's name (never its folders), a
 * search's first words, a site's host. Only the inputs listed here are shown,
 * because this line is in the default view; any other call reads as its
 * humanToolLabel.
 */
export function toolCallLabel(tc: NamedCall): string {
  const { name, args } = resolveCall(tc);
  const plain = humanToolLabel(name);
  if (!args) return plain;
  const file = fileName(args);
  const host = webHost(args.url);
  // Explorer's email search takes its words as `query` or `keywords`.
  const words = args.query || args.keywords;
  const query = snippet(Array.isArray(words) ? words.join(", ") : words, MAX_QUERY_CHARS);
  switch (name) {
    case "view_file":
      return file ? tr("Reading {0}", [file]) : plain;
    case "edit_file":
      return file ? tr("Editing {0}", [file]) : plain;
    case "write_file":
      return file ? tr("Writing {0}", [file]) : plain;
    case "xlsx_workbook":
      if (!file) return plain;
      return args.action === "inspect" ? tr("Reading {0}", [file]) : tr("Updating {0}", [file]);
    case "web_fetch":
      return host ? tr("Fetching {0}", [host]) : plain;
    case "download_url":
      return host ? tr("Downloading from {0}", [host]) : plain;
    case "web_search":
    case "smart_search":
      return query ? tr("Searching the web for “{0}”", [query]) : plain;
    case "mcp_explorer_search_emails":
    case "mcp_explorer_search_emails_fuzzy":
    case "mcp_email_search_emails":
      return query ? tr("Searching inbox for “{0}”", [query]) : plain;
    case "mcp_fastio_helpers_find":
      return query ? tr("Searching Fast.io for “{0}”", [query]) : plain;
  }
  return plain;
}

/**
 * One line for what a live turn is on, "" before its first call. It covers
 * every call still waiting for its result, or the newest call when none is, so
 * the moment between a result and the next call keeps its context.
 *
 * One call says what it is on (toolCallLabel). Calls running together stay
 * short: those that read the same are counted once ("Searching inbox (3)"),
 * two kinds are both named, and past two the first is named with how many more
 * calls run beside it.
 */
export function toolActivityLabel(calls: readonly ToolCall[]): string {
  const pending = calls.filter((tc) => tc.state === "pending");
  const live = pending.length > 0 ? pending : calls.slice(-1);
  if (live.length === 1) return toolCallLabel(live[0]);
  const counts = new Map<string, number>();
  for (const tc of live) {
    const label = humanToolLabel(effectiveToolName(tc));
    counts.set(label, (counts.get(label) ?? 0) + 1);
  }
  const labels = [...counts].map(([label, n]) => (n > 1 ? `${label} (${formatNumber(n)})` : label));
  if (labels.length <= 2) return labels.join(" · ");
  const [firstCount] = counts.values();
  return tr("{0} +{1} more", [labels[0], formatNumber(live.length - firstCount)]);
}

const MAX_RECENT_STEPS = 3;

/**
 * The last few steps a live turn has finished, oldest first, for the default
 * view's list above the status line. Only calls that worked are steps: one that
 * failed, was not run or waits on an approval card gets no check mark. Calls in
 * a row to the same kind of tool are one step with a count. `statusNamesLast`
 * says the status line is showing the newest call (toolActivityLabel between
 * calls), which is then left out here.
 */
export function recentSteps(calls: readonly ToolCall[], statusNamesLast: boolean): { id: string; label: string }[] {
  const between = statusNamesLast && !calls.some((tc) => tc.state === "pending");
  const steps: { id: string; label: string; kind: string; n: number }[] = [];
  for (const tc of between ? calls.slice(0, -1) : calls) {
    if (tc.state !== "done") continue;
    const kind = humanToolLabel(effectiveToolName(tc));
    const last = steps.at(-1);
    if (last?.kind === kind) {
      last.n += 1;
      last.label = `${kind} (${formatNumber(last.n)})`;
    } else {
      // A provider may reuse a call id within a turn, so the place counts too.
      steps.push({ id: `${steps.length}:${tc.id}`, label: toolCallLabel(tc), kind, n: 1 });
    }
  }
  return steps.slice(-MAX_RECENT_STEPS).map(({ id, label }) => ({ id, label }));
}

// Connectors whose tools are named after a product: "<product> <action>", as
// the SSPs above. Product names are not translated.
const productPrefixes: Array<{ match: string; display: string }> = [
  { match: "mcp_fast_io_", display: "Fast.io" },
  { match: "mcp_fastio_helpers_", display: "Fast.io" },
  { match: "mcp_microsoft-365_", display: "Microsoft 365" },
  { match: "mcp_microsoft_365_", display: "Microsoft 365" },
  // Before mcp_pages_: its server id is `pages_refresh`.
  { match: "mcp_pages_refresh_", display: "Pages" },
  { match: "mcp_pages_", display: "Pages" },
  { match: "mcp_keel_", display: "Keel" },
  { match: "mcp_lens_", display: "Lens" },
];

// Fast.io actions with a phrase of their own. `storage` and `share` pick what
// they do (list, move, delete) in their input, so they claim nothing specific.
function fastIoLabel(action: string): string | null {
  switch (action) {
    case "find":
    case "search":
    case "resolve_path":
      return tr("Searching Fast.io");
    case "list_partitions":
    case "workspace_info":
    case "workspace":
      return tr("Checking Fast.io folders");
    case "download":
    case "download_partitions":
      return tr("Downloading Fast.io data");
    case "upload":
    case "upload_file":
    case "upload_chunked":
    case "web_import":
      return tr("Uploading to Fast.io");
    case "storage":
    case "share":
      return tr("Working in Fast.io");
  }
  return null;
}

function outboundEmailLabel(action: string): string {
  if (action === "send_email") return tr("Sending email");
  if (action === "render_email") return tr("Rendering email");
  if (action.startsWith("validate_") || action.startsWith("check_")) return tr("Validating email");
  return tr("Preparing email");
}

/**
 * Human-readable, present-progressive label for the thinking indicator.
 * Distinct from `prettyToolName` (used in chips) because the indicator sits
 * next to a natural-language task title and should read like prose.
 */
export function humanToolLabel(name: string): string {
  switch (name) {
    case "view_file":
      return tr("Reading file");
    case "find_files":
      return tr("Finding files");
    case "search_files":
      return tr("Searching files");
    case "edit_file":
      return tr("Editing file");
    case "write_file":
      return tr("Writing file");
    case "run_python":
      return tr("Running Python");
    case "bash":
      return tr("Running shell");
    case "task_tracker":
      return tr("Updating plan");
    case "web_fetch":
      return tr("Fetching page");
    case "smart_search":
    case "web_search":
      return tr("Searching the web");
    case "tool_search":
      return tr("Finding the right tool");
    case "tool_describe":
      return tr("Checking tool options");
    case "tool_call":
      // Only a bridge call whose input names no tool gets here (effectiveToolName).
      return tr("Using a tool");
    case "xlsx_workbook":
      return tr("Working on spreadsheet");
    case "preview_email":
      return tr("Previewing email");
    case "download_url":
      return tr("Downloading file");
    case "show_ui":
      return tr("Building view");
    case "generate_image":
      return tr("Creating image");
    case "playwright_browser":
      return tr("Using the browser");
    case "manage_tasks":
      return tr("Checking scheduled tasks");
    case "schedule_task":
    case "create_task":
      return tr("Scheduling task");
    case "memory":
    case "save_memory":
      return tr("Checking memory");
    case "propose_memory":
      return tr("Suggesting a memory");
    case "chat_patrol":
      return tr("Configuring in-chat patrol");
    case "mcp_email_send_email":
      return tr("Sending email");
    case "mcp_email_search_emails":
    case "mcp_explorer_search_emails":
    case "mcp_explorer_search_emails_fuzzy":
      return tr("Searching inbox");
  }
  for (const { match, tools, display } of sspPrefixes) {
    if (!name.startsWith(match)) continue;
    // A bundle's server id may carry the `_mcp` suffix
    // (mcp_magnite_mcp_magnite_get_deal): it is part of the id, not the action.
    let rest = name.slice(match.length).replace(/^mcp_/, "");
    for (const tp of tools) {
      if (rest.startsWith(tp)) {
        rest = rest.slice(tp.length);
        break;
      }
    }
    rest = rest.replace(/_/g, " ").trim();
    return rest ? `${display} ${rest}` : display;
  }
  if (name.startsWith("mcp_ses_outbound_")) {
    return outboundEmailLabel(name.slice("mcp_ses_outbound_".length));
  }
  for (const { match, display } of productPrefixes) {
    if (!name.startsWith(match)) continue;
    const action = name.slice(match.length);
    const phrase = display === "Fast.io" ? fastIoLabel(action) : null;
    // Microsoft 365's tools are hyphenated (list-mail-messages).
    return phrase ?? `${display} ${action.replace(/[_-]+/g, " ").trim()}`.trim();
  }
  if (name.startsWith("mcp_explorer_")) {
    return tr("Email {0}", [humanize(name.slice("mcp_explorer_".length)).toLowerCase()]);
  }
  if (name.startsWith("mcp_email_")) {
    return tr("Email {0}", [humanize(name.slice("mcp_email_".length)).toLowerCase()]);
  }
  if (name.startsWith("mcp_sendgrid_")) {
    return tr("SendGrid {0}", [humanize(name.slice("mcp_sendgrid_".length)).toLowerCase()]);
  }
  if (name.startsWith("mcp_")) {
    return humanize(name.slice("mcp_".length));
  }
  return humanize(name);
}

/** Single-emoji glyph for a tool, picked for scannability in dense chips. */
export function toolIcon(name: string): string {
  if (name === "run_python") return "🐍";
  if (name === "bash") return "❯";
  if (name === "task_tracker") return "✓";
  if (name === "view_file" || name === "write_file" || name === "edit_file") return "📄";
  if (name === "find_files" || name === "search_files" || name === "web_fetch" || name === "smart_search") return "🔎";
  if (name === "chat_patrol") return "⏱";
  if (name.startsWith("mcp_explorer_") || name.startsWith("mcp_email_")) return "📧";
  if (name.startsWith("mcp_sendgrid_")) return "📤";
  return "🛠";
}

/**
 * safePretty pretty-prints a JSON string; falls back to the raw string if
 * parsing fails. Used to format tool-call input JSON in the expanded chip.
 */
export function safePretty(raw: string): string {
  try {
    return JSON.stringify(JSON.parse(raw), null, 2);
  } catch {
    return raw;
  }
}

// Huge pasted user messages (e.g. a 164 KB single-line bundle ID list) are
// collapsed by default so the transcript doesn't mount a 50,000px-tall broken
// word block or pay to parse 100+ KB of GFM inline delimiters until requested.
export const USER_BUBBLE_COLLAPSE_CHARS = 4_000;
export const USER_BUBBLE_PREVIEW_CHARS = 1_200;

/**
 * isNoticeOnlyMessage reports whether an assistant Message exists solely to
 * carry UI-only `notice` entries (for example, a model-upgrade notice appended
 * right after a compaction summary or an unanswered user turn). Such rows are
 * not assistant replies and should not steal Regenerate/Retry from the last
 * real assistant turn.
 *
 * A notice written while a turn runs lands between the turn's prompt (which
 * commits when the turn starts) and the rest of its rows (which commit when it
 * ends), so the turn's own rows join the notice's message. Its reasoning or
 * its turn_summary (the record that the turn finished, even with no written
 * reply) therefore make it the turn's reply, not a notice carrier.
 */
export function isNoticeOnlyMessage(message: Message): boolean {
  return (
    message.role === "assistant" &&
    message.kind !== "summary" &&
    !message.content.trim() &&
    !message.reasoning?.trim() &&
    !message.summary &&
    !message.cancelled &&
    !message.failed &&
    !message.modelRequired &&
    !message.retrying &&
    !(message.toolCalls && message.toolCalls.length > 0) &&
    !(message.approvals && message.approvals.length > 0) &&
    Boolean(message.notices && message.notices.length > 0)
  );
}

/**
 * isAssistantReply reports whether a Message is a turn's reply: an assistant
 * message that is neither a compaction summary (`kind === "summary"`) nor a
 * carrier for fleet's notices. historyToMessages draws both of those as
 * assistant-role messages, and either can follow a prompt that has no answer,
 * so "the last assistant message" is the turn's answer only through this test.
 */
export function isAssistantReply(message: Message): boolean {
  return message.role === "assistant" && message.kind !== "summary" && !isNoticeOnlyMessage(message);
}

/**
 * Truncates a large user message preview to `maxUnits` UTF-16 code units
 * without splitting a surrogate pair at the boundary.
 */
export function truncateUserPreview(
  content: string,
  maxUnits = USER_BUBBLE_PREVIEW_CHARS,
): string {
  if (content.length <= maxUnits) return content;
  const lastCode = content.charCodeAt(maxUnits - 1);
  const end =
    lastCode >= 0xd800 && lastCode <= 0xdbff ? maxUnits - 1 : maxUnits;
  return `${content.slice(0, end)}…`;
}
