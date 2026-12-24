// The transcript's row model — the flat, stable-indexed list the virtualizer
// consumes, plus the one rule that decides whether a message is worth a row at
// all.
//
// Extracted from ChatTranscript's inline useMemo so both halves are unit
// testable without jsdom (which does no layout, so a virtualized transcript
// renders nothing there).

import { isResendablePrompt, type Message } from "./history";
import { isRenderableCardCall } from "./genui/transcript";

export type TranscriptRow =
  // "Load earlier messages": the conversation has turns older than the ones
  // loaded (docs/CHAT-HISTORY-WINDOW.md). Always the first row.
  | { kind: "load-earlier" }
  // Live compaction progress card (only while summarizing).
  | { kind: "summarizing" }
  // Compaction error banner.
  | { kind: "summarize-error" }
  // The single "Show N earlier turns" expander that stands in for the whole
  // collapsed pre-summary range.
  | { kind: "expander" }
  // A compaction summary banner message.
  | { kind: "summary"; message: Message }
  // A normal user/assistant turn. `isPreSummary` dims pre-compaction turns when
  // the range is expanded (matching the former inline opacity-60 rule).
  | { kind: "message"; message: Message; isPreSummary: boolean };

/**
 * messageHasRenderableContent answers: would this message draw anything?
 *
 * Transcript-only teammate copies omit image attachments. Older copies may
 * contain a user text row emptied by that omission; rendering it would draw
 * a blank bubble and allocate an unnecessary virtual row. Skip that residue.
 * This is content cleanup, not the fix for image/measurement oscillation:
 * AssistantContent must preserve component identities for that.
 *
 * Deliberately conservative about what it drops:
 *
 *   - A user turn renders nothing when it has neither text nor injected
 *     context. Nothing else hangs off a user row: the Edit affordance only
 *     appears on the last user turn, and an empty message cannot be resent
 *     anyway (UserBubble's save requires a non-blank draft).
 *   - An assistant turn ALWAYS renders something, so it is never dropped: in
 *     flight it draws the thinking indicator, and a finished turn with no text
 *     draws the "finished without a written reply" safety net. Dropping a live
 *     assistant slot would delete the only sign that a turn is running.
 *   - A compaction summary row always renders its banner chrome.
 */
export function messageHasRenderableContent(message: Message): boolean {
  if (message.kind === "summary") return true;
  if (message.role !== "user") return true;
  return Boolean(message.content.trim() || message.injectedContext?.trim());
}

/**
 * showsEmptyReplyNotice answers: does this finished assistant turn draw the
 * "The assistant finished without a written reply." safety net?
 *
 * A turn can complete with no written answer — e.g. a model that stops after
 * a run of tool calls without summarizing — and the net keeps that from
 * rendering as a blank bubble. It claims the turn COMPLETED, so it must stay
 * quiet whenever another affordance already explains the state (stopped,
 * failed, model-required, retrying) or owns the turn (approval or memory
 * cards). Assistant rows only: a user turn never draws it.
 */
export function showsEmptyReplyNotice(message: Message): boolean {
  return (
    message.state === "done" &&
    !message.content.trim() &&
    !message.cancelled &&
    !message.failed &&
    !message.modelRequired &&
    !message.retrying &&
    !(message.approvals && message.approvals.length) &&
    !(message.memoryProposals && message.memoryProposals.length) &&
    // A row holding only fleet's notices (an automatic continue that was
    // skipped, say) is not a turn that finished without a reply.
    !(message.notices && message.notices.length) &&
    // A turn that ends on an interactive card has answered with the card.
    !(message.toolCalls ?? []).some(isRenderableCardCall)
  );
}

/**
 * canRetryTurn answers: may this assistant turn offer Retry (or Regenerate)?
 *
 * Every Retry under a turn runs retryLastUserMessage, which acts on the
 * conversation's LAST turn whichever bubble the button sits under: it drops
 * the last user message, truncates the last turn server-side
 * (`mode=edit_last`) and re-sends that prompt. Under an older turn that is a
 * destructive mis-action — the newest reply is deleted and the newest prompt
 * re-runs, approval-gated side effects included. So the button is offered only
 * where it does what it says: on the latest assistant turn, and not while a
 * turn is streaming. An older turn keeps its label ("Turn stopped.", "Turn
 * failed.") without the button.
 *
 * `lastUser` is the conversation's last user message, the one the retry
 * re-sends. When it is a turn fleet started itself, an administrator's
 * message, or a teammate's message in a Multiplayer chat (isResendablePrompt,
 * against `viewerEmail`), retryLastUserMessage refuses it, so no turn offers
 * the button.
 */
export function canRetryTurn(
  message: Message,
  lastAssistantMessageId: number | null,
  isStreaming: boolean,
  lastUser: Message | undefined,
  viewerEmail: string | undefined,
): boolean {
  return (
    message.id === lastAssistantMessageId &&
    !isStreaming &&
    lastUser !== undefined &&
    isResendablePrompt(lastUser, viewerEmail)
  );
}

/**
 * sentRunningTurn answers: is the turn now running the viewer's own? Its
 * prompt is the last user message that was not steered into it. A Multiplayer
 * chat stamps every user turn with its sender; one without a sender is the
 * viewer's own message, not yet echoed by the server.
 */
export function sentRunningTurn(messages: readonly Message[], viewerEmail: string | undefined): boolean {
  const prompt = messages.findLast((m) => m.role === "user" && !m.steered);
  if (!prompt) return false;
  const sender = (prompt.senderEmail ?? "").trim().toLowerCase();
  return sender === "" || sender === (viewerEmail ?? "").trim().toLowerCase();
}

/**
 * Maps each assistant message id to the senderEmail of the user turn it
 * answers (or undefined when the preceding user turn was unattributed, i.e.
 * sent by the conversation owner).
 */
export function turnSendersByMessageId(messages: readonly Message[]): Map<number, string | undefined> {
  const out = new Map<number, string | undefined>();
  let currentSender: string | undefined;
  for (const m of messages) {
    if (m.role === "user") {
      if (!m.steered) {
        currentSender = m.senderEmail;
      }
      continue;
    }
    if (m.role === "assistant" && m.kind !== "summary") {
      out.set(m.id, m.senderEmail ?? currentSender);
    }
  }
  return out;
}

/**
 * Returns true when an assistant turn's execution details (tool calls,
 * reasoning, and token/cost summary) are hidden because the turn ran under
 * another user's credentials in a multiplayer or shared conversation.
 */
export function hasHiddenOtherUserTurnDetails(
  message: Message,
  turnSenderEmail: string | undefined,
  viewerEmail: string | undefined,
  isConversationOwner: boolean,
): boolean {
  if (message.role !== "assistant" || message.kind === "summary") return false;
  const sender = (turnSenderEmail ?? "").trim().toLowerCase();
  const viewer = (viewerEmail ?? "").trim().toLowerCase();
  const isOtherUser = sender
    ? viewer !== ""
      ? sender !== viewer
      : !isConversationOwner
    : !isConversationOwner;
  if (!isOtherUser) return false;
  const hasTrail = (message.toolCalls?.length ?? 0) > 0 || (message.pythonStreams?.length ?? 0) > 0;
  if (hasTrail || message.reasoning || message.narration) return false;
  const s = message.summary;
  if (s && (s.costUsd > 0 || s.promptTokens > 0 || s.completionTokens > 0 || s.durationMs > 0)) {
    return false;
  }
  return true;
}

export type BuildTranscriptRowsInput = {
  messages: Message[];
  /** Index into `messages` of the compaction summary, or -1 when there is none. */
  summaryIndex: number;
  summaryExpanded: boolean;
  isSummarizing: boolean;
  summarizeError: string | null;
  /** Older turns exist on the server that are not loaded. */
  hasEarlier?: boolean;
};

/**
 * buildTranscriptRows flattens the message list (plus the leading summarize
 * card/error and the compaction expander) into the explicit, stable-indexed
 * row model the virtualizer consumes. It reproduces the pre-virtualization
 * map's control flow: when a compaction summary exists and the pre-summary
 * range is collapsed, the whole range [0, summaryIndex) is represented by a
 * single expander row.
 */
export function buildTranscriptRows({
  messages,
  summaryIndex,
  summaryExpanded,
  isSummarizing,
  summarizeError,
  hasEarlier = false,
}: BuildTranscriptRowsInput): TranscriptRow[] {
  const out: TranscriptRow[] = [];
  // First, above everything loaded: it stands for what precedes all of it.
  if (hasEarlier) out.push({ kind: "load-earlier" });
  if (isSummarizing) out.push({ kind: "summarizing" });
  if (summarizeError) out.push({ kind: "summarize-error" });
  const collapsed = summaryIndex >= 0 && !summaryExpanded;
  messages.forEach((message, idx) => {
    const isPreSummary = summaryIndex >= 0 && idx < summaryIndex;
    if (isPreSummary && collapsed) {
      // The single expander stands in for the first hidden turn; every other
      // hidden turn is skipped (matches the former `return null`). It stands
      // for the RANGE, so it is emitted regardless of whether message 0 itself
      // has anything to draw.
      if (idx === 0) out.push({ kind: "expander" });
      return;
    }
    if (message.kind === "summary") {
      out.push({ kind: "summary", message });
      return;
    }
    // Residue from a transcript-only copy: no row rather than an empty one.
    if (!messageHasRenderableContent(message)) return;
    out.push({ kind: "message", message, isPreSummary });
  });
  return out;
}
