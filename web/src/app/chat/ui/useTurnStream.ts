import { localizeError } from "@/app/lib/i18n/errors";
import { t as tr } from "@/app/lib/i18n";
import { findHeldUploads, uploadFiles } from "@/app/chat/lib/attachmentUpload";
import { isNotRunResult } from "@/app/shared/lib/notRun";
import { isSessionExpired, notifySessionExpired, SessionExpiredError } from "@/app/shared/sessionExpiry";
import type { OpenItem } from "./sidepanel/model";
import type { Dispatch, RefObject, SetStateAction } from "react";
import { useEffect, useRef, useState } from "react";
import {
  applyContextCompacted,
  applyContextPressure,
  applyModelRequired,
  applyRetryNotice,
  applyToolResult,
  cardCallFromResult,
  applyTurnOutcome,
  APPROVAL_RESUME_KIND,
  CHAT_PATROL_KIND,
  ADMIN_MESSAGE_KIND,
  clearRetryNotice,
  historyToMessages,
  isAssistantReply,
  isResendableAt,
  isResendablePrompt,
  turnOpeningIndex,
  parseApprovalCardData,
  parseApprovalCardSha256,
  parseApprovalNarrowable,
  parseApprovalResultCardData,
  parsePythonStream,
  resolveApprovalMode,
  type Approval,
  type ApprovalStatus,
  type ChatSchedule,
  type ContextCompactedEventPayload,
  type ContextPressureEventPayload,
  type ConversationApprovalMode,
  type HistoryEntry,
  type Message,
  type ModelRequiredEventPayload,
  type RetryEventPayload,
  type ToolCallState,
  type TurnOutcome,
} from "./history";
import { parseEmailEditable } from "./emailEdit";
import { parseEmailGrantOffer, parseUsedEmailGrants } from "./emailGrant";
import {
  answersPrompt,
  askingAfterSends,
  awaitedPrompt,
  beforeReplay,
  cutOff,
  openPromptRow,
  parseSentInputs,
  laterPromptShown,
  promptAbove,
  type SentInputs,
  splitUnsent,
  replySlot,
  storedTurnShown,
  unsentEnd,
  withSentRows,
  withTurnLast,
  withUnsentSend,
  type RunningTurn,
} from "./tabOnly";
import {
  parseSseChunk,
  stepStreamDedup,
  type ServerEvent,
} from "@/app/lib/sse";
import {
  conversationApiPath,
  conversationApiUrl,
} from "@/app/lib/conversationApiUrl";
import { currentDefaultModel } from "@/app/lib/modelAliases";
import { isPendingKey, PENDING_CONV_KEY } from "./workspaceHref";
import { mcpAccountOverrides } from "./mcpAccounts";
import { allocMessageIds } from "./messageIds";
import {
  dropRetryHold,
  isStoredCopyOf,
  noteRetryHold,
  parseReplyMessage,
  parseSubmissionMessage,
  RESEND_EVENT,
  retryHoldPending,
  type ResendDetail,
  type UIAutoSubmitState,
} from "./genui/model";
import { enabledOptionalMcpServerNames } from "./mcpSelection";
import {
  createRecoveryElection,
  type RecoveryElection,
} from "./recoveryElection";

// What the server's record of a send (#785) says became of it, by the state
// of the input that holds the send's input_id (the POST's acknowledgement, a
// resend's replay, or GET .../queue/inputs/{input_id}): "queued" while it
// waits or its turn runs, "yes" once it ran (completed: its user entry is
// stored; injected: a running turn took it as steering), "no" once the
// server settled it as never run (cancelled). Anything else is "unknown".
export function inputOutcome(state: unknown): "queued" | "yes" | "no" | "unknown" {
  if (state === "queued" || state === "running") return "queued";
  if (state === "completed" || state === "injected") return "yes";
  if (state === "cancelled") return "no";
  return "unknown";
}

// What streamTurn learned of a POST: accepted (the server took it), queued
// (it answered with a queue acknowledgement instead of a stream, whose
// input state is `ack`), and the callback for the first stream frame that
// shows the turn stored its input (COMMIT_EVIDENCE).
type AcceptRecord = {
  value: boolean;
  queued?: boolean;
  ack?: "queued" | "yes" | "no" | "unknown";
  onCommitted?: () => void;
  // The server took the POST (a stream or a queue acknowledgement started).
  onAccepted?: () => void;
};

// What Send now did to the running turn (POST .../send-now's "interrupt").
export type SendNowInterrupt = "now" | "after_write" | "none";

// One pending input in a conversation's #785 queue (wire shape of
// queue.updated / GET /queue items).
export type QueuedInput = {
  id: string;
  client_input_id: string;
  // "resume": the turn fleet starts itself after an approval card is settled
  // (docs/RESUME-AFTER-APPROVAL.md), waiting behind a running turn.
  // "patrol": an in-chat recurring patrol or one-shot timer firing.
  mode: "queued" | "steer" | "resume" | "patrol";
  state: string;
  position: number;
  message_preview: string;
  has_attachments: boolean;
  /** The submitting client's identity for the row (#1592); "" if none. */
  submission_id?: string;
  /** The turn that claimed the row ("running" and later); "" before that. */
  turn_id?: string;
  /** While the sender's budget holds the row (docs/BUDGETS.md): when it opens
   *  again, in Unix seconds. 0 or absent when nothing holds it. */
  budget_held_until?: number;
};
import { budgetHolds } from "./QueuedInputs";
import { parseBudgetRefusal, readBudgetRefusal, type BudgetRefusal } from "@/app/shared/lib/budgetRefusal";
import { formatBytes } from "./formatters";
import { requestFollowBottom } from "./stickToBottom";
import { joinTextSegments } from "./textSegments";
import { foldNarration, settleDone, settleDoneMessages, settleNarration } from "./turnNarration";
import { parseConnectorReauth } from "./ConnectorReauthCard";
import { EMPTY_LIVE_TURN, parseTurnProgress, type LiveTurn } from "./liveTurn";
import { patchApproval, placeApproval, placeAutoSavedMemory, placeConnectorReauth, placeMemoryProposal, supersedeApprovals } from "./transcriptCards";
import type { ConversationSummary, MCPServerInfo } from "./chat-experience";
import type { PerConvComposerState } from "./usePerConvComposerState";
import type { TurnStreamState } from "./useTurnStreamState";
import { errorMessage } from "@/app/shared/lib/errorMessage";

// Does the conversation still owe the user a turn? `queued` rows are waiting
// for a drain kick; `running` rows were claimed by one (their turn may not
// have registered yet). `injected` rows are NOT drain work — they were folded
// into a turn that is already generating and complete with it.
export function hasPendingQueueWork(
  items: QueuedInput[] | null | undefined,
): boolean {
  return (items ?? []).some(
    (it) => it.state === "queued" || it.state === "running",
  );
}

// Backoff for the post-turn queue handoff (#785). The server drains the
// queue from the finishing turn's own tail call, so the usual case resolves on
// the first attempt; the later steps cover a drain that had to be re-kicked
// (concurrency cap full, race-loser un-claim — 2-3s server-side timers). The
// schedule is bounded on purpose: a row that is still queued after it runs out
// is not draining on its own (a restart leaves rows queued deliberately — boot
// recovery never auto-drains), and the honest answer then is an accurate chip
// strip with a send-now button, not an endless poll.
export const queueDrainFollowDelaysMs = [250, 500, 1000, 2000, 3000, 4000];

// Backoff for following a turn fleet starts on its own after an approval card
// is settled (docs/RESUME-AFTER-APPROVAL.md). The server waits a short
// debounce (2 s by default) for other cards to settle before it starts the
// turn, so the first look is after that; later looks settle at 5 s. How long
// to keep looking is the caller's: a settled card's turn starts within
// seconds, a call still executing may take its whole approved budget.
export const approvalResumeFollowDelaysMs = [2500, 1000, 2000, 3000, 5000];
// How long to follow after a settled card, and after a card that is still
// executing (the approved-call budget's ceiling is 30 minutes).
export const approvalResumeFollowSettledMs = 30_000;
export const approvalResumeFollowExecutingMs = 31 * 60_000;

// useTurnStream owns the live chat turn/SSE loop that used to sit inline in
// ChatExperience (issue #401 step 3 / #435). It is the BEHAVIOR half of the
// turn machine; the per-conversation transport STATE it drives stays grouped
// in useTurnStreamState, and the per-conversation composer state in
// usePerConvComposerState — both are still instantiated by the component
// (their values are read during render and by component-level effects) and
// flow into this hook as `deps`. That state/behavior split is why this hook
// receives useTurnStreamState's refs/setters as inputs rather than calling
// useTurnStreamState itself.
//
// This is a behavior-preserving RELOCATION, not a rewrite: the nine callback
// bodies below are byte-for-byte the same code that ran in the component.
// The only structural change is that the values they close over arrive via a
// single typed `deps` object destructured into the SAME local names — so a
// reviewer can diff the moved bodies (git --color-moved) and see they are
// unchanged. `deps` is a fresh object literal every render and the callbacks
// are plain (non-memoized) consts recreated every render, exactly as before,
// so closure freshness is identical. Do NOT wrap these in useCallback or
// memoize `deps`: that would change behavior and is not what this lift is.
//
// Mutual recursion across the boundary (loadConversation ↔ reattachToConv)
// is handled by the component's existing latest-callback refs: this hook
// takes loadConversation as a dep and returns reattachToConv, which the
// component syncs into reattachToConvRef for loadConversation to call.

// Wall-clock read isolated in a module-level helper (mirrors the same helper
// in chat-experience.tsx): the async stream handlers run during a render pass
// for the React Compiler's lint rules, so a bare Date.now() there trips
// react-hooks/purity. These timestamps are only elapsed-time math and local
// message ids, never render-affecting derived state.
// Stream events a turn sends only after it stored its input: the server
// commits the user entry before it first asks the model, so any model output
// (or a provider retry) proves it, as do a clean finish and the ids of the
// stored rows. turn.started and user.message come before the commit, and a
// turn can still fail in between (model resolution, sandbox setup).
const COMMIT_EVIDENCE: ReadonlySet<string> = new Set([
  "text.delta",
  "text.replace",
  "reasoning.start",
  "reasoning.delta",
  "tool.call",
  "turn.retry",
  "turn.completed",
  "history.persisted",
]);

const nowMs = (): number => Date.now();

const minimumThinkingMs = 250;
const streamIdleTimeoutMs = 300000;

// ── Liveness thresholds (checkStreamLiveness) ───────────────────────────────
//
// The server heartbeats an attached stream every FLEET_SSE_HEARTBEAT_INTERVAL
// (15s by default), so a healthy socket is almost never silent for long. But
// the heartbeat is operator-configurable and could be off entirely, so nothing
// below TREATS silence as proof of death — silence only decides whether it is
// worth spending a probe. Death is proven by the server having moved past us
// while our socket produces nothing.

// How long an attached stream must have produced no bytes before the watchdog
// spends an /inflight probe on it. Derived from the cadence the server
// advertises (X-Fleet-Heartbeat-Interval-Ms) so it tracks the deployment
// rather than a hard-coded guess: an attached stream writes at least one byte
// per interval, so a stream still inside one interval is demonstrably alive
// and not worth a request. Explicit tab returns bypass this.
const streamSilenceProbeMs = (heartbeatMs: number): number =>
  heartbeatMs > 0 ? Math.max(2 * heartbeatMs, 5000) : 20000;

// How long a stream may be silent before silence ALONE is proof it is dead.
//
// This is the difference between a socket that stops mid-answer and one that
// stops while the agent is thinking. Event-based evidence — "the server has
// emitted past what we applied" — never materializes during a long tool call,
// because the server has nothing to emit. The keepalive does: every interval,
// on an attached stream, unconditionally. Miss several in a row while the tab
// is awake and the connection is gone, whatever the turn is doing.
//
// Four intervals (a full minute at the 15s default) is deliberately generous:
// three consecutive keepalives can be lost to a GC pause or a slow paint
// without the socket being dead, and being late costs the user a few seconds
// while being early costs a needless reconnect. Returns Infinity when the
// server reports keepalives disabled — with no promised cadence, silence
// proves nothing and only event-based evidence counts.
const streamDeadSilenceMs = (heartbeatMs: number): number =>
  heartbeatMs > 0 ? Math.max(4 * heartbeatMs, 15000) : Number.POSITIVE_INFINITY;

// After the probe says "the turn is alive and has emitted past you", how long
// to let the socket prove itself before declaring it dead. A socket that was
// merely frozen (backgrounded tab, suspended process) delivers its buffered
// bytes well inside this window; a severed one delivers nothing, ever.
const streamLivenessGraceMs = 2500;

// Backoff for re-asking the server about a slot whose stream died while the
// server was unreachable (#1583). Short and bounded: ~31 s in total, after
// which the event-driven recovery paths (online / visibilitychange / focus /
// the watchdog) remain the way back.
const recoveryRetryDelaysMs = [1000, 2000, 4000, 8000, 16000];

// After the backoff, the chain keeps a slow steady beat rather than giving up:
// a conversation left unsettled is no longer in attachedConvIdsRef, so the
// liveness watchdog does not sweep it, and an outage longer than the backoff
// would otherwise strand the slot until the user happened to switch tabs.
//
// That beat lengthens with the age of the outage (#1594). A flat 30 s is the
// right cadence for an outage of minutes and far more than an outage of hours
// warrants: a tab left open overnight behind a dead VPN asked 120 times an
// hour for as long as it stayed open, and a visible tab never benefited from
// the hidden-tab skip. The promise the user guide makes is "the page
// re-checks by itself", not "every 30 seconds".
//
// The attempt number IS the age of the outage, so no clock has to be carried
// beside it: every tick — one that probed, and one skipped because the tab
// was hidden — is booked by this same ladder. Counting from the end of the
// ~31 s backoff, the rungs below hold 30 s to roughly two and a half minutes
// of outage and a minute apiece to roughly seven and a half.
const recoverySteadyRetriesMs = [
  30000, 30000, 30000, 30000, 60000, 60000, 60000, 60000, 60000,
];

// …and then a ceiling, which the chain keeps for as long as the outcome stays
// unknown. Every path that learns the outage may be over — `online`,
// `visibilitychange`, `focus`, all via nudgeRecovery — re-arms the chain at
// attempt 0, so a user who comes back to the tab still gets an answer within
// seconds rather than waiting out whichever rung the chain had reached.
const recoverySteadyCapMs = 300000;

// Ladder position of the first steady rung. A tick whose probe REACHED the
// server holds here instead of climbing: the long-outage rungs are sized for
// a client that cannot reach the server at all, and that is demonstrably not
// what went wrong.
const recoverySteadyBeatAttempt = recoveryRetryDelaysMs.length;

// Ceiling on a single recovery request. Long enough for a slow-but-alive
// server, short enough that a blackholed connection costs one beat.
const recoveryRequestTimeoutMs = 8000;

// What reconcileFromPersisted learned from Postgres about the turn we hold open.
type PersistedReconcile = "adopted" | "absent" | "unreachable";

// What /inflight said — or that it could not be asked. submissionID names the
// POST /chat submission the reported turn was started FOR (#1592); "" means
// the server said nothing about it, which is no evidence rather than a denial.
type InflightProbe =
  | {
      kind: "answer";
      inflight: boolean;
      turnID: string;
      submissionID: string;
    }
  | { kind: "unreachable" };

// What the per-turn outcome endpoint said about the turn a slot is holding
// open (#1593). Three answers, and the third is not a failure of the second:
//   "answer"      — the server named the turn's state.
//   "unreachable" — we could not ask (thrown fetch, 5xx, an expired session).
//   "unknown"     — there is nothing to ask ABOUT: we never learned the turn's
//                   id, or the server has no such turn for this conversation.
//                   The caller keeps whatever behavior it had before the
//                   outcome existed, rather than waiting for an answer that is
//                   never coming.
type TurnOutcomeProbe =
  | ({ kind: "answer" } & TurnOutcome)
  | { kind: "unreachable" }
  | { kind: "unknown" };

// The response header POST /chat sets naming the conversation it is streaming
// (#1591). A brand-new chat learns its real id from the `conversation` SSE
// frame; this header carries the same id on the response itself, so a socket
// that dies before that frame still leaves an id the recovery chain can probe.
const conversationIdHeader = "X-Fleet-Conversation-Id";

// The response header naming the turn a POST /chat response streams.
const turnIdHeader = "X-Fleet-Turn-Id";

// A send this tab took for a queued one and the server started directly.
type DirectSend = {
  // The place it was sent in (sendOrderRef), which need not be the place its
  // answer came in.
  order: number;
  // Its input_id.
  id: string;
  text: string;
  // "" until the server has named it (showDirectTurn).
  turnID: string;
  // Its turn is over and was not watched here (keepUnsentSends).
  missed?: boolean;
};

// Such a send whose turn is not on screen yet (performDirectHandoff).
type DirectHandoff = {
  send: DirectSend;
  // Other work may be missing before it, so the database is read first.
  reload: boolean;
  running?: boolean;
  timer?: number;
};

// answersOurSubmission compares the submission id /inflight reported against
// the one this client sent. `null` = no evidence either way (one side is
// silent — an older server, a turn nobody's submission named). Only an
// outright `false` may stop a client attaching to a live turn: a lost
// acknowledgement leaves the browser unable to tell its own turn from one that
// was already running, and attaching to the wrong one renders a stranger's
// answer under a prompt it never saw (#1592).
const answersOurSubmission = (
  probe: InflightProbe,
  ours: string,
): boolean | null => {
  if (probe.kind !== "answer") return null;
  if (!ours || !probe.submissionID) return null;
  return probe.submissionID === ours;
};

// Ceiling on waiting for a superseded stream's own teardown to unwind before
// the replacement attaches. Bounded so a wedged unwind degrades to "no
// reconnect this round" (the watchdog retries) instead of hanging.
const supersedeUnwindTimeoutMs = 2000;

// Small awaited delay. Isolated like nowMs so the async stream handlers keep
// clear of the React Compiler's purity rules.
const delay = (ms: number) =>
  new Promise<void>((resolve) => window.setTimeout(resolve, ms));

// Classifies the /api/chat response to a mode:"queue" submission (#824).
// The server only honors queueing while a turn is actually RUNNING; if our
// busy flag was stale (the turn finished between our check and the server's),
// the same POST starts a direct turn and the response is a live SSE stream,
// not a JSON queue ack. Treating that as an ack leaves a billed turn running
// with nobody reading it — no user bubble, no stream, nothing in the queue.
//   "queued" — JSON ack (202 accepted, or 200 idempotent replay)
//   "stream" — a live turn started on this response; hand off to the
//              reattach path instead of ignoring the body
//   "error"  — refused (429 queue full, 5xx, …); give the text back
export function classifyQueueSubmitResponse(res: {
  ok: boolean;
  status: number;
  headers: { get(name: string): string | null };
}): "queued" | "stream" | "error" {
  if (!res.ok && res.status !== 202) return "error";
  const contentType = res.headers.get("content-type") ?? "";
  return contentType.toLowerCase().includes("text/event-stream")
    ? "stream"
    : "queued";
}

// Reads a refused lockdown model override off a /api/chat rejection (#1588).
//
// A lockdown deployment refuses a model its allow-list forbids with 400 rather
// than quietly running the turn on a different one — a deliberate API client
// has to be told — and names the slug to use instead in the same body. A
// browser can hold a stale slug through no fault of the user (the operator
// narrowed the allow-list, the tiers behind it moved, or the server migrated
// the conversation while this tab was asleep and the `conversation` event never
// arrived), and for it a bare refusal is a loop it can only escape by
// reloading. So we read the correction out and resend the turn once with it.
//
//   null  — not a lockdown model refusal: handle it like any other error.
//   model — "" when the server offered no correction (an allow-list made only
//           of globs has no literal slug to name); then the user must pick.
export function parseLockdownModelRefusal(
  status: number,
  bodyText: string,
): { message: string; model: string } | null {
  if (status !== 400) return null;
  let parsed: unknown;
  try {
    parsed = JSON.parse(bodyText);
  } catch {
    return null;
  }
  if (typeof parsed !== "object" || parsed === null) return null;
  const body = parsed as { code?: unknown; error?: unknown; model?: unknown };
  // Keyed off the machine-readable code, never the prose.
  if (body.code !== "lockdown_model_not_allowed") return null;
  return {
    message: typeof body.error === "string" ? body.error : "",
    model: typeof body.model === "string" ? body.model.trim() : "",
  };
}

// reportsOutageToElection decides whether a finished probe may tell the
// cross-tab election what it learned (#1595).
//
// An ANSWER always reports, whatever generation the tick belongs to: it is a
// fact about the server, and the worst it can do is put tabs back on their own
// free ladders early. An OUTAGE reports only while the tick is still current.
// A nudge deliberately arms a newer tick while an older one may still be
// inside its bounded /inflight request, so an older probe timing out AFTER a
// newer one answered would otherwise re-assert an outage that is no longer
// true — and the newer tick, needing another beat, could then be parked behind
// another tab's lock rather than keeping its own ladder. That holder may
// already be inside a long-lived stream, which is the one outcome this design
// must never produce: a tab worse off than independent recovery.
export function reportsOutageToElection(args: {
  answered: boolean;
  superseded: boolean;
}): boolean {
  return args.answered || !args.superseded;
}

// preferredTurnID picks which turn id to ask the server about.
//
// `||` semantics, deliberately, and this is a fix rather than a style choice.
// The first arm of a chain whose stream died before `turn.started` OWNS the
// empty string — it never learned an id — and `??` treats "" as present,
// because "" is neither null nor undefined. A later probe or reattach learns
// the real id, and with `??` every subsequent arm kept asking about no turn at
// all: a turn that then failed before answering settled as the generic
// connection-drop verdict instead of the server's real cause.
export function preferredTurnID(
  ownedTurnID: string | undefined,
  learnedTurnID: string | undefined,
): string {
  return ownedTurnID || learnedTurnID || "";
}

// correctedModelAdoption decides what to do with a lockdown refusal that names
// a replacement model. Two independent answers, and keeping them independent is
// the point:
//
//   resend          — retry this submission with the corrected model. Nothing
//                     was accepted by the server, so the POST *is* the
//                     submission; not resending silently drops the user's
//                     message. It must not depend on what the user is looking
//                     at now.
//   adoptIntoPicker — write the corrected model into the model picker. The
//                     picker belongs to the conversation on screen, not to the
//                     one this response answers, so this is allowed only while
//                     the refused turn's conversation is still the active one.
//                     Background and parallel streams are supported, so submit
//                     in lockdown conversation A, navigate to B, and an
//                     unguarded write would rewrite B's model to A's
//                     correction.
//
// A refusal that names no model (a glob-only allow-list has no literal slug)
// corrects nothing and is surfaced as an error instead; a retry that is itself
// refused is not retried again.
export function correctedModelAdoption(args: {
  refusalModel: string;
  // Optional because streamTurn's own parameter is: the first attempt simply
  // omits it. Absent means "not a retry".
  isModelRetry?: boolean;
  activeConvKey: string | null;
  target: string;
}): { resend: boolean; adoptIntoPicker: boolean } {
  const canCorrect = args.refusalModel !== "" && !args.isModelRetry;
  return {
    resend: canCorrect,
    adoptIntoPicker: canCorrect && args.activeConvKey === args.target,
  };
}

// persistedAnswersLocalTurn reports whether the CANONICAL (Postgres) copy of a
// conversation already contains a finished assistant reply for the turn the
// client is still holding open — i.e. whether hitting refresh right now would
// show the answer.
//
// Two conditions, both load-bearing:
//   - the transcript holds a completed, non-failed assistant message (the
//     reply landed and the turn was sealed), and
//   - the transcript UP TO that reply covers at least as many user turns as
//     our in-memory copy.
//
// The second guard is what keeps this from adopting a STALE transcript. A
// conversation whose previous turn completed also contains an assistant
// reply; without the user-turn count we would happily swap the live turn's
// prompt out of the transcript and call it a recovery. Counting user messages
// (not entries) is the comparison that survives historyToMessages' grouping:
// it merges an assistant's text/tool_call/tool_result rows into one message
// but never merges user rows.
//
// The reply need NOT be the last row, and insisting it was is how a correct
// recovery turned into a wrong "Turn failed" (#1584). The server commits a
// turn's user message when that turn STARTS, long before it has an answer, so
// a successor already running leaves the transcript ending in ITS user row
// with our completed answer immediately above. Reading that shape as "no
// answer for your turn" stamps a slot failed over an answer sitting right
// there. Trailing user rows are skipped, and excluded from the count as well:
// they belong to a LATER turn and cannot be evidence that ours is covered.
//
// `requireTrailingAnswer` turns that skipping OFF, for the one caller that
// must not have it: a successor chase is waiting on the SUCCESSOR's answer,
// and the predecessor's — which is what sits above a successor's committed
// prompt — cannot stand in for it. A successor that ended before producing
// anything would otherwise read as answered (#1584).
//
// Not every assistant-role message is a reply (isAssistantReply): a
// compaction summary and a message that only carries fleet's notices are
// drawn as assistant messages too, and either can be written after a prompt
// that has no answer (a turn that failed before writing anything, or one
// still running). They are skipped in both modes and can never be the reply,
// or the unanswered turn reads as answered and its failure, or the running
// turn's recovery, is lost. Skipping them is safe because neither is
// evidence for or against a turn: the reply, or the prompt, below them
// decides.
//
// All of that is for a prompt whose stored row is not known. When it is, from
// the tab or from what the read says of its sends (`sent`), only a reply in
// that very turn answers it. A chase (`requireTrailingAnswer`) waits for a turn
// that is not in `localMessages`.
export function persistedAnswersLocalTurn(
  history: HistoryEntry[] | null | undefined,
  localMessages: Message[],
  options: { requireTrailingAnswer?: boolean; sent?: SentInputs } = {},
): boolean {
  const persisted = historyToMessages(history ?? []);
  const row = options.requireTrailingAnswer ? undefined : openPromptRow(localMessages, options.sent);
  if (row !== undefined) return answersPrompt(persisted, row);
  const skippable = (m: Message) =>
    (m.role === "assistant" && !isAssistantReply(m)) ||
    (!options.requireTrailingAnswer && m.role === "user");
  let idx = persisted.length - 1;
  while (idx >= 0 && skippable(persisted[idx])) idx -= 1;
  const reply = persisted[idx];
  if (
    !reply ||
    !isAssistantReply(reply) ||
    reply.state !== "done" ||
    reply.failed
  ) {
    return false;
  }
  // A message the server never stored is no turn to be covered: counting it
  // would keep every later answer from being recovered.
  const userTurns = (messages: Message[]) =>
    messages.reduce((n, m, i) => n + (m.role === "user" && unsentEnd(messages, i) < 0 ? 1 : 0), 0);
  return userTurns(persisted.slice(0, idx + 1)) >= userTurns(localMessages);
}

// Server-trusted attachment metadata returned by POST /api/attachments and
// forwarded in the /api/chat body. Local to the turn loop.
type UploadedAttachmentMeta = {
  name: string;
  path: string;
  size: number;
  mime?: string;
};

// TurnStreamDeps is the complete, typed surface the moved loop bodies read or
// call. Composer- and transport-state members reuse the source hooks' types
// (indexed access) so the assembly site's `satisfies TurnStreamDeps` flags any
// drift at the point of omission, not just inside a body. Every field here is
// referenced by at least one moved body.
export interface TurnStreamDeps {
  /**
   * The chat is open in dashboard view (docs/DASHBOARD-VIEW.md): each POST
   * carries view:"dashboard" so the server notes it in the turn's injected
   * context. A presentation hint only.
   */
  dashboardView?: boolean;
  /**
   * The panels on the dashboard board, in order, sent as `board` with
   * view:"dashboard" so the agent can tell which card "this chart" is.
   */
  dashboardBoard?: { title: string; card_id: string; panel?: string; pinned?: boolean }[];
  /** What is open in the side panel (docs/SIDE-PANEL.md), sent as `open_item`. */
  openItem?: OpenItem;
  // Per-conversation message store + assorted component callbacks.
  setConvMessages: (
    convId: string,
    updater: Message[] | ((prev: Message[]) => Message[]),
  ) => void;
  getConvMessages: (convId: string) => Message[];
  renameConvKey: (oldKey: string, newKey: string) => void;
  patchAssistantMessage: (
    convId: string,
    assistantId: number,
    updater: (message: Message) => Message,
  ) => void;
  startThinkingCrossfade: (assistantId: number) => void;
  refreshConversations: () => Promise<void>;
  loadConversation: (
    conversationId: string,
    options?: {
      preserveScroll?: boolean;
      background?: boolean;
      restore?: boolean;
      /** Retires the request on a timeout; see the recovery reconciler. */
      signal?: AbortSignal;
      // Set ONLY by the recovery reconciler. An ordinary load must leave a
      // conversation whose slot recovery owns alone; this one is the
      // deliberate swap to the canonical copy (#1584).
      adopt?: boolean;
      // Called once the load has put its transcript on screen; a load can
      // end without doing so (a stream attached while it was in flight).
      onApplied?: () => void;
    },
  ) => Promise<void>;
  loadMemories: () => Promise<void>;
  loadRankedModels: () => Promise<void>;
  loadCatalogModels: () => Promise<void>;
  nextPendingKey: () => string;
  // Composer helpers (usePerConvComposerState).
  setPromptForKey: PerConvComposerState["setPromptForKey"];
  restorePromptForKey?: PerConvComposerState["restorePromptForKey"];
  setPendingAttachmentsForKey: PerConvComposerState["setPendingAttachmentsForKey"];
  setAttachmentErrorForKey: PerConvComposerState["setAttachmentErrorForKey"];
  markConvUploading: PerConvComposerState["markConvUploading"];
  markConvUploadDone: PerConvComposerState["markConvUploadDone"];
  getPendingAttachmentsForKey: PerConvComposerState["getPendingAttachmentsForKey"];
  promoteComposerKey: PerConvComposerState["promoteComposerKey"];
  // Component state setters.
  setConversations: Dispatch<SetStateAction<ConversationSummary[]>>;
  setActiveConversationId: Dispatch<SetStateAction<string | null>>;
  setSelectedPersona: Dispatch<SetStateAction<string>>;
  setSelectedModel: Dispatch<SetStateAction<string>>;
  setModelPickerOpen: Dispatch<SetStateAction<boolean>>;
  setModelSearchQuery: Dispatch<SetStateAction<string>>;
  setPendingLockdown: Dispatch<SetStateAction<boolean>>;
  draftKeyRef?: RefObject<string>;
  pendingAutoApproveRef?: RefObject<Map<string, boolean>>;
  setPendingAutoApproveForKey?: (key: string, val: boolean) => void;
  pendingApprovalModeRef?: RefObject<Map<string, ConversationApprovalMode>>;
  setPendingApprovalModeForKey?: (
    key: string,
    mode: ConversationApprovalMode,
  ) => void;
  setSidebarOpen: Dispatch<SetStateAction<boolean>>;
  setSpreadsheetNudgeDismissed: Dispatch<SetStateAction<boolean>>;
  // Component-owned refs the loop reads/mutates.
  activeConversationIdRef: RefObject<string | null>;
  messagesByConvRef: RefObject<ReadonlyMap<string, Message[]>>;
  /**
   * The query a read of this conversation's history carries so it covers
   * exactly the part held in messagesByConvRef (docs/CHAT-HISTORY-WINDOW.md):
   * "" when the conversation is held whole. The recovery checks below compare
   * the server's history with the local messages turn for turn, so both must
   * span the same turns.
   */
  heldHistoryQuery?: (convId: string) => string;
  pendingApprovalScrollRef: RefObject<string | null>;
  serverModelByConvRef?: RefObject<Map<string, string>>;
  // Component state values (read-only in the loop).
  selectedModel: string;
  selectedPersona: string;
  mcpServers: MCPServerInfo[];
  pendingLockdown: boolean;
  userEmail: string;
  modelError: { message: string; modelsUrl: string } | null;
  // Turn-stream transport state (useTurnStreamState).
  markConvStreaming: TurnStreamState["markConvStreaming"];
  markConvIdle: TurnStreamState["markConvIdle"];
  abortControllersRef: TurnStreamState["abortControllersRef"];
  attachedConvIdsRef: TurnStreamState["attachedConvIdsRef"];
  lastEventIdByConvRef: TurnStreamState["lastEventIdByConvRef"];
  currentTurnIdByConvRef: TurnStreamState["currentTurnIdByConvRef"];
  reattachInFlightRef: TurnStreamState["reattachInFlightRef"];
  streamPulseRef: TurnStreamState["streamPulseRef"];
  serverHeartbeatMsRef: TurnStreamState["serverHeartbeatMsRef"];
  supersededStreamsRef: TurnStreamState["supersededStreamsRef"];
  livenessInFlightRef: TurnStreamState["livenessInFlightRef"];
  promoteStreamKey: TurnStreamState["promoteStreamKey"];
  streamingConvsRef: TurnStreamState["streamingConvsRef"];
  isStreaming: boolean;
  onPatrolUpdated?: (
    convId: string,
    schedules: ChatSchedule[],
    autoApprove?: boolean,
    approvalMode?: ConversationApprovalMode,
  ) => void;
  onMcpServersUpdated?: (convId: string, enabledOptional: string[]) => void;
  onUIAutoSubmitUpdated?: (convId: string, item: UIAutoSubmitState) => void;
  // The two ways this hook moves a chat's stored history itself, so the tab
  // does not later take its own turn for one that ran elsewhere (catchUp.ts):
  // a followed turn named the rows it stored, and Edit or Retry deleted some
  // (told before the request and after it: a chat read either side is stale).
  onHistoryPersisted?: (convId: string, ids: number[]) => void;
  onHistoryRemoved?: (convId: string) => void;
  onAutonomousAcceptanceRequired?: (convKey: string) => void;
  // Cross-tab election for the recovery chain's beat (#1595). Omitted, the
  // hook builds its own from the platform — `navigator.locks` plus a
  // BroadcastChannel where both exist, and today's independent per-tab chain
  // where they do not. Supplied only by tests, which drive several "tabs" in
  // one process; the hook owns whatever it is given and closes it on unmount.
  recoveryElection?: RecoveryElection;
}

// The public entry points the component/JSX still call. applyStreamEvent,
// pumpStreamResponse, streamTurn, and uploadPendingAttachments are internal
// to the loop and intentionally not returned.
export interface UseTurnStream {
  /**
   * True while the recovery chain owns this conversation's unsettled slot —
   * its outcome is unknown and the chain is re-probing. Callers that would
   * otherwise refresh or replace the conversation must leave it alone.
   */
  isRecoveringConv: (convId: string) => boolean;
  /**
   * The token a long-running conversation load compares against to notice
   * that recovery took the conversation while that load was in flight.
   * 0 means nobody owns it.
   */
  recoveryToken: (convId: string) => number;
  /**
   * Pull a recovery chain's next probe forward — for a tab that has just come
   * back to a conversation the chain owns.
   */
  nudgeRecovery: (convId: string) => void;
  /**
   * End a recovery chain because the user pressed Stop: settle its slot as
   * cancelled and free the conversation. Stop has no local controller to
   * abort once recovery owns an unreachable turn.
   */
  cancelRecovery: (convId: string) => void;
  // Resolves true when this call attached to a turn and pumped its stream
  // (so the caller knows the conversation was, and may still be, ours).
  reattachToConv: (convId: string, expectTurnID?: string, how?: { ownReplyOnly?: boolean }) => Promise<boolean>;
  // Finds an owner for a reply left in progress with none, and otherwise
  // follows whatever turn is running.
  followOpenReply: (convId: string) => Promise<void>;
  // Tab-return / watchdog recovery for a socket that died while the device
  // slept: adopt the persisted transcript when the turn has since finished,
  // or reconnect the live stream when it is still generating. `force` skips
  // the silence gate (use it for explicit tab returns, not periodic ticks).
  checkStreamLiveness: (
    convId: string,
    opts?: { force?: boolean },
  ) => Promise<"idle" | "healthy" | "recovered" | "reconnected">;
  // checkStreamLiveness across every attached conversation, not just the
  // active one. No-op while the tab is hidden.
  sweepStreamLiveness: (opts?: { force?: boolean }) => Promise<void>;
  submitPrompt: (
    submittedPrompt: string,
    opts?: {
      fromCard?: boolean;
      onUnsent?: () => void;
      // Where the server can be asked about this card send (its conversation
      // and input_id), kept with the hold for a later page load.
      onHeld?: (convId: string, submissionId: string) => void;
      // Whether the card still holds this send: once it does not (the user
      // pressed Unlock), the server checks for it stop.
      stillHeld?: () => boolean;
      // Send on this model instead of the selected one: a switch made in the
      // same click has not re-rendered selectedModel yet.
      model?: string;
      // The send's input_id (#785). A resend of the same answer passes the
      // id its first send had, so the server answers with that send instead
      // of running it twice; absent, a new one is made.
      inputId?: string;
      // The server had settled the given input_id as never run, so the send
      // went out again under this new one (the card keeps it for a resend).
      onInputId?: (inputId: string) => void;
      // A held send the server says ran.
      onLanded?: () => void;
    },
  ) => Promise<boolean>;
  /**
   * Re-arms the watch on a card answer held across a page load: the stored
   * hold names the send's conversation and input_id, and the server is asked
   * about that input until it settles, releasing the hold if it never ran
   * (onUnsent) and ending it if it ran (onLanded).
   */
  resumeHeldCardSend: (
    convId: string,
    submissionId: string,
    onUnsent: () => void,
    stillHeld?: () => boolean,
    onLanded?: () => void,
    // The hold was stored by an earlier frontend, which named the send by
    // its submission_id (generated apart from its input_id).
    bySubmission?: boolean,
  ) => void;
  regenerateLastAssistant: (messageId?: number) => Promise<void>;
  // Whether resendUserMessage would refuse right now (a turn is running, or
  // the send gate is closed). The inline editor reads it to keep the edit
  // open behind a disabled Resend instead of closing on a refused send.
  resendBlocked: boolean;
  resendUserMessage: (
    userMessageId: number,
    editedContent: string,
  ) => Promise<void>;
  // opts.model sends the retry on that model (and pins it, as any turn's
  // model does), for a switch the selected-model state has not caught up with.
  // Re-sends the last prompt, or the one `messageId` names: the last turn's,
  // or an unsent message (tabOnly.ts).
  retryLastUserMessage: (opts?: { model?: string; messageId?: number }) => Promise<void>;
  // #785 pending-input queue: per-conversation snapshot + mutations.
  //
  // A Map, not a Record: the key is a conversation id that arrives from the URL
  // and from stream events, and writing it as a computed property on a plain
  // object is the remote-property-injection shape CodeQL flags (a key like
  // "constructor" or "__proto__" would address the prototype chain rather than
  // a conversation). A Map has no prototype chain to address, so the class is
  // structurally impossible rather than guarded against.
  queuedInputs: ReadonlyMap<string, QueuedInput[]>;
  // Returns the fresh snapshot (null when the fetch failed — "unknown", not
  // "empty"), so callers can decide without re-reading React state.
  refreshQueue: (convId: string) => Promise<QueuedInput[] | null>;
  removeQueuedInput: (convId: string, inputId: string) => Promise<void>;
  // Resolves to what Send now did to the running turn: "now" (stopped),
  // "after_write" (a change it is making finishes first), "none" (nothing to
  // stop), or undefined when the answer did not say.
  sendNowQueuedInput: (convId: string, inputId: string) => Promise<SendNowInterrupt | undefined>;
  // The running turn of each conversation, as the server's turn.progress
  // frames report it. No entry: no turn, or nothing reported yet.
  liveTurns: ReadonlyMap<string, LiveTurn>;
  // Ask the conversation's running turn to stop gathering and answer from what
  // it has. Unlike Stop, the turn goes on to its answer.
  finishTurn: (convId: string) => Promise<void>;
  // Follow the server-side drain of this conversation's queue to the screen
  // (#785). Call it whenever a turn's stream ends.
  followQueueDrain: (convId: string, opts?: { unseen?: boolean }) => Promise<void>;
  // Per composer slot: why the last send was refused, when a budget was the
  // reason (docs/BUDGETS.md). The next send clears it.
  budgetNotices: ReadonlyMap<string, BudgetRefusal>;
  dismissBudgetNotice: (key: string) => void;
  // Follow the conversation for the turn fleet starts on its own after an
  // approval card of a critical_tool_resume tool is settled
  // (docs/RESUME-AFTER-APPROVAL.md). waitMs bounds how long to keep looking.
  followApprovalResume: (convId: string, waitMs: number) => Promise<void>;
}

const TERMINAL_TURN_EVENTS: ReadonlySet<string> = new Set([
  "turn.completed",
  "turn.cancelled",
  "turn.error",
  "turn.model_required",
]);

// The sends the person replaced with Edit or Retry, by input_id. The turn of
// one can go on for a while after it failed, and a page that opens meanwhile
// follows it: its message is shown then, but not kept as an unsent one. Of the
// page and not of the hook, for the visit to Patrols in between.
const resentSends = new Set<string>();

// The server refused a send because of the sender's budget: nothing was
// stored or started.
class BudgetRefusedError extends Error {
  constructor(readonly refusal: BudgetRefusal) {
    super("budget refused");
    this.name = "BudgetRefusedError";
  }
}

export function useTurnStream(deps: TurnStreamDeps): UseTurnStream {
  // Destructure into the SAME local names the moved bodies already use, so
  // the bodies below are verbatim. Fresh each render; no memoization.
  const {
    setConvMessages: setConvMessagesRaw,
    getConvMessages,
    renameConvKey,
    patchAssistantMessage: patchAssistantMessageRaw,
    startThinkingCrossfade,
    refreshConversations,
    loadConversation,
    loadMemories,
    loadRankedModels,
    loadCatalogModels,
    nextPendingKey,
    setPromptForKey,
    setPendingAttachmentsForKey,
    setAttachmentErrorForKey,
    markConvUploading,
    markConvUploadDone,
    getPendingAttachmentsForKey,
    promoteComposerKey,
    setConversations,
    setActiveConversationId,
    setSelectedPersona,
    setSelectedModel,
    setModelPickerOpen,
    setModelSearchQuery,
    setPendingLockdown,
    draftKeyRef,
    pendingAutoApproveRef,
    setPendingAutoApproveForKey,
    pendingApprovalModeRef,
    setPendingApprovalModeForKey,
    setSidebarOpen,
    setSpreadsheetNudgeDismissed,
    activeConversationIdRef,
    messagesByConvRef,
    heldHistoryQuery = () => "",
    pendingApprovalScrollRef,
    serverModelByConvRef,
    selectedModel,
    selectedPersona,
    mcpServers,
    pendingLockdown,
    dashboardView,
    dashboardBoard,
    openItem,
    userEmail,
    modelError,
    markConvStreaming,
    markConvIdle: markConvIdleRaw,
    abortControllersRef,
    attachedConvIdsRef,
    lastEventIdByConvRef,
    currentTurnIdByConvRef,
    reattachInFlightRef,
    streamPulseRef,
    serverHeartbeatMsRef,
    supersededStreamsRef,
    livenessInFlightRef,
    promoteStreamKey,
    streamingConvsRef,
    isStreaming,
  } = deps;

  // Every write to the transcript passes through settleDone (turnNarration.ts):
  // a slot that turns `done` on ANY path — a terminal frame, Stop before the
  // turn.cancelled frame lands, a recovered outcome — gets its folded narration
  // back unless text.replace delivered the final answer. One choke point
  // instead of a settle call at each of the many places that end a turn.
  const setConvMessages: TurnStreamDeps["setConvMessages"] = (convId, updater) =>
    setConvMessagesRaw(convId, (prev) =>
      settleDoneMessages(typeof updater === "function" ? updater(prev) : updater),
    );
  const patchAssistantMessage: TurnStreamDeps["patchAssistantMessage"] = (
    convId,
    assistantId,
    updater,
  ) => patchAssistantMessageRaw(convId, assistantId, (m) => settleDone(updater(m)));

  // #785: per-conversation pending-input queue, fed by queue.updated events
  // on the live stream and by GET /queue on submit/reconnect.
  const [queuedInputs, setQueuedInputs] = useState<
    ReadonlyMap<string, QueuedInput[]>
  >(() => new Map<string, QueuedInput[]>());
  // The latest snapshot, for a watch registered after it arrived.
  const queuedInputsRef = useRef(queuedInputs);
  useEffect(() => {
    queuedInputsRef.current = queuedInputs;
  }, [queuedInputs]);
  // A snapshot is readable at once (the stream that delivered it reads it
  // before the next render: settleDrainedHolds), not only after the render.
  const putQueue = (convId: string, items: QueuedInput[]) => {
    queuedInputsRef.current = new Map(queuedInputsRef.current).set(convId, items);
    setQueuedInputs((cur) => new Map(cur).set(convId, items));
  };
  const [budgetNotices, setBudgetNotices] = useState<ReadonlyMap<string, BudgetRefusal>>(
    () => new Map<string, BudgetRefusal>(),
  );
  const putBudgetNotice = (key: string, refusal: BudgetRefusal | null) =>
    setBudgetNotices((cur) => {
      if (!refusal && !cur.has(key)) return cur;
      const next = new Map(cur);
      if (refusal) next.set(key, refusal);
      else next.delete(key);
      return next;
    });
  const restorePrompt = (key: string, text: string) =>
    (deps.restorePromptForKey ?? setPromptForKey)(key, text);
  // The running turns' live snapshots. Each frame replaces the last; the entry
  // goes when the turn ends or this browser stops following it, so a later
  // turn never starts with an earlier one's numbers.
  const [liveTurns, setLiveTurns] = useState<ReadonlyMap<string, LiveTurn>>(() => new Map<string, LiveTurn>());
  const patchLiveTurn = (convId: string, update: (cur: LiveTurn) => LiveTurn) =>
    setLiveTurns((cur) => new Map(cur).set(convId, update(cur.get(convId) ?? EMPTY_LIVE_TURN)));
  const dropLiveTurn = (convId: string) =>
    setLiveTurns((cur) => {
      if (!cur.has(convId)) return cur;
      const next = new Map(cur);
      next.delete(convId);
      return next;
    });
  // The server named the running turn. Another turn's state is not carried over.
  const nameLiveTurn = (convId: string, turnId: string) =>
    setLiveTurns((cur) =>
      cur.get(convId)?.turnId === turnId ? cur : new Map(cur).set(convId, { ...EMPTY_LIVE_TURN, turnId }),
    );
  const markConvIdle: TurnStreamDeps["markConvIdle"] = (convId) => {
    dropLiveTurn(convId);
    markConvIdleRaw(convId);
  };
  // One drain-follower per conversation (followQueueDrain re-enters itself
  // through the reattach it awaits).
  const queueFollowInFlightRef = useRef<Set<string>>(new Set<string>());
  // A follow request that arrived while that conversation's follower was
  // already running, and after its latest queue read. The running one may
  // have read its snapshot before the newly accepted row committed, and would
  // stop on an empty queue; it runs once more on its way out instead of the
  // request being dropped. The value carries the request's `unseen` hint.
  const queueFollowRerunRef = useRef<Map<string, boolean>>(new Map<string, boolean>());
  // Conversations with queue work a follow was told of but could not look
  // for (another stream was attached, or its own reattach was streaming):
  // the next pass of a follow counts it unseen, so a queued turn that drains
  // and finishes unobserved is still reloaded onto the screen.
  const owedUnseenRef = useRef(new Set<string>());
  // Set while a follower awaits its OWN reattach. That reattach's stream end
  // calls back into followQueueDrain, which is the follower re-entering
  // itself, not a new request: its loop re-reads the queue next anyway, and
  // counting it as a rerun would restart the follower — with a fresh turn
  // budget — after every turn it streamed.
  const queueFollowReattachingRef = useRef<Set<string>>(new Set<string>());
  // One resume-follower per conversation; a newer request only extends the
  // deadline of the one already looking.
  const resumeFollowDeadlineRef = useRef<Map<string, number>>(
    new Map<string, number>(),
  );
  // Recovery chain state (#1583/#1584); see "Recovery ownership" below.
  // The pending timer per conversation...
  const recoveryRetriesRef = useRef<Map<string, number>>(
    new Map<string, number>(),
  );
  // ...the slot each chain is recovering, held for the chain's whole life...
  // A successor chase has no assistant slot of its own — the turn it follows
  // was submitted after the one the chain recovered, so there is nothing in
  // recoveryOwnedRef to name it by. It still has to be cancellable while it is
  // inside a request, woken on tab return, and to free the conversation it
  // holds busy, so it gets its own map. Presence is the live flag and every
  // await in the chase re-checks it; the record carries only the pending
  // timer, which is absent precisely while a request is in flight.
  const recoveryChaseRef = useRef<
    Map<string, { timer?: number; turnID?: string; gen: number }>
  >(new Map<string, { timer?: number; turnID?: string; gen: number }>());
  // Per-conversation epoch: it changes on EVERY recovery transition — a chain
  // arming or releasing, a chase starting or ending. A long-running
  // conversation load captures it before its fetch and drops its response if
  // it has moved, which the owned generation alone could not do: that reads 0
  // both before recovery starts and while a chase (unattached, and about to
  // use the slot) is running, so a load spanning exactly that handover saw no
  // change at all (#1584).
  // Conversations whose submission the server started DIRECTLY while this tab
  // still had the conversation in other hands: the previous turn's stream was
  // closing, or a chase was busy with a different turn (#1584). Neither will
  // show ours, and the queue follower has nothing to find because ours is
  // running rather than queued. Whoever holds the conversation hands over to
  // it on the way out instead (performDirectHandoff). An entry goes when its
  // turn is attached (reattachToConv), when the database has shown it, or on
  // Stop. Only the newest is kept: the server starts a turn directly only once
  // the one before it is over, so a reload shows the older ones, but for one
  // that failed before it stored its prompt (keepUnsentSends).
  const pendingDirectHandoffRef = useRef<Map<string, DirectHandoff>>(
    new Map<string, DirectHandoff>(),
  );
  // The sends of a chat the server started directly, in the order they were
  // sent: the newest, and the ones keepUnsentSends has yet to ask about.
  const directSendsRef = useRef(new Map<string, DirectSend[]>());
  const sendOrderRef = useRef(0);
  const recoveryEpochRef = useRef<Map<string, number>>(
    new Map<string, number>(),
  );
  const bumpRecoveryEpoch = (convId: string): void => {
    recoveryEpochRef.current.set(
      convId,
      (recoveryEpochRef.current.get(convId) ?? 0) + 1,
    );
  };
  // `gen` serializes ticks. A tick deletes its timer entry BEFORE its first
  // await, so a focus / visibility / online event arriving during that request
  // reaches nudgeRecovery and arms a second tick for the same slot. Arming
  // bumps the generation, and every resumed callback checks its own against
  // the current one: the older tick exits instead of acting on a slot the
  // newer tick may already have adopted and released (#1584).
  const recoveryOwnedRef = useRef<
    Map<
      string,
      { assistantId: number; gap: boolean; turnID: string; gen: number }
    >
  >(
    new Map<
      string,
      { assistantId: number; gap: boolean; turnID: string; gen: number }
    >(),
  );
  // ...and the flag a callback already past its timer checks after each await.
  const recoveryUnmountedRef = useRef(false);
  // One monotonic sequence for every chain the hook ever arms. See the arming
  // comment in scheduleRecoveryRetry for why it is not per-record.
  const recoveryGenSeqRef = useRef(0);
  // The submission id this client last sent for each conversation slot
  // (#1592), carried past the POST so the recovery chain can compare it with
  // the one /inflight reports. A Map, not an object: a conversation id is
  // remote input and indexing an object with it is a property-injection sink.
  // One entry per slot is enough — a client only has one submission in flight
  // per conversation at a time. It is consulted only where the chain has no
  // turn id of its own, which is reachable only from a direct submit whose
  // stream died before turn.started; the entry is that submission's. And a
  // stale entry could at worst make a probe read as "not ours", which leaves
  // the slot mid-flight for the next tick — a later recovery, never a binding
  // to the wrong turn.
  const submissionIdByConvRef = useRef<Map<string, string>>(
    new Map<string, string>(),
  );
  // Cross-tab election for the chain's beat (#1595). Built on first use rather
  // than in an effect, because a chain can be armed before effects have run,
  // and dropped to null by the unmount cleanup so React's Strict Mode
  // setup-cleanup-setup cycle rebuilds it instead of leaving every later chain
  // holding a closed channel.
  const recoveryElectionRef = useRef<RecoveryElection | null>(null);
  const recoveryElection = (): RecoveryElection => {
    const existing = recoveryElectionRef.current;
    if (existing) return existing;
    // A callback resuming after unmount still reaches the release paths, and
    // building a real election for it would open a channel and a visibility
    // listener with nobody left to close them. Hand it an inert one — and do
    // not cache it, or the Strict Mode re-setup would inherit it.
    if (recoveryUnmountedRef.current)
      return createRecoveryElection({ locks: null });
    const made = deps.recoveryElection ?? createRecoveryElection();
    recoveryElectionRef.current = made;
    return made;
  };
  const refreshQueue = async (
    convId: string,
    signal?: AbortSignal,
  ): Promise<QueuedInput[] | null> => {
    const url = conversationApiUrl(convId, "/queue");
    if (!url) return null;
    try {
      const res = await fetch(url, signal ? { signal } : undefined);
      if (res.status === 401) {
        notifySessionExpired();
        return null;
      }
      if (!res.ok) return null;
      const body = (await res.json()) as { items?: QueuedInput[] };
      const items = body.items ?? [];
      putQueue(convId, items);
      return items;
    } catch {
      // snapshot refresh is best-effort; the next queue.updated self-heals
      return null;
    }
  };
  const removeQueuedInput = async (convId: string, inputId: string) => {
    let unauthorized = false;
    try {
      const url = conversationApiPath(convId, "queue", inputId);
      if (url) {
        const res = await fetch(url, { method: "DELETE" });
        if (res.status === 401) {
          unauthorized = true;
          notifySessionExpired();
        }
      }
    } finally {
      if (!unauthorized) void refreshQueue(convId);
    }
  };
  const sendNowQueuedInput = async (convId: string, inputId: string): Promise<SendNowInterrupt | undefined> => {
    let unauthorized = false;
    try {
      const url = conversationApiPath(convId, "queue", inputId, "send-now");
      if (!url) return undefined;
      const res = await fetch(url, { method: "POST" });
      if (res.status === 401) {
        unauthorized = true;
        notifySessionExpired();
        return undefined;
      }
      if (!res.ok) {
        // Refused before anything was stopped: the row is still queued.
        const refusal = await readBudgetRefusal(res);
        if (refusal) putBudgetNotice(convId, refusal);
        return undefined;
      }
      putBudgetNotice(convId, null);
      const body = (await res.json().catch(() => null)) as { interrupt?: unknown } | null;
      const v = body?.interrupt;
      return v === "now" || v === "after_write" || v === "none" ? v : undefined;
    } catch {
      return undefined;
    } finally {
      if (!unauthorized) void refreshQueue(convId);
    }
  };

  const finishTurn = async (convId: string) => {
    const url = conversationApiPath(convId, "finish");
    // Always names the turn on screen: the server takes a request without an id
    // for whichever turn is running, which by then may be the next one.
    const turnId = liveTurns.get(convId)?.turnId;
    if (!url || !turnId) return;
    patchLiveTurn(convId, (cur) => ({ ...cur, finishing: true, finishFailed: false }));
    let failed = true;
    try {
      const res = await fetch(url, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ turn_id: turnId }),
      });
      if (res.ok) return;
      if (res.status === 401) notifySessionExpired();
      // 409: the turn ended first. Its own end is about to reach the screen.
      failed = res.status !== 409;
    } catch {
      // Not delivered, as far as this browser knows: offer it again.
    }
    setLiveTurns((cur) => {
      const live = cur.get(convId);
      return live?.turnId === turnId ? new Map(cur).set(convId, { ...live, finishing: false, finishFailed: failed }) : cur;
    });
  };

  // ── Losing the socket is not the same as losing the turn ────────────────
  //
  // Every path below used to settle an orphaned assistant slot by stamping
  // `state: "done"` on the spot. That invents a terminal state we never
  // observed: the bubble renders as "The assistant finished without a
  // written reply." (or the literal "No response returned.") even though the
  // turn completed fine and Postgres holds the entire answer. That is the
  // walk-away-and-come-back report — a phone locks mid-turn, the OS severs
  // the socket, the user reopens the tab and is told the assistant said
  // nothing, and a manual refresh immediately shows the full reply.
  //
  // The fix is to make "we lost the stream" mean "ask the server", not
  // "declare the turn empty". Postgres is the canonical record; refreshing
  // works precisely because it reads from there. These helpers do the same
  // read automatically.

  // Every recovery request is bounded. A connection that is accepted and then
  // blackholed — not refused — would otherwise hang this await forever: the
  // tick has already dropped its timer and only schedules the next one after
  // the await returns, so the "persistent" chain would stop for good with the
  // conversation still busy and invisible to the liveness watchdog (its
  // conversation is no longer attached). A timeout reads as `unreachable`,
  // which is exactly what it is.
  const recoveryRequestSignal = (): AbortSignal | undefined =>
    typeof AbortSignal !== "undefined" &&
    typeof AbortSignal.timeout === "function"
      ? AbortSignal.timeout(recoveryRequestTimeoutMs)
      : undefined;

  // reloadCanonical swaps the in-memory transcript for the database's, which
  // is programmatically what the user's manual refresh does.
  //
  // loadConversation issues its own fetch, which carries no signal of ours. A
  // recovery tick awaits this call with its timer already gone, so a
  // connection blackholed between requests would stall the chain
  // indefinitely. Bound the WAIT, not the work: the load finishes in the
  // background either way and its adoption is idempotent.
  const reloadCanonical = async (
    convId: string,
  ): Promise<"adopted" | "unreachable"> => {
    // Release the attach handle first: loadConversation deliberately
    // short-circuits for a conversation it believes is still streaming (the
    // in-memory copy is newer than the DB in that case). Here the opposite is
    // true — the DB is the newer copy.
    attachedConvIdsRef.current.delete(convId);
    const reloadTimedOut = Symbol("reload-timeout");
    const outcome = await Promise.race([
      loadConversation(convId, {
        preserveScroll: true,
        background: true,
        restore: true,
        adopt: true,
        // Bounding the WAIT is not enough: without this the request outlives
        // its timeout, and a long outage at the steady beat would pile up
        // history fetches until the browser's per-origin pool is full.
        signal: recoveryRequestSignal(),
      }),
      delay(recoveryRequestTimeoutMs).then(() => reloadTimedOut),
    ]);
    if (outcome === reloadTimedOut) {
      // The transcript never landed, so nothing was adopted. Saying otherwise
      // would have the caller release recovery and idle the conversation over
      // a slot still marked streaming, with no timer and no stream left to
      // heal it. "Unreachable" is the truth and the chain comes back (the
      // load may still complete in the background; its adoption is
      // idempotent).
      return "unreachable";
    }
    return "adopted";
  };

  // reconcileFromPersisted adopts the canonical transcript when it already
  // answers the turn we are holding open — programmatically what the user's
  // manual refresh does.
  //
  // Three outcomes, and the third is the one that matters (#1583):
  //   "adopted"     — Postgres answered this turn; the swap happened.
  //   "absent"      — Postgres answered and has NO completed reply for it.
  //   "unreachable" — we could not ask (thrown fetch, 5xx from the proxy).
  // A phone that wakes before its radio is back throws here, and "could not
  // ask" used to be reported exactly like "no answer" — which is how a turn
  // still running on the server got stamped "Turn failed" until a refresh.
  const reconcileFromPersisted = async (
    convId: string,
    options: { requireTrailingAnswer?: boolean } = {},
  ): Promise<PersistedReconcile> => {
    if (isPendingKey(convId)) return "absent";
    // An id that fails the URL gate has no server copy we could ask for.
    const readUrl = conversationApiUrl(convId, heldHistoryQuery(convId));
    if (!readUrl) return "absent";
    const url = askingAfterSends(readUrl, messagesByConvRef.current.get(convId) ?? []);
    try {
      const res = await fetch(url, {
        cache: "no-store",
        signal: recoveryRequestSignal(),
      });
      if (res.status === 401) notifySessionExpired();
      if (indeterminateStatus(res.status)) return "unreachable";
      if (!res.ok) return "absent";
      const data = (await res.json()) as { history?: HistoryEntry[] | null; sent?: unknown };
      const local = messagesByConvRef.current.get(convId) ?? [];
      const sent = parseSentInputs(data.sent);
      for (const [key, { turnId }] of sent ?? []) if (turnId) turnOfSendRef.current.set(key, turnId);
      if (withSentRows(local, sent) !== local) setConvMessages(convId, (current) => withSentRows(current, sent));
      if (!persistedAnswersLocalTurn(data.history, local, { ...options, sent }))
        return "absent";
      // Awaited, not returned: loadConversation makes its own request, and a
      // rejection from it has to become "unreachable" HERE. A recovery tick
      // has already dropped its timer and runs fire-and-forget, so an escaped
      // rejection would leave ownership registered with no stream and no
      // retry — the conversation busy for good.
      return await reloadCanonical(convId);
    } catch {
      // The server did not answer — the caller must NOT read this as "no
      // answer exists". It leaves the slot mid-flight and re-asks later.
      return "unreachable";
    }
  };

  // submissionLanded asks the server what became of a send, by the input_id
  // it was sent with (GET .../queue/inputs/{input_id}: the read-only form of
  // the replay a resend of that id gets, so asking never runs anything). A
  // 404 is a send the server never received (or a chat that is gone): "no",
  // as for one it settled as never run. A read that could not be made is
  // "unknown", never "no": the server may well hold the send.
  const submissionLanded = async (
    convId: string,
    inputId: string,
  ): Promise<"queued" | "yes" | "no" | "unknown"> => {
    const url = conversationApiPath(convId, "queue", "inputs", inputId);
    if (!url) return "unknown";
    try {
      // Bounded like recovery's own reads: a connection accepted and then
      // blackholed would otherwise hang the card in Sending… for good.
      const res = await fetch(url, { cache: "no-store", signal: recoveryRequestSignal() });
      if (res.status === 401) {
        notifySessionExpired();
        return "unknown";
      }
      if (res.status === 404) return "no";
      if (!res.ok) return "unknown";
      const data = (await res.json()) as { input?: { state?: unknown } } | null;
      return inputOutcome(data?.input?.state);
    } catch {
      return "unknown";
    }
  };

  // askAfterSends asks what became of direct sends: one chat read without its
  // history. "gone" is a chat that is not there or not ours any more (404), or
  // an account that may not read any (403): asking again would never end.
  // undefined is a read that could not be made.
  const askAfterSends = async (
    convId: string,
    sends: readonly DirectSend[],
  ): Promise<SentInputs | "gone" | undefined> => {
    const url = conversationApiUrl(convId, "?omit_history=1");
    if (!url) return "gone";
    try {
      const res = await fetch(askingAfterSends(url, sends.map((send) => ({ sentAs: send.id }))), {
        cache: "no-store",
        signal: recoveryRequestSignal(),
      });
      if (res.status === 401) notifySessionExpired();
      if (res.status === 404 || res.status === 403) return "gone";
      if (!res.ok) return undefined;
      return parseSentInputs(((await res.json()) as { sent?: unknown }).sent);
    } catch {
      return undefined;
    }
  };

  // probeInflightTurn asks the server whether the conversation's turn is still
  // running (or finished within the SSE retain window). Like
  // reconcileFromPersisted it separates "the server said" from "we could not
  // ask": only an `answer` may drive a terminal verdict on the slot.
  // indeterminateStatus: a response that answers nothing about the TURN.
  //
  // 5xx is the proxy or the server failing. 401/403 are the same kind of
  // silence wearing a different hat: a session that expired, or an epoch the
  // server invalidated, while a turn was still running. Reading those as "no
  // turn exists" would stamp the slot failed and release ownership over a
  // backend turn that is still generating and will persist its answer — the
  // exact verdict-from-an-absence this whole path exists to prevent (#1584).
  const indeterminateStatus = (status: number): boolean =>
    status >= 500 || status === 401 || status === 403;

  const probeInflightTurn = async (convId: string): Promise<InflightProbe> => {
    // A pending key, or an id that fails the URL gate, has no server turn.
    const url = isPendingKey(convId)
      ? null
      : conversationApiUrl(convId, "/inflight");
    if (!url)
      return { kind: "answer", inflight: false, turnID: "", submissionID: "" };
    try {
      const res = await fetch(url, {
        cache: "no-store",
        signal: recoveryRequestSignal(),
      });
      if (res.status === 401) notifySessionExpired();
      if (indeterminateStatus(res.status)) return { kind: "unreachable" };
      if (!res.ok)
        return {
          kind: "answer",
          inflight: false,
          turnID: "",
          submissionID: "",
        };
      const info = (await res.json()) as {
        inflight?: boolean;
        turn_id?: string;
        submission_id?: string;
      };
      return {
        kind: "answer",
        inflight: Boolean(info?.inflight),
        turnID: info?.turn_id ?? "",
        submissionID: info?.submission_id ?? "",
      };
    } catch {
      return { kind: "unreachable" };
    }
  };

  // fetchTurnOutcome asks what became of ONE turn (#1593). /inflight answers a
  // question about the CONVERSATION and the transcript answers another; a slot
  // left open by a dead socket needs neither. In particular a turn that ended
  // BEFORE producing a reply — turn.model_required, a pre-answer provider
  // error — leaves nothing live, nothing retained, and a transcript ending at
  // the user's prompt, which is indistinguishable from a turn that simply
  // produced nothing. The server has recorded which it was all along.
  //
  // Same reachability discipline as the two probes above: only an `answer` may
  // drive a verdict. A 404 is not silence though — it is the server saying it
  // has no such turn, which is "unknown", not "unreachable": re-asking would
  // never resolve it.
  const fetchTurnOutcome = async (
    convId: string,
    turnID: string,
  ): Promise<TurnOutcomeProbe> => {
    if (isPendingKey(convId) || !turnID) return { kind: "unknown" };
    const url = conversationApiPath(convId, "turns", turnID);
    if (!url) return { kind: "unknown" };
    try {
      const res = await fetch(url, {
        cache: "no-store",
        signal: recoveryRequestSignal(),
      });
      if (res.status === 401) notifySessionExpired();
      if (indeterminateStatus(res.status)) return { kind: "unreachable" };
      if (!res.ok) return { kind: "unknown" };
      const body = (await res.json()) as Partial<TurnOutcome>;
      // A body without a state says nothing usable — an older server, or a
      // proxy that answered 200 with something else. Fall back rather than
      // reading the absence as a terminal verdict.
      if (
        body?.state !== "running" &&
        body?.state !== "completed" &&
        body?.state !== "failed" &&
        body?.state !== "cancelled"
      ) {
        return { kind: "unknown" };
      }
      return {
        kind: "answer",
        state: body.state,
        reason: typeof body.reason === "string" ? body.reason : "",
        detail:
          body.detail && typeof body.detail === "object" ? body.detail : {},
        user_committed: Boolean(body.user_committed),
      };
    } catch {
      return { kind: "unreachable" };
    }
  };

  // slotNeedsSettling is the ONE definition of "this slot has no outcome yet",
  // shared by settleStreamedSlot and the recovery chain so the two can never
  // disagree about which slots are still in play:
  //   - mid-flight (`thinking`/`streaming`): the socket ended without a
  //     terminal event, so we never learned the outcome; or
  //   - already `done` but empty after a replay GAP (see the `reconnect`
  //     handler): the terminal event arrived, the answer did not. Terminal to
  //     look at, unresolved in fact — which is why the retry has to accept it.
  const slotNeedsSettling = (
    convId: string,
    assistantId: number,
    gap: boolean,
  ): { slot: Message; midFlight: boolean } | null => {
    const slot = (messagesByConvRef.current.get(convId) ?? []).find(
      (m) => m.id === assistantId,
    );
    if (!slot) return null;
    const midFlight = slot.state === "thinking" || slot.state === "streaming";
    const emptyAfterGap =
      gap &&
      slot.state === "done" &&
      !slot.cancelled &&
      !slot.failed &&
      !slot.modelRequired &&
      !slot.content.trim() &&
      // A reasoning-only reply is a REAL answer: turn.completed keeps the
      // reasoning it accumulated, so the slot is done and its content empty
      // through no fault of the replay. Reading that as a gap reopened a
      // finished turn as recovery work, and let a confirmed Stop mark it
      // cancelled (#1584).
      !(slot.reasoning ?? "").trim() &&
      !(slot.toolCalls && slot.toolCalls.length > 0);
    if (!midFlight && !emptyAfterGap) return null;
    return { slot, midFlight };
  };

  // The turn the server started for a send, by its input_id, once a read has
  // said (reconcileFromPersisted). A send whose response was lost learns its
  // turn from no stream, and the ids below still name the turn before it.
  const turnOfSendRef = useRef(new Map<string, string>());
  const turnOfPrompt = (prompt: Message | undefined): string =>
    (prompt?.sentAs && turnOfSendRef.current.get(prompt.sentAs)) || "";

  // The prompt a reply slot stands under.
  const promptOf = (convId: string, assistantId: number): Message | undefined => {
    const messages = messagesByConvRef.current.get(convId) ?? [];
    const at = messages.findIndex((m) => m.id === assistantId);
    return at < 0 ? undefined : messages.slice(0, at).findLast((m) => m.role === "user" && !m.steered);
  };

  // Recovery ownership (#1583/#1584).
  //
  // When a stream dies and the server cannot be reached, the turn's outcome is
  // UNKNOWN — very likely still running. Something has to hold that slot open
  // and keep asking, and while it does, no other finalizer may declare the
  // turn over. Three refs express that:
  //
  //   recoveryOwnedRef   — conversations whose unsettled slot belongs to the
  //                        chain. Set when the chain is armed, cleared only
  //                        when the outcome is KNOWN (settled, adopted, or a
  //                        live stream took the conversation back). It spans
  //                        the awaits inside a tick, which a pending-timer
  //                        marker did not: the first tick used to drop the
  //                        marker before its probe returned, and the submit
  //                        `finally` could walk in and stamp the still-running
  //                        turn failed.
  //   recoveryRetriesRef — the pending timer per conversation, for cancelling.
  //   recoveryUnmountedRef — set once the hook is gone, checked after every
  //                        await: a callback already in flight must not open a
  //                        stream the unmounted parent can no longer abort.
  //
  // The chain does not give up while the outcome stays unknown. It backs off
  // (1, 2, 4, 8, 16 s) and then keeps a slow steady beat that lengthens with
  // the age of the outage — 30 s, a minute, five minutes — because the
  // alternative is a slot that stays "thinking" forever on a page whose guide
  // promises it re-checks by itself: the conversation is no longer in
  // attachedConvIdsRef, so the liveness watchdog does not sweep it, and
  // without a focus/visibility/online event nothing else would ever look
  // again. A hidden tab reschedules without probing — the tab-return handler
  // covers that case and background polling is waste.
  const recoveryOwns = (convId: string): boolean =>
    recoveryOwnedRef.current.has(convId);

  // recoveryTickPending is "the chain has a next tick booked" — the question
  // every caller that is about to release ownership after an await actually
  // means. A booked tick is a timer this tab owns, OR a beat parked with the
  // cross-tab election while another tab waits out the outage (#1595). Reading
  // only the timer map would make a stood-down chain look abandoned and
  // release the slot it is still holding open.
  const recoveryTickPending = (convId: string): boolean =>
    recoveryRetriesRef.current.has(convId) || recoveryElection().booked(convId);

  // releaseRecovery ends ownership: the outcome is known, or the slot is gone.
  // It also frees the conversation, because ownership is what suppressed the
  // busy flag while the outcome was unknown — both stream finalizers skip
  // markConvIdle for a conversation the chain owns, so if the chain does not
  // idle it here the composer keeps offering Stop for a finished turn. A
  // conversation a live stream has re-claimed is left alone: that stream owns
  // the flag and idles at its own finalizer.
  const releaseRecovery = (convId: string): void => {
    const timer = recoveryRetriesRef.current.get(convId);
    if (timer !== undefined) {
      window.clearTimeout(timer);
      recoveryRetriesRef.current.delete(convId);
    }
    // Leaving the election frees the lock, so a tab that stood down behind
    // this one is granted it and runs its own beat straight away (#1595).
    recoveryElection().leave(convId);
    const owned = recoveryOwnedRef.current.delete(convId);
    if (owned) bumpRecoveryEpoch(convId);
    if (owned && !attachedConvIdsRef.current.has(convId)) {
      markConvIdle(convId);
    }
    if (owned) {
      const waiters = recoveryWaitersRef.current.get(convId);
      recoveryWaitersRef.current.delete(convId);
      for (const w of waiters ?? []) w();
    }
  };

  // Callers waiting for a conversation's recovery to end (a card send whose
  // outcome the chain owns): released with the chain, never on a timer.
  const recoveryWaitersRef = useRef(new Map<string, (() => void)[]>());
  const recoveryReleased = (convId: string): Promise<void> => {
    if (!recoveryOwns(convId)) return Promise.resolve();
    return new Promise((resolve) => {
      const list = recoveryWaitersRef.current.get(convId) ?? [];
      list.push(resolve);
      recoveryWaitersRef.current.set(convId, list);
    });
  };

  // recoveryDelayFor is the backoff, then a steady beat that itself lengthens
  // with how long the outage has already lasted, up to a ceiling (#1594). It
  // books the successor chase and the deferred direct hand-off too: those wait
  // on the same unreachable server, so they make the same trade.
  const recoveryDelayFor = (attempt: number): number => {
    if (attempt < recoveryRetryDelaysMs.length)
      return recoveryRetryDelaysMs[attempt];
    const steady = attempt - recoveryRetryDelaysMs.length;
    return steady < recoverySteadyRetriesMs.length
      ? recoverySteadyRetriesMs[steady]
      : recoverySteadyCapMs;
  };

  // followSuccessor attaches to the turn the server is running now, after the
  // chain has settled the older turn it was recovering. Fire-and-forget was
  // not enough: that attach makes its own probe and /stream request, either
  // of which can lose the same connectivity flap, and a `false` return with
  // no chain and no timer left the successor running with nothing on screen
  // until a focus event or a reload. A short bounded retry covers the flap.
  // lastUnsettledAssistant reads back the slot a just-ended stream left open.
  // The chase never learns the successor's slot id — reattachToConv created
  // it — so the transcript is the only place to find it.
  //
  // It reports the SHAPE as well as the id. A replay that reported missed
  // events and then reached a terminal event without content leaves a slot
  // that is `done` and empty — unresolved, but only recognisable when the gap
  // flag is carried. Hard-coding it false made this helper miss exactly that
  // slot, so the chase ended and idled the conversation over an empty reply
  // whose answer was sitting in the database (#1584).
  const lastUnsettledAssistant = (
    convId: string,
  ): { assistantId: number; gap: boolean } | null => {
    const messages = messagesByConvRef.current.get(convId) ?? [];
    const last = messages[messages.length - 1];
    if (!last || last.role !== "assistant") return null;
    if (slotNeedsSettling(convId, last.id, false))
      return { assistantId: last.id, gap: false };
    if (slotNeedsSettling(convId, last.id, true))
      return { assistantId: last.id, gap: true };
    return null;
  };

  const chasingSuccessor = (convId: string): boolean =>
    recoveryChaseRef.current.has(convId);

  // recordDirectHandoff notes a turn the server started directly for a send,
  // for performDirectHandoff to put on screen.
  const recordDirectHandoff = (convId: string, send: DirectSend): void => {
    const sends = [...(directSendsRef.current.get(convId) ?? []), send].sort((a, b) => a.order - b.order);
    directSendsRef.current.set(convId, sends);
    const earlier = pendingDirectHandoffRef.current.get(convId);
    if (sends.at(-1) !== send) {
      // Its answer came after a later send's, so its turn is over: the database
      // has it, or nobody.
      send.missed = true;
      if (earlier) earlier.reload = true;
      else void keepUnsentSends(convId);
      void followQueueDrain(convId, { unseen: true });
      return;
    }
    if (earlier) {
      earlier.send.missed = true;
      window.clearTimeout(earlier.timer);
    }
    pendingDirectHandoffRef.current.set(convId, {
      send,
      reload: earlier !== undefined || recoveryOwns(convId) || chasingSuccessor(convId) || owedUnseenRef.current.has(convId),
    });
    bumpRecoveryEpoch(convId);
  };

  // keepUnsentSends asks what became of the direct sends whose turns were not
  // watched here. The database shows a stored one. A turn that failed before it
  // stored its prompt left the person's text nowhere, so the text stays in this
  // tab as any failed send does: an unsent message, with the reason and Retry
  // (tabOnly.ts).
  const keepUnsentSends = async (convId: string, attempt = 0): Promise<void> => {
    const asked = directSendsRef.current.get(convId) ?? [];
    const missed = asked.filter((send) => send.missed);
    const found = missed.length > 0 ? await askAfterSends(convId, asked) : undefined;
    let again = false;
    for (const send of missed) {
      if (recoveryUnmountedRef.current) return;
      const input = found === "gone" ? undefined : found?.get(send.id);
      const landed = found === undefined || input ? inputOutcome(input?.state) : "no";
      if (landed === "no") {
        const outcome = await fetchTurnOutcome(convId, send.turnID);
        if (recoveryUnmountedRef.current) return;
        if (outcome.kind === "unreachable" && found !== "gone") {
          again = true;
          continue;
        }
        const promptId = allocMessageIds(2);
        const reply: Message = { id: promptId + 1, role: "assistant", content: "", state: "thinking", madeHere: true };
        const ended = outcome.kind === "answer" && (outcome.state === "failed" || outcome.state === "cancelled");
        const later = (directSendsRef.current.get(convId) ?? [])
          .filter((s) => s.order > send.order)
          .map(({ id }) => ({ id, row: found === "gone" ? undefined : found?.get(id)?.messageId }));
        setConvMessages(convId, (current) =>
          withUnsentSend(
            current,
            { id: promptId, role: "user", content: send.text, sentAs: send.id, notSent: true, state: "done" },
            ended ? applyTurnOutcome(reply, outcome) : cutOff(reply),
            later,
          ),
        );
      } else if (landed !== "yes") {
        again = true;
        continue;
      }
      send.missed = false;
    }
    if (recoveryUnmountedRef.current) return;
    const sends = directSendsRef.current.get(convId) ?? [];
    directSendsRef.current.set(convId, sends.filter((s) => s.missed || s === sends.at(-1)));
    if (again) window.setTimeout(() => void keepUnsentSends(convId, attempt + 1), recoveryDelayFor(attempt));
  };

  const dropDirectHandoff = (convId: string): boolean => {
    window.clearTimeout(pendingDirectHandoffRef.current.get(convId)?.timer);
    if (!pendingDirectHandoffRef.current.delete(convId)) return false;
    bumpRecoveryEpoch(convId);
    return true;
  };

  // performDirectHandoff puts a submission the server started directly on
  // screen once nothing else holds the conversation. Everything that lets go of
  // a conversation ends here: a stream and a chain or chase through
  // followQueueDrain, an attach that came to nothing through reattachToConv.
  // So while one of them has it, this only returns.
  //
  // The hand-off is recovery work until it lands: a turn IS running on the
  // server, so the conversation stays busy rather than offering Send, and
  // isRecoveringConv covers it, so the tab-return handler's generic unbound
  // reattach cannot take a later turn before ours is shown. It comes back on
  // the recovery ladder until then; Stop ends it by dropping the record, and so
  // does a chat that is gone. Only a server that cannot be asked keeps it.
  const performDirectHandoff = async (
    convId: string,
    attempt: number,
  ): Promise<void> => {
    const handoff = pendingDirectHandoffRef.current.get(convId);
    if (!handoff || handoff.running || recoveryUnmountedRef.current) return;
    if (recoveryOwns(convId) || chasingSuccessor(convId)) return;
    if (attachedConvIdsRef.current.has(convId) || reattachInFlightRef.current.has(convId)) return;
    window.clearTimeout(handoff.timer);
    handoff.running = true;
    markConvStreaming(convId);
    let shown = false;
    try {
      shown = await showDirectTurn(convId, handoff);
    } catch {
      // Could not be read: come back.
    }
    if (recoveryUnmountedRef.current) return;
    if (pendingDirectHandoffRef.current.get(convId) !== handoff) return;
    const gone = !shown && (await askAfterSends(convId, [handoff.send])) === "gone";
    handoff.running = false;
    if (recoveryUnmountedRef.current) return;
    if (pendingDirectHandoffRef.current.get(convId) !== handoff) return;
    if (!shown && !gone) {
      handoff.timer = window.setTimeout(() => {
        void performDirectHandoff(convId, attempt + 1);
      }, recoveryDelayFor(attempt));
      return;
    }
    dropDirectHandoff(convId);
    handoff.send.missed = true;
    void keepUnsentSends(convId);
    if (gone) {
      if (!recoveryOwns(convId)) markConvIdle(convId);
      return;
    }
    // Then take whatever is running, which is the newest turn. It inherits
    // the busy flag the hand-off has been holding.
    void followSuccessor(convId, 0);
  };

  // showDirectTurn attaches to the hand-off's turn, which takes the record off
  // (reattachToConv), or answers true once the database has shown that turn.
  //
  // The attach is bound to the turn the response named. When other work may be
  // missing before it, or the turn cannot be attached (it is over and the
  // server went on, a request was lost), the database is adopted first: a
  // later turn attached over a transcript predating ours would drop our prompt
  // and our answer.
  const showDirectTurn = async (convId: string, handoff: DirectHandoff): Promise<boolean> => {
    const { send } = handoff;
    const superseded = () =>
      recoveryUnmountedRef.current ||
      pendingDirectHandoffRef.current.get(convId) !== handoff ||
      attachedConvIdsRef.current.has(convId);
    // A reply the previous stream left open is that turn's, and an attach
    // would write ours into it. Its turn is over, so it can be settled; if the
    // server cannot be asked, the chain has it now and hands over at its end.
    const open = lastUnsettledAssistant(convId);
    if (open) {
      await settleStreamedSlot(convId, open.assistantId, open.gap, 0, true);
      if (superseded() || recoveryOwns(convId)) return false;
    }
    let over = false;
    // A response can come without the turn's name (a proxy that drops the
    // header). The send's own record has it, unless its turn never got one.
    if (!send.turnID) {
      const found = await askAfterSends(convId, [send]);
      if (found === undefined || found === "gone" || superseded()) return false;
      const input = found.get(send.id);
      send.turnID = input?.turnId ?? "";
      over = !input || ["yes", "no"].includes(inputOutcome(input.state));
    }
    const { turnID } = send;
    if (turnID && !handoff.reload && (await reattachToConv(convId, turnID, { handoff: true }))) return false;
    if (superseded()) return false;
    if (turnID) {
      const probe = await probeInflightTurn(convId);
      if (probe.kind === "unreachable" || superseded()) return false;
      over = !(probe.inflight && probe.turnID === turnID);
    }
    if ((await reloadCanonical(convId)) !== "adopted" || superseded()) return false;
    handoff.reload = false;
    // Still running, or over with something only its events tell: a turn can
    // fail before it stores its prompt.
    if (turnID && (await reattachToConv(convId, turnID, { handoff: true }))) return false;
    return over;
  };

  // endSuccessorChase drops the chase and frees the conversation it was
  // holding busy. A conversation a live stream has taken is left alone: that
  // stream owns the flag and idles at its own finalizer.
  const endSuccessorChase = (convId: string): void => {
    const chase = recoveryChaseRef.current.get(convId);
    if (chase?.timer !== undefined) window.clearTimeout(chase.timer);
    if (!recoveryChaseRef.current.delete(convId)) return;
    bumpRecoveryEpoch(convId);
    if (!attachedConvIdsRef.current.has(convId)) markConvIdle(convId);
  };

  // scheduleSuccessorRetry books the chase's next tick on the schedule the
  // chain uses — backoff, then a steady beat. Giving up would abandon a turn
  // the server is running: ownership has been released and the conversation
  // is not attached, so the liveness watchdog does not inspect it either, and
  // nothing would put it on screen without a focus event or a reload.
  const scheduleSuccessorRetry = (convId: string, attempt: number): void => {
    const chase = recoveryChaseRef.current.get(convId);
    if (!chase) return;
    if (chase.timer !== undefined) window.clearTimeout(chase.timer);
    chase.timer = window.setTimeout(() => {
      const current = recoveryChaseRef.current.get(convId);
      if (current) current.timer = undefined;
      void followSuccessor(convId, attempt + 1);
    }, recoveryDelayFor(attempt));
  };

  // followSuccessor never lets a throw strand the chase. A registered chase
  // with no timer holds the conversation busy and, because it reads as
  // recovering, turns the tab-return reattach away as well — so an unexpected
  // rejection anywhere below would freeze the conversation for good. Come
  // back instead.
  const followSuccessor = async (
    convId: string,
    attempt = 0,
    expectTurnID?: string,
  ): Promise<void> => {
    if (recoveryUnmountedRef.current) return;
    // Registered HERE, before the try, so this frame holds the chase's token
    // and its catch can tell its own chase from a replacement. Stop can drop
    // a chase while one of its requests is in flight and a new chase can be
    // registered before that request rejects; rescheduling on the newcomer
    // would clear its timer or start a second tick beside it.
    if (!recoveryChaseRef.current.has(convId)) {
      bumpRecoveryEpoch(convId);
      recoveryChaseRef.current.set(convId, {
        turnID: expectTurnID,
        gen: ++recoveryGenSeqRef.current,
      });
    }
    const myChase = recoveryChaseRef.current.get(convId)?.gen;
    try {
      await chaseSuccessorOnce(convId, attempt, myChase);
    } catch {
      if (recoveryUnmountedRef.current) return;
      if (recoveryChaseRef.current.get(convId)?.gen !== myChase) return;
      scheduleSuccessorRetry(convId, attempt);
    }
  };

  const chaseSuccessorOnce = async (
    convId: string,
    attempt: number,
    myChase: number | undefined,
  ): Promise<void> => {
    if (recoveryUnmountedRef.current) return;
    // This chase's own unrepeatable token, handed down by followSuccessor,
    // which registers the chase before its try so its catch holds the token
    // too. Presence alone would let a callback resuming after Stop end,
    // retarget or reschedule the chase that replaced it.
    const stillMine = (): boolean =>
      recoveryChaseRef.current.get(convId)?.gen === myChase;
    if (!stillMine()) return;
    if (attachedConvIdsRef.current.has(convId)) {
      endSuccessorChase(convId);
      return;
    }
    // The turn this chase is FOR. Two queued successors can drain in quick
    // succession, so an unbound attach could take the later one and replay
    // its answer under the earlier one's committed prompt — the first answer
    // missing, the second misattributed, until a reload (#1584).
    const expect = recoveryChaseRef.current.get(convId)?.turnID;
    // A turn IS running on the server; we simply have no stream on it yet.
    // Releasing recovery marked the conversation idle, so hold it busy for
    // the chase — otherwise the UI hides Stop and offers to clear a
    // conversation that is actively generating.
    markConvStreaming(convId);
    if (await reattachToConv(convId, expect)) {
      // Stop can have dropped this chase and a new one taken its place while
      // that stream ran; ending or re-arming the newcomer's slot would be
      // acting on someone else's turn.
      if (recoveryUnmountedRef.current || !stillMine()) return;
      // That await spanned the WHOLE stream, and its finalizer deferred to
      // this chase rather than settling. So if the successor's socket died
      // mid-flight its slot is still open, and the chain — not the chase — is
      // what knows how to resolve an unknown outcome. Hand it over; the busy
      // flag passes with it. A stream that reached a terminal event leaves
      // nothing unsettled and the chase simply ends.
      const unsettled = lastUnsettledAssistant(convId);
      if (unsettled !== null && !attachedConvIdsRef.current.has(convId)) {
        recoveryChaseRef.current.delete(convId);
        scheduleRecoveryRetry(convId, unsettled.assistantId, unsettled.gap, 0);
        return;
      }
      endSuccessorChase(convId);
      // Same reason as above: the follower this stream's end already tried to
      // start was turned away by the chase that is only now ending.
      void followQueueDrain(convId);
      return;
    }
    if (recoveryUnmountedRef.current || !stillMine()) return;
    if (attachedConvIdsRef.current.has(convId)) {
      endSuccessorChase(convId);
      return;
    }
    // A direct send's turn is the newest, and only its hand-off may attach. It
    // reads the database first, which has the turn this chase was for.
    if (pendingDirectHandoffRef.current.has(convId)) {
      endSuccessorChase(convId);
      void followQueueDrain(convId);
      return;
    }
    // An attach that failed to connect idled the conversation on its way out.
    markConvStreaming(convId);
    // A reattach fails for two very different reasons and only the server can
    // tell them apart: the connectivity flap that started all this, or a
    // successor that finished and whose retained buffer has since expired.
    // Only the second may be adopted from Postgres, and asking is not
    // optional — startTurn registers and exposes a turn BEFORE the manager
    // commits its user message, so during that window the canonical
    // transcript still ends at the PREDECESSOR's completed answer, which
    // reads exactly like a finished successor. Adopting there would abandon a
    // turn that is running and show its question to nobody. A live turn, or a
    // server that cannot be asked, means keep chasing.
    const probe = await probeInflightTurn(convId);
    if (recoveryUnmountedRef.current || !stillMine()) return;
    if (
      expect &&
      probe.kind === "answer" &&
      probe.turnID !== "" &&
      probe.turnID !== expect
    ) {
      // The turn we were chasing is over and a LATER one is running. Put the
      // finished one's answer on screen from the database before following
      // the new one, or its reply would be skipped and the new one's written
      // under its prompt.
      const adopted = await reloadCanonical(convId);
      if (recoveryUnmountedRef.current || !stillMine()) return;
      if (adopted !== "adopted") {
        // Its transcript never landed. Re-targeting now would attach the new
        // turn's replay to a transcript still ending in the OLD turn's
        // prompt, so the new answer would render under the old question and
        // the old answer would be missing. Keep chasing the one we know.
        scheduleSuccessorRetry(convId, attempt);
        return;
      }
      const chase = recoveryChaseRef.current.get(convId);
      if (!chase) return;
      chase.turnID = probe.turnID;
      scheduleSuccessorRetry(convId, 0);
      return;
    }
    if (probe.kind === "answer" && !probe.inflight) {
      // Nothing live: the turn is over and has stored what it will store. The
      // server may still remember it (an hour, by default), and reattachToConv
      // declines a finished turn, so waiting for it to be forgotten would hold
      // the conversation busy all that time. Postgres has both the question
      // and the answer.
      //
      // Strictly, though. What we are waiting on is the SUCCESSOR's answer,
      // and the shape that sits above a successor's committed prompt is the
      // PREDECESSOR's — so the skipping that lets the chain find its own
      // answer behind a successor's prompt would, here, accept the wrong
      // turn's reply and call the successor answered.
      const persisted = await reconcileFromPersisted(convId, {
        requireTrailingAnswer: true,
      });
      if (recoveryUnmountedRef.current || !stillMine()) return;
      if (persisted === "absent") {
        // The server says that turn is over and the database has no answer
        // for it: it ended before producing one. Show what a refresh would
        // show and stop chasing something that has finished — polling on
        // would hold the conversation busy for ever.
        const shown = await reloadCanonical(convId);
        if (recoveryUnmountedRef.current || !stillMine()) return;
        if (shown !== "adopted") {
          // The transcript never landed, so this submission may have no trace
          // on screen at all — the predecessor's adoption can have happened
          // before the successor's prompt was committed. Ending here would
          // leave nothing to repair it.
          scheduleSuccessorRetry(convId, attempt);
          return;
        }
        endSuccessorChase(convId);
        // Same hand-off as the adoption beside this one: the follower that
        // this turn's end tried to start was turned away while the chase
        // still owned the conversation, and the reload above deliberately
        // suppresses loadConversation's own trailing attach.
        void followQueueDrain(convId);
      }
      if (persisted === "adopted") {
        // The answer came from the database, so no turn is running: the
        // conversation must stop showing Stop. reconcileFromPersisted's
        // reload only makes a best-effort reattach and never clears the
        // busy flag, so leaving it set would route the next submission
        // through the queue path for a conversation with nothing to queue
        // behind.
        endSuccessorChase(convId);
        // A further queued input may still be waiting, and the hand-off that
        // this turn's end already attempted was turned away by the chase that
        // is only now ending.
        void followQueueDrain(convId);
        return;
      }
    }
    scheduleSuccessorRetry(convId, attempt);
  };

  // scheduleRecoveryRetry re-asks the server about a slot left unsettled
  // because the server was unreachable when its stream died. The online /
  // visibilitychange / focus handlers and the liveness watchdog also recover
  // such a slot; this is the belt to their braces, for a radio that comes back
  // without firing any of them.
  //
  // The chain carries the SLOT it is recovering (assistantId) and whether that
  // slot is the replay-gap shape, because a gap slot already reads as `done`:
  // re-deriving "the last mid-flight message" would skip it and leave an empty
  // bubble for good.
  const scheduleRecoveryRetry = (
    convId: string,
    assistantId: number,
    gap: boolean,
    attempt = 0,
  ): void => {
    if (recoveryUnmountedRef.current) return;
    // Ownership starts here and outlives the individual timers. The turn id is
    // captured on the FIRST arm and carried for the chain's life: what this
    // chain is recovering is one particular turn, and the server may well be
    // running a different one by the time a tick fires.
    const owned = recoveryOwnedRef.current.get(convId);
    // Arming supersedes any tick already running for this slot. The counter
    // is a single monotonic sequence for the hook, never derived from the
    // record being replaced: deriving it would reset to 1 when ownership is
    // deleted, and a gen-1 tick still blocked in a bounded request could then
    // wake up inside a LATER chain that had also reached gen 1, and act on it
    // with the old chain's assistant id.
    const gen = ++recoveryGenSeqRef.current;
    bumpRecoveryEpoch(convId);
    recoveryOwnedRef.current.set(convId, {
      assistantId,
      gap,
      // `||`, not `??`: the first arm of a chain whose stream died before
      // turn.started owns the EMPTY string, and `??` would keep that forever
      // because "" is neither null nor undefined. A later probe or reattach
      // learns the real id into currentTurnIdByConvRef, and every subsequent
      // arm has to pick it up — otherwise the chain keeps asking about a turn
      // it cannot name.
      turnID: preferredTurnID(
        owned?.turnID,
        currentTurnIdByConvRef.current.get(convId),
      ),
      gen,
    });
    const existing = recoveryRetriesRef.current.get(convId);
    if (existing !== undefined) window.clearTimeout(existing);
    const runTick = (): void => {
      recoveryRetriesRef.current.delete(convId);
      void (async () => {
        // Ownership is NOT released here: it is released when the outcome is
        // known. Everything below re-checks unmount AND generation after each
        // await: this callback dropped its timer entry before its first
        // request, so a nudge arriving during that request arms a newer tick
        // for the same slot, and only one of them may act on it.
        const superseded = (): boolean =>
          recoveryOwnedRef.current.get(convId)?.gen !== gen;
        if (recoveryUnmountedRef.current) return;
        if (!slotNeedsSettling(convId, assistantId, gap)) {
          // Settled meanwhile, by a send that found its reply open, say.
          releaseRecovery(convId);
          void followQueueDrain(convId);
          return;
        }
        if (attachedConvIdsRef.current.has(convId)) {
          // A live stream owns the conversation again — it will settle.
          releaseRecovery(convId);
          return;
        }
        if (
          typeof document !== "undefined" &&
          document.visibilityState === "hidden"
        ) {
          // Nothing is on screen to be wrong, and the tab-return handler
          // probes on the way back. Keep the chain alive, spend nothing.
          scheduleRecoveryRetry(convId, assistantId, gap, attempt + 1);
          return;
        }
        const probe = await probeInflightTurn(convId);
        const answered = probe.kind === "answer";
        // What this tab just learned about the server decides two things: its
        // own next beat, and — when the server answered — a wake-up for every
        // other tab parked on this conversation, so they resolve their own
        // slots at the same moment rather than on their own ladders (#1595).
        //
        // An ANSWER is reported whatever this tick's generation, because it is
        // a fact about the server and reporting it can only put tabs back on
        // their own (free) ladders. An OUTAGE is reported only while this tick
        // is still the current one. A nudge deliberately creates a newer
        // generation while an older tick may still be inside its bounded
        // /inflight request, so without that guard an older probe timing out
        // AFTER a newer one answered would re-assert an outage that is no
        // longer true — and the newer tick, needing another beat, could then
        // be parked behind another tab's lock instead of keeping its own
        // ladder. That holder may already be inside a long-lived stream, which
        // is the one thing this design must never do: leave a tab worse off
        // than independent recovery.
        if (reportsOutageToElection({ answered, superseded: superseded() })) {
          recoveryElection().report(convId, answered);
        }
        if (recoveryUnmountedRef.current || superseded()) return;
        if (probe.kind === "unreachable") {
          scheduleRecoveryRetry(convId, assistantId, gap, attempt + 1);
          return;
        }
        const ask = promptOf(convId, assistantId);
        const ownedTurnID = turnOfPrompt(ask) || (recoveryOwnedRef.current.get(convId)?.turnID ?? "");
        // adoptOurTurnThenFollow settles OUR slot from the canonical
        // transcript and then picks up whatever the server is running now.
        // Used when the live turn is demonstrably not the one this chain is
        // recovering: reattaching to it would pour a successor's replay into
        // the old turn's bubble, and ignoring it would leave that successor
        // running with no stream, no user bubble and no answer on screen
        // until a reload.
        const adoptOurTurnThenFollow = async (): Promise<void> => {
          await settleStreamedSlot(convId, assistantId, gap, attempt + 1, true);
          if (recoveryUnmountedRef.current || superseded()) return;
          if (recoveryTickPending(convId)) return;
          releaseRecovery(convId);
          void followSuccessor(convId, 0, probe.turnID || undefined);
        };
        // A send the server never took has no turn: whichever one it names is
        // another's, and `ownedTurnID` can only be the last turn's here. A
        // running one is followed; one it merely remembers is not waited for.
        const neverArrived =
          probe.turnID !== "" &&
          ask?.sentAs !== undefined &&
          ask.dbId === undefined &&
          (await submissionLanded(convId, ask.sentAs)) === "no";
        if (recoveryUnmountedRef.current || superseded()) return;
        if (
          probe.turnID !== "" &&
          (neverArrived ? probe.inflight : ownedTurnID !== "" && probe.turnID !== ownedTurnID)
        ) {
          await adoptOurTurnThenFollow();
          return;
        }
        if (probe.turnID !== "" && ownedTurnID === "" && !neverArrived) {
          // We never learned our turn's id — the socket died before
          // turn.started — so the ids cannot settle the question. Postgres
          // can: if the canonical transcript already ANSWERS our slot, our
          // turn is over and this live one is a successor. If it does not,
          // the live turn is almost certainly still ours, and attaching is
          // right.
          const persisted = await reconcileFromPersisted(convId);
          if (recoveryUnmountedRef.current || superseded()) return;
          if (persisted === "unreachable") {
            scheduleRecoveryRetry(convId, assistantId, gap, attempt + 1);
            return;
          }
          if (persisted === "adopted") {
            releaseRecovery(convId);
            void followSuccessor(convId, 0, probe.turnID || undefined);
            return;
          }
          // Postgres has no answer for our slot, so our turn is not over —
          // and yet the ids still cannot say whether the LIVE one is ours.
          // The submission id can (#1592): a turn the server started for a
          // different submission is one our input is queued behind, not ours
          // finally running. Attaching would replay a stranger's answer into
          // this bubble. Come back instead — when our input drains into its
          // own turn, /inflight names us and the branch below takes it.
          if (
            answersOurSubmission(
              probe,
              submissionIdByConvRef.current.get(convId) ?? ask?.sentAs ?? "",
            ) === false
          ) {
            scheduleRecoveryRetry(convId, assistantId, gap, attempt + 1);
            return;
          }
        }
        if ((probe.inflight || probe.turnID) && !neverArrived) {
          // Bound to the turn this tick identified: between this probe and the
          // reattach's own, our turn can finish and a successor start, and
          // that successor must not be replayed into our bubble.
          await reattachToConv(convId, probe.turnID || undefined);
          if (recoveryUnmountedRef.current || superseded()) return;
          // The reattach's own finalizer may have re-armed the chain — it
          // settles with the gap IT observed, which can differ from ours (a
          // replacement stream can report missed events our chain never saw).
          // That pending retry owns the slot now; cancelling it here by
          // releasing would strand an empty bubble.
          if (recoveryTickPending(convId)) return;
          // `await` here spans the WHOLE replay, so "is it still attached" is
          // not the question — a reattach that ran a stream to its terminal
          // event has already let the handle go. Judge by the slot: no longer
          // needing settlement means the replay finished the turn.
          //
          // And judge it by the shape it has NOW. A replacement replay can
          // report missed events this chain never saw, and its finalizer
          // cannot re-arm with that discovery because the ownership guard
          // makes its settle return immediately. Testing only the shape we
          // armed with would read the resulting done-and-empty slot as
          // settled and release recovery without loading the answer.
          const gapNow = slotNeedsSettling(convId, assistantId, gap)
            ? gap
            : slotNeedsSettling(convId, assistantId, true)
              ? true
              : null;
          if (gapNow === null) {
            releaseRecovery(convId);
            // The replay's own hand-off to the queue follower was turned away
            // while this chain still owned the conversation, so a further
            // queued input would otherwise drain with no stream on it.
            void followQueueDrain(convId);
            return;
          }
          if (attachedConvIdsRef.current.has(convId)) {
            // Still streaming: that stream owns the slot and will settle it.
            releaseRecovery(convId);
            return;
          }
          // The probe said the turn is LIVE (or retained) and the reattach did
          // not take it — its own probe or stream fetch lost the same
          // connectivity flap, or another path is inside it. Either way this
          // is not evidence the turn is gone, so it must not become a verdict:
          // come back instead of settling. reattachToConv idles the
          // conversation on its way out, so restore the busy flag: recovery
          // still owns a turn that may well be running, and a UI that hides
          // Stop and offers to clear the conversation would be lying.
          markConvStreaming(convId);
          // This tick's probe was ANSWERED, so the long-outage rungs do not
          // apply: what failed is the attach, not the network, and a turn the
          // server says is running deserves the steady beat rather than a
          // five-minute wait (#1594). Clamping also walks a chain that had
          // climbed those rungs back down as soon as the server answers again.
          scheduleRecoveryRetry(
            convId,
            assistantId,
            gapNow,
            Math.min(attempt + 1, recoverySteadyBeatAttempt),
          );
          return;
        }
        // Definitive: nothing in flight or retained is this slot's. Now a settle is
        // honest — and only this call may bypass the ownership guard.
        await settleStreamedSlot(convId, assistantId, gap, attempt + 1, true);
        if (recoveryUnmountedRef.current || superseded()) return;
        // Settled (or adopted, or re-armed by settleStreamedSlot when Postgres
        // itself was unreachable). If nothing re-armed the chain, the outcome
        // is known and the conversation is free (releaseRecovery idles it).
        if (recoveryTickPending(convId)) return;
        releaseRecovery(convId);
        // Same hand-off: this chain's settle is a turn-ends moment reached
        // without any stream's finally, and the follower it displaced has to
        // be started now that ownership is gone.
        void followQueueDrain(convId);
      })();
    };
    // Who books this beat is the one thing the election decides (#1595). While
    // THIS tab's own last probe could not reach the server, every tab open on
    // the conversation would re-learn the same nothing, so one of them asks
    // and the rest park their beat until it reports an answer — or until the
    // lock comes to them, which is what a tab that dies mid-recovery hands
    // over. Any other state, including no election at all (no
    // `navigator.locks`, no BroadcastChannel, or a hidden tab whose ticks cost
    // nothing anyway), books the timer right here exactly as before.
    const delayMs = recoveryDelayFor(attempt);
    if (recoveryElection().book(convId, delayMs, runTick) === "elected") return;
    recoveryRetriesRef.current.set(convId, window.setTimeout(runTick, delayMs));
  };

  // nudgeRecovery pulls a chain's next tick forward. The hidden-tab branch
  // reschedules without probing on the understanding that the tab-return
  // handler does the work; that handler now leaves recovery-owned
  // conversations alone, so it wakes the chain instead — otherwise a return
  // landing just after a steady-phase tick was scheduled leaves the reply
  // stuck for most of another 30 seconds.
  const nudgeRecovery = (convId: string): void => {
    if (recoveryUnmountedRef.current) return;
    const chase = recoveryChaseRef.current.get(convId);
    if (chase) {
      // A chase with no timer is already inside a request; starting a second
      // one would run two attach attempts at each other.
      if (chase.timer === undefined) return;
      window.clearTimeout(chase.timer);
      chase.timer = undefined;
      void followSuccessor(convId, 0);
      return;
    }
    const owned = recoveryOwnedRef.current.get(convId);
    if (!owned) {
      void performDirectHandoff(convId, 0);
      return;
    }
    const timer = recoveryRetriesRef.current.get(convId);
    if (timer !== undefined) {
      window.clearTimeout(timer);
      recoveryRetriesRef.current.delete(convId);
    }
    // A nudge is a person coming back to THIS tab (or its radio returning), so
    // its next beat is its own however the election stands: the tab being
    // looked at never waits on another tab's ladder (#1595).
    recoveryElection().claimNextBeat(convId);
    scheduleRecoveryRetry(convId, owned.assistantId, owned.gap, 0);
  };

  // armRecoveryForUnsettled hands a slot with no outcome to the chain. It is
  // for the places an attach fails BEFORE it could establish: the slot exists,
  // nothing is streaming into it, and the generic callers — the initial
  // conversation load, the tab-return handler — own no chain of their own. The
  // liveness watchdog does not cover them either, because it only visits
  // attached conversations. Without this the bubble spins for ever under a
  // composer offering Send (#1584).
  const armRecoveryForUnsettled = (convId: string): void => {
    if (recoveryUnmountedRef.current) return;
    if (recoveryOwns(convId) || chasingSuccessor(convId)) return;
    if (attachedConvIdsRef.current.has(convId)) return;
    const unsettled = lastUnsettledAssistant(convId);
    if (unsettled === null) return;
    // The chain owns an unknown outcome, so the conversation is busy: Stop
    // stays offered and a follow-up queues rather than racing.
    markConvStreaming(convId);
    scheduleRecoveryRetry(convId, unsettled.assistantId, unsettled.gap, 0);
  };

  // followOpenReply finds an owner for the reply a reload left in progress:
  // the live stream, or the chain, which settles it with a reason and Retry.
  // Called after every reload, whatever asked for it (tabOnly.ts). Only for a
  // reply in progress: a stored one can be empty, or a mere notice, and is over.
  const followOpenReply = async (convId: string): Promise<void> => {
    await reattachToConv(convId, undefined, { ownReplyOnly: true });
    if (lastUnsettledAssistant(convId)?.gap === false) armRecoveryForUnsettled(convId);
  };

  // cancelRecovery ends a chain because the USER stopped the turn. By the time
  // recovery owns an unreachable turn the submit finalizer has dropped the
  // AbortController, so Stop has nothing local to abort: without this it would
  // send the server cancellation and leave the conversation busy with a chain
  // still probing for a turn the user has just killed.
  const cancelRecovery = (convId: string): void => {
    const owned = recoveryOwnedRef.current.get(convId);
    const chasing = chasingSuccessor(convId);
    const pendingHandoff = pendingDirectHandoffRef.current.has(convId);
    if (!owned && !chasing && !pendingHandoff) return;
    // A chase's turn belongs to a later submission, so the ownership record
    // names no slot for it — but a chase that already attached HAS a slot,
    // created by its reattach, whose finalizer deliberately deferred to the
    // chase. Read it off the transcript before the chase is dropped, or Stop
    // leaves a spinner under an idle conversation.
    const chasedSlot = chasing ? lastUnsettledAssistant(convId) : null;
    // A chase that never attached has no slot at all — its bound reattach may
    // have been declining through a turn transition — so there is nothing
    // local to settle, and the successor's prompt and its cancelled outcome
    // exist only in the database. Ending the chase here would leave no path
    // that repairs that until a manual reload, so adopt it on the way out.
    // The same goes for a hand-off: its turn is not on screen at all.
    const needsCanonical = pendingHandoff || (chasing && chasedSlot === null);
    // Dropping the chase is what stops it re-marking the conversation busy,
    // reattaching after the cancellation, or polling for ever once the
    // cancelled turn's buffer expires.
    // The user has stopped waiting for this conversation, so a hand-off
    // recorded for it is dropped rather than performed. That also ends its
    // retry, which checks the record before every step.
    const unwatched = pendingDirectHandoffRef.current.get(convId)?.send;
    if (unwatched) unwatched.missed = true;
    dropDirectHandoff(convId);
    endSuccessorChase(convId);
    if (owned) releaseRecovery(convId);
    // releaseRecovery leaves the election for an owned chain; a conversation
    // Stop found in some other state may still hold a seat from an earlier
    // one, and a seat left behind would keep its lock from the tabs still
    // waiting (#1595).
    recoveryElection().leave(convId);
    // slotNeedsSettling, not a state test: a replay-gap slot already reads as
    // `done` and empty, so a state test would skip it and leave a blank
    // bubble that no stream or retry can ever repair.
    const markCancelled = (assistantId: number, gap: boolean): void => {
      if (!slotNeedsSettling(convId, assistantId, gap)) return;
      patchAssistantMessage(convId, assistantId, (m) => ({
        ...m,
        state: "done",
        cancelled: true,
      }));
    };
    if (owned) markCancelled(owned.assistantId, owned.gap);
    if (chasedSlot !== null)
      markCancelled(chasedSlot.assistantId, chasedSlot.gap);
    // Stop waits for the server to confirm, and in that window the chase or a
    // recovery tick can have installed a REPLACEMENT socket. Settling its
    // slot without retiring it leaves a stream attached to a terminal slot
    // the watchdog no longer visits, which a later turn would then race for
    // the same handles.
    retireStream(convId, abortControllersRef.current.get(convId) ?? null);
    attachedConvIdsRef.current.delete(convId);
    markConvIdle(convId);
    if (needsCanonical) {
      void reloadCanonical(convId)
        .catch(() => {
          // Best effort: the user has stopped waiting, so a transcript we
          // cannot fetch is not worth holding the conversation busy for.
        })
        .then(() => keepUnsentSends(convId));
    }
  };

  // Stop every chain when the hook goes away: cancel pending timers AND flag
  // the callbacks already past their timer, which no timer id can reach. A
  // callback that resumed after unmount would reattach and open an SSE stream
  // the unmounted parent's AbortController cleanup can no longer abort.
  useEffect(() => {
    // React's development Strict Mode runs setup → cleanup → setup. Without
    // resetting here, that simulated cleanup would leave the flag set and
    // every later chain would refuse to arm — recovery silently dead for the
    // whole dev session.
    recoveryUnmountedRef.current = false;
    // Captured in setup: these refs hold one stable object for the hook's
    // lifetime, and the lint rule (rightly) refuses `.current` reads in a
    // cleanup that may run long after.
    const unmounted = recoveryUnmountedRef;
    const timers = recoveryRetriesRef.current;
    const owned = recoveryOwnedRef.current;
    const chases = recoveryChaseRef.current;
    const pending = pendingDirectHandoffRef.current;
    const election = recoveryElectionRef;
    return () => {
      unmounted.current = true;
      // Drop the locks and the relay channel with the chains they served, and
      // forget the instance so the Strict Mode re-setup builds a fresh one
      // rather than booking beats on a closed channel (#1595).
      election.current?.close();
      election.current = null;
      for (const chase of chases.values()) {
        if (chase.timer !== undefined) window.clearTimeout(chase.timer);
      }
      chases.clear();
      for (const handoff of pending.values()) window.clearTimeout(handoff.timer);
      pending.clear();
      for (const timer of timers.values()) {
        window.clearTimeout(timer);
      }
      timers.clear();
      owned.clear();
    };
  }, []);

  // consultTurnOutcome asks the server what became of the turn a slot is
  // holding open, and reduces the answer to the three things a caller can do
  // about it. Shared by settleStreamedSlot and submitPrompt's catch because
  // both finalize a slot whose transcript is ambiguous by construction — a
  // turn that FAILED before it could reply leaves exactly the transcript a
  // turn that merely produced nothing leaves.
  //
  // Sharing it is the fix, not a tidy-up. The catch used to stamp its own
  // verdict without asking, and its `finally` then found an already-terminal
  // slot and skipped settleStreamedSlot entirely — so after a phone slept past
  // the retain TTL, a pre-answer turn.model_required settled as the generic
  // "connection dropped" instead of restoring the model-picker banner, with
  // the design note claiming the finalizer had asked (#1593).
  //
  //   "wait"    — could not ask, or the turn is still generating. Not a
  //               verdict: the caller leaves the slot mid-flight and re-arms.
  //   "settled" — the server named a terminal cause and it is now stamped.
  //   "silent"  — nothing to ask about, or a completed turn whose answer
  //               Postgres does not hold yet. The caller applies its own
  //               fallback, which is the pre-#1593 behavior.
  const consultTurnOutcome = async (
    convId: string,
    assistantId: number,
  ): Promise<"wait" | "settled" | "silent"> => {
    // The server is not known to have taken the prompt, so its turn, if it has
    // one, has no id here: the ids below still name the turn before it.
    const prompt = promptOf(convId, assistantId);
    const own = turnOfPrompt(prompt);
    if (!own && prompt?.notSent) return "silent";
    const outcome = await fetchTurnOutcome(
      convId,
      // `||` rather than `??`, for the reason above: an owned turn id of ""
      // means "we never learned it", not "we know it is empty", so it must
      // fall through to whatever the chain has since learned. With `??` a
      // turn that failed before answering settled as the generic
      // connection-drop verdict, because this asked about no turn at all.
      own ||
        preferredTurnID(
          recoveryOwnedRef.current.get(convId)?.turnID,
          currentTurnIdByConvRef.current.get(convId),
        ),
    );
    if (
      outcome.kind === "unreachable" ||
      (outcome.kind === "answer" && outcome.state === "running")
    ) {
      return "wait";
    }
    if (
      outcome.kind === "answer" &&
      (outcome.state === "failed" || outcome.state === "cancelled")
    ) {
      // Stamp it even on a slot that is not mid-flight: a gap slot reads
      // `done` already, and returning would leave a real failure rendered as
      // a blank reply with nothing to retry.
      patchAssistantMessage(convId, assistantId, (m) =>
        applyTurnOutcome(m, outcome),
      );
      return "settled";
    }
    return "silent";
  };

  // settleStreamedSlot finalizes the assistant slot a drained/severed stream
  // was writing to. Two slots need help:
  //   - one still mid-flight (`thinking`/`streaming`): the socket ended
  //     without a terminal event, so we never learned the outcome; and
  //   - one already `done` but empty after a replay GAP (see the `reconnect`
  //     handler): the terminal event arrived, the answer did not.
  // Both ask Postgres first. Only when the DB has nothing better do we settle
  // the slot ourselves, and then honestly — a retryable dropped-connection
  // notice, never a silent empty success.
  const settleStreamedSlot = async (
    convId: string,
    assistantId: number,
    gap: boolean,
    retryAttempt = 0,
    fromRecovery = false,
  ): Promise<void> => {
    // A recovery chain owns this slot's unknown outcome (#1583): it re-asks on
    // a backoff and settles when the server actually answers. Settling here as
    // well — the stream's `finally` runs right behind the catch that armed the
    // chain — would race it: if connectivity returns in that instant, our
    // persisted read succeeds, finds no completed answer for a turn that is
    // STILL RUNNING, and stamps `failed`, after which the chain sees a
    // terminal slot and stops. Ownership spans the chain's awaits, so only the
    // chain's own settle (fromRecovery) passes.
    // An active successor chase owns its slot the same way. The chase awaits
    // reattachToConv for the WHOLE stream, so a successor socket that dies
    // mid-flight runs this finalizer while the chase is still registered: a
    // reachable database holding the successor's committed prompt but no
    // answer yet would read as definitive absence and stamp a running turn
    // failed, with the chase then opening a second slot below it (#1584).
    if (!fromRecovery && (recoveryOwns(convId) || chasingSuccessor(convId)))
      return;
    const eligible = slotNeedsSettling(convId, assistantId, gap);
    if (!eligible) return;
    const { slot, midFlight } = eligible;
    const persisted = await reconcileFromPersisted(convId);
    if (persisted === "adopted") return;
    if (persisted === "unreachable") {
      // Could not ask Postgres. Leave the slot as it is (unsettled, and so
      // visible to every recovery path) and come back to it — carrying the
      // gap shape, since a gap slot already looks terminal.
      scheduleRecoveryRetry(convId, assistantId, gap, retryAttempt);
      return;
    }
    // A slot holding a pending approval or memory proposal is waiting on the
    // USER, not on the network: resolving the card resumes the turn. Settle
    // it quietly — a "Turn failed / Retry" banner over a live action card
    // would tell the reader to throw away the very decision we're asking for.
    // (ChatTranscript already suppresses the empty-reply notice here.)
    // Decided BEFORE the outcome below, deliberately: such a turn really is
    // still running server-side, so asking would only re-arm the chain for as
    // long as the card sits unanswered.
    const awaitingUser =
      (slot.approvals ?? []).some((a) => a.status === "pending") ||
      (slot.memoryProposals ?? []).some((mp) => mp.status === "pending");
    if (awaitingUser) {
      if (!midFlight) return;
      patchAssistantMessage(convId, assistantId, (m) =>
        m.state === "thinking" || m.state === "streaming"
          ? { ...m, state: "done" }
          : m,
      );
      return;
    }
    // Postgres holds no answer for this slot, and that shape is ambiguous by
    // construction: a turn that FAILED before it could reply leaves exactly
    // the transcript a turn that merely produced nothing leaves. Ask the
    // server what became of THIS turn (#1593) rather than guessing — the
    // guess was "the connection dropped", and for a slot that already reads
    // `done` after a replay gap there was no guess at all, just a blank reply
    // with no Retry under it.
    const consulted = await consultTurnOutcome(convId, assistantId);
    if (consulted === "wait") {
      // Could not ask, or the turn is still generating. Neither is a verdict,
      // so leave the slot unsettled and come back — exactly what an
      // unreachable Postgres gets above.
      scheduleRecoveryRetry(convId, assistantId, gap, retryAttempt);
      return;
    }
    if (consulted === "settled") return;
    // Either the server reported a COMPLETED turn whose answer Postgres does
    // not (yet) hold, or there was nothing to ask about. Both land on the
    // pre-#1593 behavior below.
    if (!midFlight) return;
    patchAssistantMessage(convId, assistantId, (m) =>
      // Keep whatever partial answer did arrive; say plainly that the rest
      // was lost, and offer Retry. Anything already streamed is more useful
      // to the reader than a blanket error string.
      m.state === "thinking" || m.state === "streaming" ? cutOff(m) : m,
    );
  };

  // promotePendingTarget renames a per-submission pending key onto the real
  // conversation id the server has now named, in one synchronous step.
  //
  // Two callers learn that id, and they must do exactly the same thing with
  // it: the `conversation` SSE frame, and — for the stream that dies before
  // that frame ever arrives — the POST's X-Fleet-Conversation-Id response
  // header (#1591). Sharing one body is what keeps them from drifting: every
  // pending-keyed handle (messages, abort controller, attached/streaming sets,
  // composer draft) has to move together, and the user's view has to follow if
  // it was pointing at the old key. Both promote* helpers mutate synchronously
  // and run back-to-back, so JS single-threadedness guarantees no SSE event
  // can observe a half-renamed state between the two families. Returns false
  // when there was nothing to promote.
  const promotePendingTarget = (oldKey: string, convId: string): boolean => {
    if (!convId || !isPendingKey(oldKey) || oldKey === convId) return false;
    renameConvKey(oldKey, convId);
    promoteStreamKey(oldKey, convId);
    promoteComposerKey(oldKey, convId);
    const mySubmission = submissionIdByConvRef.current.get(oldKey);
    if (mySubmission !== undefined) {
      submissionIdByConvRef.current.delete(oldKey);
      submissionIdByConvRef.current.set(convId, mySubmission);
    }
    // The pending lockdown flag has been promoted onto the real
    // conversation row by the backend; clear the local flag so a
    // subsequent "+ New chat" doesn't accidentally re-flag.
    setPendingLockdown(false);
    setPendingAutoApproveForKey?.(oldKey, false);
    setPendingApprovalModeForKey?.(oldKey, "manual");
    // The user is looking at the slot that just got a real id — follow it, or
    // their view empties out onto a key nothing writes to any more. They may
    // instead have navigated away (submit → "+ New chat" race), and that is
    // deliberately left alone.
    if (activeConversationIdRef.current === oldKey) {
      activeConversationIdRef.current = convId;
      setActiveConversationId(convId);
    }
    return true;
  };

  const applyStreamEvent = async (
    event: ServerEvent,
    payload: unknown,
    ctx: {
      target: string;
      assistantId: number;
      thinkingStartedAt: number;
      hasStartedStreaming: boolean;
      isReattach: boolean;
      sawTerminal: boolean;
      evicted: boolean;
      gap: boolean;
      // Runs once, on the first event that shows this turn stored its input
      // (COMMIT_EVIDENCE).
      onCommitted?: () => void;
      // The send a turn attached to was started for, as /inflight names it.
      running?: RunningTurn;
    },
  ) => {
    if (ctx.onCommitted && COMMIT_EVIDENCE.has(event.event)) {
      const committed = ctx.onCommitted;
      ctx.onCommitted = undefined;
      committed();
    }
    if (COMMIT_EVIDENCE.has(event.event)) settleDrainedHolds(ctx.target);
    if (event.event === "reconnect") {
      // Synthetic server frame. type:"evicted" means our subscription was
      // dropped for falling behind while the turn kept running — the stream
      // is about to end with a clean EOF that must NOT be read as
      // turn-complete; the pump's caller reattaches instead.
      //
      // A `missed_events` count means the server's sliding window dropped
      // events we never saw (a long, chatty turn can outrun the per-turn
      // byte cap). Record it: a turn that then completes with an empty
      // assistant slot has NOT necessarily produced no answer — we just
      // didn't receive it — so the finalizers below reconcile against
      // Postgres instead of stamping "No response returned."
      const p = payload as { type?: string; missed_events?: number };
      if (p.type === "evicted") ctx.evicted = true;
      if ((p.missed_events ?? 0) > 0) ctx.gap = true;
      return;
    }

    if (event.event === "conversation") {
      const p = payload as {
        id: string;
        title: string;
        persona: string;
        model?: string;
        auto_approve?: boolean;
        approval_mode?: ConversationApprovalMode;
      };
      // oldTarget is the per-submission pending key this turn was
      // launched with (e.g. "__pending__:1"). It's distinct from the
      // PENDING_CONV_KEY singleton — the singleton stays reserved for
      // the empty new-chat view's composer state, and every brand-new
      // submission gets its own unique pending key from nextPendingKey().
      const oldTarget = ctx.target;
      // A no-op when the POST's X-Fleet-Conversation-Id header already did
      // this (#1591) — the header and this frame carry the same id, and the
      // promotion is idempotent.
      if (promotePendingTarget(oldTarget, p.id)) ctx.target = p.id;
      const currentActive = activeConversationIdRef.current;
      // Two cases land on the active view: the user is already on this
      // conv (e.g. a sidebar-driven reattach) or the user is on the
      // per-submission pending slot that just got promoted to a real
      // id. We deliberately do NOT auto-switch when currentActive is
      // null — that would yank a user back to a chat they've explicitly
      // navigated away from (submit → click "+ New chat" race).
      // submitPrompt sets active = pending key synchronously before the
      // POST, so by the time this event lands the user's slot is either
      // still pk (match the second branch) or they moved on (don't
      // touch their view).
      if (typeof p.model === "string") {
        serverModelByConvRef?.current.set(
          p.id,
          p.model || currentDefaultModel(),
        );
      }
      if (currentActive === p.id || currentActive === oldTarget) {
        activeConversationIdRef.current = p.id;
        setActiveConversationId(p.id);
        setSelectedPersona(p.persona);
        if (typeof p.model === "string")
          setSelectedModel(p.model || currentDefaultModel());
      }
      // Optimistically insert the row into the sidebar list so the
      // streaming dot can render *during* the turn rather than racing
      // refreshConversations(). The async refresh below still runs and
      // fills in any fields the conv event didn't carry (lockdown
      // status, accurate updated_at). Without this insert the sidebar
      // row only appeared after the async fetch came back — and on a
      // fast mock turn that often landed after turn.completed, so the
      // dot never painted.
      setConversations((curr) => {
        if (curr.some((c) => c.id === p.id)) {
          return curr.map((c) => {
            if (c.id !== p.id) return c;
            const nextTitle =
              p.title && (!c.title || c.title === "New conversation")
                ? p.title
                : c.title;
            const nextModel =
              typeof p.model === "string" ? p.model : c.model;
            return nextTitle !== c.title || nextModel !== c.model
              ? { ...c, title: nextTitle, model: nextModel }
              : c;
          });
        }
        const resolvedMode = resolveApprovalMode(p.approval_mode, p.auto_approve);
        const optimistic: ConversationSummary = {
          id: p.id,
          title: p.title,
          persona: p.persona,
          model: typeof p.model === "string" ? p.model : "",
          pinned: false,
          updated_at: Math.floor(Date.now() / 1000),
          auto_approve: resolvedMode !== "manual",
          approval_mode: resolvedMode,
        };
        return [optimistic, ...curr];
      });
      void refreshConversations();
      return;
    }

    if (event.event === "user.message") {
      // Replay-only event from chat-server's per-turn buffer (see
      // server.go:postChat). On the live POST, the user message slot
      // was already created locally in submitMessage; this handler
      // is a no-op then. On a refresh-mid-turn, the local cache was
      // wiped and Postgres doesn't have the user message yet
      // (AppendHistory only fires after RunTurn completes), so reattach
      // would otherwise show a stranded "Thinking…" with no question
      // above it. Insert the user slot if it's missing — keyed on
      // adjacency to the assistant slot so we don't double-up.
      const p = payload as {
        text?: string;
        steered?: boolean;
        injected_context?: string;
        kind?: string;
        sender_email?: string;
        admin_email?: string;
        created_at?: number;
      };
      const text = (p.text ?? "").trim();
      if (!text) return;
      // When the message was sent (Unix seconds on the frame). A steer frame
      // carries none, and a steered bubble shows no time: its row is stored
      // when the turn ends, so a reload could not show the same one.
      const sentAt =
        typeof p.created_at === "number" && p.created_at > 0 ? p.created_at * 1000 : undefined;
      const senderEmail =
        typeof p.admin_email === "string" && p.admin_email.trim()
          ? p.admin_email.trim()
          : typeof p.sender_email === "string" && p.sender_email.trim()
          ? p.sender_email.trim()
          : undefined;
      // A turn fleet started itself after an approval card was settled
      // (docs/RESUME-AFTER-APPROVAL.md) or when an in-chat patrol/timer fired:
      // its input is fleet's notice, and the row renders as one — the same
      // marker the persisted entry carries.
      const resumeKind =
        p.kind === APPROVAL_RESUME_KIND
          ? APPROVAL_RESUME_KIND
          : p.kind === CHAT_PATROL_KIND
            ? CHAT_PATROL_KIND
            : p.kind === ADMIN_MESSAGE_KIND
              ? ADMIN_MESSAGE_KIND
              : undefined;
      // The server-added suffix for this turn, on its own field since
      // migration 056 (docs/ATTACHMENT-SCOPING.md). Carried onto the bubble so
      // a reattach mid-turn shows the collapsed "context fleet added" note the
      // reload path shows — without it the same turn renders two ways.
      const injectedContext = (p.injected_context ?? "").trim()
        ? p.injected_context
        : undefined;
      if (p.steered) {
        // A steered mid-turn input accepted at a step boundary (#785): render
        // its user bubble above the streaming assistant slot. This must be
        // handled HERE, before the replay dedup below — the adjacency check
        // would see the turn's ORIGINAL user message directly above the
        // assistant slot and silently drop the steered bubble (which is
        // exactly what happened when this case lived in a second, unreachable
        // user.message branch further down).
        setConvMessages(ctx.target, (current) => {
          const next = current.slice();
          const aIdx = next.findIndex((m) => m.id === ctx.assistantId);
          const prev = aIdx > 0 ? next[aIdx - 1] : null;
          // Replay dedup: on a reattach that kept local state, the bubble is
          // already there.
          if (prev && prev.role === "user" && prev.content === text)
            return current;
          const bubble = {
            id: allocMessageIds(),
            role: "user" as const,
            content: text,
            ...(senderEmail ? { senderEmail } : {}),
            steered: true,
            madeHere: true,
            injectedContext,
            state: "done" as const,
          };
          if (aIdx >= 0) next.splice(aIdx, 0, bubble);
          else next.push(bubble);
          return next;
        });
        return;
      }
      const startedFor = ctx.running?.sentAs;
      const spareId = allocMessageIds();
      setConvMessages(ctx.target, (current) => {
        const assistantIdx = current.findIndex((m) => m.id === ctx.assistantId);
        if (assistantIdx < 0) return current;
        const promptIdx = promptAbove(current, ctx.assistantId, ctx.running);
        if (promptIdx >= 0) {
          const prev = current[promptIdx];
          // The optimistic row submitPrompt inserted. It is already showing the
          // right words, so the row stays — but the SERVER's injected context
          // is new information, and only this frame carries it. Merging it in
          // rather than returning early is what makes the live turn show the
          // same collapsed note the turn shows after a reload; without it a
          // plain turn silently dropped the workspace inventory and shared
          // library notes, and an attachment turn showed only the composer's
          // own receipt. Its text is left alone (it may legitimately differ:
          // an edited resend) with one exception: a card answer whose
          // password fields the server vaulted. The frame carries the copy
          // the server stored ("$secret:<field>", re-encoded JSON), and the
          // row takes it, so this tab's transcript holds what a reload would
          // and what submissionLanded compares against the history; a row
          // keeping the typed password would never match its own stored copy.
          const stored =
            text !== prev.content && isStoredCopyOf(text, prev.content) ? text : undefined;
          if (stored === undefined && injectedContext === undefined && senderEmail === undefined)
            return current;
          if (
            stored === undefined &&
            prev.injectedContext === injectedContext &&
            prev.senderEmail === senderEmail
          )
            return current;
          const next = current.slice();
          next[promptIdx] = {
            ...prev,
            ...(stored !== undefined ? { content: stored } : {}),
            ...(injectedContext !== undefined ? { injectedContext } : {}),
            ...(senderEmail !== undefined ? { senderEmail } : {}),
          };
          return next;
        }
        // The person's own message is asked about by the send it is
        // (Message.sentAs): when its turn fails before it is stored, only this
        // tab has it, unless they sent it again meanwhile: that send has it
        // now. The server says nothing of anybody else's.
        const own = !resumeKind && isResendablePrompt({ role: "user", senderEmail } as Message, userEmail);
        const userMsg: Message = {
          ...(own && startedFor && !resentSends.has(startedFor) ? { sentAs: startedFor, madeHere: true } : {}),
          // A slot taken over from another turn has that turn's prompt at this id.
          id: current.some((m) => m.id === ctx.assistantId - 1) ? spareId : ctx.assistantId - 1,
          ...(sentAt ? { createdAt: sentAt } : {}),
          role: "user",
          content: text,
          ...(senderEmail ? { senderEmail } : {}),
          injectedContext,
          ...(resumeKind ? { kind: resumeKind } : {}),
          state: "done",
        };
        const next = current.slice();
        next.splice(assistantIdx, 0, userMsg);
        return next;
      });
      return;
    }

    if (
      event.event === "reasoning.start" ||
      event.event === "reasoning.delta"
    ) {
      const p = payload as { text?: string };
      // A reasoning.start opens a new block: it begins a new paragraph even
      // when it carries no text of its own (deltas follow), so two blocks
      // never run together as "…deal.**Checking**".
      if (event.event === "reasoning.start" && !p.text) {
        patchAssistantMessage(ctx.target, ctx.assistantId, (m) =>
          m.reasoning?.trim() ? { ...m, reasoning: `${m.reasoning.trimEnd()}\n\n` } : m,
        );
        return;
      }
      if (!p.text) return;
      const text = p.text;
      patchAssistantMessage(ctx.target, ctx.assistantId, (m) => ({
        ...clearRetryNotice(m),
        reasoning:
          event.event === "reasoning.start"
            ? joinTextSegments(m.reasoning ?? "", text)
            : (m.reasoning ?? "") + text,
      }));
      return;
    }

    if (event.event === "reasoning.end") {
      return;
    }

    if (event.event === "fleet.context_pressure") {
      patchAssistantMessage(ctx.target, ctx.assistantId, (m) =>
        applyContextPressure(m, payload as ContextPressureEventPayload),
      );
      return;
    }

    if (event.event === "fleet.context_compacted") {
      patchAssistantMessage(ctx.target, ctx.assistantId, (m) =>
        applyContextCompacted(m, payload as ContextCompactedEventPayload),
      );
      return;
    }

    if (event.event === "text.replace") {
      // Authoritative replacement for the assistant's visible text. The
      // runtime emits this at finish so a pre-audit draft concatenated from
      // earlier text.delta events is replaced by the persisted final answer.
      const p = payload as { text?: string };
      if (!ctx.hasStartedStreaming) {
        ctx.hasStartedStreaming = true;
        startThinkingCrossfade(ctx.assistantId);
      }
      patchAssistantMessage(ctx.target, ctx.assistantId, (m) => ({
        ...clearRetryNotice(m),
        content: p.text ?? "",
        // The answer is final; the narration stays for "Show details".
        finalAnswer: true,
        state: "streaming",
      }));
      return;
    }

    if (event.event === "text.delta") {
      const p = payload as { text?: string };
      if (!p.text) return;

      // Honor the minimum-thinking delay only on the initial POST path.
      // On reattach the turn is already well underway, so holding back
      // tokens would just add perceived latency on top of the reconnect.
      if (!ctx.isReattach) {
        const elapsed = nowMs() - ctx.thinkingStartedAt;
        if (elapsed < minimumThinkingMs) {
          await new Promise((resolve) =>
            window.setTimeout(resolve, minimumThinkingMs - elapsed),
          );
        }
      }
      if (!ctx.hasStartedStreaming) {
        ctx.hasStartedStreaming = true;
        startThinkingCrossfade(ctx.assistantId);
      }
      patchAssistantMessage(ctx.target, ctx.assistantId, (m) => ({
        ...clearRetryNotice(m),
        content: m.content + p.text,
        state: "streaming",
      }));
      return;
    }

    if (event.event === "tool.call") {
      const p = payload as { id: string; name: string; input: string };
      patchAssistantMessage(ctx.target, ctx.assistantId, (m) => ({
        // The text this step streamed was narration ahead of the call, not
        // the answer: move it aside so the default view shows the status line.
        ...foldNarration(clearRetryNotice(m)),
        toolCalls: [
          ...(m.toolCalls ?? []),
          { id: p.id, name: p.name, input: p.input, state: "pending" },
        ],
      }));
      return;
    }

    if (event.event === "turn.retry") {
      // Non-terminal: fantasy's inner retry is backing off after a
      // transient provider failure (429 / 5xx / etc). Surface a small
      // inline badge so the user knows we're waiting, not stuck.
      // clearRetryNotice is called on the next forward-progress event
      // (text.delta / tool.call) or when a terminal event supersedes.
      patchAssistantMessage(ctx.target, ctx.assistantId, (m) =>
        applyRetryNotice(m, payload as RetryEventPayload),
      );
      return;
    }

    if (event.event === "turn.model_required") {
      // Terminal: the server gave up on the current model and wants the
      // user to pick a different one. We mark the turn done+failed (so the
      // composer unlocks) and stash the server's reason + copy on the
      // message for the inline "pick another model" banner. We also
      // auto-open the model picker so the user doesn't have to hunt for
      // it — the picker is dismissible with Escape.
      patchAssistantMessage(ctx.target, ctx.assistantId, (m) =>
        applyModelRequired(m, payload as ModelRequiredEventPayload),
      );
      // Only auto-open the picker when the affected conversation is the
      // one currently on screen; otherwise the user just switched tabs
      // and a surprise dropdown in the new view would be jarring.
      if (ctx.target === activeConversationIdRef.current) {
        setModelPickerOpen(true);
        setModelSearchQuery("");
        void loadRankedModels();
        void loadCatalogModels();
      }
      return;
    }

    if (event.event === "tool.result") {
      const p = payload as {
        id: string;
        name: string;
        text: string;
        is_err: boolean;
        // A show_ui card drawn by reference: its validated spec (JSON text).
        card?: string;
        // The call was not run: the turn ended before it started.
        not_run?: boolean;
        // A card another participant's turn showed (docs/MULTIPLAYER-CHAT.md):
        // that turn's tool.call frames are not delivered to this viewer, so
        // the result carries the call's input and stands for both.
        input?: string;
      };
      patchAssistantMessage(ctx.target, ctx.assistantId, (m) => {
        const calls = cardCallFromResult(m.toolCalls ?? [], p);
        // A reused call id: the result answers the first call still
        // waiting for one (applyToolResult), so each occurrence keeps its own.
        const toolCalls = applyToolResult(calls, p.id, (tc) => ({
          ...tc,
          resultText: p.text,
          state: (p.is_err ? "error" : "done") as ToolCallState,
          ...(typeof p.card === "string" && p.card ? { card: p.card } : {}),
          ...(p.not_run === true ? { notRun: true } : {}),
        }));
        let pythonStreams = m.pythonStreams;
        if (p.name === "run_python" && p.text) {
          pythonStreams = [
            ...(m.pythonStreams ?? []),
            parsePythonStream(p.text),
          ];
        }
        return { ...clearRetryNotice(m), toolCalls, pythonStreams };
      });
      return;
    }

    if (event.event === "conversation.title_updated") {
      const p = payload as { id: string; title: string };
      setConversations((curr) =>
        curr.map((c) => (c.id === p.id ? { ...c, title: p.title } : c)),
      );
      return;
    }

    if (event.event === "tool.approval_required") {
      const p = payload as {
        approval_id: string;
        tool: string;
        summary: Approval["summary"];
        expires_at?: number;
        mcp_server?: string;
        mcp_account?: string;
        no_session_approval?: boolean;
        resume_after_approval?: boolean;
        card?: unknown;
        card_sha256?: unknown;
        group_id?: string;
        progress_updates?: boolean;
        narrowable?: unknown;
        stoppable?: boolean;
        private_option?: boolean;
        email_editable?: unknown;
        email_grant_offer?: unknown;
        email_grant_held?: string;
        frozen_args?: unknown;
      };
      // send_email cards can land below an expanded preview iframe — queue
      // a scroll-into-view so the user sees the action card without
      // hunting for it. Bash/preview cards stay quiet (preview is always
      // attention-grabbing on its own; bash typically already has focus).
      const isSendApproval =
        p.tool === "send_email" || p.tool.endsWith("_send_email");
      if (isSendApproval) pendingApprovalScrollRef.current = p.approval_id;
      // One card per approval: a reload mid-turn already put this one on
      // the message before, and the replay moves it here (placeApproval).
      setConvMessages(ctx.target, (curr) =>
        placeApproval(curr, ctx.assistantId, {
          id: p.approval_id,
          tool: p.tool,
          summary: p.summary,
          status: "pending",
          expiresAt: p.expires_at,
          mcpServer: p.mcp_server,
          mcpAccount: p.mcp_account,
          noSessionApproval: p.no_session_approval === true || undefined,
          resumeAfterApproval: p.resume_after_approval === true || undefined,
          card: parseApprovalCardData(p.card),
          cardSha256: parseApprovalCardSha256(p.card_sha256),
          groupId: p.group_id || undefined,
          progressUpdates: p.progress_updates === true || undefined,
          narrowable: parseApprovalNarrowable(p.narrowable),
          stoppable: p.stoppable === true || undefined,
          privateOption: p.private_option === true || undefined,
          emailEditable: parseEmailEditable(p.email_editable, p.frozen_args),
          emailGrantOffer: parseEmailGrantOffer(p.email_grant_offer),
          emailGrantHeld: p.email_grant_held === "limit" || undefined,
        }),
      );
      return;
    }

    // A notify-mode critical tool (#1153) runs without asking. The card is a
    // record, not a question: it lands already approved, carries the
    // bundle-authored undo line in its result, and has no countdown to miss —
    // which was the point. Fleet writes it before the call runs
    // (record_running), so it says the call is running, with no outcome yet,
    // until the call's result settles it (tool.action_record_ran,
    // tool.action_record_settled). A record written after its action
    // (an optional connector turned on without asking) ran already.
    if (event.event === "tool.action_recorded") {
      const p = payload as {
        approval_id: string;
        tool: string;
        summary: Approval["summary"];
        card?: unknown;
        undo_hint?: string;
        result_text?: string;
        record_running?: boolean;
        mcp_server?: string;
        mcp_account?: string;
        enabled_optional?: string[];
        email_grants?: unknown;
      };
      const running = p.record_running === true;
      if (Array.isArray(p.enabled_optional)) {
        deps.onMcpServersUpdated?.(ctx.target, p.enabled_optional);
      }
      // Prefer the server's persisted record text so the live card reads
      // byte-identically to the reloaded one; the undo-hint synthesis stays
      // as the fallback for a server one release behind this client.
      const fallback = (p.undo_hint ?? "").trim()
        ? tr("Ran without asking. {0}", [(p.undo_hint ?? "").trim()])
        : tr("Ran without asking.");
      // One card per record: a reload mid-turn already put this one on the
      // message before (its call is not in history yet), and the replay
      // moves it here rather than adding a second (placeApproval).
      setConvMessages(ctx.target, (curr) =>
        placeApproval(curr, ctx.assistantId, {
          id: p.approval_id,
          tool: p.tool,
          summary: p.summary,
          card: parseApprovalCardData(p.card),
          status: (running ? "execution_unknown" : "approved") as ApprovalStatus,
          resultText: (p.result_text ?? "").trim() || fallback,
          recorded: true,
          recordRunning: running || undefined,
          emailGrants: parseUsedEmailGrants(p.email_grants),
          mcpServer: p.mcp_server,
          mcpAccount: p.mcp_account,
        }),
      );
      return;
    }

    // The call a notify-mode record announced has returned, and its result
    // carried an outcome card (docs/APPROVAL-RESULT-CARDS.md): the record
    // shows it. A card that fails the client check changes nothing. Like
    // every event about a record, it reaches the record wherever it is
    // (patchApproval), not only on this turn's reply.
    if (event.event === "tool.action_record_card") {
      const p = payload as { approval_id: string; result_card?: unknown };
      const resultCard = parseApprovalResultCardData(p.result_card);
      if (!resultCard) return;
      setConvMessages(ctx.target, (curr) =>
        patchApproval(curr, p.approval_id, (a) => (a.recorded ? { ...a, resultCard } : a)),
      );
      return;
    }

    // A recorded call whose card says it is running (record_running) ran and
    // succeeded: the card says it ran without asking, with the row's new text.
    // A success has an event of its own, so a client from before running
    // records never reads it from tool.action_record_settled as a failure.
    if (event.event === "tool.action_record_ran") {
      const p = payload as { approval_id: string; result_text?: string };
      const resultText = (p.result_text ?? "").trim();
      setConvMessages(ctx.target, (curr) =>
        patchApproval(curr, p.approval_id, (a) =>
          a.recorded
            ? {
                ...a,
                status: "approved" as ApprovalStatus,
                resultText: resultText || a.resultText,
                recordRunning: undefined,
                notRun: undefined,
              }
            : a,
        ),
      );
      return;
    }

    // A call fleet recorded as run without asking (a notify-mode record, or
    // Autonomous mode's receipt) failed, returned an outcome that leaves open
    // whether it took effect, or was refused before it ran: its card stops
    // saying it is running, never reads as a success, and stays a record (no
    // one decided it). It reads as not run when the turn ended first (the
    // server's not_run flag, or the not-run text), as an unknown outcome
    // (execution_unknown), and as failed otherwise. The event carries the
    // row's new text (a server from before running records sent none for a
    // call that ran and failed, whose text did not change).
    if (event.event === "tool.action_record_settled") {
      const p = payload as {
        approval_id: string;
        result_text?: string;
        is_err?: boolean;
        execution_unknown?: boolean;
        not_run?: boolean;
      };
      const resultText = (p.result_text ?? "").trim();
      const unknown = p.execution_unknown === true;
      setConvMessages(ctx.target, (curr) =>
        patchApproval(curr, p.approval_id, (a) =>
          a.recorded
            ? {
                ...a,
                status: (unknown ? "execution_unknown" : "failed") as ApprovalStatus,
                resultText: resultText || a.resultText,
                recordRunning: undefined,
                notRun: (!unknown && isNotRunResult(true, p.not_run, resultText)) || undefined,
                resultCard: undefined,
              }
            : a,
        ),
      );
      return;
    }

    if (event.event === "tool.approval_superseded") {
      const p = payload as { tool: string; approval_ids?: unknown; kept_approval_ids?: unknown };
      // approval_ids: exactly the cards the server rejected. A reload in the
      // middle of the turn replays this event while the card that replaced
      // them is already on screen, pending, and matching by tool would
      // cancel it too. An older server sent only the tool, and
      // kept_approval_ids, the batch the same turn staged for it, which stays
      // pending (supersedeApprovals).
      const ids = (v: unknown) =>
        Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : undefined;
      setConvMessages(ctx.target, (curr) =>
        supersedeApprovals(
          curr,
          { tool: p.tool, approvalIds: ids(p.approval_ids), keptIds: ids(p.kept_approval_ids) },
          tr("Superseded by a newer call."),
        ),
      );
      return;
    }

    if (event.event === "memory.proposed") {
      const p = payload as {
        proposal_id: string;
        content: string;
        kind?: string;
        supersedes_content?: string;
        team_chats?: boolean;
      };
      // Idempotent against the re-hydrated proposal a loadConversation may
      // have just dropped on this message, or (a reload mid-turn) on the
      // message before: one card, on this turn's reply (placeMemoryProposal).
      setConvMessages(ctx.target, (curr) =>
        placeMemoryProposal(curr, ctx.assistantId, {
          id: p.proposal_id,
          content: p.content,
          kind: p.kind,
          supersedesContent: p.supersedes_content,
          teamChats: p.team_chats,
          status: "pending",
        }),
      );
      return;
    }

    if (event.event === "memory.auto_saved") {
      const p = payload as { id?: string; content?: string; kind?: string; team_chats?: boolean };
      if (p.id && p.content) {
        const saved = { id: p.id, content: p.content, kind: p.kind, teamChats: p.team_chats };
        setConvMessages(ctx.target, (curr) => placeAutoSavedMemory(curr, ctx.assistantId, saved));
      }
      return;
    }

    if (event.event === "connector.reauth_required") {
      const card = parseConnectorReauth(payload);
      if (card) setConvMessages(ctx.target, (curr) => placeConnectorReauth(curr, ctx.assistantId, card));
      return;
    }

    if (TERMINAL_TURN_EVENTS.has(event.event)) {
      // The terminal frame carries the final numbers; the live ones are over.
      dropLiveTurn(ctx.target);
    }

    if (event.event === "turn.started") {
      // The agent sends a second one, without an id, for the same turn.
      const { turn_id: turnId } = payload as { turn_id?: string };
      if (turnId) nameLiveTurn(ctx.target, turnId);
    }

    if (event.event === "turn.progress") {
      const { progress, finishing } = parseTurnProgress(payload, performance.now());
      patchLiveTurn(ctx.target, (cur) => ({
        ...cur,
        progress,
        // A click the server has not answered yet still counts.
        finishing: finishing || cur.finishing,
      }));
      return;
    }

    if (event.event === "turn.error") {
      ctx.sawTerminal = true;
      const p = payload as { message?: string };
      patchAssistantMessage(ctx.target, ctx.assistantId, (m) => {
        const settled = settleNarration(clearRetryNotice(m));
        return {
          ...settled,
          content: settled.content || localizeError(p.message || tr("Something went wrong.")),
          state: "done",
          failed: true,
        };
      });
      return;
    }

    if (event.event === "turn.cancelled") {
      ctx.sawTerminal = true;
      const p = payload as {
        cost_usd?: number;
        prompt_tokens?: number;
        prompt_tokens_last_step?: number;
        completion_tokens?: number;
        cached_tokens?: number;
        cache_creation_tokens?: number;
        duration_ms?: number;
        model?: string;
      };
      patchAssistantMessage(ctx.target, ctx.assistantId, (m) => ({
        ...settleNarration(clearRetryNotice(m)),
        state: "done",
        cancelled: true,
        summary: {
          costUsd: p.cost_usd ?? 0,
          promptTokens: p.prompt_tokens ?? 0,
          promptTokensLastStep: p.prompt_tokens_last_step,
          completionTokens: p.completion_tokens ?? 0,
          cachedTokens: p.cached_tokens ?? 0,
          cacheCreationTokens: p.cache_creation_tokens ?? 0,
          durationMs: p.duration_ms ?? 0,
          cancelled: true,
          model: p.model,
        },
      }));
      return;
    }

    if (event.event === "queue.updated") {
      // Full snapshot on every queue mutation (#785) — no event sourcing.
      const p = payload as { items?: QueuedInput[] };
      putQueue(ctx.target, p.items ?? []);
      return;
    }

    if (event.event === "patrol.updated") {
      const p = payload as {
        schedules?: ChatSchedule[];
        auto_approve?: boolean;
        approval_mode?: ConversationApprovalMode;
      };
      deps.onPatrolUpdated?.(
        ctx.target,
        p.schedules ?? [],
        p.auto_approve,
        p.approval_mode,
      );
      return;
    }

    if (event.event === "mcp.servers_updated") {
      const p = payload as {
        enabled_optional?: string[];
      };
      if (Array.isArray(p.enabled_optional)) {
        deps.onMcpServersUpdated?.(ctx.target, p.enabled_optional);
      }
      return;
    }

    if (event.event === "ui.autosubmit") {
      const p = payload as Partial<UIAutoSubmitState>;
      if (typeof p.call_id === "string" && typeof p.status === "string") {
        deps.onUIAutoSubmitUpdated?.(ctx.target, {
          id: typeof p.id === "string" ? p.id : undefined,
          conversation_id:
            typeof p.conversation_id === "string" ? p.conversation_id : ctx.target,
          call_id: p.call_id,
          action_id: typeof p.action_id === "string" ? p.action_id : "",
          deadline_ms: typeof p.deadline_ms === "number" ? p.deadline_ms : 0,
          ...(typeof p.remaining_ms === "number" ? { remaining_ms: p.remaining_ms } : {}),
          status: p.status as UIAutoSubmitState["status"],
        });
      }
      return;
    }

    if (event.event === "history.persisted") {
      // Post-persist id notification (server.go:runTurnAsync): the turn's
      // history rows now exist in Postgres, and this carries their {id, role}
      // pairs in insert order. Backfill Message.dbId on the just-streamed
      // user + assistant messages so persisted-only affordances (the Branch
      // button, #454) appear immediately instead of after a reload. Mirrors
      // historyToMessages: a message's dbId is the MAX entry id it spans.
      const p = payload as { entries?: Array<{ id?: number; role?: string }> };
      let userMax = 0;
      let assistantMax = 0;
      const ids: number[] = [];
      for (const e of p.entries ?? []) {
        const id = typeof e.id === "number" ? e.id : 0;
        if (!id) continue;
        ids.push(id);
        if (e.role === "user") userMax = Math.max(userMax, id);
        else if (e.role === "assistant")
          assistantMax = Math.max(assistantMax, id);
      }
      deps.onHistoryPersisted?.(ctx.target, ids);
      if (!userMax && !assistantMax) return;
      setConvMessages(ctx.target, (current) => {
        const next = current.slice();
        const aIdx = next.findIndex((m) => m.id === ctx.assistantId);
        if (aIdx >= 0 && assistantMax) {
          // The rows were written just now, which is the time a reload
          // would show for this reply (Message.createdAt).
          next[aIdx] = {
            ...next[aIdx],
            dbId: Math.max(next[aIdx].dbId ?? 0, assistantMax),
            createdAt: next[aIdx].createdAt ?? Date.now(),
          };
        }
        // Only fill a missing dbId (an edited/branched historical message
        // keeps its own).
        const uIdx = promptAbove(next, ctx.assistantId, ctx.running);
        if (
          userMax &&
          uIdx >= 0 &&
          !next[uIdx].dbId
        ) {
          // A load can have brought the prompt after /inflight said that none
          // was stored, and the replay then told it a second time.
          if (next.some((m) => m.role === "user" && m.dbId === userMax)) next.splice(uIdx, 1);
          else next[uIdx] = { ...next[uIdx], dbId: userMax };
        }
        return next;
      });
      return;
    }

    if (event.event === "turn.completed") {
      ctx.sawTerminal = true;
      const p = payload as {
        cost_usd?: number;
        prompt_tokens?: number;
        prompt_tokens_last_step?: number;
        completion_tokens?: number;
        cached_tokens?: number;
        cache_creation_tokens?: number;
        duration_ms?: number;
        model?: string;
        carry_forward?: boolean;
      };
      // Settle first: a turn that ended without text.replace keeps its
      // narration as part of the answer (turnNarration.ts).
      patchAssistantMessage(ctx.target, ctx.assistantId, settleNarration);
      patchAssistantMessage(ctx.target, ctx.assistantId, (m) => ({
        ...clearRetryNotice(m),
        // ctx.gap: the replay skipped events we never received, so an empty
        // slot means "we missed the answer", not "there was no answer".
        // Leave it empty and let settleStreamedSlot pull the real one from
        // Postgres once the stream has drained. A slot already marked
        // stopped keeps its banner as the explanation, as in streamTurn's
        // finalizer.
        content:
          m.content ||
          (m.reasoning || ctx.gap || m.cancelled ? "" : tr("No response returned.")),
        state: "done",
        ...(p.carry_forward ? { carryForward: true } : {}),
        summary: {
          costUsd: p.cost_usd ?? 0,
          promptTokens: p.prompt_tokens ?? 0,
          promptTokensLastStep: p.prompt_tokens_last_step,
          completionTokens: p.completion_tokens ?? 0,
          cachedTokens: p.cached_tokens ?? 0,
          cacheCreationTokens: p.cache_creation_tokens ?? 0,
          durationMs: p.duration_ms ?? 0,
          model: p.model,
        },
      }));
      return;
    }
  };

  const pumpStreamResponse = async (
    response: Response,
    ctx: {
      target: string;
      assistantId: number;
      thinkingStartedAt: number;
      hasStartedStreaming: boolean;
      isReattach: boolean;
      sawTerminal: boolean;
      evicted: boolean;
      gap: boolean;
      // Runs once, on the first event that shows this turn stored its input
      // (COMMIT_EVIDENCE).
      onCommitted?: () => void;
      running?: RunningTurn;
    },
  ) => {
    if (!response.body) {
      throw new Error(tr("Empty response body from chat-server."));
    }
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";

    // The cadence this stream promises. An attached stream writes at least one
    // byte per interval (a real event resets the timer, otherwise a `:
    // keepalive` comment fires), which is what lets checkStreamLiveness treat
    // prolonged silence as proof of death rather than merely as grounds for
    // suspicion. Absent or 0 → keepalives are off and silence proves nothing.
    const advertisedHeartbeat = Number(
      response.headers.get("X-Fleet-Heartbeat-Interval-Ms") ?? "",
    );
    serverHeartbeatMsRef.current = Number.isFinite(advertisedHeartbeat)
      ? Math.max(0, advertisedHeartbeat)
      : 0;

    // Liveness pulse. Every byte off the socket counts — including a heartbeat
    // comment, which carries no event but does prove the connection is alive.
    // Seeded at attach so silence is measured from when this stream started,
    // not from the epoch.
    const beat = () => {
      const prev = streamPulseRef.current.get(ctx.target);
      streamPulseRef.current.set(ctx.target, {
        at: nowMs(),
        seq: (prev?.seq ?? 0) + 1,
      });
    };
    beat();

    const readChunk = async () =>
      await new Promise<ReadableStreamReadResult<Uint8Array>>(
        (resolve, reject) => {
          let timeoutId: number | null = null;
          let settled = false;

          const cleanup = () => {
            settled = true;
            if (timeoutId !== null) window.clearTimeout(timeoutId);
            document.removeEventListener(
              "visibilitychange",
              handleVisibilityChange,
            );
          };
          const rejectIdle = () => {
            cleanup();
            void reader.cancel("idle timeout");
            reject(new Error(tr("The chat server stopped responding.")));
          };
          const armTimeout = () => {
            if (settled) return;
            if (timeoutId !== null) window.clearTimeout(timeoutId);
            timeoutId = window.setTimeout(() => {
              if (document.visibilityState !== "visible") {
                timeoutId = null;
                return;
              }
              rejectIdle();
            }, streamIdleTimeoutMs);
          };
          const handleVisibilityChange = () => {
            if (document.visibilityState === "visible") armTimeout();
          };

          document.addEventListener("visibilitychange", handleVisibilityChange);
          if (document.visibilityState === "visible") {
            armTimeout();
          }
          void reader.read().then(
            (result) => {
              cleanup();
              resolve(result);
            },
            (err: unknown) => {
              cleanup();
              reject(err);
            },
          );
        },
      );

    while (true) {
      const { done, value: chunk } = await readChunk();
      if (done) break;
      beat();
      buffer += decoder.decode(chunk, { stream: true });
      const parsed = parseSseChunk(buffer);
      buffer = parsed.remainder;

      for (const event of parsed.events) {
        let payload: unknown = {};
        try {
          payload = JSON.parse(event.data);
        } catch {
          continue;
        }

        // Turn-boundary reset + monotonic id dedup. SSE event IDs are
        // monotonic WITHIN a turn but reset to 1 for each new turn, so a
        // `turn.started` with a new turn_id clears the idempotency guard
        // (otherwise the fresh turn's id=1 is dropped against the prior turn's
        // final id), and any already-applied id is dropped (the reattach replay
        // overlap). This is the pure stepStreamDedup reducer (tested in
        // sse.test.ts); the two ref maps persist its per-conv state.
        const prev = {
          lastEventId: lastEventIdByConvRef.current.get(ctx.target) ?? 0,
          currentTurnId: currentTurnIdByConvRef.current.get(ctx.target),
        };
        const { state, drop } = stepStreamDedup(prev, event, payload);
        if (state.currentTurnId !== undefined) {
          currentTurnIdByConvRef.current.set(ctx.target, state.currentTurnId);
        }
        lastEventIdByConvRef.current.set(ctx.target, state.lastEventId);
        if (drop) continue;
        // A replay from the start tells the whole reply again. The slot can
        // hold part of it already: the page was left and come back to, which
        // keeps the transcript and forgets how far its stream had got.
        if (ctx.isReattach && prev.lastEventId === 0 && state.lastEventId > 0) {
          setConvMessages(ctx.target, (current) => beforeReplay(current, ctx.assistantId));
        }

        await applyStreamEvent(event, payload, ctx);
      }
    }
  };

  // Resolves true when this call took ownership of the conversation and pumped
  // a stream — the signal followQueueDrain uses to tell "we showed that turn"
  // apart from "there was nothing to attach to (yet)".
  //
  // expectTurnID binds the attach to ONE turn. A caller that probed /inflight
  // itself has identified the turn it means to attach to, and the probe below
  // is a SECOND look at a server that may have moved on: the turn it asked
  // about can finish and a queued successor start in between. Attaching then
  // reuses the caller's still-open assistant slot and pours the successor's
  // replay into the predecessor's bubble — the exact mix-up the caller's own
  // id comparison was written to prevent (#1584). Callers with no particular
  // turn in mind (the successor chase, the queue follower) pass nothing and
  // take whatever is running.
  const reattachToConv = async (
    convId: string,
    expectTurnID?: string,
    // ownReplyOnly: do not write a turn into an open reply whose prompt is not
    // known to be stored, unless the server names that prompt's submission: it
    // may be the turn before, which the server still remembers. The chain finds
    // out.
    // handoff: the pending direct hand-off attaches to its turn. While there is
    // one nobody else may attach: only the hand-off knows whether an older
    // reply is open or a turn is missing before the running one, and anybody
    // else would show the running turn without that.
    { ownReplyOnly = false, handoff = false } = {},
  ): Promise<boolean> => {
    if (attachedConvIdsRef.current.has(convId)) return false;
    if (reattachInFlightRef.current.has(convId)) return false;
    reattachInFlightRef.current.add(convId);
    // Hoisted so the outer catch can ask the same "was this socket superseded
    // on purpose?" question the inner finally does.
    let abortController: AbortController | null = null;
    try {
      const inflightUrl = conversationApiUrl(convId, "/inflight");
      if (!inflightUrl) return false;
      // Bounded like every other recovery request: a recovery tick awaits this
      // call, and a blackholed connection here would hang the tick that has
      // already dropped its timer — stopping the chain for good.
      const probe = await fetch(inflightUrl, {
        cache: "no-store",
        signal: recoveryRequestSignal(),
      });
      if (probe.status === 401) {
        notifySessionExpired();
        return false;
      }
      if (!probe.ok) return false;
      const info = (await probe.json()) as {
        inflight?: boolean;
        turn_id?: string;
        last_event_id?: number;
        submission_id?: string;
        prompt_id?: number;
        reply_stored?: boolean;
        history_mark?: unknown;
      };
      // The hook can have unmounted while that probe was in flight. The
      // parent's controller cleanup has already run, so a stream opened from
      // here would have nothing left to abort it.
      if (recoveryUnmountedRef.current) return false;
      // A load that landed just before may still wait for React to apply it,
      // and what is decided below is decided from what it brought.
      await new Promise<void>((applied) => {
        setConvMessages(convId, (curr) => {
          applied();
          return curr;
        });
      });
      if (recoveryUnmountedRef.current) return false;
      // Reattach in two cases:
      //   - inflight=true: turn still generating, attach for live tokens.
      //   - inflight=false + turn_id present: turn finished within the
      //     retain window (server.go:bufferRetainTTL). The buffer holds
      //     events the SSE missed when the socket got severed at lock
      //     time, including turn.finished. Replaying drains them and
      //     transitions the slot to "done" — exactly what the
      //     phone-lock-mid-turn flow needs. Without this, the catch
      //     branch in streamTurn paints "Turn failed" even though the
      //     server actually finished cleanly.
      if (!info.inflight && !info.turn_id) return false;
      // Not the turn the caller identified: decline rather than bind its slot
      // to a stranger. The caller's own recovery path re-probes and handles a
      // successor properly.
      if (expectTurnID && info.turn_id && info.turn_id !== expectTurnID)
        return false;
      if (attachedConvIdsRef.current.has(convId)) return false;

      // Nothing left to put on screen: the conversation already ends in a
      // FINISHED assistant turn, so replaying would duplicate every event onto
      // a fresh slot at the end of the conversation. Two ways we get here, and
      // both must decline.
      //
      //   - The server says the turn is finished and is only holding its
      //     retain buffer. That reattach (PR #94) exists for the
      //     *missing-events* case: phone locked mid-stream, SSE dropped,
      //     browser missed turn.completed, AppendHistory hadn't landed yet.
      //     Once loadConversation pulled the persisted shape, it is redundant.
      //
      //   - The server still says INFLIGHT, but for the very turn we have
      //     already streamed to completion. followQueueDrain re-reads the
      //     queue milliseconds after a turn ends, and both that snapshot and
      //     this probe lag behind it, so the follower gets sent back at a turn
      //     that is already on screen. Attaching appends a "thinking" slot
      //     below (no live slot to reuse — the last message is done), and
      //     every replayed event is then dropped by the Last-Event-ID dedup
      //     because we already applied all of them. Nothing lands in that slot
      //     and no terminal event clears it: a spinner under a finished answer.
      //     settleStreamedSlot erases it on the way out only when no other
      //     attach is in flight — loadConversation short-circuits while the
      //     conversation still looks attached — so under concurrency it
      //     survives, which is why this surfaced as an intermittent orphan
      //     rather than a reliable one.
      // A server that names no prompt_id but gives the history_mark has none stored.
      const running: RunningTurn = {
        row: info.prompt_id ?? (info.history_mark ? 0 : undefined),
        sentAs: info.submission_id,
      };
      const pending = pendingDirectHandoffRef.current.get(convId);
      if (handoff ? pending?.send.turnID !== expectTurnID : pending) return false;
      // The hand-off's turn can be over already, and its retained events are
      // then all there is to show of it if it failed before it stored its
      // prompt.
      if (info.turn_id && !handoff) {
        const alreadyStreamedThisTurn =
          currentTurnIdByConvRef.current.get(convId) === info.turn_id &&
          (lastEventIdByConvRef.current.get(convId) ?? 0) > 0;
        if (!info.inflight || alreadyStreamedThisTurn) {
          const last = withTurnLast(messagesByConvRef.current.get(convId) ?? [], running).at(-1);
          if (last && last.role === "assistant" && last.state === "done")
            return false;
        }
      }

      // A load has put the turn on screen from its rows. The server's work
      // after the reply (title, memory, escalation) still counts as running,
      // and a replay would show the whole turn a second time.
      if (
        info.prompt_id &&
        info.reply_stored &&
        storedTurnShown(messagesByConvRef.current.get(convId) ?? [], info.prompt_id)
      )
        return false;
      // Nor is a turn the server went on from: what is stored of it is in its
      // place, and a replay would tell it below the turns that followed.
      if (info.prompt_id && laterPromptShown(messagesByConvRef.current.get(convId) ?? [], info.prompt_id))
        return false;

      // Nor is it written into the reply to another send.
      const awaited = info.prompt_id ? awaitedPrompt(messagesByConvRef.current.get(convId) ?? []) : undefined;
      if (awaited?.sentAs && awaited.dbId !== info.prompt_id && awaited.sentAs !== info.submission_id) return false;
      const open = ownReplyOnly ? lastUnsettledAssistant(convId) : null;
      const ask = open && !open.gap ? promptOf(convId, open.assistantId) : undefined;
      if (ask?.sentAs && ask.dbId === undefined && ask.sentAs !== info.submission_id) return false;
      // Nor into the reply to a prompt stored as another row than this turn's.
      if (ask?.dbId !== undefined && running.row !== undefined && ask.dbId !== running.row) return false;

      // Align the idempotency baseline with the turn we're reattaching
      // to. If the server reports a turn_id we've never seen, this
      // is a brand-new turn (e.g. page refresh mid-flight after a
      // post-restart reissue) — reset lastEventId so id=1 isn't
      // dropped. If the turn_id matches what we already tracked, keep
      // the counter so the replay picks up exactly where we left off.
      if (
        info.turn_id &&
        currentTurnIdByConvRef.current.get(convId) !== info.turn_id
      ) {
        currentTurnIdByConvRef.current.set(convId, info.turn_id);
        lastEventIdByConvRef.current.set(convId, 0);
      }

      // Find or create the assistant slot for this turn.
      const existing = withTurnLast(messagesByConvRef.current.get(convId) ?? [], running);
      const slot = replySlot(existing, running);
      let assistantId: number;
      if (slot !== undefined) {
        assistantId = slot;
        setConvMessages(convId, (curr) => withTurnLast(curr, running));
      } else {
        // Reserve a pair: the replayed user.message bubble takes
        // assistantId - 1, and both must be unique in the conversation.
        assistantId = allocMessageIds(2) + 1;
        setConvMessages(convId, (curr) => [
          ...withTurnLast(curr, running),
          {
            id: assistantId,
            role: "assistant",
            content: "",
            state: "thinking",
            madeHere: true,
          },
        ]);
      }

      attachedConvIdsRef.current.add(convId);
      markConvStreaming(convId);
      // The replay may start after turn.started.
      if (info.turn_id) nameLiveTurn(convId, info.turn_id);

      const lastSeen = lastEventIdByConvRef.current.get(convId) ?? 0;
      const qs = info.turn_id
        ? `?turn_id=${encodeURIComponent(info.turn_id)}`
        : "";
      // A hand-off whose events cannot be had is as it was: not shown yet.
      const stillOwed = (): boolean => {
        if (!handoff || slot !== undefined) return false;
        setConvMessages(convId, (curr) => curr.filter((m) => m.id !== assistantId));
        return true;
      };
      // Registered like a live turn's controller so unmount cleanup closes
      // this socket too — without it every /chat visit during a long turn
      // opened another reader that outlived the tree it patched.
      abortController = new AbortController();
      abortControllersRef.current.set(convId, abortController);
      const ourController = abortController;
      let response: Response;
      const streamUrl = conversationApiUrl(convId, `/stream${qs}`);
      if (!streamUrl) {
        attachedConvIdsRef.current.delete(convId);
        markConvIdle(convId);
        abortControllersRef.current.delete(convId);
        return false;
      }
      // A recovery tick awaits this whole call, so the CONNECT has to be
      // bounded too: a request blackholed before its response headers arrive
      // would hang the tick that has already dropped its timer, and with
      // heartbeats disabled the liveness watchdog has no evidence to supersede
      // it either. The timer only covers establishment — once headers are in,
      // the stream is long-lived by design and the timer is cleared.
      let connected = false;
      const connectTimer = window.setTimeout(() => {
        if (!connected) ourController.abort();
      }, recoveryRequestTimeoutMs);
      try {
        response = await fetch(streamUrl, {
          method: "GET",
          cache: "no-store",
          headers: { "Last-Event-ID": String(lastSeen) },
          signal: ourController.signal,
        });
        connected = true;
        window.clearTimeout(connectTimer);
        if (!response.ok) {
          if (response.status === 401) notifySessionExpired();
          // A failed reattach (server restart, expired retain buffer) must
          // not strand the conversation in "streaming": that locks the
          // composer and routes every next submit down the queue path
          // against a turn that no longer exists, until a full reload.
          attachedConvIdsRef.current.delete(convId);
          abortControllersRef.current.delete(convId);
          if (stillOwed()) return false;
          markConvIdle(convId);
          // The slot was created before this request, so a proxy's 502 or a
          // server bounce strands a thinking bubble exactly as a blackholed
          // connect does. The generic callers own no chain and the watchdog
          // skips a detached conversation, so hand it over (#1584).
          armRecoveryForUnsettled(convId);
          return false;
        }
      } catch (err) {
        const neverConnected = !connected;
        window.clearTimeout(connectTimer);
        attachedConvIdsRef.current.delete(convId);
        abortControllersRef.current.delete(convId);
        if (stillOwed()) return false;
        markConvIdle(convId);
        // The slot was created before this fetch, so a connect that never
        // established leaves a thinking bubble with nothing behind it.
        if (neverConnected) armRecoveryForUnsettled(convId);
        throw err;
      }

      // A later send can have taken the hand-off over meanwhile.
      if (handoff && pendingDirectHandoffRef.current.get(convId) === pending) {
        dropDirectHandoff(convId);
        void keepUnsentSends(convId);
      }

      const ctx = {
        target: convId,
        assistantId,
        thinkingStartedAt: nowMs(),
        hasStartedStreaming: false,
        isReattach: true,
        sawTerminal: false,
        evicted: false,
        gap: false,
        running,
      };
      try {
        await pumpStreamResponse(response, ctx);
      } finally {
        // Belt-and-suspenders: if the slot the pump was writing to is
        // still in a mid-flight state (`thinking` or `streaming`),
        // force it to `done`. This catches the rare case where the
        // server's retain-buffer replay seals without delivering a
        // terminal event (turn.completed/cancelled/error) — without
        // this nudge the indicator hangs and the composer stays
        // disabled until the user manually reloads. Refreshing the
        // page fixed it because it reloaded from Postgres, which has
        // the canonical final state; this just makes the in-memory
        // store converge to the same shape without a reload.
        if (ctx.evicted) {
          // The server dropped this subscription for falling behind while
          // the turn kept running (event: reconnect, type: evicted). Do NOT
          // force the slot to done or mark the conversation idle — it isn't.
          // Detach and reattach with Last-Event-ID to resume the stream.
          attachedConvIdsRef.current.delete(convId);
          if (abortControllersRef.current.get(convId) === ourController) {
            abortControllersRef.current.delete(convId);
          }
        } else if (supersededStreamsRef.current.has(ourController)) {
          // We aborted this socket ourselves because it was dead and a
          // replacement stream now owns the conversation (checkStreamLiveness).
          // Touch nothing: the attach/streaming handles and the assistant slot
          // belong to the newer stream, and settling here would tear down a
          // turn that is very much still running.
          if (abortControllersRef.current.get(convId) === ourController) {
            abortControllersRef.current.delete(convId);
          }
        } else {
          // Release the attach handle BEFORE settling: settleStreamedSlot may
          // pull the canonical transcript, and loadConversation short-circuits
          // while the conversation still looks attached. The BUSY flag is a
          // different question and is decided after the settle, below: the
          // settle may hand this slot to the recovery chain, and a turn whose
          // outcome is unknown must keep Stop offered and keep a follow-up
          // queueing rather than racing.
          const wasAttached = attachedConvIdsRef.current.delete(convId);
          if (abortControllersRef.current.get(convId) === ourController) {
            abortControllersRef.current.delete(convId);
          }
          // The replay ended — cleanly, or because the socket died under a
          // locked phone. Either way the canonical record is in Postgres.
          // Reconcile against it rather than stamping a terminal state we
          // never observed; only a turn the DB has no answer for is settled
          // locally, and then as a retryable dropped connection.
          await settleStreamedSlot(convId, ctx.assistantId, ctx.gap);
          // Free the composer only when the outcome is actually known. If the
          // settle armed a recovery chain the server may still be generating.
          if (
            wasAttached &&
            !recoveryOwns(convId) &&
            !chasingSuccessor(convId) &&
            !pendingDirectHandoffRef.current.has(convId)
          ) {
            markConvIdle(convId);
          }
          // Refresh so any server-side state we missed (new title, updated
          // metrics sidebar) shows.
          void refreshConversations();
          // This turn is over — anything queued behind it is draining
          // server-side right now, and nothing else would put it on screen.
          void followQueueDrain(convId);
        }
      }
      if (ctx.evicted) {
        // Outside the finally so the in-flight guard (cleared by our caller's
        // finally) is released before the retry fires.
        setTimeout(() => {
          void reattachToConv(convId, info.turn_id).then((resumed) => {
            // Its probe was lost, or that turn is over and the next one runs:
            // the reply is open with nobody on it.
            if (!resumed) armRecoveryForUnsettled(convId);
          });
        }, 150);
      }
      return true;
    } catch {
      // Silent — reattach is best-effort. A stream we superseded on purpose is
      // not a failure and no longer owns these handles; leave them to the
      // replacement.
      if (
        !(
          abortController && supersededStreamsRef.current.has(abortController)
        ) &&
        attachedConvIdsRef.current.has(convId)
      ) {
        attachedConvIdsRef.current.delete(convId);
        markConvIdle(convId);
      }
      return false;
    } finally {
      reattachInFlightRef.current.delete(convId);
      // A hand-off recorded while this attach was under way.
      void performDirectHandoff(convId, 0);
    }
  };

  // ── Following the queue to the screen ──────────────────────────────────
  //
  // A submission accepted while a turn was running (#785) is durable
  // server-side and drains as its OWN turn, kicked from the finishing turn's
  // tail call. Nothing pushed that to the browser: the finishing turn's event
  // buffer is already sealed when the drain happens (so the settle-time
  // `queue.updated` lands nowhere), and the drained turn opens a brand-new
  // buffer that this client never asked to attach to. The result was the bug
  // users reported as "my queued message never sent": the composer went idle,
  // the QUEUED chip sat there forever, and the drained turn ran — invisibly —
  // to a Postgres row only a page reload revealed.
  //
  // So after every turn's stream ends, follow the queue: re-read the
  // authoritative snapshot, attach to the turn the drain started, and repeat
  // for the next row. Three outcomes, all honest:
  //   - attached → the drained turn streams like any other turn, and when it
  //     ends this runs again for whatever is behind it;
  //   - the queue emptied without us ever attaching → the row drained and
  //     finished faster than we looked (or its retain buffer went), so adopt
  //     the canonical transcript from Postgres;
  //   - the backoff ran out with the row still queued → stop, leaving an
  //     ACCURATE chip strip whose send-now button forces the drain. That is
  //     the deliberate no-auto-drain-at-boot case (docs/INPUT-QUEUE.md).
  // `unseen`: the caller already knows the queue held work this tab has not
  // shown (a submission's queue ack). An empty first snapshot then means the
  // turn ran and finished before we looked, so the transcript is reloaded.
  const followQueueDrain = async (convId: string, opts?: { unseen?: boolean }) => {
    if (isPendingKey(convId)) return; // a brand-new chat has no queue
    // Recovery owns an unresolved slot on this conversation, and its attach
    // is bound to the turn it is recovering. This follower's is not: it would
    // take whatever /inflight reports and reuse the recovered turn's
    // still-streaming slot, so a successor starting between the queue
    // snapshot and that probe would have its replay written into the
    // predecessor's bubble. The chain drains the queue itself once it settles
    // (both stream finalizers call back into here), so deferring loses
    // nothing (#1584). Work this follow was told is unseen is owed to the
    // follow that chain runs (owedUnseenRef): it does not know of it.
    if (recoveryOwns(convId) || chasingSuccessor(convId)) {
      if (opts?.unseen === true) owedUnseenRef.current.add(convId);
      return;
    }
    // A send whose turn runs already, not in any queue, goes on screen first;
    // that turn's end follows the queue.
    if (pendingDirectHandoffRef.current.has(convId)) {
      if (opts?.unseen === true) owedUnseenRef.current.add(convId);
      void performDirectHandoff(convId, 0);
      return;
    }
    if (queueFollowInFlightRef.current.has(convId)) {
      if (!queueFollowReattachingRef.current.has(convId)) {
        const prior = queueFollowRerunRef.current.get(convId) === true;
        queueFollowRerunRef.current.set(convId, prior || opts?.unseen === true);
      } else if (opts?.unseen === true) {
        // That follow is streaming a turn; the work it was not told of is
        // owed to its next look at the queue.
        owedUnseenRef.current.add(convId);
      }
      return;
    }
    queueFollowInFlightRef.current.add(convId);
    // Set whenever we see drain work we have not yet put on screen; cleared
    // by attaching to the turn that ran it. Still set when the queue empties
    // means the turn happened where nobody could see it.
    let unseenWork = opts?.unseen === true;
    // Work this follow was TOLD it has not shown (the hint, a rerun, an owed
    // follow), as against work it saw in a snapshot. A turn it streams can
    // answer the second, never the first: that work may be an earlier turn
    // that drained and finished before any snapshot listed it.
    let toldUnseen = unseenWork;
    // Hard stop on how many turns one follow-through will chain. The server
    // caps a conversation at maxPendingInputs (20) queued rows, so this can
    // only bite if a reattach kept reporting success without the queue ever
    // shrinking — a loop no user action could break out of.
    let streamed = 0;
    // Set once this follow has decided whether to reload. A follow that
    // stops before that (another stream attached, recovery took the chat, a
    // queue read failed) owes its unseen work to the next one (finally).
    let decided = false;
    try {
      for (let attempt = 0; ; attempt++) {
        // Another path (a fresh submission, a liveness reconnect) owns the
        // conversation now; its own stream end re-enters here. Work this
        // follow knows is unseen is owed to that run: the stream end does
        // not know of it, and if the queued turn drains and finishes before
        // that run's first snapshot, only this flag gets it on screen.
        if (attachedConvIdsRef.current.has(convId)) return;
        // Re-checked every iteration, not just on the way in: an awaited
        // reattach that loses its socket or its connect arms recovery before
        // it returns, and the next unbound attach would then reuse the
        // recovery-owned slot.
        if (recoveryOwns(convId) || chasingSuccessor(convId)) return;
        // This read answers every request made before it; only one made
        // after it can need a rerun.
        const rerunUnseen = queueFollowRerunRef.current.get(convId) === true;
        queueFollowRerunRef.current.delete(convId);
        if (rerunUnseen) toldUnseen = true;
        // So does work a follow that stood aside was told of (owedUnseenRef).
        if (owedUnseenRef.current.delete(convId)) toldUnseen = true;
        if (toldUnseen) unseenWork = true;
        const items = await refreshQueue(convId);
        if (items === null) return; // snapshot unknown — don't guess
        if (!hasPendingQueueWork(items)) break;
        // A budget holds all of it: nothing drains until it opens, and the
        // chat page looks again then (its held-row poll).
        if (items.every((it) => it.state !== "running" && (it.state !== "queued" || budgetHolds(it)))) return;
        unseenWork = true;
        queueFollowReattachingRef.current.add(convId);
        let attached: boolean;
        try {
          attached = await reattachToConv(convId);
        } finally {
          queueFollowReattachingRef.current.delete(convId);
        }
        if (attached) {
          // That turn is on screen and finished. Look again from the top:
          // the next queued row gets the same treatment.
          // It showed only the turn /inflight named, which need not be any
          // row the snapshot listed: a turn that never came from the queue
          // (another tab's, a teammate's, a patrol's), or the one before a
          // row the server had already claimed ("running", under its own
          // turn id, before that turn registered). A listed row that turn
          // did not run stays unseen: if it drains and finishes before the
          // next snapshot, that snapshot is empty and only the reload below
          // puts it on screen. A running row without a turn id (a server
          // that does not send one) is taken to be the turn streamed.
          const shown = currentTurnIdByConvRef.current.get(convId);
          unseenWork =
            toldUnseen ||
            items.some((it) => it.state === "queued" || (it.state === "running" && !!it.turn_id && it.turn_id !== shown));
          streamed += 1;
          if (streamed >= 20) return;
          attempt = -1;
          continue;
        }
        const delay = queueDrainFollowDelaysMs[attempt];
        if (delay === undefined) return;
        await new Promise((resolve) => window.setTimeout(resolve, delay));
      }
      if (unseenWork) {
        // Only a reload that put the transcript on screen has shown the
        // work. One that stood aside (a stream attached while it was in
        // flight, a failed read) leaves it owed to the next follow, which
        // that stream's end runs.
        let applied = false;
        await loadConversation(convId, { background: true, onApplied: () => (applied = true) });
        decided = applied;
      } else {
        decided = true;
      }
    } finally {
      if (!decided && unseenWork) owedUnseenRef.current.add(convId);
      queueFollowInFlightRef.current.delete(convId);
      const rerun = queueFollowRerunRef.current.get(convId);
      queueFollowRerunRef.current.delete(convId);
      if (rerun !== undefined && !recoveryUnmountedRef.current) {
        void followQueueDrain(convId, { unseen: rerun });
      }
    }
  };

  // ── Following a turn fleet starts on its own ───────────────────────────
  //
  // A card of a critical_tool_resume tool (docs/RESUME-AFTER-APPROVAL.md)
  // makes the server start ONE turn once the conversation's cards are
  // settled, a couple of seconds after the click — or, for a call that
  // answered "executing", whenever its result lands. Nothing pushes that turn
  // to this tab (it opens a buffer the tab never asked for), so after such a
  // card resolves, look for it the way followQueueDrain looks for a drained
  // turn: attach to whatever /inflight reports, bounded by waitMs. Three
  // outcomes:
  //   - attached → the turn streams like any turn; its stream end runs the
  //     queue follower as usual;
  //   - another path attached first (a submission, the queue follower, a
  //     tab-return reattach) → stop, it is on screen;
  //   - nothing came within waitMs → adopt the persisted transcript, which
  //     shows a turn that ran unseen, or the note saying why none started.
  // A hidden tab keeps waiting without probing: the tab-return handler
  // reattaches when the user comes back.
  const followApprovalResume = async (convId: string, waitMs: number) => {
    if (isPendingKey(convId)) return;
    const deadline = nowMs() + waitMs;
    const running = resumeFollowDeadlineRef.current.get(convId);
    if (running !== undefined) {
      if (deadline > running) resumeFollowDeadlineRef.current.set(convId, deadline);
      return;
    }
    resumeFollowDeadlineRef.current.set(convId, deadline);
    // The turn on screen when the card was settled: its stream may still be
    // closing, and it is not the one looked for.
    const settledIn = currentTurnIdByConvRef.current.get(convId);
    let attached = false;
    try {
      for (let attempt = 0; ; attempt++) {
        const delay =
          approvalResumeFollowDelaysMs[
            Math.min(attempt, approvalResumeFollowDelaysMs.length - 1)
          ];
        const until = resumeFollowDeadlineRef.current.get(convId) ?? deadline;
        if (nowMs() + delay > until) break;
        await new Promise((resolve) => window.setTimeout(resolve, delay));
        if (recoveryUnmountedRef.current) return;
        if (attachedConvIdsRef.current.has(convId)) {
          if (currentTurnIdByConvRef.current.get(convId) !== settledIn) return;
          continue;
        }
        if (recoveryOwns(convId) || chasingSuccessor(convId)) return;
        if (typeof document !== "undefined" && document.visibilityState !== "visible") continue;
        if (await reattachToConv(convId)) {
          attached = true;
          return;
        }
      }
      if (!attached && !attachedConvIdsRef.current.has(convId)) {
        await loadConversation(convId, { background: true });
        // No turn came: its queue row says so when a budget holds it.
        await refreshQueue(convId);
      }
    } finally {
      resumeFollowDeadlineRef.current.delete(convId);
    }
  };

  // ── Telling a DEAD socket apart from a QUIET one ────────────────────────
  //
  // A phone that locks mid-turn leaves a ZOMBIE socket: the fetch reader
  // neither delivers another chunk nor rejects, so the conversation goes on
  // looking attached long after its connection is gone. Every other recovery
  // path bails out on "already attached", so nothing notices until the
  // multi-minute idle timeout fires.
  //
  // Two different things can be true behind that silence, and they need
  // opposite responses:
  //   - the turn FINISHED while we were away → adopt the persisted transcript
  //     (reconcileFromPersisted); the answer is already in Postgres.
  //   - the turn is STILL GENERATING → there is nothing to adopt yet. Replace
  //     the dead socket and resume the live stream from our last applied
  //     event id, so tokens start landing again instead of the user watching
  //     a thinking indicator that will never move.
  //
  // The hard part is proving deadness without false-positiving a healthy but
  // quiet stream. The proof used here is two-part and does not depend on the
  // (operator-configurable) heartbeat: the server reports it has emitted PAST
  // our last applied event id, and our socket then produces no bytes at all
  // during a grace window. A frozen-but-alive socket delivers its buffered
  // bytes as soon as the page thaws, well inside that window; a severed one
  // delivers nothing, ever.
  //
  // A false positive is cheap by construction — the replacement attaches with
  // Last-Event-ID set to what we already applied, the server replays from
  // there, and stepStreamDedup drops anything we have seen. The cost is one
  // reconnect, never a duplicated or lost token.

  // supersedeStream retires the socket currently attached to convId in favor
  // of a replacement. The marker is what keeps the retiring stream's own
  // teardown from tearing down the turn (see the supersededStreamsRef checks
  // in reattachToConv and submitPrompt): without it the abort would land as a
  // user Stop, or settle a still-running turn as a dropped connection.
  // Resolves once the old stream has unwound far enough for a reattach to be
  // able to claim the conversation.
  // retireStream marks `doomed` superseded and aborts it — but only if it is
  // still the controller registered for this conversation. The identity check
  // is what keeps a slow await earlier in the caller from retiring a stream
  // that arrived in the meantime: aborting someone else's live socket while
  // flagging it "superseded" would silently strand the turn it was reading.
  // Reports whether it actually retired anything.
  const retireStream = (
    convId: string,
    doomed: AbortController | null,
  ): boolean => {
    if (!doomed) return false;
    if (abortControllersRef.current.get(convId) !== doomed) return false;
    supersededStreamsRef.current.add(doomed);
    abortControllersRef.current.delete(convId);
    doomed.abort();
    return true;
  };

  // supersedeStream retires the dead socket and waits until a replacement can
  // actually claim the conversation.
  const supersedeStream = async (
    convId: string,
    doomed: AbortController | null,
  ): Promise<void> => {
    retireStream(convId, doomed);
    // Hand the slot back so the replacement's own guards let it through. The
    // retiring stream will not do this for us — that is the whole point of
    // the marker.
    attachedConvIdsRef.current.delete(convId);
    // Wait for the retiring stream's in-flight guard to clear, or reattach
    // would refuse ("a reattach is already running for this conv") and we
    // would end up with no stream at all. Bounded: a wedged unwind degrades
    // to no reconnect this round, and the watchdog tries again.
    const deadline = nowMs() + supersedeUnwindTimeoutMs;
    while (reattachInFlightRef.current.has(convId) && nowMs() < deadline) {
      await delay(50);
    }
  };

  // retireOutlivedStream is the check for a conversation whose next turn waits
  // for the attached stream to close (performDirectHandoff). The server started
  // that turn, so the attached one is over there and its reply usually reads as
  // finished here, which the test below would call idle: a half-open connection
  // would hide the new turn until the idle timeout. What is left to find out is
  // whether bytes are still on their way, so the socket gets the same grace
  // window. A stream on a turn that does run (a later one another path attached
  // to) is left alone.
  const retireOutlivedStream = async (
    convId: string,
  ): Promise<"idle" | "healthy" | "reconnected"> => {
    const pulse = streamPulseRef.current.get(convId)?.seq;
    livenessInFlightRef.current.add(convId);
    try {
      const probe = await probeInflightTurn(convId);
      if (probe.kind === "unreachable") return "healthy";
      if (probe.inflight && probe.turnID === currentTurnIdByConvRef.current.get(convId)) return "healthy";
      await delay(streamLivenessGraceMs);
      if (recoveryUnmountedRef.current || !attachedConvIdsRef.current.has(convId)) return "idle";
      if (streamPulseRef.current.get(convId)?.seq !== pulse) return "healthy";
      await supersedeStream(convId, abortControllersRef.current.get(convId) ?? null);
      void performDirectHandoff(convId, 0);
      return "reconnected";
    } finally {
      livenessInFlightRef.current.delete(convId);
    }
  };

  // checkStreamLiveness is the single entry point for the tab-return listener
  // and the watchdog interval. `force` skips the silence gate: an explicit
  // return to the tab is always worth a probe, whereas the periodic watchdog
  // only spends one on a stream that has actually gone quiet (a healthy
  // stream heartbeats, so it is never probed).
  //
  // Returns what it did, for tests and for the caller's logging:
  //   "idle"        — nothing attached / nothing mid-flight here
  //   "healthy"     — the socket is fine (or too fresh to suspect)
  //   "recovered"   — the turn had finished; the persisted transcript is in
  //   "reconnected" — the turn is alive; a fresh socket now owns it
  const checkStreamLiveness = async (
    convId: string,
    opts: { force?: boolean } = {},
  ): Promise<"idle" | "healthy" | "recovered" | "reconnected"> => {
    if (isPendingKey(convId)) return "idle";
    if (!attachedConvIdsRef.current.has(convId)) return "idle";
    if (livenessInFlightRef.current.has(convId)) return "idle";
    if (pendingDirectHandoffRef.current.has(convId)) return retireOutlivedStream(convId);
    const local = messagesByConvRef.current.get(convId) ?? [];
    const last = local[local.length - 1];
    if (!last || last.role !== "assistant") return "idle";
    if (last.state !== "thinking" && last.state !== "streaming") return "idle";

    const heartbeatMs = serverHeartbeatMsRef.current;
    const pulseBefore = streamPulseRef.current.get(convId);
    const silentMs = nowMs() - (pulseBefore?.at ?? 0);
    // Bytes arrived recently — the socket is demonstrably alive, so there is
    // nothing to probe. The watchdog uses the wide gate (this is its common
    // case, and it costs nothing). A forced call still skips a stream that
    // produced bytes within the grace window it would otherwise sit through:
    // on an actively streaming conversation, `focus` fires often and every
    // one of those probes could only ever conclude "healthy".
    if (
      silentMs <
      (opts.force ? streamLivenessGraceMs : streamSilenceProbeMs(heartbeatMs))
    ) {
      return "healthy";
    }

    // Captured before the first await: every retire below checks that this is
    // still the conversation's registered controller.
    const doomed = abortControllersRef.current.get(convId) ?? null;
    livenessInFlightRef.current.add(convId);
    try {
      let inflight = false;
      let serverLastEventId = 0;
      try {
        const probeUrl = conversationApiUrl(convId, "/inflight");
        // Same answer as a failed probe: nothing to say about this socket.
        if (!probeUrl) return "healthy";
        const probe = await fetch(probeUrl, { cache: "no-store" });
        if (probe.status === 401) {
          notifySessionExpired();
          return "healthy";
        }
        if (!probe.ok) return "healthy";
        const info = (await probe.json()) as {
          inflight?: boolean;
          last_event_id?: number;
        };
        inflight = Boolean(info?.inflight);
        serverLastEventId = info?.last_event_id ?? 0;
      } catch {
        // The probe itself failed (offline, server bounce). Assume nothing.
        return "healthy";
      }

      if (!inflight) {
        // The turn is over. Postgres is authoritative; adopt it and retire the
        // socket. reconcileFromPersisted releases the attach handle itself.
        const adopted = await reconcileFromPersisted(convId);
        if (adopted === "unreachable") {
          // The probe said the turn is OVER, so this socket is finished
          // whatever the database said — but we could not read the answer.
          // Retire the socket and hand the slot to the chain: reporting
          // health would strand the bubble, because reloadCanonical releases
          // the attach handle on its way and every later sweep visits only
          // attached conversations, so nothing would ever look again.
          const holder = abortControllersRef.current.get(convId);
          if (holder && holder !== doomed) return "healthy";
          retireStream(convId, doomed);
          // The adopted path gets this release from reloadCanonical; here
          // nothing reached it, and armRecoveryForUnsettled will not touch a
          // conversation that still looks attached.
          attachedConvIdsRef.current.delete(convId);
          armRecoveryForUnsettled(convId);
          return "healthy";
        }
        if (adopted !== "adopted") return "healthy";
        // If something else has claimed the conversation since we started
        // (loadConversation ends by re-probing for an in-flight turn), that
        // stream owns the streaming flag — leave it be. Otherwise the turn is
        // over and the composer should be free. Note this is about a
        // DIFFERENT controller having appeared, not about `doomed` existing:
        // an attach handle with no registered controller still needs idling.
        const current = abortControllersRef.current.get(convId);
        const claimedByOther = Boolean(current) && current !== doomed;
        retireStream(convId, doomed);
        if (!claimedByOther) markConvIdle(convId);
        // Another turn-ends moment, reached without any stream's finally: a
        // follow-up queued behind this turn is draining server-side and needs
        // the same hand-off. Self-guards if another controller owns the conv.
        void followQueueDrain(convId);
        return "recovered";
      }

      // Still generating. Two independent kinds of evidence that our socket is
      // not carrying it:
      //
      //   - the server has emitted PAST what we applied, so events exist that
      //     we are not receiving; or
      //   - the stream has been silent for longer than the keepalive cadence
      //     it promised us. This is the one that covers a turn sitting in a
      //     long tool call: the server emits nothing to fall behind on, so the
      //     first test can never fire, but the keepalive still should have.
      //
      // Neither alone is conclusive — hence the grace window below — but
      // without the second, a socket that dies during a quiet stretch is
      // invisible until the turn resumes emitting.
      const applied = lastEventIdByConvRef.current.get(convId) ?? 0;
      const serverAhead = serverLastEventId > applied;
      const missedKeepalives = silentMs >= streamDeadSilenceMs(heartbeatMs);
      if (!serverAhead && !missedKeepalives) return "healthy";

      // Give the socket its chance: a frozen-but-alive connection flushes as
      // soon as the page thaws.
      await delay(streamLivenessGraceMs);
      const pulseAfter = streamPulseRef.current.get(convId);
      if ((pulseAfter?.seq ?? 0) !== (pulseBefore?.seq ?? 0)) return "healthy";
      // Re-check the preconditions: the grace window is long enough for the
      // turn to have ended, or for another path to have settled the slot.
      if (!attachedConvIdsRef.current.has(convId)) return "idle";
      const stillLocal = messagesByConvRef.current.get(convId) ?? [];
      const stillLast = stillLocal[stillLocal.length - 1];
      if (
        !stillLast ||
        stillLast.role !== "assistant" ||
        (stillLast.state !== "thinking" && stillLast.state !== "streaming")
      ) {
        return "idle";
      }

      // Dead. Retire it and resume the turn on a fresh socket; reattachToConv
      // reuses the mid-flight slot and replays from our last applied event id,
      // so the partial answer on screen is kept and nothing is rendered twice.
      await supersedeStream(convId, doomed);
      const turnID = currentTurnIdByConvRef.current.get(convId);
      if (!(await reattachToConv(convId, turnID || undefined))) armRecoveryForUnsettled(convId);
      return "reconnected";
    } finally {
      livenessInFlightRef.current.delete(convId);
    }
  };

  // sweepStreamLiveness checks EVERY conversation this client has a socket
  // attached to, not just the one on screen. Chats stream in parallel (the
  // sidebar paints a working dot per busy chat), and a background
  // conversation's socket dies exactly the same way the foreground one's does
  // — it just has nobody watching it. Snapshotted because checkStreamLiveness
  // mutates the attached set when it reconnects, and per-conversation failures
  // are contained so one bad conv cannot abort the sweep.
  //
  // Only while the tab is visible: a hidden tab's timers are throttled and its
  // sockets may be legitimately frozen, so probing then would be both
  // unreliable and pointless. The tab-return listener covers the wake-up.
  const sweepStreamLiveness = async (
    opts: { force?: boolean } = {},
  ): Promise<void> => {
    if (
      typeof document !== "undefined" &&
      document.visibilityState !== "visible"
    )
      return;
    const attached = Array.from(attachedConvIdsRef.current);
    if (attached.length === 0) return;
    await Promise.all(
      attached.map((convId) =>
        checkStreamLiveness(convId, opts).catch(() => "idle" as const),
      ),
    );
  };

  const streamTurn = async (
    assistantId: number,
    abortController: AbortController,
    body: Record<string, unknown>,
    initialTarget: string,
    // Flipped once the POST is ACCEPTED. submitPrompt's catch reads it: a
    // submission the server never took started no turn, so there is nothing
    // for the recovery chain to recover and attaching to whatever /inflight
    // reports (a previous turn still inside its retain window, say) would
    // replay the wrong turn into this slot (#1584). onCommitted runs once
    // the turn shows it stored the input (not when the server starts it:
    // the turn can still fail before it stores anything).
    accepted?: AcceptRecord,
    // Set on the one resend a lockdown model refusal is allowed to trigger
    // (#1588), so a server that refuses the very slug it just named cannot
    // bounce the turn between us forever.
    isModelRetry?: boolean,
    // Annotated because the body references streamTurn (that resend) and TS
    // cannot infer the type of a const that appears in its own initializer.
  ): Promise<void> => {
    const thinkingStartedAt = nowMs();
    let hasStartedStreaming = false;
    // Which conversation slot do this turn's events write to? Caller
    // (submitPrompt) picked the key: a real conv id for existing chats,
    // a per-submission pending key for brand-new chats. The conversation
    // event will rename pending → real id mid-stream. Decoupling this
    // from body.conversation_id lets two brand-new chats run in
    // parallel without colliding on a single PENDING sentinel.
    let target = initialTarget;
    attachedConvIdsRef.current.add(target);
    const response = await fetch("/api/chat", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
      signal: abortController.signal,
    });

    if (!response.ok || !response.body) {
      if (response.status === 401) {
        notifySessionExpired();
        throw new SessionExpiredError();
      }
      const errorText = await response.text();
      const overBudget = parseBudgetRefusal(response.status, errorText);
      if (overBudget) throw new BudgetRefusedError(overBudget);
      if (response.status === 429) {
        const retry = (response.headers.get("Retry-After") ?? "").replace(/\D/g, "");
        throw new Error(
          retry
            ? tr("Rate limit reached. Try again in {0}s.", [retry])
            : tr("Rate limit reached. Try again in a moment."),
        );
      }
      if (response.status === 409) {
        try {
          const parsed = JSON.parse(errorText) as { error?: unknown };
          if (parsed?.error === "autonomous_acceptance_required") {
            deps.onAutonomousAcceptanceRequired?.(target);
            throw new Error(
              tr("Accept the Autonomous mode risk notice to continue."),
            );
          }
        } catch (innerErr) {
          if (
            innerErr instanceof Error &&
            innerErr.message ===
              tr("Accept the Autonomous mode risk notice to continue.")
          ) {
            throw innerErr;
          }
        }
      }
      // A chat this tab still shows but the server no longer opens for us: its
      // owner removed us from Multiplayer (or stopped sharing), or it was
      // deleted. The server never says which, so neither does this.
      if (response.status === 404 && errorText.trim() === "conversation not found" && target && !isPendingKey(target)) {
        throw new Error(
          tr("You can no longer send messages in this chat. It was deleted, or you no longer have access to it."),
        );
      }
      const refusal = parseLockdownModelRefusal(response.status, errorText);
      if (refusal) {
        // The server refused our model and named the one this conversation may
        // use. Adopt it — so the picker stops showing a slug the deployment
        // forbids — and resend the turn once, which is the whole reason the
        // refusal carries a model at all. Nothing was accepted, so no turn is
        // lost: this POST is the submission, retried.
        const adoption = correctedModelAdoption({
          refusalModel: refusal.model,
          isModelRetry,
          activeConvKey: activeConversationIdRef.current,
          target,
        });
        if (adoption.adoptIntoPicker) {
          if (target && !isPendingKey(target)) {
            serverModelByConvRef?.current.set(target, refusal.model);
          }
          setSelectedModel(refusal.model);
        }
        if (adoption.resend) {
          const { base_model: _droppedBaseModel, ...retryBody } = body;
          void _droppedBaseModel;
          return streamTurn(
            assistantId,
            abortController,
            { ...retryBody, model: refusal.model },
            target,
            accepted,
            true,
          );
        }
        throw new Error(
          localizeError(refusal.message || tr("That model is not allowed in lockdown mode.")),
        );
      }
      throw new Error(errorText || tr("Unable to reach the chat server."));
    }

    // The mirror image of the stale-busy race (#824): we believed the
    // conversation was IDLE, so we posted a direct submission — and the server,
    // which knew better, queued it (#785) and answered with a JSON ack instead
    // of an SSE stream. Pumping that ack as SSE is how a queued follow-up used
    // to end up as a permanent "Thinking…" bubble over a turn that was never
    // started. Drop the optimistic pair we just rendered so this submission
    // looks exactly like one made from the queue path — a chip, nothing more —
    // and let the caller's followQueueDrain put the real turn on screen when
    // the drain runs it.
    if (classifyQueueSubmitResponse(response) === "queued") {
      // The acknowledgement names the input's state: a resend's replay can
      // report one that already ran, or one settled as never run.
      const ack = (await response.json().catch(() => null)) as { input?: { state?: unknown } } | null;
      attachedConvIdsRef.current.delete(target);
      setConvMessages(target, (current) =>
        current.filter(
          (m) =>
            m.id !== assistantId &&
            // submitPrompt renders this submission's user bubble one id below.
            !(m.id === assistantId - 1 && m.role === "user"),
        ),
      );
      // Queued is accepted: the server holds this submission and will run it
      // (callers such as a generative-UI card must not offer to resend it).
      if (accepted) {
        accepted.value = true;
        accepted.queued = true;
        accepted.ack = inputOutcome(ack?.input?.state ?? "queued");
        // A replay of an input settled as never run holds nothing: the send
        // goes out again under a new id, and that one is published as held.
        // Publishing the settled id would have other tabs ask about it, be
        // told "not run", and release the new send's hold.
        if (accepted.ack !== "no") accepted.onAccepted?.();
      }
      return;
    }

    // Brand-new chat: the response headers name the conversation the server
    // created (#1591), and they are already here — the `conversation` frame,
    // the only other place this id appears, is not. Promote now, before the
    // per-conversation bookkeeping below picks a key to write under. A socket
    // that died in this window used to leave the slot under a pending key no
    // endpoint knows: probeInflightTurn short-circuits on one and the
    // persisted transcript is keyed by conversation id, so the recovery chain
    // had nothing to ask about and the turn read as failed while the server
    // wrote its answer to the database.
    const namedConv = response.headers.get(conversationIdHeader)?.trim() ?? "";
    if (promotePendingTarget(target, namedConv)) target = namedConv;

    // Fresh turn — reset the idempotency baseline for this conv so
    // the first event (id=1, usually `conversation`) isn't dropped as
    // "≤ the previous turn's final id". The turn_id arrives a frame
    // later (in turn.started) and the boundary-detection logic in
    // pumpStreamResponse keeps currentTurnIdByConvRef in sync.
    lastEventIdByConvRef.current.set(target, 0);
    // Drop the PREVIOUS turn's id alongside it, now that the POST has been
    // ACCEPTED: from here a new turn is starting, and until turn.started
    // arrives this conversation has no known turn — which is the truth, and
    // what lets the recovery chain fall back to the transcript instead of
    // mistaking a successor for ours. Deliberately not before the request:
    // a POST that is rejected or never arrives starts no turn, and clearing
    // then would let the catch's probe mistake a previous turn still inside
    // its retain window for this submission (#1584).
    currentTurnIdByConvRef.current.delete(target);
    dropLiveTurn(target);
    // The server has accepted this submission, so there IS a turn for the
    // recovery chain to recover if the stream dies. A failure before this
    // point started nothing, and recovery must not attach to anything.
    if (accepted) {
      accepted.value = true;
      accepted.onAccepted?.();
    }

    // Thread mutable per-turn state through the shared pump. The
    // "conversation" SSE event may rename target from PENDING_CONV_KEY
    // → a real id; pumpStreamResponse mutates ctx.target in place so
    // subsequent events in the same stream land in the right slot.
    const ctx = {
      target,
      assistantId,
      thinkingStartedAt,
      hasStartedStreaming,
      isReattach: false,
      sawTerminal: false,
      evicted: false,
      gap: false,
      onCommitted: accepted?.onCommitted,
    };
    await pumpStreamResponse(response, ctx);
    target = ctx.target;
    hasStartedStreaming = ctx.hasStartedStreaming;

    if (!ctx.sawTerminal) {
      // The SSE body ended cleanly (reader hit EOF) WITHOUT a terminal
      // turn event (turn.completed / .error / .cancelled). On mobile
      // this is the phone-lock signature: iOS/Android close the TCP
      // socket on screen-lock while chat-server keeps generating, and
      // the closed socket surfaces here as a graceful end-of-stream
      // rather than a thrown error. Finalizing now would stamp a bogus
      // "No response returned." (or, downstream, "Turn failed") that the
      // user can only clear by refreshing. Throw instead so the catch in
      // submitPrompt runs the same probe-/inflight-then-reattach recovery
      // a refresh would — the turn is almost certainly still alive.
      throw new Error("__stream_closed_before_turn_end__");
    }

    patchAssistantMessage(target, assistantId, settleNarration);
    patchAssistantMessage(target, assistantId, (m) => ({
      ...m,
      // A stopped turn (turn.cancelled — an API cancel, a time or cost limit)
      // already says so in its own "Turn stopped." banner; filler text under
      // it is a second, vaguer account of the same turn that a reload, which
      // reads Postgres, would not show.
      content:
        m.content ||
        (m.reasoning || ctx.gap || m.cancelled ? "" : tr("No response returned.")),
      state: "done",
    }));
    // A replay gap (server-side sliding-window eviction on a long, chatty
    // turn) can leave the slot terminal but empty. Postgres has the answer.
    await settleStreamedSlot(target, assistantId, ctx.gap);
  };

  const regenerateLastAssistant = async (messageId?: number) => {
    await retryLastUserMessage({ messageId });
  };

  // The send gate, in one place: no turn goes out before the viewer's email
  // has loaded, and none on the selected model while it is unavailable
  // (modelError). modelError is about the SELECTED model, so a send that
  // names its own model (a retry on the advanced model) is not blocked by
  // it. submitPrompt refuses when it is closed; Edit and Retry check it
  // BEFORE they delete the turn they re-send, locally and with
  // /truncate?mode=edit_last, because a re-send it then refused would lose
  // that turn for good.
  const sendBlocked = (model?: string) => !userEmail || (modelError !== null && !model);
  // Edit re-sends on the selected model, so it is refused whenever that
  // model's send is, and while a turn runs. Exposed so the editor refuses
  // where it is asked (it keeps the edit) rather than closing on a send this
  // function then drops (F-225).
  const resendBlocked = isStreaming || sendBlocked();

  // What Edit or Retry of history[idx] removes before it re-sends that
  // prompt: `kept` is the transcript left on screen, and `truncateUrl` the
  // /truncate?mode=edit_last request that removes the same thing on the
  // server (null when nothing of it is stored). Both name the turn by a
  // stored user row (Message.dbId), never by position: the server stamps that
  // id on a prompt the moment it stores it (history.persisted, sent even by a
  // turn that then fails), and a prompt it never stored (refused before
  // acceptance, or its turn failed before it committed its input) has none,
  // so its re-send deletes nothing. Deleting "the latest user turn" by
  // position instead removed the turn BEFORE an unstored prompt for good
  // (F-110), and could reach turns this tab has not loaded.
  //
  // A message steered into a running turn is part of that turn, not one of
  // its own: live it shows above the turn's one reply, after a reload between
  // the reply's parts. Its re-send becomes a turn of its own after the turn's
  // opening prompt, so the opening prompt stays and the rest of its turn goes,
  // pre-steer tool calls included, here and on the server (&after=<opening
  // row>). That does not need the steered row's own id, which a turn stopped
  // or failed after the steer never sends.
  const resendPlan = (history: Message[], idx: number): { kept: Message[]; truncateUrl: string | null } => {
    if (history[idx].sentAs) resentSends.add(history[idx].sentAs);
    // Nothing of an unsent message is stored, and turns that ran since it
    // failed stay below the place it leaves.
    const end = unsentEnd(history, idx);
    if (end > 0) return { kept: [...history.slice(0, idx), ...history.slice(end)], truncateUrl: null };
    let cut = idx;
    let param = "row";
    const opening = history[idx].steered ? turnOpeningIndex(history, idx) : -1;
    if (opening >= 0) {
      cut = opening + 1;
      param = "after";
    }
    const named = param === "after" ? history[cut - 1] : history[idx];
    const convId = activeConversationIdRef.current;
    const rowId = named.dbId;
    const truncateUrl =
      convId && Number.isSafeInteger(rowId) && (rowId as number) > 0
        ? conversationApiUrl(convId, `/truncate?mode=edit_last&${param}=${encodeURIComponent(String(rowId))}`)
        : null;
    // Unsent messages below it are not part of its turn.
    return { kept: [...history.slice(0, cut), ...splitUnsent(history.slice(idx + 1)).unsent], truncateUrl };
  };

  // Whether re-sending history[idx] leaves every other turn alone: it was
  // never stored, or no stored turn is below it.
  const resendableFrom = (history: Message[], idx: number): boolean =>
    unsentEnd(history, idx) > 0 || !splitUnsent(history.slice(idx + 1)).rest.some((m) => m.role === "user");

  // Whether the server refused to remove a turn because the re-send it makes
  // room for would be over budget. It deleted nothing.
  const refusedByBudget = async (res: Response, key: string): Promise<boolean> => {
    if (res.ok) return false;
    const refusal = await readBudgetRefusal(res);
    if (refusal) putBudgetNotice(key, refusal);
    return refusal !== null;
  };

  const resendUserMessage = async (
    userMessageId: number,
    editedContent: string,
  ) => {
    if (resendBlocked) return;
    const trimmedContent = editedContent.trim();
    if (!trimmedContent) return;
    const targetKey = activeConversationIdRef.current ?? PENDING_CONV_KEY;
    const history = getConvMessages(targetKey);
    const idx = history.findIndex((m) => m.id === userMessageId);
    // Only the owner's own prompt is theirs to edit and re-send: fleet's
    // turns, an administrator's message and a teammate's message keep their
    // row (isResendablePrompt).
    if (idx < 0 || !isResendableAt(history, idx, userEmail)) return;
    // Only the LAST user turn: mode=edit_last deletes the conversation's last
    // user turn on the server, so editing an older one (an editor held open
    // while a newer turn ran) would drop it and everything after it here
    // while the server deleted the newer turn instead. An unsent message
    // deletes nothing.
    if (!resendableFrom(history, idx)) return;

    // Drop the edited user bubble and everything after it client-side (for a
    // steered message, from its turn's reply on: resendPlan); submitPrompt
    // will re-add the user bubble with the edited content.
    const { kept: trimmed, truncateUrl } = resendPlan(history, idx);
    setConvMessages(targetKey, trimmed);

    if (truncateUrl) {
      deps.onHistoryRemoved?.(targetKey);
      try {
        // mode=edit_last drops the edited prompt's stored turn AND its
        // assistant tail, so submitPrompt below can start fresh with the
        // edit as the current-last user message.
        const res = await fetch(truncateUrl, { method: "POST" });
        if (res.status === 401) {
          notifySessionExpired();
          setConvMessages(targetKey, history);
          return;
        }
        if (await refusedByBudget(res, targetKey)) {
          // Nothing was deleted, so the turn is still there. The edit is new
          // text: it goes to the composer.
          setConvMessages(targetKey, history);
          if (trimmedContent !== history[idx].content.trim()) restorePrompt(targetKey, trimmedContent);
          return;
        }
      } catch {
        /* non-fatal */
      } finally {
        deps.onHistoryRemoved?.(targetKey);
      }
    }

    await submitPrompt(trimmedContent);
  };

  const retryLastUserMessage = async (retryOpts?: { model?: string; messageId?: number }) => {
    // Check the send gate BEFORE deleting anything (sendBlocked). An
    // explicit model bypasses the selected model's error.
    if (isStreaming || sendBlocked(retryOpts?.model)) return;
    const targetKey = activeConversationIdRef.current ?? PENDING_CONV_KEY;
    const history = getConvMessages(targetKey);
    let lastUser: Message | undefined;
    if (retryOpts?.messageId !== undefined) {
      const at = history.findIndex((m) => m.id === retryOpts.messageId);
      // An unsent message, or the last turn: the only one the server can
      // run again without losing another.
      if (at < 0 || !resendableFrom(history, at)) return;
      lastUser = history[at];
    } else {
      lastUser = history.findLast((m) => m.role === "user");
    }
    // A turn fleet started itself, an administrator's message or a teammate's
    // message is not the owner's prompt to re-send (isResendablePrompt).
    // Refuse before anything is deleted: the re-send would post it as an
    // ordinary owner turn, without its kind or the person who sent it, and
    // run it with the owner's connections and approval mode.
    if (!lastUser) return;
    const idx = history.findIndex((m) => m.id === lastUser.id);
    // A steered message's re-send replaces the rest of the turn it was
    // steered into, so that turn must be the owner's own too (isResendableAt).
    if (!isResendableAt(history, idx, userEmail)) return;

    // Drop the user bubble and everything after it client-side —
    // submitPrompt re-adds it. Keeping the bubble AND re-submitting (the
    // old behavior) left two identical user bubbles in the UI and, since
    // the default truncate keeps the latest user row server-side too,
    // persisted the prompt twice so the model was fed it twice. Mirrors
    // resendUserMessage, which is the same flow with edited content.
    const { kept: trimmed, truncateUrl } = resendPlan(history, idx);
    setConvMessages(targetKey, trimmed);

    if (truncateUrl) {
      deps.onHistoryRemoved?.(targetKey);
      try {
        // mode=edit_last drops the retried prompt's stored turn AND its
        // assistant tail server-side, so the re-submit below starts from a
        // clean point.
        const res = await fetch(truncateUrl, { method: "POST" });
        if (res.status === 401) {
          notifySessionExpired();
          setConvMessages(targetKey, history);
          return;
        }
        if (await refusedByBudget(res, targetKey)) {
          setConvMessages(targetKey, history);
          return;
        }
      } catch {
        // Non-fatal — the turn still works, history just contains the
        // cancelled tail (the model can handle it).
      } finally {
        deps.onHistoryRemoved?.(targetKey);
      }
    }

    // A card's answer is retried as a card send: it leaves the composer's
    // text and pending attachments alone, like the original click did. The
    // card that owns it sends it itself when it is mounted, so the retry
    // holds the card (and watches its queue row) exactly like a click; a
    // card scrolled out of the virtualized transcript falls back to a plain
    // card send.
    const answer = parseSubmissionMessage(lastUser.content) ?? parseReplyMessage(lastUser.content);
    if (answer && typeof window !== "undefined") {
      // Let the transcript drop the retried bubble first, so the card holds
      // against the answer it will show without it.
      await new Promise((resolve) => window.setTimeout(resolve, 0));
      const detail: ResendDetail = {
        cardId: answer.cardId,
        actionId: answer.actionId,
        message: lastUser.content,
        model: retryOpts?.model,
      };
      window.dispatchEvent(new CustomEvent(RESEND_EVENT, { detail }));
      if (detail.handled) {
        await detail.done;
        return;
      }
    }
    if (!answer) {
      await submitPrompt(lastUser.content, { model: retryOpts?.model });
      return;
    }
    // No mounted card took it: the hold the card would set is kept for it
    // to take over when it scrolls back into view (takeRetryHold).
    let sid = "";
    await submitPrompt(lastUser.content, {
      model: retryOpts?.model,
      fromCard: true,
      onHeld: (conv, submissionId) => {
        sid = submissionId;
        noteRetryHold(answer.cardId, { conv, sid, actionId: answer.actionId, message: lastUser.content });
      },
      onUnsent: () => dropRetryHold(answer.cardId, sid),
      // Ran: the card has nothing left to take over when it scrolls back.
      onLanded: () => dropRetryHold(answer.cardId, sid),
      stillHeld: () => retryHoldPending(answer.cardId, sid),
    });
  };

  const uploadPendingAttachments = async (
    composerKey: string,
  ): Promise<UploadedAttachmentMeta[]> => {
    const files = getPendingAttachmentsForKey(composerKey);
    markConvUploading(composerKey);
    setPendingAttachmentsForKey(
      composerKey,
      files.map((a) => ({ ...a, status: "uploading" as const })),
    );
    try {
      // Files this user already uploaded come back from the server without
      // being sent again; the rest go up with progress and retries
      // (attachmentUpload.ts).
      const held = await findHeldUploads(files.map((a) => ({ file: a.file, name: a.name })));
      const toSend = files.filter((_, i) => !held[i]);
      let sent: UploadedAttachmentMeta[] = [];
      if (toSend.length > 0) {
        let shown = -1;
        sent = await uploadFiles(
          toSend.map((a) => ({ file: a.file, name: a.name })),
          (fraction) => {
            const pct = Math.min(99, Math.floor(fraction * 100));
            if (pct === shown) return;
            shown = pct;
            setPendingAttachmentsForKey(
              composerKey,
              files.map((a, i) => ({
                ...a,
                status: "uploading" as const,
                progress: held[i] ? undefined : pct,
              })),
            );
          },
        );
        if (sent.length !== toSend.length) {
          throw new Error(tr("Server accepted upload but returned no attachments."));
        }
      }
      // Back in the order the files were attached.
      let next = 0;
      return files.map((_, i) => held[i] ?? sent[next++]);
    } catch (err) {
      // Put the chips back as they were (no stale percentage) so the user
      // can send again.
      setPendingAttachmentsForKey(composerKey, files);
      throw err;
    } finally {
      markConvUploadDone(composerKey);
    }
  };

  // `fromCard`: a generative-UI card is sending its answer. Said by the
  // caller, never inferred from the text — a user may type anything.
  // A held card send (queued behind a running turn, running in a turn of its
  // own, or one whose response was lost) is followed until the server
  // settles it: the input holding its input_id is asked about
  // (submissionLanded) on the recovery backoff, and again at once whenever a
  // queue snapshot shows its row move. "yes" ends the hold (onLanded), "no"
  // releases it (onUnsent). The server keeps a settled input's record for
  // days (FLEET_INPUT_QUEUE_RETENTION_DAYS), so the question always has an
  // answer: nothing is read off the transcript. An unmount, or the card
  // letting go of the send (stillHeld false: the user pressed Unlock, or the
  // hold expired), stops it.
  type HeldCardSend = {
    convId: string;
    onUnsent: () => void;
    stillHeld?: () => boolean;
    onLanded?: () => void;
    // Called once, the first time the server says the send is still waiting
    // or running.
    onQueued?: () => void;
  };
  type HeldWatch = { w: HeldCardSend; attempt: number; seen?: string; timer?: number; queuedSeen?: boolean };
  const heldCardSendsRef = useRef(new Map<string, HeldWatch>());
  // A held send that drained into the turn now streaming here has landed
  // once that turn shows it stored its input (COMMIT_EVIDENCE), as a direct
  // send's does: the server reports the row "running" until the turn ends,
  // and the card would otherwise hold (with Unlock) for the whole turn. The
  // queue snapshot names the turn that claimed each row.
  function settleDrainedHolds(convId: string) {
    if (heldCardSendsRef.current.size === 0) return;
    const turnId = currentTurnIdByConvRef.current.get(convId);
    if (!turnId) return;
    const rows = queuedInputsRef.current.get(convId) ?? [];
    for (const [sid, entry] of heldCardSendsRef.current) {
      if (entry.w.convId !== convId) continue;
      if (!rows.some((r) => r.client_input_id === sid && r.state === "running" && r.turn_id === turnId)) continue;
      window.clearTimeout(entry.timer);
      heldCardSendsRef.current.delete(sid);
      entry.w.onLanded?.();
    }
  }
  const scheduleHeldAsk = (sid: string, entry: HeldWatch, delayMs: number) => {
    window.clearTimeout(entry.timer);
    entry.timer = window.setTimeout(() => void askHeldSend(sid, entry), delayMs);
  };
  const askHeldSend = async (sid: string, entry: HeldWatch) => {
    const ours = () => !recoveryUnmountedRef.current && heldCardSendsRef.current.get(sid) === entry;
    if (!ours()) return;
    if (entry.w.stillHeld && !entry.w.stillHeld()) {
      heldCardSendsRef.current.delete(sid);
      return;
    }
    const landed = await submissionLanded(entry.w.convId, sid);
    if (!ours()) return;
    if (landed === "yes" || landed === "no") {
      heldCardSendsRef.current.delete(sid);
      if (landed === "yes") entry.w.onLanded?.();
      else entry.w.onUnsent();
      return;
    }
    if (landed === "queued" && !entry.queuedSeen) {
      entry.queuedSeen = true;
      entry.w.onQueued?.();
    }
    entry.attempt += 1;
    scheduleHeldAsk(sid, entry, recoveryDelayFor(entry.attempt));
  };
  // now: ask at once (a resumed hold, a lost response); otherwise after the
  // first backoff step (a send the server just acknowledged as queued).
  const watchHeldSend = (sid: string, w: HeldCardSend, now = false) => {
    const prev = heldCardSendsRef.current.get(sid);
    if (prev) window.clearTimeout(prev.timer);
    const seen = queuedInputsRef.current.get(w.convId)?.find((q) => q.submission_id === sid)?.state;
    const entry: HeldWatch = { w, attempt: 0, seen };
    heldCardSendsRef.current.set(sid, entry);
    scheduleHeldAsk(sid, entry, now ? 0 : recoveryDelayFor(0));
  };

  useEffect(() => {
    for (const [sid, entry] of heldCardSendsRef.current) {
      const items = queuedInputs.get(entry.w.convId);
      if (!items) continue;
      // The row moved (claimed by a drain, or gone from the list: it ran, or
      // was removed): ask now rather than at the next backoff step.
      const state = items.find((q) => q.submission_id === sid)?.state ?? "gone";
      if (state === entry.seen) continue;
      entry.seen = state;
      entry.attempt = 0;
      scheduleHeldAsk(sid, entry, 0);
    }
  }, [queuedInputs]);

  // Holds the previous frontend stored, whose input_id is being looked up.
  const resolvingHeldSendsRef = useRef(new Set<string>());
  const resumeHeldCardSend = (
    convId: string,
    submissionId: string,
    onUnsent: () => void,
    stillHeld?: () => boolean,
    onLanded?: () => void,
    bySubmission?: boolean,
  ) => {
    const nextW: HeldCardSend = {
      convId,
      onUnsent,
      stillHeld,
      onLanded,
      onQueued: () => void followQueueDrain(convId, { unseen: true }),
    };
    // One watch per send at a time: every remount of the card (a
    // virtualized transcript) would otherwise start another. If a watch is
    // already live under this id (e.g. a card mounting to take over an
    // off-screen retry hold after takeRetryHold removed the retry entry, or a
    // virtualized remount with fresh state callbacks), transfer the watch's
    // callbacks in place instead of ignoring the caller.
    const existing = heldCardSendsRef.current.get(submissionId);
    if (existing) {
      existing.w = nextW;
      return;
    }
    if (resolvingHeldSendsRef.current.has(submissionId)) return;
    // A tab that did not send it (another tab's hold, a reload) may have no
    // stream to show its turn: while it is still waiting, the queue follower
    // shows the turn when it drains.
    const watch = (inputId: string) => watchHeldSend(inputId, nextW, true);
    if (!bySubmission) {
      watch(submissionId);
      return;
    }
    // A hold the previous frontend stored names the send by submission_id,
    // which it generated apart from the input_id: asked as an input_id it
    // would read as never received, and invite a duplicate. While the send
    // is still in the queue, its row carries both, so the watch follows the
    // input_id from there. Once the row is gone (it ran, or was removed),
    // nothing this page can read says which: the card stays held, with
    // Unlock, rather than guess.
    const resolve = async (attempt: number) => {
      const done = () => resolvingHeldSendsRef.current.delete(submissionId);
      if (recoveryUnmountedRef.current || (stillHeld && !stillHeld())) return done();
      const items = await refreshQueue(convId);
      if (recoveryUnmountedRef.current || (stillHeld && !stillHeld())) return done();
      if (items === null) {
        window.setTimeout(() => void resolve(attempt + 1), recoveryDelayFor(attempt));
        return;
      }
      done();
      const row = items.find((it) => it.submission_id === submissionId);
      if (row?.client_input_id) watch(row.client_input_id);
    };
    resolvingHeldSendsRef.current.add(submissionId);
    void resolve(0);
  };

  const submitPrompt = async (
    submittedPrompt: string,
    // onUnsent: a card send reported as held (uncertain) whose absence the
    // server later proves — the card releases its hold.
    // onHeld: the conversation and queue row a held card send is watched
    // by, so the card can store them with its hold and resume the watch
    // after a page load (resumeHeldCardSend).
    opts?: {
      fromCard?: boolean;
      onUnsent?: () => void;
      onHeld?: (convId: string, submissionId: string) => void;
      // Whether the card still holds this send: once it does not (the user
      // pressed Unlock), the server checks for it stop.
      stillHeld?: () => boolean;
      // Send on this model instead of the selected one: a switch made in the
      // same click has not re-rendered selectedModel yet.
      model?: string;
      // The send's input_id (#785). A resend of the same answer passes the
      // id its first send had, so the server answers with that send instead
      // of running it twice; absent, a new one is made.
      inputId?: string;
      // The server had settled the given input_id as never run, so the send
      // went out again under this new one (the card keeps it for a resend).
      onInputId?: (inputId: string) => void;
      // A held send the server says ran.
      onLanded?: () => void;
      // Internal: this send already replaced a settled input_id once.
      reminted?: boolean;
    },
  ): Promise<boolean> => {
    const value = submittedPrompt.trim();
    // composerKey is the slot the user was typing into (real conv id or
    // the PENDING singleton for the empty new-chat view). All the
    // composer cleanup below targets THIS key so we don't blow away an
    // unrelated chat's draft if the user has navigated since clicking
    // Submit.
    const convId = activeConversationIdRef.current;
    const composerKey = convId ?? PENDING_CONV_KEY;
    if (!value || sendBlocked(opts?.model)) return false;
    // This send's identity: its input_id (#785), the key the server dedupes
    // on, and its submission_id (#1592), which the queue row and the turn
    // started for it carry. One value for both, so every record of the send
    // names it the same way. A card's resend of the same answer reuses the
    // first send's id.
    const sendId = opts?.inputId ?? crypto.randomUUID();
    // A generative-UI card's answer is not composer text: it neither clears
    // nor restores what the user is typing, and never takes the composer's
    // pending attachments with it.
    const fromCard = opts?.fromCard === true;
    putBudgetNotice(composerKey, null);
    const clearComposer = () => {
      if (!fromCard) setPromptForKey(composerKey, "");
    };
    const restoreComposer = () => {
      if (!fromCard) setPromptForKey(composerKey, value);
    };
    // Once the server has taken the send, a card's hold names where it can
    // be asked about (its conversation and input_id), so a page reloaded at
    // any point after can ask what became of it. Not before: another tab
    // asking while the POST is still in flight would be told it was never
    // received.
    const noteHeld = (target: string) => {
      if (fromCard && !isPendingKey(target)) opts?.onHeld?.(target, sendId);
    };
    // How a card send the server holds is followed until it settles.
    const cardWatch = (target: string, extra?: Partial<HeldCardSend>): HeldCardSend | null =>
      fromCard && opts?.onUnsent
        ? { convId: target, onUnsent: opts.onUnsent, stillHeld: opts.stillHeld, onLanded: opts.onLanded, ...extra }
        : null;
    // A resend under an input_id the server had settled as never run is
    // answered with that settled input, and nothing runs: the send goes out
    // again under a new id (once), which the card keeps.
    const mayRemint = !!opts?.inputId && !opts?.reminted;
    const remint = (): Promise<boolean> => {
      // submitPrompt sends to the conversation open now. One the user left
      // while the first POST was out would take the answer to another chat
      // (with that chat's model and view): it is reported not sent instead,
      // and the card's Try again, back in its own chat, sends it again.
      if (activeConversationIdRef.current !== convId) return Promise.resolve(false);
      const fresh = crypto.randomUUID();
      opts?.onInputId?.(fresh);
      return submitPrompt(submittedPrompt, { ...opts, inputId: fresh, reminted: true });
    };
    // Busy conversation (#785): the submission QUEUES server-side instead of
    // being dropped (and instead of the old implicit cancel). The composer
    // clears; the chip strip under it tracks the queued input's lifecycle.
    if (convId && streamingConvsRef.current.has(convId)) {
      clearComposer();
      // This submission's identity (#1592), stored on the queue row: if the
      // response is lost, the queue snapshot is how we learn it was taken.
      const queueSubmissionId = sendId;
      const order = ++sendOrderRef.current;
      // What the acknowledgement says of the send (inputOutcome): a resend's
      // replay can report one that already settled.
      let queuedOutcome: ReturnType<typeof inputOutcome> = "queued";
      try {
        const res = await fetch("/api/chat", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            message: value,
            conversation_id: convId,
            input_id: queueSubmissionId,
            submission_id: queueSubmissionId,
            // Typed text steers the running turn (read at its next step, as
            // in Codex); it runs as the next turn if the turn ends first. A
            // card's answer keeps its own turn (docs/INPUT-QUEUE.md).
            mode: fromCard ? "queue" : "steer",
            ...(dashboardView ? { view: "dashboard", board: dashboardBoard ?? [] } : {}),
            ...(openItem ? { open_item: openItem } : {}),
          }),
        });
        if (res.status === 401) {
          notifySessionExpired();
          restoreComposer();
          return false;
        }
        const kind = classifyQueueSubmitResponse(res);
        const overBudget = kind === "error" ? await readBudgetRefusal(res) : null;
        if (overBudget) {
          putBudgetNotice(composerKey, overBudget);
          if (!fromCard) restorePrompt(composerKey, value);
          return false;
        }
        if (kind === "error") {
          restoreComposer(); // give the text back
          return false;
        }
        if (kind === "queued") {
          const ack = (await res.json().catch(() => null)) as { input?: { state?: unknown } } | null;
          queuedOutcome = inputOutcome(ack?.input?.state ?? "queued");
        }
        // Not for a replay of an input settled as never run (remint below):
        // other tabs would ask about that id and release the new send's hold.
        if (queuedOutcome !== "no") noteHeld(convId);
        if (kind === "stream") {
          // The turn runs under this send's id, wherever it is shown from:
          // a card's hold is settled by what the server says of it.
          const w = cardWatch(convId);
          if (w) watchHeldSend(queueSubmissionId, w);
          // Stale busy flag (#824): the turn we thought was running had
          // already finished server-side, so the server ignored mode:"queue"
          // and started a direct turn on THIS response. Nobody here is set
          // up to consume it — hand off to reattachToConv, which attaches
          // to the turn's buffer and replays from event 0 (the user.message
          // echo renders this submission's bubble, then tokens stream
          // normally). Cancelling this body is safe: the turn deliberately
          // outlives its originating request (server.go startTurn).
          void res.body?.cancel().catch(() => {});
          // Another path is on this turn already.
          const turnID = res.headers.get(turnIdHeader)?.trim() ?? "";
          if (turnID && attachedConvIdsRef.current.has(convId) && currentTurnIdByConvRef.current.get(convId) === turnID)
            return true;
          // Usually the previous turn's stream is still closing here, or a
          // chase is running, BOUND to a turn that is not this one. An attach
          // is refused then, and neither will show our turn: the queue
          // follower each starts on the way out finds nothing, because our
          // turn is running rather than queued. So the turn is recorded, and
          // shown now or when the conversation is let go. Before anything is
          // awaited: until it is, any attach may take the turn.
          recordDirectHandoff(convId, { order, id: sendId, text: value, turnID });
          // The busy flag was stale because the predecessor had already
          // finished — and if recovery still owns that predecessor's slot it
          // is mid-flight on screen, which makes it the slot an unbound
          // reattach reuses. This submission's replay would then land in the
          // previous turn's bubble. Settle it from the canonical transcript
          // first, exactly as the chain's own tick does when it finds the
          // server on a different turn, and release the chain so the attach
          // below starts a fresh slot (#1584).
          const owned = recoveryOwnedRef.current.get(convId);
          if (owned) {
            await settleStreamedSlot(
              convId,
              owned.assistantId,
              owned.gap,
              0,
              true,
            );
            // settleStreamedSlot re-arms the chain when Postgres itself was
            // unreachable: the predecessor's outcome is still UNKNOWN, so
            // releasing here would throw that chain away and let the attach
            // below reuse its slot. The chain keeps the conversation, and the
            // hand-off runs once it settles.
            //
            // Judged by the GENERATION, not by the presence of a timer: a
            // chain waiting for its next tick always has one, so testing for
            // presence returned early even when the settle had succeeded —
            // and the old timer then found the slot settled, released, and
            // never followed the turn this submission had just started.
            const after = recoveryOwnedRef.current.get(convId);
            if (after && after.gen !== owned.gen) return true;
            releaseRecovery(convId);
          }
          // A stream that never closes would never let go.
          void checkStreamLiveness(convId);
          await performDirectHandoff(convId, 0);
          return true;
        }
      } catch {
        // The response never arrived, which is not a refusal: the server may
        // have queued the input. Report it sent only if the queue holds a
        // row with this submission's id — otherwise a card would offer a
        // resend and queue a duplicate.
        const landed = await submissionLanded(convId, queueSubmissionId);
        // It ran (the response was lost after the server took it): nothing
        // to hold. Its turn ran unseen here, so the follower reloads it onto
        // the screen.
        if (landed === "yes") {
          if (fromCard) opts?.onLanded?.();
          void followQueueDrain(convId, { unseen: true });
          return true;
        }
        // Waiting, or not known yet: a card holds (with Unlock) instead of
        // offering a resend, and the server is asked until it settles; a
        // definitive "never ran" releases the hold. Typed text goes back to
        // the composer either way, so it is not lost.
        if (landed === "queued" || (landed === "unknown" && fromCard)) {
          noteHeld(convId);
          const w = cardWatch(convId);
          if (w) watchHeldSend(queueSubmissionId, w, landed === "unknown");
          // Its turn may be running already, with this tab on another stream.
          if (landed === "queued") void followQueueDrain(convId, { unseen: true });
          return true;
        }
        restoreComposer();
        return false;
      }
      // A resend's replay may say the send already settled: it ran (nothing
      // to hold), or it never ran (send it again under a new id).
      if (queuedOutcome === "yes") {
        if (fromCard) opts?.onLanded?.();
        void followQueueDrain(convId, { unseen: true });
        return true;
      }
      if (queuedOutcome === "no" && mayRemint) return remint();
      const w = cardWatch(convId);
      if (w) watchHeldSend(queueSubmissionId, w);
      // Show the chip, then follow the queue. The turn we queued behind may
      // have ended in the instant this POST was in flight — its terminal
      // frame was out, but the server had not yet unregistered it, so it
      // still answered "queued" — and its stream-end follower has already
      // looked at the queue and found nothing. The server drains the row the
      // moment that turn lets go, so without a follower here the follow-up
      // runs where this tab cannot see it and its chip reads "queued" until a
      // reload. While the turn is still streaming this is a no-op: its own
      // stream end follows the queue.
      // The ack proves there is work this tab has not shown, so a follower
      // that finds the queue already empty reloads the transcript.
      void refreshQueue(convId).then(() => followQueueDrain(convId, { unseen: true }));
      return true;
    }

    // Remember which draft / pending slot originated this submission so its
    // Auto-approve toggle stays visible and mutable while attachments upload
    // without leaking into another draft opened in the meantime.
    const originPendingKey = convId ?? draftKeyRef?.current ?? "__draft_0__";

    // Upload any pending attachments FIRST. If it fails, we bail out with
    // the text still in the composer so the user can retry without losing
    // their message. Empty list → no-op, fast path unchanged.
    const originalPendingAttachments = !fromCard
      ? getPendingAttachmentsForKey(composerKey)
      : [];
    let uploadedAttachments: UploadedAttachmentMeta[] = [];
    if (!fromCard && originalPendingAttachments.length > 0) {
      try {
        uploadedAttachments = await uploadPendingAttachments(composerKey);
      } catch (err) {
        if (err instanceof SessionExpiredError) {
          setAttachmentErrorForKey(composerKey, null);
          return false;
        }
        setAttachmentErrorForKey(
          composerKey,
          errorMessage(err, tr("Upload failed.")),
        );
        return false;
      }
    }

    if (!fromCard) {
      setPromptForKey(composerKey, "");
      setPendingAttachmentsForKey(composerKey, []);
      setAttachmentErrorForKey(composerKey, null);
      // Composer just emptied — re-arm the spreadsheet nudge for the next
      // upload (formerly handled by a pendingAttachments.length effect).
      setSpreadsheetNudgeDismissed(false);
    }

    const baseId = allocMessageIds(2);
    const assistantId = baseId + 1;

    // The receipt for the chips the user saw in the composer, so an
    // attachment doesn't silently disappear on send. It goes on
    // injectedContext, NOT into content: it is not what the user typed, and
    // putting it in the bubble is the same defect the server fix removed from
    // the stored message (docs/ATTACHMENT-SCOPING.md). It also has to match
    // where the same turn lands after a reload — the server returns the
    // block on its own field, so concatenating here made one turn render two
    // different ways depending on whether you had refreshed.
    const attachmentReceipt =
      uploadedAttachments.length > 0
        ? tr("\n\n---\n**Attached files:**\n{0}", [uploadedAttachments
            .map((a) => `- ${a.name} (${formatBytes(a.size)})`)
            .join("\n")])
        : undefined;

    // Sending is the reader saying "take me to the end", wherever they had
    // scrolled to and however long the message is. Said here, once the
    // message is about to appear: after the upload (scrolling while a large
    // file goes up must not cancel it, and a failed upload must not leave the
    // reader marked "at the end" with nothing sent), and only if they are
    // still in the chat they sent from, since it applies to whichever
    // transcript is on screen.
    if (activeConversationIdRef.current === (convId ?? null)) requestFollowBottom();
    const nextMessages: Message[] = [
      {
        id: baseId,
        createdAt: Date.now(),
        role: "user",
        content: value,
        injectedContext: attachmentReceipt,
        sentAs: sendId,
        state: "done",
      },
      { id: assistantId, role: "assistant", content: "", state: "thinking", madeHere: true },
    ];

    // Where do this turn's stream events write to? Existing chat → its
    // slot. Brand-new chat → a per-submission pending key (NOT the
    // PENDING singleton), so subsequent "+ New chat" clicks while this
    // turn is still pre-promotion can't collide with this controller.
    // The conversation event will rename the per-submission key → the
    // real conv id when it lands.
    const isUnpromoted = !convId || isPendingKey(convId);
    const initialTarget = convId ?? nextPendingKey();
    const submittedApprovalMode: ConversationApprovalMode = isUnpromoted
      ? resolveApprovalMode(
          pendingApprovalModeRef?.current.get(originPendingKey),
          pendingAutoApproveRef?.current.get(originPendingKey) === true,
        )
      : "manual";
    const submittedAutoApprove = submittedApprovalMode !== "manual";
    if (isUnpromoted && submittedAutoApprove) {
      setPendingAutoApproveForKey?.(initialTarget, true);
      setPendingApprovalModeForKey?.(initialTarget, submittedApprovalMode);
      if (originPendingKey !== initialTarget) {
        setPendingAutoApproveForKey?.(originPendingKey, false);
        setPendingApprovalModeForKey?.(originPendingKey, "manual");
      }
    }
    // This submission's identity (#1592). The server stamps it on the turn it
    // starts for us — where /inflight echoes it back — and stores it in the
    // queue row's own submission_id column if it queues us behind a turn we
    // did not know was running. Without it, a submission whose acknowledgement
    // is lost in
    // transit has no way to tell the turn started FOR IT from one that was
    // already running: the turn id is brand new either way, and the server
    // exposes a turn before committing its user message, so the transcript
    // agrees with both readings.
    const submissionId = sendId;
    submissionIdByConvRef.current.set(initialTarget, submissionId);
    setConvMessages(initialTarget, (current) => [...current, ...nextMessages]);
    setSidebarOpen(false);

    // If this is a brand-new chat and the user is still on the empty
    // view, point the active view at the per-submission slot so the
    // messages render. If they navigated away while we were uploading
    // attachments, leave them there — the chat will land in the
    // sidebar via the optimistic insert when the conv event arrives,
    // and they can click into it from there. The ref is updated
    // synchronously so the conv-event handler (which can race the
    // React commit) sees the right "current view" value.
    const activatedPendingSlot = !convId && activeConversationIdRef.current === null;
    if (activatedPendingSlot) {
      activeConversationIdRef.current = initialTarget;
      setActiveConversationId(initialTarget);
    }

    const abortController = new AbortController();
    abortControllersRef.current.set(initialTarget, abortController);
    markConvStreaming(initialTarget);

    const trimmedModel = (opts?.model ?? selectedModel).trim();
    const body: Record<string, unknown> = {
      message: value,
      persona: selectedPersona,
      model: trimmedModel,
      submission_id: submissionId,
      // The key the server dedupes on (#785): a direct turn claims it before
      // it starts, and a send the server queues instead keeps it on its row,
      // so whatever becomes of this send can be asked about by it.
      input_id: submissionId,
    };
    if (dashboardView) {
      body.view = "dashboard";
      body.board = dashboardBoard ?? [];
    }
    if (openItem) body.open_item = openItem;
    if (uploadedAttachments.length > 0) {
      body.attachments = uploadedAttachments;
    }
    if (convId && !isPendingKey(convId)) {
      body.conversation_id = convId;
      if (opts?.model === undefined) {
        const baseModel = serverModelByConvRef?.current.get(convId)?.trim();
        if (baseModel && baseModel === trimmedModel) {
          body.base_model = baseModel;
        }
      }
    } else {
      body.title = value.length > 80 ? value.slice(0, 80) + "…" : value;
      // Pre-chat tool toggles — the backend persists these onto the
      // new conversation so the first turn can actually use them.
      const enabledOptional = enabledOptionalMcpServerNames(mcpServers);
      if (enabledOptional.length > 0) {
        body.enabled_optional = enabledOptional;
      }
      // Seats picked before the first message (#988) — same full-map shape
      // the per-conversation POST sends, so the choice sticks.
      const mcpAccounts = mcpAccountOverrides(mcpServers);
      if (Object.keys(mcpAccounts).length > 0) {
        body.mcp_accounts = mcpAccounts;
      }
      if (pendingLockdown) {
        body.lockdown = true;
      }
      if (submittedAutoApprove) {
        body.auto_approve = true;
        if (submittedApprovalMode === "autonomous") {
          body.approval_mode = "autonomous";
        }
      }
    }

    // resolveTarget reverse-maps our AbortController back to whatever
    // conv-id key it lives under right now. streamTurn promotes
    // PENDING_CONV_KEY → real id mid-stream by re-keying the abort
    // controllers / attached sets / streaming set as a unit; this
    // scan is how the catch/finally below relocates "our" slot after
    // that swap. Falls back to initialTarget when no swap happened.
    const resolveTarget = (): string => {
      for (const [k, v] of abortControllersRef.current) {
        if (v === abortController) return k;
      }
      return initialTarget;
    };
    // Whether the server took this submission (see streamTurn's parameter).
    // A card's direct send has landed once its turn shows it stored the
    // answer (COMMIT_EVIDENCE). The copy the turn echoes (user.message)
    // reads exactly like the answer before it when only a password changed,
    // so the card's hold ends then rather than when the turn finishes. Not
    // when the server merely starts the turn: model resolution and sandbox
    // setup can still fail before the answer is stored.
    // A card's direct send has landed once its stream shows the turn stored
    // its input (COMMIT_EVIDENCE); a turn that ends without showing it is
    // asked about by its input_id instead.
    let committed = false;
    const accepted: AcceptRecord = {
      value: false,
      onAccepted: () => noteHeld(resolveTarget()),
      onCommitted: fromCard
        ? () => {
            committed = true;
            opts?.onLanded?.();
          }
        : undefined,
    };
    // The response was lost and the server could not be asked whether it
    // holds the submission: a card holds rather than offering a resend.
    let uncertain = false;
    // The server answered that it holds no copy of this submission.
    let absent = false;

    try {
      await streamTurn(
        assistantId,
        abortController,
        body,
        initialTarget,
        accepted,
      );
      await refreshConversations();
      void loadMemories();
    } catch (error) {
      const target = resolveTarget();
      if (error instanceof SessionExpiredError) {
        // The server rejected the POST with HTTP 401: nothing was created or
        // started. Remove the optimistic bubbles and restore the user's draft
        // and pending attachments behind the SessionExpiredModal so nothing
        // is lost and no cryptic failure bubble appears.
        setConvMessages(target, (current) =>
          current.filter((m) => m.id !== baseId && m.id !== assistantId),
        );
        if (activatedPendingSlot && activeConversationIdRef.current === initialTarget) {
          activeConversationIdRef.current = null;
          setActiveConversationId(null);
        }
        restoreComposer();
        if (!fromCard && originalPendingAttachments.length > 0) {
          setPendingAttachmentsForKey(composerKey, originalPendingAttachments);
        }
        return false;
      }
      if (error instanceof BudgetRefusedError) {
        // Refused before anything was stored: as if Send was never pressed,
        // with the reason above the composer. For a chat not created yet that
        // is the empty view, with its draft and its approval mode.
        setConvMessages(target, (current) => current.filter((m) => m.id !== baseId && m.id !== assistantId));
        if (activatedPendingSlot && activeConversationIdRef.current === initialTarget) {
          activeConversationIdRef.current = null;
          setActiveConversationId(null);
        }
        if (isUnpromoted && submittedAutoApprove && originPendingKey !== initialTarget) {
          setPendingAutoApproveForKey?.(originPendingKey, true);
          setPendingApprovalModeForKey?.(originPendingKey, submittedApprovalMode);
        }
        if (!fromCard) {
          restorePrompt(composerKey, value);
          if (originalPendingAttachments.length > 0) {
            setPendingAttachmentsForKey(composerKey, originalPendingAttachments);
          }
        }
        putBudgetNotice(composerKey, error.refusal);
        return false;
      }
      if (!accepted.value) {
        // The server never took this submission: say so on its bubble, so a
        // generative-UI card does not count it as an answer (#1700). The
        // recovery below may still find a turn the server started for it —
        // the card then sees that turn's tool calls and keeps the answer.
        setConvMessages(target, (current) =>
          current.map((m) => (m.id === baseId && m.role === "user" ? { ...m, notSent: true } : m)),
        );
      }
      if (supersededStreamsRef.current.has(abortController)) {
        // We aborted this POST ourselves because its socket was dead and a
        // replacement stream has taken over the conversation
        // (checkStreamLiveness). This is NOT a user Stop and NOT a failure:
        // the turn is still running and someone else is reading it now.
        // Leave the slot, the attach handle and the streaming flag alone —
        // the `finally` below makes the same check.
        return true;
      }
      if (abortController.signal.aborted) {
        // User clicked Stop. Mark the turn cancelled — the server's
        // turn.cancelled event may or may not reach us before the socket
        // closes, so we set the flag defensively on the client side too.
        // A reply that had already ended was not what Stop stopped.
        patchAssistantMessage(target, assistantId, (m) =>
          m.state === "done" ? m : { ...m, state: "done", cancelled: true },
        );
      } else {
        // Probe /inflight before declaring the turn failed. When a
        // phone backgrounds mid-stream, iOS/Android often sever the
        // TCP socket while chat-server keeps generating — flashing
        // "Turn failed" there is wrong and leaves the user unable to
        // resubmit (reattach from visibilitychange may have already
        // run with the slot still in attachedConvIdsRef, and no second
        // visibility event fires once the user is back on screen).
        //
        // Two recoverable cases — both hand off to reattachToConv,
        // which knows how to drain a finished-but-retained buffer the
        // same way it handles a still-running one:
        //   - inflight=true: live turn, attach for tokens.
        //   - inflight=false + turn_id present: turn finished while
        //     we were locked, but the buffer's still in the retain
        //     window. The replay carries turn.finished + any events
        //     the dead SSE missed; the slot lands at state="done"
        //     instead of "failed".
        const probe = await probeInflightTurn(target);
        // Whether the turn it names was started for another send than ours. The
        // server names the send of every turn it starts for one: a running turn
        // that names none is a patrol's, or fleet's own.
        const anothers =
          answersOurSubmission(probe, submissionId) === false ||
          (probe.kind === "answer" && probe.inflight && !probe.submissionID && !accepted.value);
        if (probe.kind === "unreachable") {
          // The socket died AND the server cannot be reached right now — the
          // phone-unlock signature: the OS severed the stream while the radio
          // was off, and the page woke before the network was back. "Could
          // not ask" is not "the server said no": the turn is very likely
          // still running (reproduced on fleetdev — /inflight answered
          // inflight=true the moment the network returned, while the bubble
          // already read "Turn failed"). Leave the slot mid-flight, which is
          // what keeps the online / visibilitychange / focus handlers and the
          // watchdog treating it as recoverable; release the attach handle so
          // a reattach can claim it; and re-probe on a short backoff so a
          // radio that comes back without any of those events still heals.
          // Only a definitive server answer may stamp `failed` (#1583).
          patchAssistantMessage(target, assistantId, (m) =>
            m.state === "done" ? m : { ...m, state: "streaming" },
          );
          attachedConvIdsRef.current.delete(target);
          scheduleRecoveryRetry(target, assistantId, false);
        } else if (anothers) {
          // The server is running a turn it started for a DIFFERENT
          // submission (#1592). We believed this conversation was idle, so we
          // posted directly; the server knew better and queued our input
          // behind the turn it names — and that response never reached us.
          // Attaching here would render a running turn's answer under a
          // prompt it never saw, while the user's actual question waits in
          // the queue. The submission id is the only evidence that separates
          // the two, and it says this turn is not ours. Same posture as an
          // unreachable server (#1584): leave the slot mid-flight, release
          // the attach handle, and re-probe — when our input drains into its
          // own turn, /inflight names US and the chain attaches to it.
          patchAssistantMessage(target, assistantId, (m) =>
            m.state === "done" ? m : { ...m, state: "streaming" },
          );
          attachedConvIdsRef.current.delete(target);
          scheduleRecoveryRetry(target, assistantId, false);
          // The input is queued server-side; show its chip while it waits.
          const landed = await submissionLanded(target, submissionId);
          // A live turn for another submission proves only that the turn is
          // not ours — another tab may have started it while our POST never
          // arrived. Only a queue row carrying our submission id, or a
          // persisted copy of it (submissionLanded), proves the server holds
          // this input. Then it is accepted, as on the direct
          // path's queued ack: undo the notSent mark so a generative-UI card
          // holds instead of offering a resend that would queue a duplicate.
          if (landed === "unknown" && !accepted.value) uncertain = true;
          if (landed === "no") absent = true;
          if (!accepted.value && landed === "queued" && fromCard && opts?.onUnsent) {
            // A card answer still waiting in the queue is handled exactly as
            // the queued ack would have been: the card reads its answer off
            // the transcript, so the optimistic pair goes (the answer is not
            // in until it runs), recovery stands down, and the card holds,
            // watched (below), until it runs or leaves the queue. The queue
            // follower shows its turn when it drains.
            releaseRecovery(target);
            setConvMessages(target, (current) => current.filter((m) => m.id !== baseId && m.id !== assistantId));
            accepted.value = true;
            accepted.queued = true;
            accepted.onAccepted?.();
          } else if (!accepted.value && (landed === "yes" || landed === "queued")) {
            accepted.value = true;
            setConvMessages(target, (current) =>
              current.map((m) => (m.id === baseId && m.notSent ? { ...m, notSent: false } : m)),
            );
          }
        } else if (probe.inflight || (accepted.value && probe.turnID)) {
          if (!accepted.value && answersOurSubmission(probe, submissionId) === true) {
            // The POST's response was lost, but /inflight names this
            // submission: the server took it. Undo the notSent mark above so
            // a generative-UI card counts the answer (and is told it was sent).
            accepted.value = true;
            setConvMessages(target, (current) =>
              current.map((m) => (m.id === baseId && m.notSent ? { ...m, notSent: false } : m)),
            );
          }
          patchAssistantMessage(target, assistantId, (m) => ({
            ...m,
            state: "streaming",
          }));
          // A LIVE turn (inflight) is trusted whatever happened to our POST:
          // the server can register and start a turn whose response headers
          // never reach us, and refusing to reattach there would fail a turn
          // that is running. A merely RETAINED turn (inflight=false with an
          // id) is trusted only when we know the server took this submission,
          // or an earlier turn still inside its retain window would be
          // mistaken for it (#1584).
          // Release the attach handle so reattachToConv can re-claim
          // it; the finally below will only reset state we still own.
          // Bound to the turn the probe named: a message sent meanwhile can
          // have a turn of its own, which is not to be written into this reply.
          attachedConvIdsRef.current.delete(target);
          await reattachToConv(target, probe.turnID || undefined);
          if (
            slotNeedsSettling(target, assistantId, false) &&
            !attachedConvIdsRef.current.has(target)
          ) {
            // The probe said the turn was LIVE (or retained) and the reattach
            // did not take it — its own probe or stream request lost the same
            // flap, or another recovery path is already inside it. That is not
            // evidence the turn is gone, so it must not become a verdict:
            // settling here on a reachable-but-unanswered transcript would
            // stamp a running turn failed. Hand it to the chain, which
            // re-probes and only settles on a definitive answer.
            scheduleRecoveryRetry(target, assistantId, false);
          }
          // Defensive reconcile against the probe/reattach race: if the turn
          // completed between our /inflight probe and reattach's own probe,
          // reattach short-circuits without attaching and the slot is left
          // mid-flight. Postgres has the canonical shape — pull it (and, if
          // it doesn't, leave an honest retryable marker instead of a blank
          // bubble that reads as "the assistant said nothing"). The chain's
          // ownership guard makes this a no-op when the branch above armed it.
          await settleStreamedSlot(target, assistantId, false);
        } else {
          // Guard against the two-recovery-path race. When a phone
          // unlocks, the visibilitychange/focus reattach and this catch
          // can both move to settle the same slot. The reattach resumes
          // the turn and renders the full answer (state="done"), but our
          // /inflight probe only lands in this failed branch once the
          // turn has finished AND its retain buffer has been evicted —
          // by which point the slot is already a successful `done`.
          // Stamping `failed` here is the bug behind a fully-rendered
          // answer that flips to "Turn failed" a beat later. If another
          // path already finalized the turn successfully, leave it.
          const resolved = messagesByConvRef.current
            .get(target)
            ?.find((m) => m.id === assistantId);
          if (resolved && resolved.state === "done" && !resolved.failed) {
            // Already settled successfully by another path — leave it.
          } else {
            // The server says nothing is in flight and no retained buffer. For
            // a LONG job that finished while the phone was locked, the turn has
            // already been persisted to Postgres and its retain buffer
            // (server.go:bufferRetainTTL) has since expired — so /inflight
            // legitimately reports nothing even though the full answer exists
            // in the DB. That's the "looks failed until I refresh" report: a
            // manual refresh recovers it because it reads Postgres. Do the
            // same here BEFORE declaring failure — only stamp "failed" when
            // the DB confirms there's no completed answer for THIS turn.
            const persisted = await reconcileFromPersisted(target);
            if (persisted === "unreachable") {
              // Same rule as above: no verdict without an answer.
              patchAssistantMessage(target, assistantId, (m) =>
                m.state === "done" ? m : { ...m, state: "streaming" },
              );
              attachedConvIdsRef.current.delete(target);
              scheduleRecoveryRetry(target, assistantId, false);
            } else if (persisted === "absent") {
              // Postgres holding no answer is not a cause, only an absence —
              // so ask the server what became of THIS turn before stamping a
              // verdict on it (#1593). Without this the branch below wrote its
              // own guess and the `finally` then saw a terminal slot and
              // skipped settleStreamedSlot, which is where the question used
              // to be asked: a pre-answer turn.model_required that outlived
              // the retain TTL settled as "the connection dropped", with no
              // model picker offered and nothing naming the real cause.
              const consulted = await consultTurnOutcome(target, assistantId);
              if (consulted === "wait") {
                // The server could not be asked, or says the turn is still
                // running. Same rule as an unreachable Postgres above: no
                // verdict without an answer.
                patchAssistantMessage(target, assistantId, (m) =>
                  m.state === "done" ? m : { ...m, state: "streaming" },
                );
                attachedConvIdsRef.current.delete(target);
                scheduleRecoveryRetry(target, assistantId, false);
              } else if (consulted === "silent") {
                // Nothing to ask about. Fall back to this stream's own error,
                // which is more specific than anything the server would add.
                //
                // The premature-EOF sentinel is an internal signal, never a
                // user-facing string — only reachable when the turn is
                // genuinely gone (not inflight, no buffer, nothing completed
                // in the DB).
                const rawMsg =
                  errorMessage(error, tr("Something went wrong."));
                const msg =
                  rawMsg === "__stream_closed_before_turn_end__"
                    ? tr("The connection dropped before the response finished.")
                    : rawMsg;
                // Re-check inside the patch: never downgrade a slot that
                // reached a successful terminal state between our read and
                // this write (the reattach pump runs concurrently).
                patchAssistantMessage(target, assistantId, (m) =>
                  m.state === "done" && !m.failed
                    ? m
                    : {
                        ...m,
                        content: m.content || msg,
                        state: "done",
                        failed: true,
                      },
                );
              }
              // "settled": the server named the cause and consultTurnOutcome
              // has already stamped it.
            }
          }
        }
      }
      // A card's lost POST that nothing above settled: the probe can only
      // say what the conversation is doing (a turn that already finished, or
      // another sender's turn such as a patrol's, which names no submission),
      // not what became of this send. The server can, by its input_id.
      if (fromCard && opts?.onUnsent && !accepted.value && !absent && !uncertain && !abortController.signal.aborted) {
        const landed = await submissionLanded(target, submissionId);
        if (landed === "yes") {
          accepted.value = true;
          setConvMessages(target, (current) =>
            current.map((m) => (m.id === baseId && m.notSent ? { ...m, notSent: false } : m)),
          );
        } else if (landed === "queued") {
          // Waiting behind that turn: handled as the queued ack would have
          // been (the card must not read an answer that has not run).
          releaseRecovery(target);
          setConvMessages(target, (current) => current.filter((m) => m.id !== baseId && m.id !== assistantId));
          accepted.value = true;
          accepted.queued = true;
          accepted.onAccepted?.();
        } else if (landed === "unknown") {
          uncertain = true;
        } else {
          absent = true;
        }
      }
      await refreshConversations();
    } finally {
      const finalTarget = resolveTarget();
      const holder = abortControllersRef.current.get(finalTarget);
      if (holder === abortController) {
        abortControllersRef.current.delete(finalTarget);
      }
      // Superseded: a replacement stream owns this conversation's handles and
      // its assistant slot. Releasing them here would idle a composer for a
      // turn that is still generating and detach the socket that just took
      // over. Everything else below is this stream's own cleanup.
      if (!supersededStreamsRef.current.has(abortController)) {
        // A send the server queued (streamTurn's "queued" branch) let go of
        // the conversation there and then: it detached and dropped its
        // optimistic pair, and never had a turn to settle. Anything attached
        // since is another path's stream (a focus, visibility or online
        // reattach, the patrol poller) reading the turn that is running, and
        // it owns the attach handle and the busy flag: releasing them here
        // would drop that stream from the liveness checks and free the
        // composer mid-turn.
        //
        // The same goes for a stream another path attached while the catch
        // above was still asking: it registered its own controller.
        const letGo = accepted.queued === true || (holder !== undefined && holder !== abortController);
        if (!letGo) {
          attachedConvIdsRef.current.delete(finalTarget);
          // Last resort: if every path above missed this slot it is still
          // mid-flight, and the indicator would hang until the user refreshed.
          // Settle it — but settle it the same way the rest of the loop does,
          // by asking Postgres first. The old version stamped a bare
          // `state: "done"` here, which turned an unknown outcome into a
          // *silent empty success*: the transcript claimed the assistant
          // finished without a written reply while the DB held the full answer.
          // Any already-terminal slot (done/failed/cancelled) is left alone.
          await settleStreamedSlot(finalTarget, assistantId, false);
        }
        // Free the composer only when the outcome is actually known. While
        // recovery owns an unknown outcome the turn may still be running on
        // the server, so the conversation stays BUSY: Stop remains offered, a
        // follow-up queues instead of racing, and nothing treats the slot as
        // finished. The chain idles it when it settles.
        if (
          !recoveryOwns(finalTarget) &&
          !chasingSuccessor(finalTarget) &&
          !pendingDirectHandoffRef.current.has(finalTarget) &&
          !attachedConvIdsRef.current.has(finalTarget)
        ) {
          markConvIdle(finalTarget);
        }
        // Same hand-off as the reattach path: a follow-up the user queued
        // while this turn ran drains as its own turn, and this is the only
        // moment we learn about it. A direct send the server queued instead
        // (streamTurn's "queued" branch) is work this tab has not shown, as
        // in the busy path: an empty first snapshot then means it already
        // ran, so the follower reloads the transcript.
        if (!isSessionExpired()) {
          void followQueueDrain(finalTarget, accepted.queued ? { unseen: true } : undefined);
        }
      }
    }
    // True only when the server accepted the POST (streamTurn flips
    // `accepted` on the response headers). A request refused before that — a
    // 429, a 5xx, a network failure — reports false, so callers that are not
    // the composer (a generative-UI card) never treat it as sent. A turn that
    // was accepted and then failed still counts as sent: its failure is shown
    // on the turn, with Retry.
    //
    // A card send whose outcome recovery still owns (the response was lost
    // and the server could not yet be asked, or is still being asked) is
    // uncertain too, unless the server definitively said it holds nothing:
    // the card holds instead of inviting a retry that could duplicate it.
    if (!accepted.value && !absent && recoveryOwns(resolveTarget())) uncertain = true;
    if (
      submittedAutoApprove &&
      !accepted.value &&
      !uncertain &&
      resolveTarget() === initialTarget &&
      activeConversationIdRef.current === null &&
      draftKeyRef?.current === originPendingKey
    ) {
      setPendingAutoApproveForKey?.(originPendingKey, true);
      setPendingApprovalModeForKey?.(originPendingKey, submittedApprovalMode);
    }
    if (accepted.queued && fromCard) {
      // A direct send the server queued instead (it knew a turn was running),
      // or answered with a replay of the send this id names.
      if (accepted.ack === "no" && mayRemint) return remint();
      if (accepted.ack === "yes") opts?.onLanded?.();
      else {
        const w = cardWatch(resolveTarget());
        if (w) watchHeldSend(submissionId, w);
      }
    } else if (accepted.value && fromCard && !committed) {
      // Its turn ended without showing that it stored the input (it failed
      // first, or its stream was lost and recovery found it): the server
      // says whether it ran.
      noteHeld(resolveTarget());
      const target = resolveTarget();
      const w = cardWatch(target);
      if (w)
        watchHeldSend(
          submissionId,
          {
            ...w,
            // Never ran: its optimistic row reads as refused, or the card
            // would read it as the answer it holds.
            onUnsent: () => {
              setConvMessages(target, (current) =>
                current.map((m) => (m.id === baseId && m.role === "user" ? { ...m, notSent: true } : m)),
              );
              w.onUnsent();
            },
          },
          true,
        );
    }
    const held = !accepted.value && uncertain && fromCard;
    const heldWatch = held ? cardWatch(resolveTarget()) : null;
    if (heldWatch) {
      noteHeld(resolveTarget());
      // The card now holds. Once recovery lets go of the conversation, the
      // server is asked about the send until it settles.
      void (async () => {
        await recoveryReleased(resolveTarget());
        if (recoveryUnmountedRef.current) return;
        const target = resolveTarget();
        watchHeldSend(
          submissionId,
          {
            ...heldWatch,
            convId: target,
            // Never ran: the optimistic row reads as refused.
            onUnsent: () => {
              setConvMessages(target, (current) =>
                current.map((m) => (m.id === baseId && m.role === "user" ? { ...m, notSent: true } : m)),
              );
              heldWatch.onUnsent();
            },
            // Still waiting in the queue: as on the queued ack, the optimistic
            // pair goes (the card must not read an answer that has not run),
            // and the queue follower shows its turn when it drains.
            onQueued: () => {
              setConvMessages(target, (current) => current.filter((m) => m.id !== baseId && m.id !== assistantId));
              void followQueueDrain(target, { unseen: true });
            },
            // Ran: the optimistic row stops reading as refused.
            onLanded: () => {
              setConvMessages(target, (current) =>
                current.map((m) => (m.id === baseId && m.notSent ? { ...m, notSent: false } : m)),
              );
              heldWatch.onLanded?.();
            },
          },
          true,
        );
      })();
    }
    return accepted.value || held;
  };

  return {
    reattachToConv,
    followOpenReply,
    // True while the recovery chain owns this conversation's unsettled slot.
    // The tab-return refresh in chat-experience consults it: reloading the
    // conversation there would replace the live prompt and assistant slot
    // with an incomplete Postgres transcript, and the chain would then find
    // its slot gone.
    isRecoveringConv: (convId: string) =>
      recoveryOwnedRef.current.has(convId) ||
      recoveryChaseRef.current.has(convId) ||
      pendingDirectHandoffRef.current.has(convId),
    // The token a long-running load compares against to notice that recovery
    // took the conversation while it was in flight. 0 = nobody owns it. It is
    // the chain's monotonic generation, so a chain that was released and
    // re-armed reads as different rather than identical.
    recoveryToken: (convId: string) =>
      recoveryEpochRef.current.get(convId) ?? 0,
    nudgeRecovery,
    cancelRecovery,
    checkStreamLiveness,
    sweepStreamLiveness,
    submitPrompt,
    resumeHeldCardSend,
    regenerateLastAssistant,
    resendBlocked,
    resendUserMessage,
    retryLastUserMessage,
    queuedInputs,
    followQueueDrain,
    followApprovalResume,
    refreshQueue,
    removeQueuedInput,
    sendNowQueuedInput,
    budgetNotices,
    dismissBudgetNotice: (key: string) => putBudgetNotice(key, null),
    liveTurns,
    finishTurn,
  };
}
