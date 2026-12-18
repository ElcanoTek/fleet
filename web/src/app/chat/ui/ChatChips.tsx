import { rich } from "@/app/lib/i18n/rich";
import { formatNumber, t as tr, tCount } from "@/app/lib/i18n";
// Small presentational chips and badges extracted from chat-experience.tsx
// (slice 4 of #169). These are the glanceable, self-contained bits of chrome
// the chat surface scatters around the transcript and composer — model-row
// badges, the copy-to-clipboard button, the context-usage ring, the per-turn
// and conversation-total cost chips, the compaction banner, and the pending-
// attachment chip. None of them touch the ChatExperience component's mutable
// closure state; each takes plain props (and a couple of callbacks) so moving
// them here is a pure relocation. Behavior, markup, and class names are
// byte-identical to the in-module originals.

import type { ReactNode } from "react";
import { Fragment, useEffect, useMemo, useRef, useState } from "react";
import { type ModelTier } from "@/app/lib/modelAliases";
import {
  formatContextUsage,
  shouldShowDegradationCaption,
  type ContextUsage,
} from "@/app/lib/contextUsage";
import {
  cachedPercent,
  conversationTotals,
  shortModelName,
  type Message,
  type PythonStream,
  type ToolCall,
  type TurnSummary,
} from "./history";
import { withEarlierTotals, type EarlierTotals } from "./historyWindow";
import { Icon } from "./Icon";
import { formatBytes, formatDuration, formatTokens } from "./formatters";
import { formatCredits } from "@/app/shared/lib/credits";
import { StatusChip } from "@/app/shared/ui/StatusChip";
import { copyRichText, copyText } from "@/app/shared/lib/clipboard";

// PendingAttachment describes a file the user has picked to send with the
// next turn. We carry the live File object for display (chip name/size
// before upload) and, once the upload finishes, the server-returned path
// the /api/chat body needs to include so chat-server can hand it to the
// agent. "uploading" / "done" / "error" reflects the per-file state when
// multiple files are in flight.
export type PendingAttachment = {
  clientId: string;
  file: File;
  status: "pending" | "uploading" | "done" | "error";
  name: string;
  size: number;
  mime: string;
  // Percent of the bytes sent while "uploading" (attachmentUpload.ts);
  // absent before the first progress event and for a file the server
  // already held.
  progress?: number;
  // Populated once the server accepts the upload.
  serverPath?: string;
  errorMessage?: string;
};

// ModelValidationBadge renders a small pill next to non-tier rows in the
// model picker. "tested" means we've validated end-to-end with our tools
// + system prompt; "experimental" means it should still work but no
// guarantees. Three-tier visual hierarchy with the recommended pill on
// tier rows: solid accent fill > translucent accent (tested) > muted
// outline (experimental). The pill reads in the interface language, as the
// guides name it ("probado", "testado").
export function ModelValidationBadge({ tier }: { tier: Extract<ModelTier, "tested" | "experimental"> }) {
  return (
    <StatusChip tone={tier === "tested" ? "accent" : "neutral"} className="shrink-0 tabular-nums">
      {tier === "tested" ? tr("tested\u0004model") : tr("experimental")}
    </StatusChip>
  );
}

// "✨ new" pill for entries listed on OpenRouter within the last
// NEW_MODEL_WINDOW_DAYS. Uses the success tone (green) so it sits
// alongside the accent `tested` pill without competing for the same slot.
export function NewModelBadge() {
  return (
    <StatusChip
      tone="success"
      className="shrink-0 tabular-nums"
      title={tr("Listed on OpenRouter within the last two weeks")}
    >
      {tr("✨ new")}
    </StatusChip>
  );
}

export function CopyButton({
  text,
  title = tr("Copy reply to clipboard"),
  variant = "default",
  getHtml,
}: {
  text: string;
  title?: string;
  // "action" is the reply footer's button (.reply-action), shared with the
  // Regenerate / Branch / Save actions beside it.
  variant?: "default" | "compact" | "action";
  // Optional clean-HTML provider for rich-text targets (Teams, Outlook, Word).
  // When provided, the clipboard gets both raw `text` (text/plain) and the
  // returned style-free semantic HTML (text/html).
  getHtml?: (button: HTMLButtonElement | null) => string | null;
}) {
  const [state, setState] = useState<"idle" | "ok" | "err">("idle");
  const resetRef = useRef<number | null>(null);
  const buttonRef = useRef<HTMLButtonElement | null>(null);

  useEffect(() => {
    return () => {
      if (resetRef.current) window.clearTimeout(resetRef.current);
    };
  }, []);

  const onClick = async () => {
    const ok = getHtml
      ? await copyRichText(text, getHtml(buttonRef.current))
      : await copyText(text);
    setState(ok ? "ok" : "err");
    resetRef.current = window.setTimeout(() => setState("idle"), 1500);
  };

  return (
    <button
      ref={buttonRef}
      type="button"
      onClick={() => void onClick()}
      className={
        variant === "compact"
          ? "assistant-markdown-pre-copy"
          : variant === "action"
            ? "reply-action"
            : "touch-target text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)]"
      }
      title={title}
    >
      {state === "idle" ? tr("Copy") : state === "ok" ? tr("Copied") : tr("Copy failed")}
    </button>
  );
}

// ── Turn summary chip ────────────────────────────────────────────────────
//
// Compact, one-line footer under the assistant reply showing what the
// turn cost, how long it took, and how many tools ran. Deliberately
// understated — this is a trust signal ("yes, you spent 3 cents"), not
// the hero content.

export function TurnSummaryChip({
  summary,
  toolCalls,
  pythonStreams,
}: {
  summary: TurnSummary;
  toolCalls: ToolCall[];
  pythonStreams: PythonStream[];
}) {
  const parts: ReactNode[] = [];
  const executionCount = toolCalls.length + pythonStreams.length;
  if (summary.cancelled) parts.push(<span key="stopped">{tr("stopped\u0004turn")}</span>);
  parts.push(<span key="cost">{formatCredits(summary.costUsd)}</span>);
  if (summary.durationMs > 0) parts.push(<span key="duration">{formatDuration(summary.durationMs)}</span>);
  if (executionCount > 0) {
    parts.push(
      // whole-message: two count labels joined by a plus ("3 tools + 2 logs"), each whole.
      <span key="execution">
        {toolCalls.length > 0 ? tCount(toolCalls.length, "{0} tool", "{0} tools", [formatNumber(toolCalls.length)]) : null}
        {toolCalls.length > 0 && pythonStreams.length > 0 ? " + " : null}
        {pythonStreams.length > 0 ? tCount(pythonStreams.length, "{0} log", "{0} logs", [formatNumber(pythonStreams.length)]) : null}
      </span>,
    );
  }
  const tokens = summary.promptTokens + summary.completionTokens;
  if (tokens > 0) parts.push(<span key="tokens">
        {tCount(tokens, "1 token", "{0} tokens", [formatTokens(tokens)])}
      </span>);
  const pct = cachedPercent(summary);
  if (pct !== null) parts.push(<span key="cached">
        {rich("{0}% cached", pct)}
      </span>);
  const modelLabel = shortModelName(summary.model);
  if (modelLabel) parts.push(<span key="model">{modelLabel}</span>);

  return (
    <p className="text-[0.7rem] text-[var(--color-text-muted)] tabular-nums self-start break-words">
      {parts.map((part, index) => (
        <span key={index}>
          {index > 0 ? " · " : null}
          {part}
        </span>
      ))}
    </p>
  );
}

/**
 * Pill rendered in the TurnSummaryChip slot when "Show details" is active on a
 * turn sent by another user in a multiplayer or shared conversation (whose
 * tool calls, reasoning, and token/cost telemetry are withheld by the server).
 */
export function OtherUserTurnDetailsPill({
  cancelled,
  model,
}: {
  cancelled?: boolean;
  model?: string;
}) {
  const modelLabel = shortModelName(model);
  return (
    <p
      data-testid="other-user-turn-details-pill"
      title={tr("Tool calls, reasoning, and token/cost details are only visible to the user who ran this turn.")}
      className="inline-flex items-center gap-1.5 self-start rounded-[var(--radius-pill)] border border-[var(--color-border)] bg-[var(--color-overlay-soft)] px-2.5 py-0.5 text-[0.7rem] text-[var(--color-text-muted)]"
    >
      <Icon name="lock" className="size-3 shrink-0 opacity-75" aria-hidden="true" />
      <span>
        {[cancelled ? tr("stopped\u0004turn") : "", tr("Turn details hidden for other users' turns"), modelLabel].filter(Boolean).join(" · ")}
      </span>
    </p>
  );
}

/**
 * SummaryBanner renders a compaction marker — the message inserted by
 * the user-initiated "summarize and continue" flow. Reads as a
 * distinct phase boundary, not a regular assistant turn:
 *
 *   - Bordered, slightly accented background so the eye lands on it.
 *   - Caption naming the model that produced the summary + token cost
 *     (folded into ConversationTotalsChip elsewhere; surfaced here
 *     only as model attribution).
 *   - Toggle to expand/collapse the pre-summary scroll.
 *   - Re-summarize button — replace semantics on the backend means a
 *     new call swaps this banner's content for a fresher summary.
 *
 * Earlier turns above the banner are dimmed (handled in the parent
 * loop) so users grok they remain in the transcript for reference but
 * are no longer in the model's live context.
 */
export function SummaryBanner({
  message,
  collapsedRangeCount,
  summaryExpanded,
  onToggleExpand,
  onResummarize,
  isSummarizing,
}: {
  message: Message;
  collapsedRangeCount: number;
  summaryExpanded: boolean;
  onToggleExpand: () => void;
  onResummarize?: () => void;
  isSummarizing: boolean;
}) {
  const meta = message.summaryMeta;
  // Who summarized, what it cost, how much it condensed: each only when
  // known, with a separator between two, never before the first.
  const caption: ReactNode[] = [];
  if (meta?.model) {
    caption.push(
      rich("Summarized by {0}", <span className="font-medium">{shortModelName(meta.model)}</span>),
    );
  }
  if (meta?.costUsd && meta.costUsd > 0) caption.push(formatCredits(meta.costUsd));
  if (meta?.promptTokens) {
    caption.push(tCount(meta.promptTokens, "1 prompt token condensed", "{0} prompt tokens condensed", [formatNumber(meta.promptTokens)]));
  }
  return (
    <div className="rounded-[0.85rem] border border-[var(--color-border-strong)] bg-[var(--color-overlay-soft)] p-3 sm:p-4">
      <div className="flex items-center justify-between gap-2 pb-2">
        <span className="inline-flex items-center gap-1.5 text-[0.72rem] font-medium uppercase tracking-wide text-[var(--color-text-muted)]">
          <Icon name="summarize" className="size-3.5" aria-hidden="true" />
          {tr("Conversation summary")}
        </span>
        <span className="flex items-center gap-1">
          {collapsedRangeCount > 0 ? (
            <button
              type="button"
              className="rounded-[var(--radius-md)] px-2 py-0.5 text-[0.7rem] text-[var(--color-text-muted)] transition hover:bg-[var(--color-overlay-strong)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
              onClick={onToggleExpand}
              aria-expanded={summaryExpanded}
            >
              {summaryExpanded
                ? tCount(collapsedRangeCount, "Collapse 1 earlier turn", "Collapse {0} earlier turns", [formatNumber(collapsedRangeCount)])
                : tCount(collapsedRangeCount, "Show 1 earlier turn", "Show {0} earlier turns", [formatNumber(collapsedRangeCount)])}
            </button>
          ) : null}
          {onResummarize ? (
            <button
              type="button"
              className="rounded-[var(--radius-md)] px-2 py-0.5 text-[0.7rem] text-[var(--color-text-muted)] transition hover:bg-[var(--color-overlay-strong)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] disabled:cursor-not-allowed disabled:opacity-50"
              onClick={onResummarize}
              disabled={isSummarizing}
              title={tr("Write a fresh summary of the conversation so far. It replaces this one.")}
            >
              {isSummarizing ? tr("Summarizing…") : tr("Summarize again")}
            </button>
          ) : null}
        </span>
      </div>
      <div className="whitespace-pre-wrap text-[0.86rem] leading-[1.55] text-[var(--color-text-primary)] sm:text-[0.92rem]">
        {message.content}
      </div>
      {meta?.model || (meta?.costUsd ?? 0) > 0 ? (
        <p className="mt-2 text-[0.65rem] text-[var(--color-text-muted)] tabular-nums">
          {caption.map((part, i) => (
            <Fragment key={i}>
              {i > 0 ? " · " : null}
              {part}
            </Fragment>
          ))}
        </p>
      ) : null}
    </div>
  );
}

/**
 * ConversationTotalsChip sits above the composer and answers the "is caching
 * actually paying off overall, and what has this chat cost me?" question in
 * one glanceable line. Hidden until at least one turn has completed.
 *
 * Rendered in the same muted micro-type as the per-turn chip so the two read
 * as a set rather than competing signals. On mobile we drop the "turns"
 * suffix if there's no room — cost + cache% are the load-bearing numbers.
 */
export function ConversationTotalsChip({
  messages,
  earlier = null,
  usage,
}: {
  messages: Message[];
  // The server's sum for the turns older than the loaded part of the
  // conversation (docs/CHAT-HISTORY-WINDOW.md), so the total is the whole
  // conversation's whether or not all of it is loaded. Null when it is.
  earlier?: EarlierTotals | null;
  // Provided by the parent so both the stats panel and the composer
  // ring read from the same computation — no duplicate memos, no
  // chance of the two surfaces disagreeing.
  usage: ContextUsage | null;
}) {
  const summaries = useMemo(
    () =>
      messages
        .map((m) => m.summary)
        .filter(
          (s): s is TurnSummary =>
            !!s &&
            (s.costUsd > 0 ||
              s.promptTokens > 0 ||
              s.completionTokens > 0 ||
              s.durationMs > 0),
        ),
    [messages],
  );

  if (summaries.length === 0 && !earlier) return null;
  const totals = withEarlierTotals(conversationTotals(summaries), earlier);
  if (totals.turns === 0) return null;

  const parts: string[] = [];
  parts.push(`Σ ${formatCredits(totals.costUsd)}`);
  if (totals.cachedPercent !== null) parts.push(tr("{0}% cached", [totals.cachedPercent]));
  parts.push(tCount(totals.turns, "{0} turn", "{0} turns", [formatNumber(totals.turns)]));
  if (usage) parts.push(formatContextUsage(usage));

  // Only the context-usage cell color-shifts; the rest stays muted so
  // the bar reads as a single chip with one variable bit.
  const contextColor =
    usage?.severity === "danger"
      ? "var(--color-danger)"
      : usage?.severity === "warn"
        ? "var(--color-warning)"
        : "var(--color-text-muted)";

  return (
    <div className="flex flex-col items-end gap-0.5">
      <p
        className="text-[0.7rem] text-[var(--color-text-muted)] tabular-nums text-right"
        title={tr("Cumulative cost, token-weighted cache-hit rate, and context-window usage across this chat.")}
      >
        <span className="sr-only">{tr("Conversation totals")}: </span>
        {parts.slice(0, -1).join(" · ")}
        {/* The last part is the context usage when there is one; either way
            a separator goes before it (without usage the turn count used to
            run into the cache rate: "40% cached1 turn"). */}
        {parts.length > 1 ? " · " : ""}
        {usage ? <span style={{ color: contextColor }}>{parts[parts.length - 1]}</span> : parts[parts.length - 1]}
      </p>
      {shouldShowDegradationCaption(usage) ? (
        <p
          className="text-[0.65rem] text-[var(--color-text-muted)] text-right italic"
          role="note"
        >
          {tr("Long chats may produce shallower analysis — context fills, recall fades.")}
        </p>
      ) : null}
    </div>
  );
}

// PendingAttachmentChip renders a single attachment chip in the composer's
// pending tray. Image attachments get a small inline thumbnail preview built
// from a blob URL of the local File so the user can see what's about to be
// sent — useful confirmation when an image is being attached for vision
// input. Non-image attachments fall back to the original paperclip chip.
export function PendingAttachmentChip({
  attachment,
  onRemove,
  removalDisabled,
}: {
  attachment: PendingAttachment;
  onRemove: () => void;
  removalDisabled: boolean;
}) {
  const isImage = isImageMimeOrName(attachment.mime, attachment.name);
  // Compute the blob URL synchronously via useMemo so we don't trigger a
  // cascading re-render on first paint. The URL is owned by this component
  // for as long as the attachment chip is mounted; the cleanup-effect below
  // revokes it when the component unmounts or the underlying File changes
  // (which happens when the user removes the chip and adds a new one).
  const previewUrl = useMemo(
    () => (isImage ? URL.createObjectURL(attachment.file) : null),
    [isImage, attachment.file],
  );
  useEffect(() => {
    if (!previewUrl) return;
    return () => URL.revokeObjectURL(previewUrl);
  }, [previewUrl]);

  return (
    <span
      className={[
        "inline-flex items-center gap-1.5 rounded-full border px-2 py-1 text-[0.72rem]",
        attachment.status === "error"
          ? "border-[var(--color-danger)] text-[var(--color-danger)]"
          : "border-[var(--color-border-strong)] text-[var(--color-text-secondary)]",
        attachment.status === "uploading" ? "opacity-60" : "",
      ].join(" ")}
      title={`${attachment.name} (${formatBytes(attachment.size)})`}
    >
      {isImage && previewUrl ? (
        <img
          src={previewUrl}
          alt=""
          className="size-4 rounded-sm object-cover"
          draggable={false}
        />
      ) : (
        <Icon name="paperclip" className="size-3" />
      )}
      {/* The whole name, wrapped: the chip's tooltip never shows on a touch
          screen (#2102 QA, FU-38). */}
      <span className="min-w-0 max-w-[14rem] [overflow-wrap:anywhere]">{attachment.name}</span>
      <span className="text-[0.65rem] text-[var(--color-text-muted)]">
        {attachment.status === "uploading" && attachment.progress !== undefined
          ? tr("{0} · {1}% sent", [formatBytes(attachment.size), attachment.progress])
          : formatBytes(attachment.size)}
      </span>
      <button
        type="button"
        aria-label={tr("Remove {0}", [attachment.name])}
        className="hit-area touch-target-hit text-[var(--color-text-muted)] transition hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
        disabled={removalDisabled}
        onClick={onRemove}
      >
        <Icon name="close" className="size-3" />
      </button>
    </span>
  );
}

// isImageMimeOrName returns true when an attachment looks like an image based
// on its declared MIME (preferred) or filename extension (fallback for clients
// that omit the Content-Type — e.g. some drag-and-drop sources). Mirrors the
// allow list the Go side uses in tools.IsImageMIME / tools.ImageMIMEFromName.
function isImageMimeOrName(mime: string, name: string): boolean {
  const m = mime.trim().toLowerCase();
  if (m === "image/png" || m === "image/jpeg" || m === "image/jpg" || m === "image/gif" || m === "image/webp") {
    return true;
  }
  const idx = name.lastIndexOf(".");
  if (idx < 0) return false;
  const ext = name.slice(idx).toLowerCase();
  return ext === ".png" || ext === ".jpg" || ext === ".jpeg" || ext === ".gif" || ext === ".webp";
}
