import { localizeError } from "@/app/lib/i18n/errors";
import { rich } from "@/app/lib/i18n/rich";
import { formatNumber, getLanguage, tCount } from "@/app/lib/i18n";
import { t as tr } from "@/app/lib/i18n";
// ChatTranscript — the scrollable conversation transcript extracted from
// ChatExperience (issue #169 decomposition, slice 8). This is a *presentational*
// component: it owns no turn/send/SSE state machine of its own. Every value,
// setter, ref, and callback it needs is threaded in as a prop from
// ChatExperience, which keeps owning the per-conversation message state, the
// streaming turn loop, and all data loading. The JSX below is the former inline
// `<section ref={conversationRef}>` block, moved verbatim so the live specs
// (message rendering, thinking indicator, approval/memory cards, edit/resend,
// retry/regenerate, compaction expander) keep driving identical DOM.
//
// The three message-render helpers below — UserBubble, ReasoningBlock, and
// SummarizeProgressCard — were module-level functions in chat-experience whose
// only callers are this transcript JSX, so they move here verbatim (the
// originals are removed from chat-experience to keep one definition each).
import { Children, Fragment, lazy, memo, Suspense, useCallback, useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { Dispatch, ReactNode, RefObject, SetStateAction } from "react";
import { useFocusBackAfterEdit } from "@/app/shared/ui/focusAfterEdit";
import { useVirtualizer } from "@tanstack/react-virtual";
import { LoadingLogo } from "./LoadingLogo";
import { EmptyStatePrompts, ProtocolPillForm } from "./EmptyStatePrompts";
import { getPill, type ProtocolPill } from "./protocolPills";
import { Icon } from "./Icon";
import { createPortal } from "react-dom";
import { useNarrowScreen } from "./useNarrowScreen";
import { PythonOutput, ToolChip, isNotRun, isStagedForApproval, stagedApprovalIds, taskTrackerDisplayForMessage } from "./ToolChips";
import { CopyButton, OtherUserTurnDetailsPill, SummaryBanner, TurnSummaryChip } from "./ChatChips";
import { handleCleanCopy, serializeElementForClipboard } from "@/app/shared/lib/cleanCopy";
import {
  ApprovalCard,
  askAgainPrompt,
} from "./ApprovalCards";
import {
  MemoryDestinationPicker,
  useMemoryDestination,
  type MemoryDestination,
  type MemoryProject,
} from "@/app/shared/memories/MemoryDestination";
import { AutoSavedMemoryChip } from "./AutoSavedMemoryChip";
import { ConnectorReauthCard } from "./ConnectorReauthCard";
import { DecidedViaNote } from "./DecidedViaNote";
import { MessageFigures } from "./MessageFigures";
import { MemoryProposalGroup } from "./MemoryProposalGroup";
import { ConnectorNamesContext } from "./approvalToolLabel";
import { ApprovalGroupCard } from "./ApprovalGroupCard";
import { retryFailedPrompt } from "./ApprovalResultCard";
import { approvalRenderItems } from "./approvalGroups";
import { dismissConnectorReauth, patchApproval, patchAutoSavedMemory, patchMemoryProposal } from "./transcriptCards";
import { MessageMinimap, MINIMAP_MAX, type MinimapEntry } from "./MessageMinimap";
// The assistant markdown pipeline (react-markdown + micromark, ~43 KiB
// transfer) is lazy-loaded: nothing renders it until a transcript message is
// on screen, so the first-load critical path (hydrate + boot fetch + paint
// the empty state or transcript shell) doesn't pay its download/parse cost.
// While the chunk loads, messages show their raw text with preserved
// whitespace — same box, same type metrics — then upgrade in place.
const AssistantMarkdown = lazy(() => import("./AssistantContent"));

const MessageMarkdown = memo(function MessageMarkdown({
  content,
  isStreaming,
  conversationId,
}: {
  content: string;
  isStreaming?: boolean;
  conversationId?: string | null;
}) {
  if (!content.trim()) return null;
  return (
    <Suspense fallback={<div dir="auto" className="whitespace-pre-wrap">{content}</div>}>
      <AssistantMarkdown
        content={content}
        isStreaming={isStreaming}
        conversationId={conversationId}
      />
    </Suspense>
  );
});
import {
  APPROVAL_RESUME_KIND,
  CHAT_PATROL_KIND,
  ADMIN_MESSAGE_KIND,
  approvalMayHaveChangedSchedules,
  recentSteps,
  toolActivityLabel,
  isResendableAt,
  shortModelName,
  truncateUserPreview,
  USER_BUBBLE_COLLAPSE_CHARS,
  USER_BUBBLE_PREVIEW_CHARS,
  type Approval,
  type Message,
} from "./history";
export {
  truncateUserPreview,
  USER_BUBBLE_COLLAPSE_CHARS,
  USER_BUBBLE_PREVIEW_CHARS,
};
import { currentAdvancedModel } from "@/app/lib/modelAliases";
import { advancedRetryAllowed, anySwitchSuggestionPending, useQueuedSwitchRetry } from "./useQueuedSwitchRetry";
import { AdminMessageNotice, AutoContinueNotice, FleetNotices, PatrolTurnNotice } from "./FleetNotices";
import { InjectedContextNote } from "./InjectedContextNote";
import { MessageTime } from "./MessageTime";
import {
  buildTranscriptRows,
  canRetryTurn,
  hasHiddenOtherUserTurnDetails,
  showsEmptyReplyNotice,
  turnSendersByMessageId,
  type TranscriptRow,
} from "./transcriptRows";
import { unsentPrompts } from "./tabOnly";
import { useStickToBottom, requestHoldPosition } from "./stickToBottom";
import { assistantDisplayContent } from "./turnNarration";
import { ReplyBubble, SubmissionBubble } from "./genui/SubmissionBubble";
import type { AutoSubmitPauseResult, UIAutoSubmitState } from "./genui/model";
import { answerOf, cardSpecOf, deriveGenUiState, GenUiContext, isRenderableCardCall } from "./genui/transcript";
import { DashboardTranscriptContext } from "./dashboard/context";
import { SidePanelContext } from "./sidepanel/context";
import type { TranscriptModelCatalog } from "./useChatModelCatalog";
// Generative-UI cards (show_ui) carry their own renderer and the markdown
// pipeline; lazy-loaded like AssistantMarkdown so chats without a card never
// pay for it.
const GenerativeCard = lazy(() => import("./genui/GenerativeCard"));

export type ChatTranscriptProps = {
  // Scroll container + bottom sentinel refs (owned by ChatExperience)
  conversationRef: RefObject<HTMLElement | null>;
  streamEndRef: RefObject<HTMLDivElement | null>;
  promptRef: RefObject<HTMLTextAreaElement | null>;

  // Load / empty / lockdown gating
  isLoadingHistory: boolean;
  isLockdown: boolean;
  // The lockdown allow-list (empty outside lockdown). Retry with the advanced
  // model is offered in a lockdown chat only when the list names that model.
  lockdownAllowedModels?: readonly string[];
  // FLEET_LOCKDOWN_ONLY: the server treats every chat as lockdown, including
  // ones created before it was turned on, whose own flag is still false.
  lockdownOnly?: boolean;
  // The Patrol bar's "Review": bring a waiting approval card into view, by
  // the same row-level jump the dashboard's approvals light uses (the card's
  // message may not be mounted). The dashboard's own request wins in that view.
  approvalJumpRequest?: { messageId: number; approvalId: string; nonce: number } | null;
  messages: Message[];

  // Empty-state protocol pills
  pills: ProtocolPill[];
  activePillId: string | null;
  setActivePillId: Dispatch<SetStateAction<string | null>>;
  submitPrompt: (
    submittedPrompt: string,
    opts?: {
      fromCard?: boolean;
      onUnsent?: () => void;
      onHeld?: (convId: string, submissionId: string) => void;
      stillHeld?: () => boolean;
      model?: string;
      inputId?: string;
      onInputId?: (inputId: string) => void;
      onLanded?: () => void;
    },
  ) => void | Promise<void | boolean>;
  /** Resumes the watch on a card answer held across a page load. */
  resumeHeldCardSend?: (
    convId: string,
    submissionId: string,
    onUnsent: () => void,
    stillHeld?: () => boolean,
    onLanded?: () => void,
    // The hold was stored by an earlier frontend, which named the send by
    // its submission_id (generated apart from its input_id).
    bySubmission?: boolean,
  ) => void;
  setPrompt: Dispatch<SetStateAction<string>>;

  // Compaction / summarize
  isSummarizing: boolean;
  summarizeStartedAt: number | null;
  summarizeStream: string;
  summarizeError: string | null;
  summaryIndex: number;
  summaryExpanded: boolean;
  setSummaryExpanded: Dispatch<SetStateAction<boolean>>;
  setConfirmSummarize: Dispatch<SetStateAction<boolean>>;

  // Per-message render context
  showStats: boolean;
  // "Answer now" was pressed on the running turn.
  finishingTurn?: boolean;
  crossfadingMessageIds: number[];
  currentConvKey: string;
  realConvId: (key: string | null) => string | null;
  isStreaming: boolean;
  lastUserMessageId: number | null;
  lastAssistantMessageId: number | null;
  // Keyboard `e` shortcut (#306): a bumped nonce paired with the target message
  // id, asking that message to enter its inline editor. UserBubble owns the edit
  // state, so the request arrives as a signal it watches. Pairing with the id
  // (not a bare counter) means only the explicitly-requested message opens.
  // null = no request yet.
  editLastUserSignal: { id: number; nonce: number } | null;
  selectedModel: string;
  isConversationOwner?: boolean;
  viewerEmail?: string;

  // Turn / message actions
  // Updates one conversation's messages. A card's answer is written by the
  // card's id, wherever the card is when the answer lands: a mid-turn reload's
  // replay moves a card to the turn's reply, and an answer patched onto the
  // message it was rendered on would be lost (patchApproval).
  patchConvMessages: (convId: string, updater: (messages: Message[]) => Message[]) => void;
  resendUserMessage: (userMessageId: number, editedContent: string) => void | Promise<void>;
  // resendUserMessage would refuse now (useTurnStream's resendBlocked): the
  // inline editor stays open with the edit behind a disabled Resend.
  resendBlocked: boolean;
  retryLastUserMessage: (opts?: { model?: string; messageId?: number }) => void | Promise<void>;
  // An approval card of a critical_tool_resume tool resolved: fleet starts a
  // turn on its own (docs/RESUME-AFTER-APPROVAL.md). executing = the call is
  // still running, so that turn starts only when its result lands.
  followApprovalResume?: (convId: string, executing: boolean) => void;
  // An approved chat_patrol card ran its action on the server outside any
  // turn (approvalMayHaveChangedSchedules): re-read the chat's schedules so
  // the Patrol bar and the composer's clock show it.
  onSchedulesChanged?: (convId: string) => void;
  regenerateLastAssistant: (messageId?: number) => void | Promise<void>;
  // "Save as workflow" under a finished reply — writes the whole chat up as a
  // reusable template (see chat-experience.savePromptFromMessage).
  savePromptFromMessage: () => void;
  // Fork the conversation at a persisted message into a new thread (#454).
  branchFromMessage: (message: Message) => void | Promise<void>;
  loadMemories: () => void | Promise<void>;
  // The project this chat belongs to, when it is in one — the destination
  // choice ("My memory" / "Team learnings") on the memory approval card and
  // on the Save action under a reply (Item D1). null = not in a project, so
  // there is no second destination and no picker.
  memoryProject?: MemoryProject | null;
  // Where a shared chat in no project can save a team learning instead.
  memoryTeamProjects?: MemoryProject[];
  // The user has a team, so their memories can be used in its chats.
  inTeam?: boolean;
  /** A memory suggested in this chat starts allowed in team chats. */
  memoryTeamChatsByDefault?: boolean;

  // Model picker / model-required affordance
  setSelectedModel: Dispatch<SetStateAction<string>>;
  modelCatalog: TranscriptModelCatalog;
  onMcpServersUpdated?: (enabledOptional: string[]) => void;
  uiAutoSubmits?: ReadonlyMap<string, UIAutoSubmitState>;
  onPauseAutoSubmit?: (cardId: string) => void | Promise<void | AutoSubmitPauseResult>;
  onAutoSubmitDue?: (cardId: string) => void;

  // The windowed load (docs/CHAT-HISTORY-WINDOW.md). `messages` may be only
  // the newest part of the conversation:
  //  - cardMessages is what card state is derived from: `messages` preceded
  //    by the cards older than them (the same array when all is loaded);
  //  - earlierMessages says whether older turns exist and how the request for
  //    them stands; onLoadEarlier asks for the next page.
  cardMessages?: Message[];
  earlierMessages?: "none" | "available" | "loading" | "failed";
  onLoadEarlier?: () => void;
};

// The transcript is virtualized (@tanstack/react-virtual): only the rows near
// the viewport are mounted, so a long conversation no longer pays to render
// react-markdown + the syntax highlighter for every message on every keystroke
// or scroll. To feed a flat, stable-indexed list to the virtualizer, the former
// inline `messages.map` — with its compaction-boundary early-returns and the
// leading summarize card/error — is flattened into an explicit row model, built
// by buildTranscriptRows (transcriptRows.ts) so it is unit-testable without a
// layout engine.

// VirtualTranscriptRow is the absolutely-positioned wrapper the virtualizer
// places each visible row into. It also owns the entrance-animation gate:
// because virtualization mounts/unmounts rows as they scroll past the viewport,
// applying the `message-enter-*` class unconditionally would replay the 200ms
// slide every time a row re-entered view. Instead a row plays its entrance only
// the first time its message id is ever shown (tracked in the shared `seenIds`
// set, marked after render by ChatTranscript). The decision is captured in lazy
// state so it stays stable across the streaming re-renders of a live turn —
// mirroring the pre-virtualization behavior where the class lived on one
// persistent DOM node and fired once on mount.
function VirtualTranscriptRow({
  index,
  start,
  measureElement,
  animationId,
  animationClass,
  seenIds,
  children,
}: {
  index: number;
  start: number;
  measureElement: (node: HTMLDivElement | null) => void;
  animationId: number | undefined;
  animationClass: string | undefined;
  seenIds: Set<number>;
  children: (enterClass: string) => ReactNode;
}) {
  const [animate] = useState(
    () => animationId !== undefined && !seenIds.has(animationId),
  );
  const enterClass = animate ? animationClass ?? "" : "";
  return (
    <div
      data-index={index}
      ref={measureElement}
      className="min-w-0"
      style={{
        position: "absolute",
        top: 0,
        left: 0,
        width: "100%",
        transform: `translateY(${start}px)`,
      }}
    >
      {children(enterClass)}
    </div>
  );
}

/**
 * The first row of a conversation loaded only in part: a button that loads
 * the page before it. While the request runs it says so (aria-busy, and a
 * polite status a screen reader announces); a failed request says so and the
 * button offers it again.
 */
function LoadEarlierMessages({
  state,
  onLoad,
}: {
  state: "none" | "available" | "loading" | "failed";
  onLoad: () => void;
}) {
  const loading = state === "loading";
  return (
    <div className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-1">
      <button
        type="button"
        data-load-earlier="true"
        data-testid="load-earlier-messages"
        className="mx-auto flex w-full items-center justify-center gap-2 rounded-[0.6rem] border border-dashed border-[var(--color-border-strong)] bg-[var(--color-overlay-soft)] px-3 py-2 text-[0.75rem] text-[var(--color-text-muted)] transition hover:border-[var(--color-accent)] hover:text-[var(--color-text-primary)] aria-disabled:cursor-progress aria-disabled:opacity-70"
        aria-busy={loading}
        // aria-disabled, not disabled: a disabled button drops the keyboard
        // focus the moment it is pressed.
        aria-disabled={loading}
        onClick={() => {
          if (!loading) onLoad();
        }}
      >
        <Icon name="arrow-up" className="size-3" />
        {loading ? tr("Loading earlier messages…") : tr("Load earlier messages")}
      </button>
      <p role="status" aria-live="polite" className={state === "failed" ? "text-center text-[0.75rem] text-[var(--color-danger)]" : "sr-only"}>
        {state === "failed"
          ? tr("Could not load earlier messages. Try again.")
          : loading
            ? tr("Loading earlier messages…")
            : ""}
      </p>
    </div>
  );
}

export function ChatTranscript({
  conversationRef,
  streamEndRef,
  promptRef,
  isLoadingHistory,
  isLockdown,
  lockdownAllowedModels = [],
  lockdownOnly = false,
  messages,
  pills,
  activePillId,
  setActivePillId,
  submitPrompt,
  resumeHeldCardSend,
  setPrompt,
  isSummarizing,
  summarizeStartedAt,
  summarizeStream,
  summarizeError,
  summaryIndex,
  summaryExpanded,
  setSummaryExpanded,
  setConfirmSummarize,
  showStats,
  finishingTurn = false,
  crossfadingMessageIds,
  currentConvKey,
  realConvId,
  isStreaming,
  lastUserMessageId,
  lastAssistantMessageId,
  editLastUserSignal,
  selectedModel,
  isConversationOwner = true,
  viewerEmail,
  patchConvMessages,
  resendUserMessage,
  resendBlocked,
  retryLastUserMessage,
  followApprovalResume,
  onSchedulesChanged,
  regenerateLastAssistant,
  savePromptFromMessage,
  branchFromMessage,
  loadMemories,
  memoryProject,
  memoryTeamProjects,
  inTeam,
  memoryTeamChatsByDefault,
  setSelectedModel,
  modelCatalog,
  onMcpServersUpdated,
  uiAutoSubmits,
  onPauseAutoSubmit,
  onAutoSubmitDue,
  approvalJumpRequest = null,
  cardMessages,
  earlierMessages = "none",
  onLoadEarlier,
}: ChatTranscriptProps) {
  "use no memo";
  const { setModelPickerOpen, setModelSearchQuery, loadRankedModels, loadCatalogModels } = modelCatalog;
  // The empty state's open protocol-pill form, when its pill still exists.
  const activePill = activePillId ? getPill(activePillId, pills) : undefined;
  // TanStack Virtual returns imperative functions whose identities cannot be
  // safely memoized by React Compiler. Keep this component opted out until the
  // library exposes a compiler-compatible API; its own virtualizer still
  // provides the transcript's intended rendering optimization.
  // Flatten the message list (plus the leading summarize card/error and the
  // compaction expander) into the explicit, stable-indexed row model the
  // virtualizer consumes. See transcriptRows.ts — including why a message with
  // nothing to draw gets no row at all rather than an empty container.
  const rows = useMemo<TranscriptRow[]>(
    () =>
      buildTranscriptRows({
        messages,
        summaryIndex,
        summaryExpanded,
        isSummarizing,
        summarizeError,
        hasEarlier: earlierMessages !== "none",
      }),
    [messages, summaryIndex, summaryExpanded, isSummarizing, summarizeError, earlierMessages],
  );
  const turnSenderMap = useMemo(() => turnSendersByMessageId(messages), [messages]);

  // Message ids whose entrance animation has already been accounted for. Marked
  // after every render (see below), so a row re-mounting on scroll never
  // replays its slide-in — only genuinely new turns animate. See
  // VirtualTranscriptRow for how the gate is applied.
  // Switch & retry, held until the stream closes (docs/CHAT-ESCALATION.md).
  // Named to the retry, which else takes the last message: an unsent one can
  // stand below the last turn.
  const lastTurnPromptId = lastUserMessageId ?? undefined;
  const switchAndRetry = useQueuedSwitchRetry(isStreaming, currentConvKey, (opts) =>
    retryLastUserMessage({ ...opts, messageId: lastTurnPromptId }),
  );
  // Retry with the advanced model, unless a lockdown allow-list excludes it.
  const canRetryWithAdvanced = advancedRetryAllowed(isLockdown || lockdownOnly, lockdownAllowedModels, currentAdvancedModel());
  // A switch card still waiting anywhere in the chat hides Retry with: the
  // card's Switch & retry answers it, and the server offers no new card
  // while one is pending.
  const switchSuggestionPending = anySwitchSuggestionPending(messages);
  // Every retry, and Edit, re-sends the conversation's last user turn (or a
  // message the server never stored, unsentPrompts below). A turn
  // fleet started itself (a patrol run, an automatic continue), an
  // administrator's message, or a teammate's message in a Multiplayer chat is
  // not the viewer's prompt to re-send (isResendablePrompt), so then no Retry,
  // Regenerate, Switch & retry or Edit is offered: the button would do nothing.
  const lastUserMessage = useMemo(
    () => (lastUserMessageId === null ? undefined : messages.find((m) => m.id === lastUserMessageId)),
    [messages, lastUserMessageId],
  );
  // A steered message's re-send also replaces the rest of the turn it was
  // steered into, so that turn must be the viewer's own too (isResendableAt).
  const lastPromptResendable = useMemo(() => {
    if (lastUserMessage === undefined) return false;
    return isResendableAt(messages, messages.indexOf(lastUserMessage), viewerEmail);
  }, [messages, lastUserMessage, viewerEmail]);

  // A message the server never stored keeps its Retry and Edit under later
  // turns: re-sending it deletes nothing (unsentEnd).
  const unsentPromptByReply = useMemo(() => unsentPrompts(messages), [messages]);
  const unsentPromptIds = useMemo(() => new Set(unsentPromptByReply.values()), [unsentPromptByReply]);

  const animatedIdsRef = useRef<Set<number>>(new Set());
  useEffect(() => {
    for (const message of messages) animatedIdsRef.current.add(message.id);
  }, [messages]);

  // Stable callback reference so memoized UserTurn rows do not re-render on
  // parent keystrokes when ChatExperience re-creates resendUserMessage.
  const resendUserMessageRef = useRef(resendUserMessage);
  useEffect(() => {
    resendUserMessageRef.current = resendUserMessage;
  });
  const handleResendUserMessage = useCallback(
    (messageId: number, edited: string) => {
      void resendUserMessageRef.current(messageId, edited);
    },
    [],
  );

  // Inter-row gap, matched to the former `gap-5 sm:gap-6` grid (20px / 24px at
  // the 640px `sm` breakpoint). Fed to the virtualizer so measured offsets and
  // the total size include the spacing. Lazy-initialized from the current
  // breakpoint and only updated on media-query changes, so it never sets state
  // during the effect body.
  // The chat's connector names: Ask again splits an older row's tool id with
  // them, the way its card does.
  const connectorNameMap = useContext(ConnectorNamesContext);
  // Approval groups the person split with "One at a time"
  // (docs/GROUPED-APPROVALS.md): their cards render individually from then on.
  // Held for the page's lifetime; a reload regroups any cards still pending.
  const [splitApprovalGroups, setSplitApprovalGroups] = useState<ReadonlySet<string>>(
    () => new Set(),
  );
  const [rowGap, setRowGap] = useState(() =>
    typeof window !== "undefined" &&
    window.matchMedia("(min-width: 640px)").matches
      ? 24
      : 20,
  );
  useEffect(() => {
    const mq = window.matchMedia("(min-width: 640px)");
    const onChange = (event: MediaQueryListEvent) => setRowGap(event.matches ? 24 : 20);
    mq.addEventListener("change", onChange);
    return () => mq.removeEventListener("change", onChange);
  }, []);

  // The virtualizer scrolls inside the existing conversation <section> (the same
  // element the parent's auto-scroll / snap-to-bottom effects drive), so those
  // behaviors keep working unchanged: the spacer's height feeds scrollHeight and
  // the streamEndRef sentinel still sits at the very bottom. Rows are
  // dynamically measured (variable-height markdown/code) via measureElement;
  // unmeasured rows use a running average around this estimate.
  // TanStack Virtual is intentionally isolated in this no-memo component.
  // incompatible-library only reports that the compiler skips a component
  // using it; this one already opts out ("use no memo" above).
  // oxlint-disable-next-line react/incompatible-library
  const virtualizer =useVirtualizer<HTMLElement, HTMLDivElement>({
    count: rows.length,
    getScrollElement: () => conversationRef.current,
    estimateSize: (index) => {
      const row = rows[index];
      if (row?.kind === "load-earlier") return 44;
      if (!row || row.kind !== "message") return 110;
      const text = row.message.content ?? "";
      if (row.message.role === "user") {
        return Math.min(540, 72 + Math.ceil(text.length / 70) * 22);
      }
      const newlines = (text.match(/\n/g) || []).length;
      const wrappedLines = Math.ceil(text.length / 65);
      const lineCount = Math.max(newlines, wrappedLines);
      const approvalEstimate = (row.message.approvals?.length ?? 0) * 240;
      return Math.min(
        2600,
        Math.max(140, 96 + lineCount * 22 + approvalEstimate),
      );
    },
    overscan: 10,
    gap: rowGap,
    getItemKey: (index) => {
      const row = rows[index];
      switch (row.kind) {
        case "load-earlier":
          return "row:load-earlier";
        case "summarizing":
          return "row:summarizing";
        case "summarize-error":
          return "row:summarize-error";
        case "expander":
          return "row:expander";
        case "summary":
          return `row:summary:${row.message.id}`;
        case "message":
          return `row:message:${row.message.id}`;
      }
    },
  });

  // Keep the transcript pinned to its end, guarded against the measure →
  // follow-scroll → measure oscillation a dynamically-measured virtual list
  // invites (QA finding #11). See stickToBottom.ts for the rules. It sits
  // below the virtualizer because the measured total height is one of its
  // triggers: a row re-measured after the last message update (a finished
  // reply's action row) must still pull a pinned reader down.
  useStickToBottom({
    conversationRef,
    streamEndRef,
    messages,
    isStreaming,
    contentHeight: virtualizer.getTotalSize(),
    conversationKey: currentConvKey,
  });

  // "Load earlier messages" puts a page of rows ABOVE what the reader is
  // looking at. Nothing else compensates for rows inserted above (the
  // virtualizer adjusts only for a measured row changing size, and the
  // scroller opts out of browser scroll anchoring), so without this the view
  // would jump to the top of the new page. The row the reader had first stays
  // where it was: the scroll offset moves by exactly the height that arrived
  // above it. A reader pinned to the end stays pinned (the same arithmetic).
  const firstLoadedKey = (() => {
    const first = rows.find((r) => r.kind === "message" || r.kind === "summary");
    return first ? `${currentConvKey}:${first.message.id}` : null;
  })();
  const prependAnchorRef = useRef<{ conv: string; firstKey: string | null; keys: Set<string>; total: number }>({
    conv: currentConvKey,
    firstKey: null,
    keys: new Set(),
    total: 0,
  });
  const totalSize = virtualizer.getTotalSize();
  // The control unmounts when its page arrives (it moves far above, or goes
  // away with the last page). If it held the keyboard focus, the focus goes
  // to the transcript rather than being dropped to the page.
  const restoreFocusAfterEarlierRef = useRef(false);
  const loadEarlier = useCallback(() => {
    restoreFocusAfterEarlierRef.current =
      document.activeElement instanceof HTMLElement &&
      document.activeElement.dataset.loadEarlier === "true";
    onLoadEarlier?.();
  }, [onLoadEarlier]);
  useLayoutEffect(() => {
    const prev = prependAnchorRef.current;
    const keys = new Set<string>();
    for (const r of rows) {
      if (r.kind === "message" || r.kind === "summary") keys.add(`${currentConvKey}:${r.message.id}`);
    }
    const prepended =
      prev.conv === currentConvKey &&
      prev.firstKey !== null &&
      firstLoadedKey !== null &&
      firstLoadedKey !== prev.firstKey &&
      keys.has(prev.firstKey) &&
      !prev.keys.has(firstLoadedKey);
    if (prepended) {
      const el = conversationRef.current;
      const delta = totalSize - prev.total;
      // The reader is being kept at the row they were on, which is the app
      // placing them: the follow-the-end logic must not also move them for
      // this change. (A reader who is at the end is still at the end after
      // the offset moves, and the scroll event below pins them again.)
      requestHoldPosition();
      if (el && delta > 0) el.scrollTop += delta;
      if (restoreFocusAfterEarlierRef.current) {
        restoreFocusAfterEarlierRef.current = false;
        el?.focus({ preventScroll: true });
      }
    }
    prependAnchorRef.current = { conv: currentConvKey, firstKey: firstLoadedKey, keys, total: totalSize };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [rows, currentConvKey, totalSize]);

  // ── Message minimap (Codex-style jump rail) ────────────────────────────────
  // One dash per user message currently present in the row model (a collapsed
  // pre-summary turn has no row, so it can't be a jump target), capped to the
  // most recent MINIMAP_MAX. Each entry carries its row index for
  // scrollToIndex and the start of the assistant's reply for the hover card.
  const minimapEntries = useMemo<
    Array<MinimapEntry & { rowIndex: number }>
  >(() => {
    // Pair each user message with the first assistant reply that follows it.
    const replyByUserId = new Map<number, string>();
    let pendingUserId: number | null = null;
    for (const m of messages) {
      if (m.kind === "summary") continue;
      if (m.role === "user") pendingUserId = m.id;
      else if (m.role === "assistant" && pendingUserId != null && m.content) {
        replyByUserId.set(pendingUserId, m.content.slice(0, 280));
        pendingUserId = null;
      }
    }
    const out: Array<MinimapEntry & { rowIndex: number }> = [];
    rows.forEach((row, rowIndex) => {
      if (row.kind !== "message" || row.message.role !== "user") return;
      out.push({
        id: row.message.id,
        rowIndex,
        userText: row.message.content,
        replySnippet: replyByUserId.get(row.message.id),
      });
    });
    return out.slice(-MINIMAP_MAX);
  }, [rows, messages]);

  // The dash under the reading position: the last user turn whose row starts
  // above ~1/3 of the viewport. Tracked from the scroller (rAF-throttled);
  // getOffsetForIndex works for unmounted rows, so this needs no querySelector.
  const [minimapActiveId, setMinimapActiveId] = useState<number | null>(null);
  useEffect(() => {
    const el = conversationRef.current;
    if (!el || minimapEntries.length === 0) return;
    let raf = 0;
    const update = () => {
      raf = 0;
      if (typeof window !== "undefined" && window.innerWidth < 640) return;
      const probe = el.scrollTop + el.clientHeight * 0.33;
      let current: number | null = minimapEntries[0]?.id ?? null;
      for (const entry of minimapEntries) {
        const offset = virtualizer.getOffsetForIndex(entry.rowIndex, "start")?.[0];
        if (offset != null && offset <= probe) current = entry.id;
      }
      setMinimapActiveId((prev) => (prev === current ? prev : current));
    };
    const onScroll = () => {
      if (!raf) raf = requestAnimationFrame(update);
    };
    onScroll();
    el.addEventListener("scroll", onScroll, { passive: true });
    return () => {
      el.removeEventListener("scroll", onScroll);
      if (raf) cancelAnimationFrame(raf);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [minimapEntries, conversationRef]);

  // Card state (spec, submission, replaced) is derived from the transcript
  // itself — see genui/transcript.ts.
  // cardMessages: the cards older than the loaded messages count too, so an
  // answer to one keeps its labels and a later card still replaces it.
  const derivedGenUi = useMemo(() => deriveGenUiState(cardMessages ?? messages), [cardMessages, messages]);
  const genUi = useMemo(
    () => ({
      ...derivedGenUi,
      autoSubmits: uiAutoSubmits,
      onPauseAutoSubmit,
      onAutoSubmitDue,
    }),
    [derivedGenUi, uiAutoSubmits, onPauseAutoSubmit, onAutoSubmitDue],
  );
  const dashboard = useContext(DashboardTranscriptContext);
  const sidePanel = useContext(SidePanelContext);

  // Dashboard view's "approvals waiting" light asks for a message that may
  // not be mounted (virtualized): scroll its row in, then centre the card.
  // A message folded into compacted history has no row of its own: expand
  // the history first, then jump once its row exists.
  // The Patrol bar's Review asks the same (approvalJumpRequest). The two
  // sources keep their own nonces and stay set after they are handled, so
  // each is tracked apart and the newer unhandled one wins; handling either
  // marks both as seen, so one click never jumps twice. The approval nonce
  // never resets across chats (chat-experience.tsx).
  const dashboardRequest = dashboard?.jumpRequest ?? null;
  const handledJump = useRef<{ dashboard: number | null; approval: number | null }>({
    dashboard: null,
    approval: null,
  });
  useEffect(() => {
    const handled = handledJump.current;
    const dashboardJump =
      approvalJumpRequest && handled.approval !== approvalJumpRequest.nonce
        ? approvalJumpRequest
        : dashboardRequest && handled.dashboard !== dashboardRequest.nonce
          ? dashboardRequest
          : null;
    if (!dashboardJump) return;
    const rowIndex = rows.findIndex((r) => r.kind === "message" && r.message.id === dashboardJump.messageId);
    if (rowIndex < 0 && summaryIndex >= 0 && !summaryExpanded) {
      setSummaryExpanded(true);
      return;
    }
    handledJump.current = {
      dashboard: dashboardRequest?.nonce ?? null,
      approval: approvalJumpRequest?.nonce ?? null,
    };
    // Below lg this arrives together with the chat pane being shown again:
    // tell the follow rule the reader is being placed here, or its "back to
    // where you were" would run over the jump.
    // Only when there is a row to go to: a hold with no jump after it would
    // leave the reader neither at the end nor back where they were.
    if (rowIndex >= 0) {
      requestHoldPosition();
      virtualizer.scrollToIndex(rowIndex, { align: "start" });
    }
    // Not cleared on re-run: rows change with every streamed token, which
    // must not cancel the centring of a request already handled.
    const approvalId = dashboardJump.approvalId;
    window.setTimeout(() => {
      const el = document.querySelector(`[data-approval-id="${CSS.escape(approvalId)}"]`);
      el?.scrollIntoView?.({ block: "center" });
    }, 120);
    // Re-run when rows change (the expanded history); the virtualizer is
    // read live.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [dashboardRequest, approvalJumpRequest, rows]);

  const jumpToMessage = (id: number) => {
    const entry = minimapEntries.find((e) => e.id === id);
    if (!entry) return;
    // Instant (not smooth): dynamic row measurement makes smooth scrolling
    // land short, and the scrub gesture needs immediate response anyway.
    virtualizer.scrollToIndex(entry.rowIndex, { align: "start" });
    setMinimapActiveId(id);
  };

  const showJumpRail = minimapEntries.length >= 2 && !dashboard;

  return (
          <GenUiContext.Provider value={genUi}>
          <section
            ref={conversationRef}
            // An aria-labelled <section> already exposes the implicit `region`
            // role (ARIA in HTML: section maps to region when it has an
            // accessible name), so `role="region"` was redundant. Removing it
            // keeps getByRole("region", { name: "Conversation" }) — used by the
            // mocked/live/canary Playwright specs — resolving to this element.
            aria-label={tr("Conversation")}
            // Focusable from script only (no tab stop): where the keyboard
            // focus goes when "Load earlier messages" is replaced by the
            // messages it loaded.
            tabIndex={-1}
            // overflow-x-hidden: belt-and-suspenders against a stray wide
            // child (long unbreakable token, syntax-highlighted long line)
            // creating a horizontal scroll inside the chat column on mobile.
            // The min-w-0 chain below should already prevent it, but if a
            // future renderer regresses, this caps the visible bleed.
            // [overflow-anchor:none] prevents native browser CSS scroll anchoring
            // from fighting TanStack Virtual's scrollTop compensation when
            // VirtualTranscriptRow translateY offsets update as tall turns
            // (such as email patrol digests) are measured above the fold.
            // -ml-3 pl-3: the reply actions hang 7px left of the reply text
            // (so their first label lines up with it) and this scroller clips
            // sideways; where the column sits flush against its left edge the
            // overhang, with Copy's hover wash and focus ring, was cut off.
            // The scroller reaches 12px into its parent's gutter and pads the
            // same amount back, so nothing moves and the overhang has room.
            className="-ml-3 min-h-0 min-w-0 overflow-x-hidden overflow-y-auto pl-3 pr-0 sm:pr-1 [overflow-anchor:none]"
          >
            {/* Jump rail: sticky (height 0, so the column below is unshifted)
                pinned to the scroller's visible top; the rail hangs in the
                left gutter from ~18vh down. Desktop-only — hover previews and
                press-drag scrubbing have no touch equivalent. Not in
                Dashboard view either: the chat column there is a narrow side
                pane with no gutter, so the rail landed on top of the reply
                text and its Copy action. In the ordinary view the column
                below makes room for it where the window leaves no gutter
                (.transcript-column-railed). */}
            {showJumpRail ? (
              <div className="pointer-events-none sticky top-0 z-10 hidden h-0 sm:block">
                <div className="pointer-events-auto absolute left-0 top-[18vh]">
                  <MessageMinimap
                    entries={minimapEntries}
                    activeId={minimapActiveId}
                    onJump={jumpToMessage}
                  />
                </div>
              </div>
            ) : null}
            <div
              onCopy={handleCleanCopy}
              className={`mx-auto grid min-h-full w-full min-w-0 max-w-[53rem] content-start gap-3 pb-4 sm:gap-4 sm:pb-6${showJumpRail ? " transcript-column-railed" : ""}`}
            >
              {isLoadingHistory ? (
                <div className="flex min-h-full items-center justify-center pb-8 text-[0.875rem] text-[var(--color-text-muted)]">
                  {tr("Loading conversation...")}
                </div>
              ) : messages.length === 0 ? (
                <div className="flex min-h-full flex-col items-center justify-start gap-6 pb-6 pt-10 sm:gap-8 sm:pb-8">
                  <div className="text-center">
                    <h2 className="font-heading text-[1.4rem] font-semibold text-[var(--color-text-primary)] sm:text-[1.75rem]">
                      {isLockdown ? tr("Lockdown chat") : dashboard ? tr("What should we watch?") : tr("What can I help with?")}
                    </h2>
                    {isLockdown ? (
                      <p className="mt-2 max-w-md text-[0.8125rem] text-[var(--color-text-muted)] sm:text-[0.875rem]">
                        {tr("Sealed and private. Your data and an approved model stay inside this sandbox — nothing leaves. Open a standard chat when you need full web access.")}
                      </p>
                    ) : null}
                  </div>
                  {!isLockdown && pills.length > 0 ? (
                    activePill ? (
                      <ProtocolPillForm
                        pill={activePill}
                        onRun={(promptText) => {
                          setActivePillId(null);
                          void submitPrompt(promptText);
                        }}
                        onStartChat={(starter) => {
                          setActivePillId(null);
                          void submitPrompt(starter);
                        }}
                        onDescribe={(preload) => {
                          setActivePillId(null);
                          setPrompt(preload);
                          requestAnimationFrame(() => promptRef.current?.focus());
                        }}
                        onCancel={() => setActivePillId(null)}
                      />
                    ) : (
                      <EmptyStatePrompts
                        pills={pills}
                        singleColumn={!!dashboard}
                        onPick={(id) => {
                          const picked = getPill(id, pills);
                          if (!picked) return;
                          // A pure conversation pill jumps straight into the
                          // intake; form pills (and the diagnostic's optional
                          // form) open the inline panel first.
                          if (picked.type === "conversation" && !picked.optionalForm) {
                            void submitPrompt(picked.starterPrompt ?? "");
                          } else {
                            setActivePillId(id);
                          }
                        }}
                      />
                    )
                  ) : null}
                </div>
              ) : (
                <div className="min-w-0">
                  {/* Virtualized transcript: only rows near the viewport are
                      mounted. The spacer div carries the full measured height so
                      the parent's scrollHeight-based auto-scroll + snap-to-bottom
                      effects (driven off conversationRef) and the streamEndRef
                      sentinel below keep behaving exactly as before. */}
                  <div
                    className="relative min-w-0"
                    style={{ height: virtualizer.getTotalSize(), width: "100%" }}
                  >
                    {virtualizer.getVirtualItems().map((virtualRow) => {
                      const row = rows[virtualRow.index];
                      const animationId =
                        row.kind === "message" ? row.message.id : undefined;
                      const animationClass =
                        row.kind === "message"
                          ? row.message.role === "user"
                            ? "message-enter-user"
                            : "message-enter-assistant"
                          : undefined;
                      return (
                        <VirtualTranscriptRow
                          key={virtualRow.key}
                          index={virtualRow.index}
                          start={virtualRow.start}
                          measureElement={virtualizer.measureElement}
                          animationId={animationId}
                          animationClass={animationClass}
                          seenIds={animatedIdsRef.current}
                        >
                          {(enterClass) => {
                            if (row.kind === "load-earlier") {
                              return (
                                <LoadEarlierMessages
                                  state={earlierMessages}
                                  onLoad={loadEarlier}
                                />
                              );
                            }
                            if (row.kind === "summarizing") {
                              return (
                                <SummarizeProgressCard
                                  startedAt={summarizeStartedAt}
                                  streamingText={summarizeStream}
                                />
                              );
                            }
                            if (row.kind === "summarize-error") {
                              return (
                                <div
                                  role="alert"
                                  className="rounded-[0.6rem] border border-[var(--color-danger)] bg-[color-mix(in_srgb,var(--color-danger)_10%,transparent)] px-3 py-2 text-[0.78rem] text-[var(--color-danger)]"
                                >
                                  {summarizeError}
                                </div>
                              );
                            }
                            if (row.kind === "expander") {
                              return (
                                <button
                                  type="button"
                                  className="mx-auto flex w-full items-center justify-center gap-2 rounded-[0.6rem] border border-dashed border-[var(--color-border-strong)] bg-[var(--color-overlay-soft)] px-3 py-2 text-[0.75rem] text-[var(--color-text-muted)] transition hover:border-[var(--color-accent)] hover:text-[var(--color-text-primary)]"
                                  aria-expanded={false}
                                  onClick={() => setSummaryExpanded(true)}
                                >
                                  <Icon name="chevron-down" className="size-3" />
                                  {tCount(summaryIndex, "Show {0} earlier message, summarized below", "Show {0} earlier messages, summarized below")}
                                </button>
                              );
                            }
                            if (row.kind === "summary") {
                              return (
                                <SummaryBanner
                                  message={row.message}
                                  collapsedRangeCount={summaryIndex}
                                  summaryExpanded={summaryExpanded}
                                  onToggleExpand={() => setSummaryExpanded((v) => !v)}
                                  onResummarize={isConversationOwner ? () => setConfirmSummarize(true) : undefined}
                                  isSummarizing={isSummarizing}
                                />
                              );
                            }
                            const message = row.message;
                            const isPreSummary = row.isPreSummary;
                            const taskTrackerDisplay = taskTrackerDisplayForMessage(message);
                    const activeTaskTitle = taskTrackerDisplay?.activeTask ?? null;
                    const toolCalls = message.toolCalls ?? [];
                    const approvalIds = stagedApprovalIds(message.approvals);
                    const pythonStreams = message.pythonStreams ?? [];
                    const hasExecutionTrail = toolCalls.length > 0 || pythonStreams.length > 0;
                    // With "Show details" on, the tool-call pills
                    // stream in live so someone debugging a stuck agent
                    // can see which tool is in flight. With it off, the
                    // "Thinking…" indicator (named with the active tool
                    // when we have one) is the only signal. Either way,
                    // the stats chip waits until the turn completes
                    // since its numbers don't exist until then.
                    const showExecutionTrail = showStats && hasExecutionTrail;
                    // Retry and Regenerate both re-run the conversation's LAST
                    // turn, so they are offered only under it, only when that
                    // turn is the owner's own prompt (canRetryTurn), and only
                    // to the conversation owner (truncation is owner-scoped).
                    const canRetryLast =
                      isConversationOwner &&
                      lastPromptResendable &&
                      canRetryTurn(message, lastAssistantMessageId, isStreaming, lastUserMessage, viewerEmail);
                    const unsentPromptId = unsentPromptByReply.get(message.id);
                    const canRetry =
                      canRetryLast || (isConversationOwner && !isStreaming && unsentPromptId !== undefined);
                    const retryTurn = () => void retryLastUserMessage({ messageId: unsentPromptId ?? lastTurnPromptId });
                    // Two signals feed the thinking indicator:
                    //
                    //   activity — the tools this turn is on: every
                    //     call still running (parallel reads are all
                    //     named), or the latest call in the brief gap
                    //     before the next one, so the indicator doesn't
                    //     blank to "Thinking". "Answering now…" once
                    //     asked to: no other call starts.
                    //   stepsDone, steps — how many calls have worked,
                    //     and the last few of them: a calm sign of
                    //     progress for the default view, gone once the
                    //     answer shows. "Show details" has the calls
                    //     themselves.
                    //   activeTaskTitle — the task_tracker's
                    //     in-progress task title (the agent's stated
                    //     intention for the current step). Updates
                    //     only when the agent re-calls task_tracker,
                    //     so it can lag the live tool by several
                    //     seconds.
                    //
                    // The render below shows tool name as the primary
                    // live signal (with dots) and task title as
                    // secondary context — picking task title alone
                    // (the previous behavior) made the indicator
                    // appear to "stick" on whatever step the agent
                    // last marked in_progress, e.g. "Authenticate to
                    // Index Exchange" while the agent was actually
                    // calling list_reports / pull_report.
                    const activity = finishingTurn ? tr("Answering now…") : toolActivityLabel(toolCalls);
                    const statusTitle = finishingTurn ? null : activeTaskTitle;
                    const stepsDone =
                      showStats || finishingTurn
                        ? 0
                        : toolCalls.filter((tc) => tc.state === "done").length;
                    // What renders as the answer. In the default view a live
                    // turn's narration (text written between tool calls) is
                    // not the answer: the status line below stands in for it,
                    // and "Show details" shows it (turnNarration.ts).
                    const displayContent = assistantDisplayContent(message, showStats);
                    const working =
                      message.state === "thinking" ||
                      (message.state === "streaming" && !displayContent);
                    const steps =
                      working && !displayContent && !showStats ? recentSteps(toolCalls, !finishingTurn) : [];
                    return (
                      <article
                        className={[
                          // min-w-0 lets this grid item shrink to its track
                          // instead of expanding to fit a wide descendant
                          // (long URL in a user bubble, long stdout line in
                          // a tool result). Without it the item's default
                          // min-width:auto pushes the whole chat column
                          // past the viewport on mobile.
                          "flex min-w-0 gap-3",
                          message.role === "user" ? "justify-end" : "justify-start",
                          // Entrance animation — gated by VirtualTranscriptRow so
                          // it plays once per turn and never replays when a row
                          // re-mounts on scroll. Empty string when not animating.
                          enterClass,
                          // Pre-summary turns visible only when expanded;
                          // dim them so users grok they are reference
                          // history and not part of the model's live
                          // context anymore.
                          isPreSummary ? "opacity-60" : "",
                        ].join(" ")}
                      >
                        <div
                          className={
                            message.role === "user" &&
                            message.kind !== APPROVAL_RESUME_KIND &&
                            message.kind !== CHAT_PATROL_KIND
                              ? "min-w-0 max-w-[88%] sm:max-w-[72%]"
                              : "min-w-0 flex-1"
                          }
                        >
                          {message.role === "user" ? (
                            <UserTurn
                              message={message}
                              isLastUser={
                                isConversationOwner &&
                                ((message.id === lastUserMessageId && lastPromptResendable) ||
                                  unsentPromptIds.has(message.id))
                              }
                              isStreaming={isStreaming}
                              resendBlocked={resendBlocked}
                              editRequestSignal={
                                editLastUserSignal && editLastUserSignal.id === message.id
                                  ? editLastUserSignal.nonce
                                  : 0
                              }
                              onResendMessage={handleResendUserMessage}
                              composerRef={promptRef}
                            />
                          ) : (
                            <div className="relative min-h-[1.75rem] min-w-0">
                            <div
                              className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-2 text-[0.9rem] leading-[1.55] text-[var(--color-text-primary)] sm:gap-2.5 sm:text-[0.96875rem] sm:leading-[1.6]"
                            >
                              {/*
                                Render order is chronological-then-actionable:
                                  1. Execution trail (tool chips + python streams) — what the agent did.
                                  2. Reasoning block — the agent's narrated thinking, if "show details" is on.
                                  3. Figures from run_python (always shown), then the thinking indicator — the live "currently working" cue (only fires before any text).
                                  4. Text + images — the actual response.
                                  5. Status banners (retrying / cancelled / failed / modelRequired) — what happened to this turn.
                                  6. Turn summary chip — token/cost metrics, if "show details" is on.
                                  7. Approval + memory cards — the call-to-action for the user.
                                  8. Copy / regenerate footer — utility actions on the finished response.
                                Anything that needs the human's attention sits at the bottom so the
                                eye lands on it last. Anything that traces past work sits at the top
                                so it doesn't compete with the answer for the reader's first glance.
                              */}
                              {showExecutionTrail ? (
                                <div className="grid gap-1.5 pb-0.5">
                                  {toolCalls.length > 0 ? (
                                    <div className="flex flex-wrap gap-1.5">
                                      {toolCalls.map((tc) => (
                                        <ToolChip
                                          key={tc.id}
                                          tc={tc}
                                          taskTrackerDisplay={taskTrackerDisplay}
                                          stagedForApproval={isStagedForApproval(tc, approvalIds)}
                                          notRun={isNotRun(tc)}
                                        />
                                      ))}
                                    </div>
                                  ) : null}
                                  {pythonStreams.length > 0 ? (
                                    <div className="grid gap-1.5">
                                      {pythonStreams.map((stream, i) => (
                                        <PythonOutput key={i} stream={stream} />
                                      ))}
                                    </div>
                                  ) : null}
                                </div>
                              ) : null}

                              {showStats && message.reasoning ? (
                                <ReasoningBlock text={message.reasoning} />
                              ) : null}

                              {showStats && message.narration ? (
                                <ReasoningBlock label={tr("Working notes")} text={message.narration} />
                              ) : null}

                              <MessageFigures
                                streams={message.pythonStreams}
                                content={displayContent}
                                conversationId={realConvId(currentConvKey)}
                              />

                              {steps.length > 0 ? (
                                <ul
                                  data-testid="assistant-recent-steps"
                                  className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-1 text-xs text-[var(--color-text-muted)]"
                                >
                                  {steps.map((step) => (
                                    <li key={step.id} className="flex min-w-0 animate-in items-center gap-2 fade-in-0 motion-reduce:animate-none">
                                      {/* As wide as the logo below, so the words line up. */}
                                      <span className="flex w-5 shrink-0 justify-center opacity-75">
                                        <Icon name="check" className="size-3.5" />
                                      </span>
                                      <span className="min-w-0 truncate">{step.label}</span>
                                    </li>
                                  ))}
                                </ul>
                              ) : null}

                              {(working || crossfadingMessageIds.includes(message.id)) && !displayContent ? (
                                <div
                                  data-testid="assistant-working-status"
                                  className={[
                                    "flex min-w-0 items-center gap-2 text-[0.875rem] text-[var(--color-text-muted)] transition-opacity duration-base",
                                    working
                                      ? "opacity-100"
                                      : "pointer-events-none opacity-0",
                                  ].join(" ")}
                                >
                                  {/*
                                    The animated logo orbit IS the "we're working" cue — the
                                    earlier `thinking-dots` ellipsis was redundant next to it,
                                    so it's gone. Truncation priority is reversed: the task
                                    description (the persistent context the user picked) stays
                                    intact at content width via `shrink-0 whitespace-nowrap`,
                                    and the tool label (a short generic verb-phrase like
                                    "Reading file") gets `min-w-0 flex-1 truncate` so it
                                    shrinks/ellipsizes first when the row is tight.
                                  */}
                                  <LoadingLogo size={20} />
                                  <span className="flex min-w-0 items-center gap-1.5">
                                    {statusTitle ? (
                                      <span className="thinking-shimmer shrink-0 whitespace-nowrap" title={statusTitle}>
                                        {statusTitle}
                                      </span>
                                    ) : null}
                                    {statusTitle && activity ? (
                                      <span className="shrink-0 opacity-50" aria-hidden="true">
                                        ·
                                      </span>
                                    ) : null}
                                    {activity ? (
                                      <span className="thinking-shimmer min-w-0 flex-1 truncate">
                                        {activity}
                                      </span>
                                    ) : null}
                                    {!statusTitle && !activity ? (
                                      <span className="thinking-shimmer shrink-0">{tr("Thinking")}</span>
                                    ) : null}
                                    {stepsDone > 0 ? (
                                      <span data-testid="assistant-working-steps" className="shrink-0 whitespace-nowrap text-xs">
                                        {"· "}
                                        {tCount(stepsDone, "1 step", "{0} steps", [formatNumber(stepsDone)])}
                                      </span>
                                    ) : null}
                                  </span>
                                </div>
                              ) : null}

                              <div
                                dir="auto"
                                className="contents"
                                data-assistant-reply-body=""
                                data-assistant-reply-id={message.id}
                              >
                                <MessageMarkdown
                                  content={displayContent}
                                  isStreaming={
                                    message.state === "streaming" || message.state === "thinking"
                                  }
                                  conversationId={realConvId(currentConvKey)}
                                />
                              </div>
                              {(message.state === "streaming" ||
                                (message.state === "thinking" && message.reasoning)) &&
                              displayContent ? (
                                <LoadingLogo size={18} className="mt-1 opacity-60" />
                              ) : null}

                              {toolCalls.some(isRenderableCardCall) ? (
                                <div className="grid min-w-0 gap-2">
                                  {toolCalls.filter(isRenderableCardCall).map((tc) => {
                                    // A reused tool-call id belongs to the newest card;
                                    // an older card with it shows as replaced.
                                    const owns = genUi.owners.get(tc.id) === tc;
                                    const spec = owns ? genUi.cards.get(tc.id) : cardSpecOf(tc);
                                    if (!spec) return null;
                                    // Dashboard view: a card that lives on the board is drawn
                                    // there; the rail keeps a pointer to it, never a second copy.
                                    const slot = owns ? dashboard?.cardSlots.get(tc.id) : undefined;
                                    if (dashboard && slot) {
                                      const current = !genUi.superseded.has(tc.id);
                                      return (
                                        <button
                                          key={tc.id}
                                          type="button"
                                          data-testid="dashboard-card-pointer"
                                          data-card-id={tc.id}
                                          className="dash-pointer"
                                          onClick={() => dashboard.focusPanel(slot)}
                                        >
                                          <Icon name="grid" className="size-3.5 shrink-0 text-[var(--color-accent)]" />
                                          <span className="min-w-0 flex-1 truncate">
                                            <span className="font-medium text-[var(--color-text-primary)]">{spec.title}</span>
                                            {current ? tr(" · on the board") : tr(" · earlier version, updated on the board")}
                                          </span>
                                          <Icon name="arrow-right" className="size-3.5 shrink-0" />
                                        </button>
                                      );
                                    }
                                    // The same, for a card open in the side panel.
                                    const besideSlot =
                                      owns && !genUi.superseded.has(tc.id) ? sidePanel?.chartSlots.get(tc.id) : undefined;
                                    if (sidePanel && besideSlot && besideSlot === sidePanel.shownChartSlot) {
                                      return (
                                        <button
                                          key={tc.id}
                                          type="button"
                                          data-testid="chart-in-side-panel"
                                          data-card-id={tc.id}
                                          className="dash-pointer"
                                          onClick={sidePanel.close}
                                        >
                                          <Icon name="panel-left" className="size-3.5 shrink-0 -scale-x-100 text-[var(--color-accent)] rtl:scale-x-100" />
                                          <span className="min-w-0 flex-1 truncate">
                                            <span className="font-medium text-[var(--color-text-primary)]">{spec.title}</span>
                                            {tr(" · in the side panel")}
                                          </span>
                                          <span className="shrink-0 underline">{tr("Show here")}</span>
                                        </button>
                                      );
                                    }
                                    const pinnable =
                                      dashboard && owns && !genUi.superseded.has(tc.id) && !isPreSummary;
                                    return (
                                      <Suspense
                                        key={tc.id}
                                        fallback={
                                          <div className="rounded-[var(--radius-lg)] border border-[var(--color-border)] px-3 py-2 text-[0.75rem] text-[var(--color-text-muted)]">
                                            {spec.title}
                                          </div>
                                        }
                                      >
                                        <GenerativeCard
                                          cardId={tc.id}
                                          spec={spec}
                                          submission={owns ? (genUi.submissions.get(tc.id) ?? null) : null}
                                          reply={owns ? (genUi.replies.get(tc.id) ?? null) : null}
                                          superseded={!owns || genUi.superseded.has(tc.id)}
                                          readOnly={!owns || undefined}
                                          occurrence={genUi.occurrences.get(tc) ?? 0}
                                          retired={isPreSummary}
                                          storageScope={realConvId(currentConvKey) ?? currentConvKey}
                                          autoSubmit={owns ? (uiAutoSubmits?.get(tc.id) ?? null) : null}
                                          onPauseAutoSubmit={owns ? onPauseAutoSubmit : undefined}
                                          onAutoSubmitDue={owns ? onAutoSubmitDue : undefined}
                                          onSubmit={(text, onUnsent, onHeld, stillHeld, model, card) =>
                                            submitPrompt(text, { fromCard: true, onUnsent, onHeld, stillHeld, model, ...card })
                                          }
                                          onResumeHeld={resumeHeldCardSend}
                                        />
                                        {pinnable ? (
                                          <button
                                            type="button"
                                            data-testid="dashboard-pin-card"
                                            className="mt-1 inline-flex items-center gap-1.5 self-start rounded-full px-2 py-1 text-[0.75rem] text-[var(--color-text-muted)] transition hover:bg-[var(--color-overlay-soft)] hover:text-[var(--color-accent)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
                                            onClick={() => dashboard.pinCard(tc.id, genUi.occurrences.get(tc) ?? 0, spec.panel)}
                                          >
                                            <Icon name="pin" className="size-3.5" />
                                            {tr("Pin to board")}
                                          </button>
                                        ) : null}
                                        {sidePanel && besideSlot ? (
                                          <button
                                            type="button"
                                            data-testid="chart-open-beside"
                                            className="mt-1 inline-flex items-center gap-1.5 self-start justify-self-start rounded-full px-2 py-1 text-[0.75rem] text-[var(--color-text-muted)] transition hover:bg-[var(--color-overlay-soft)] hover:text-[var(--color-accent)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
                                            onClick={() => sidePanel.openChart(besideSlot)}
                                          >
                                            <Icon name="panel-left" className="size-3.5 -scale-x-100 rtl:scale-x-100" />
                                            {tr("Open in side panel")}
                                          </button>
                                        ) : null}
                                      </Suspense>
                                    );
                                  })}
                                </div>
                              ) : null}

                              {message.retrying ? (
                                <div
                                  className="flex items-center gap-2 text-[0.75rem] text-[var(--color-text-muted)]"
                                  title={message.retrying.message ? localizeError(message.retrying.message) : undefined}
                                >
                                  <span className="inline-block size-1.5 animate-pulse rounded-full bg-[var(--color-text-muted)]" />
                                  {message.retrying.statusCode
                                    ? tr("Retrying (HTTP {0})…", [message.retrying.statusCode])
                                    : tr("Retrying…")}
                                  {message.retrying.delayMs > 0 ? (
                                    <span className="text-[var(--color-text-muted)]">
        {rich("next attempt in {0}s", Math.max(1, Math.round(message.retrying.delayMs / 1000)))}
      </span>
                                  ) : null}
                                </div>
                              ) : null}

                              {message.contextPressure ? (
                                <div
                                  className="flex flex-wrap items-center gap-2 rounded-[0.75rem] border border-[var(--color-warning-border)] bg-[var(--color-overlay-soft)] px-3 py-2 text-[0.75rem] text-[var(--color-text-secondary)]"
                                  // never-one: a context window is thousands of tokens.
                                  title={tr("{0} of {1} tokens", [message.contextPressure.usedTokens.toLocaleString(getLanguage()), message.contextPressure.windowSize.toLocaleString(getLanguage())])}
                                >
                                  <span className="inline-block size-1.5 shrink-0 rounded-full bg-[var(--color-warning)]" />
                                  <span>
        {isConversationOwner
                                      ? rich("Conversation is {0}% full — {1:summarize earlier messages} or start a new session for complex tasks.", Math.round(message.contextPressure.pct * 100), (words) => (
                                        <button
                                          type="button"
                                          disabled={isStreaming || isSummarizing}
                                          className="font-medium underline hover:text-[var(--color-text-primary)] disabled:opacity-50"
                                          onClick={() => setConfirmSummarize(true)}
                                        >
                                          {words}
                                        </button>
                                      ))
                                      : tr("Conversation is {0}% full — consider starting a new session for complex tasks.", [Math.round(message.contextPressure.pct * 100)])}
      </span>
                                </div>
                              ) : null}

                              {message.contextCompacted ? (
                                <div className="flex items-center gap-2 rounded-[0.75rem] border border-[var(--color-border-strong)] bg-[var(--color-overlay-soft)] px-3 py-2 text-[0.75rem] text-[var(--color-text-secondary)]">
                                  <span className="inline-block size-1.5 shrink-0 rounded-full bg-[var(--color-accent)]" />
                                  {message.contextCompacted.removedTurns > 0
                                    ? tCount(
                                      message.contextCompacted.removedTurns,
                                      "Older context was summarized to make room (1 earlier message).",
                                      "Older context was summarized to make room ({0} earlier messages).",
                                      [formatNumber(message.contextCompacted.removedTurns)],
                                    )
                                    : tr("Older context was summarized to make room.")}
                                  {message.contextCompacted.keptSkills?.length
                                    ? " " + tr("Skill instructions kept in full: {0}.", [message.contextCompacted.keptSkills.join(", ")])
                                    : null}
                                </div>
                              ) : null}

                              {message.carryForward ? (
                                <div className="flex items-center gap-2 rounded-[0.75rem] border border-[var(--color-border-strong)] bg-[var(--color-overlay-soft)] px-3 py-2 text-[0.75rem] text-[var(--color-text-secondary)]">
                                  <span className="inline-block size-1.5 shrink-0 rounded-full bg-[var(--color-accent)]" />
                                  {tr("Notes saved for the next run. If it starts after more than an hour, it reads them instead of the whole chat. To turn this off, edit the patrol.")}
                                </div>
                              ) : null}

                              {message.cancelled ? (
                                <div className="flex items-center gap-2 text-[0.75rem] text-[var(--color-text-muted)]">
                                  <span className="inline-block size-1.5 rounded-full bg-[var(--color-text-muted)]" />
                                  {tr("Turn stopped.")}{" "}
                                  {canRetry ? (
                                    <button
                                      type="button"
                                      className="underline hover:text-[var(--color-text-primary)]"
                                      onClick={retryTurn}
                                    >
                                      {tr("Retry")}
                                    </button>
                                  ) : null}
                                </div>
                              ) : null}

                              {message.modelRequired ? (() => {
                                // context_too_large is the only reason where retrying with the
                                // same model definitely won't help — the conversation simply
                                // doesn't fit. fatal and retry_exhausted are usually transient
                                // (e.g. an OpenRouter 400 mid-stream that resolves on the next
                                // attempt), so retry is the primary action and the model
                                // picker is a fallback.
                                const reason = message.modelRequired.reason;
                                const mustSwap = reason === "context_too_large";
                                const creditsExhausted = reason === "credits_exhausted";
                                return (
                                <div className="flex flex-col gap-1.5 rounded-[0.75rem] border border-[var(--color-border-strong)] bg-[var(--color-overlay-soft)] p-3 text-[0.75rem] text-[var(--color-text-secondary)]">
                                  <div className="flex items-center gap-2">
                                    <span className="inline-block size-1.5 rounded-full bg-[var(--color-danger)]" />
                                    <span className="font-medium text-[var(--color-text-primary)]">
                                      {creditsExhausted
                                        ? tr("Out of credits")
                                        : mustSwap
                                          ? tr("Pick a different model")
                                          : tr("Turn failed")}
                                    </span>
                                    {message.modelRequired.failedModel ? (
                                      <span className="truncate text-[var(--color-text-muted)]">
                                        {shortModelName(message.modelRequired.failedModel)}
                                      </span>
                                    ) : null}
                                  </div>
                                  {/* The server also stores this sentence as the reply's
                                      own text, shown just above; say it once. */}
                                  {message.modelRequired.message.trim() !== (message.content ?? "").trim() ? (
                                    <p>{message.modelRequired.message}</p>
                                  ) : null}
                                  {isConversationOwner ? (
                                  <div className="flex flex-wrap items-center gap-3 pt-0.5">
                                    {creditsExhausted ? (
                                      <>
                                        <a
                                          href="mailto:licensing@elcanotek.com?subject=Fleet%20Credits"
                                          className="font-medium text-[var(--color-text-primary)] underline hover:text-[var(--color-accent)]"
                                        >
                                          {tr("Contact licensing@elcanotek.com")}
                                        </a>
                                        {canRetry ? (
                                        <button
                                          type="button"
                                          className="underline hover:text-[var(--color-text-primary)]"
                                          onClick={retryTurn}
                                        >
        {rich("Retry with {0}", shortModelName(selectedModel))}
      </button>
                                        ) : null}
                                      </>
                                    ) : mustSwap ? (
                                      <>
                                        <button
                                          type="button"
                                          className="underline hover:text-[var(--color-text-primary)]"
                                          onClick={() => {
                                            setModelPickerOpen(true);
                                            setModelSearchQuery("");
                                            void loadRankedModels();
                                            void loadCatalogModels();
                                          }}
                                        >
                                          {tr("Open model picker")}
                                        </button>
                                        {canRetry ? (
                                        <button
                                          type="button"
                                          className="underline hover:text-[var(--color-text-primary)]"
                                          onClick={retryTurn}
                                        >
        {rich("Retry with {0}", shortModelName(selectedModel))}
      </button>
                                        ) : null}
                                      </>
                                    ) : (
                                      <>
                                        {canRetry ? (
                                        <button
                                          type="button"
                                          className="font-medium text-[var(--color-text-primary)] underline hover:text-[var(--color-accent)]"
                                          onClick={retryTurn}
                                        >
        {rich("Retry with {0}", shortModelName(selectedModel))}
      </button>
                                        ) : null}
                                        <button
                                          type="button"
                                          className="underline hover:text-[var(--color-text-primary)]"
                                          onClick={() => {
                                            setModelPickerOpen(true);
                                            setModelSearchQuery("");
                                            void loadRankedModels();
                                            void loadCatalogModels();
                                          }}
                                        >
                                          {canRetry ? tr("Pick a different model") : tr("Open model picker")}
                                        </button>
                                      </>
                                    )}
                                  </div>
                                  ) : null}
                                </div>
                                );
                              })() : message.failed ? (
                                <div className="flex items-center gap-2 text-[0.75rem] text-[var(--color-danger)]">
                                  <span className="inline-block size-1.5 rounded-full bg-[var(--color-danger)]" />
                                  {tr("Turn failed.")}{" "}
                                  {canRetry ? (
                                    <button
                                      type="button"
                                      className="underline hover:text-[var(--color-text-primary)]"
                                      onClick={retryTurn}
                                    >
                                      {tr("Retry")}
                                    </button>
                                  ) : null}
                                </div>
                              ) : null}

                              {/*
                                Empty-reply safety net. A turn can complete
                                with no written answer — e.g. Gemini Flash
                                stops after a run of tool calls without
                                summarizing (reported as "it keeps stopping" /
                                "i am not getting any responses"). The server
                                now forces a final summary in that case, but
                                this catches anything that still slips through
                                (incl. older persisted turns) so the user never
                                sees a blank assistant bubble. Suppressed when
                                another affordance already explains the state
                                (cancelled/failed/model-required/retrying) or
                                owns the turn (approval / memory cards).
                                The predicate lives in transcriptRows.ts so
                                it is unit-testable without jsdom.
                              */}
                              {showsEmptyReplyNotice(message) ? (
                                <div className="flex items-center gap-2 text-[0.75rem] text-[var(--color-text-muted)]">
                                  <span className="inline-block size-1.5 rounded-full bg-[var(--color-text-muted)]" />
                                  {tr("The assistant finished without a written reply.")}{" "}
                                  {canRetry ? (
                                    <button
                                      type="button"
                                      className="underline hover:text-[var(--color-text-primary)]"
                                      onClick={retryTurn}
                                    >
                                      {tr("Retry")}
                                    </button>
                                  ) : null}
                                </div>
                              ) : null}

                              {showStats &&
                              hasHiddenOtherUserTurnDetails(
                                message,
                                turnSenderMap.get(message.id),
                                viewerEmail,
                                isConversationOwner,
                              ) ? (
                                <OtherUserTurnDetailsPill
                                  cancelled={message.summary?.cancelled}
                                  model={message.summary?.model}
                                />
                              ) : showStats && message.summary ? (
                                <TurnSummaryChip
                                  summary={message.summary}
                                  toolCalls={toolCalls}
                                  pythonStreams={pythonStreams}
                                />
                              ) : null}

                              {message.approvals && message.approvals.length > 0 ? (
                                <div className="grid gap-1.5">
                                  {approvalRenderItems(message.approvals, splitApprovalGroups).map((item) => {
                                    const onResolved = (next: Approval) => {
                                      patchConvMessages(currentConvKey, (messages) =>
                                        patchApproval(messages, next.id, () => next),
                                      );
                                      if (approvalMayHaveChangedSchedules(next)) {
                                        const convId = realConvId(currentConvKey);
                                        if (convId) onSchedulesChanged?.(convId);
                                      }
                                    };
                                    const onResumeExpected = (executing: boolean) => {
                                      const convId = realConvId(currentConvKey);
                                      if (convId) followApprovalResume?.(convId, executing);
                                    };
                                    if (item.kind === "group") {
                                      return (
                                        <ApprovalGroupCard
                                          key={`group-${item.groupId}`}
                                          groupId={item.groupId}
                                          approvals={item.approvals}
                                          conversationId={realConvId(currentConvKey) ?? ""}
                                          onResolved={onResolved}
                                          onResumeExpected={onResumeExpected}
                                          onOneAtATime={() =>
                                            setSplitApprovalGroups((prev) => new Set(prev).add(item.groupId))
                                          }
                                        />
                                      );
                                    }
                                    const ap = item.approval;
                                    return (
                                      <Fragment key={ap.id}>
                                        <ApprovalCard
                                          approval={ap}
                                          conversationId={realConvId(currentConvKey) ?? ""}
                                          onResolved={onResolved}
                                          onModelSwitched={(model) => setSelectedModel(model)}
                                          onMcpServersUpdated={onMcpServersUpdated}
                                          onResumeExpected={onResumeExpected}
                                          onSwitchAndRetry={lastPromptResendable ? switchAndRetry : undefined}
                                          onAskAgain={(timedOut) => void submitPrompt(askAgainPrompt(timedOut, connectorNameMap))}
                                          onRetryFailed={(settled, keys) =>
                                            // A card's own request: it neither takes nor clears
                                            // the composer's draft and attachments.
                                            submitPrompt(retryFailedPrompt(settled, keys), { fromCard: true })
                                          }
                                        />
                                        <DecidedViaNote approval={ap} />
                                      </Fragment>
                                    );
                                  })}
                                </div>
                              ) : null}

                              <FleetNotices notices={message.notices} items={message.noticeItems} />

                              {message.memoryProposals && message.memoryProposals.length > 0 ? (
                                <MemoryProposalGroup
                                  proposals={message.memoryProposals}
                                  project={memoryProject}
                                  teamProjects={memoryTeamProjects}
                                  inTeam={inTeam}
                                  teamChatsByDefault={memoryTeamChatsByDefault}
                                  onResolved={(ids, outcome) =>
                                    patchConvMessages(currentConvKey, (messages) =>
                                      ids.reduce(
                                        (acc, id) => patchMemoryProposal(acc, id, (p) => ({ ...p, ...outcome })),
                                        messages,
                                      ),
                                    )
                                  }
                                  onSaved={() => void loadMemories()}
                                />
                              ) : null}

                              {(message.connectorReauths ?? []).map((card) => (
                                <ConnectorReauthCard
                                  key={card.id}
                                  card={card}
                                  onDismiss={() =>
                                    patchConvMessages(currentConvKey, (messages) => dismissConnectorReauth(messages, card.id))
                                  }
                                />
                              ))}

                              {(message.autoSavedMemories ?? []).map((saved) => (
                                <AutoSavedMemoryChip
                                  key={saved.id}
                                  memory={saved}
                                  onUndone={() => {
                                    patchConvMessages(currentConvKey, (messages) =>
                                      patchAutoSavedMemory(messages, saved.id, (m) => ({ ...m, undone: true })),
                                    );
                                    void loadMemories();
                                  }}
                                  onEdited={(content) => {
                                    patchConvMessages(currentConvKey, (messages) =>
                                      patchAutoSavedMemory(messages, saved.id, (m) => ({ ...m, content })),
                                    );
                                    void loadMemories();
                                  }}
                                />
                              ))}

                              {/* When the reply was finished. Not while it streams:
                                  there is no finished time yet. */}
                              {message.state === "done" ? <MessageTime at={message.createdAt} /> : null}

                              {message.state === "done" && message.content ? (
                                <div className="reply-actions">
                                  <CopyButton
                                    text={message.content}
                                    variant="action"
                                    getHtml={(btn) => {
                                      const body = btn
                                        ?.closest("article")
                                        ?.querySelector("[data-assistant-reply-body]");
                                      return body ? serializeElementForClipboard(body) : null;
                                    }}
                                  />
                                  {!message.cancelled && !message.failed && canRetryLast ? (
                                    <button
                                      type="button"
                                      className="reply-action"
                                      title={tr("Ask again and replace this reply")}
                                      onClick={() => void regenerateLastAssistant(lastTurnPromptId)}
                                    >
                                      {tr("Regenerate")}
                                    </button>
                                  ) : null}
                                  {/* Copy and Regenerate stay in view; on a phone the
                                      rest open from a "more actions" menu, so the row
                                      is one line instead of six text links wrapped
                                      over two. */}
                                  <ReplyMoreActions>
                                  {/* One click from "that's wrong" to a stronger answer
                                      (docs/CHAT-ESCALATION.md): the same retry, on the
                                      advanced model, which the conversation then keeps.
                                      The model is passed explicitly because the switch
                                      below has not re-rendered selectedModel yet. Hidden
                                      while a switch card is pending: the card's Switch &
                                      retry resolves it, this would orphan it. */}
                                  {!message.cancelled && !message.failed && canRetryLast && canRetryWithAdvanced && selectedModel !== currentAdvancedModel() && !switchSuggestionPending ? (
                                    <button
                                      type="button"
                                      className="reply-action"
                                      title={tr("Run your last message again on the fallback model, and keep it for this chat")}
                                      data-testid="retry-with-advanced"
                                      onClick={() => {
                                        const advanced = currentAdvancedModel();
                                        setSelectedModel(advanced);
                                        void retryLastUserMessage({ model: advanced, messageId: lastTurnPromptId });
                                      }}
                                    >
                                      <ReplyActionBody
                                        icon="model"
                                        label={rich("Retry with {0}", shortModelName(currentAdvancedModel()))}
                                        hint={tr("Run your last message again on the fallback model, and keep it for this chat")}
                                      />
                                    </button>
                                  ) : null}
                                  {/* Fork the conversation at this (persisted) message into a
                                      new thread (#454). Only persisted messages carry a dbId;
                                      in-flight ones can't be a branch point yet. */}
                                  {message.dbId && !isStreaming ? (
                                    <button
                                      type="button"
                                      className="reply-action"
                                      title={tr("Start a new chat from this point and keep this one as it is")}
                                      onClick={() => void branchFromMessage(message)}
                                    >
                                      <ReplyActionBody
                                        icon="message"
                                        label={tr("Branch")}
                                        hint={tr("Start a new chat from this point and keep this one as it is")}
                                      />
                                    </button>
                                  ) : null}
                                  {/* The capture point for a session worth keeping. It sits
                                      with Copy/Branch because that is where the reader already
                                      is when they decide so — the same action from the sidebar
                                      kebab needs the chat found and hovered first. It saves the
                                      WHOLE chat as a workflow template, not this one exchange:
                                      the reply is where the user is standing, not the scope. */}
                                  {!isStreaming && isConversationOwner ? (
                                    <button
                                      type="button"
                                      className="reply-action"
                                      title={tr("Save this whole chat as a reusable workflow")}
                                      onClick={() => savePromptFromMessage()}
                                    >
                                      <ReplyActionBody
                                        icon="book"
                                        label={tr("Save as workflow")}
                                        hint={tr("Save this whole chat as a reusable workflow")}
                                      />
                                    </button>
                                  ) : null}
                                  {/* Capture what the agent just said, without
                                      having to compose a "remember this" turn
                                      for it. Same destination model as the
                                      approval card, so there is one thing to
                                      learn (Item D1). */}
                                  {!isStreaming ? (
                                    <SaveToMemoryAction
                                      content={message.content}
                                      project={memoryProject ?? null}
                                      onSaved={() => void loadMemories()}
                                    />
                                  ) : null}
                                  </ReplyMoreActions>
                                </div>
                              ) : null}
                            </div>
                          </div>
                          )}
                        </div>
                      </article>
                            );
                          }}
                        </VirtualTranscriptRow>
                      );
                    })}
                  </div>
                  <div ref={streamEndRef} />
                </div>
              )}
            </div>
          </section>
          </GenUiContext.Provider>
  );
}

// ── One user turn: the bubble, and anything attached to it ───────────────
//
// Exactly two things: what the user typed (inside the bubble) and what fleet
// added on their behalf (outside it, as a collapsed note). Keeping the split
// here — rather than inside UserBubble — is the point: the bubble's markup is
// "the sender's words", and nothing that isn't may enter it.
//
// Exported for tests: the transcript itself is virtualized, and jsdom performs
// no layout, so the row that would render this never mounts there.
export const UserTurn = memo(function UserTurn({
  message,
  isLastUser,
  isStreaming,
  resendBlocked = false,
  editRequestSignal,
  onResend,
  onResendMessage,
  composerRef,
}: {
  message: Message;
  isLastUser: boolean;
  isStreaming: boolean;
  // A resend would be refused now: the editor keeps the edit, Resend is off.
  resendBlocked?: boolean;
  editRequestSignal: number;
  onResend?: (edited: string) => void;
  onResendMessage?: (messageId: number, edited: string) => void | Promise<void>;
  // The chat's composer, where a resend from the keyboard leaves the focus.
  composerRef?: RefObject<HTMLTextAreaElement | null>;
}) {
  // A message that never reached the server was not sent, so it has no send
  // time to show beside its "not sent" notice.
  const sentAt = message.notSent ? undefined : message.createdAt;
  if (message.kind === APPROVAL_RESUME_KIND) {
    // fleet's own input for a turn it started after an approval card was
    // settled: a notice, never the user's bubble, and no Edit.
    return (
      <>
        <AutoContinueNotice text={message.content} />
        <MessageTime at={message.createdAt} />
        <InjectedContextNote text={message.injectedContext} />
      </>
    );
  }
  if (message.kind === CHAT_PATROL_KIND) {
    // fleet's own input for an automatic in-chat patrol or timer turn:
    // rendered as a patrol notice banner rather than a user bubble.
    return (
      <>
        <PatrolTurnNotice text={message.content} />
        <MessageTime at={message.createdAt} />
        <InjectedContextNote text={message.injectedContext} />
      </>
    );
  }
  if (message.kind === ADMIN_MESSAGE_KIND) {
    // A message an administrator sent with the admin tools (ADR-0115): not
    // the owner's words, so it is labelled with who sent it and offers no Edit.
    return (
      <>
        <AdminMessageNotice sender={message.senderEmail} text={message.content} />
        <MessageTime at={message.createdAt} />
        <InjectedContextNote text={message.injectedContext} />
      </>
    );
  }
  const { sub: submission, reply } = answerOf(message);
  if (submission) {
    // A card submission: show the answers by label, not the JSON the model
    // reads. No Edit — the card's own "Edit and resend" is the way to amend.
    // Attachments staged in the composer ride along on a card answer too, so
    // their receipt note is shown here exactly as under a typed message.
    return (
      <>
        <SubmissionBubble submission={submission} raw={message.content} notSent={message.notSent} message={message} />
        <MessageTime at={sentAt} align="end" />
        <InjectedContextNote text={message.injectedContext} />
      </>
    );
  }
  if (reply) {
    return (
      <>
        <ReplyBubble reply={reply} notSent={message.notSent} message={message} />
        <MessageTime at={sentAt} align="end" />
        <InjectedContextNote text={message.injectedContext} />
      </>
    );
  }
  return (
    <>
      <UserBubble
        message={message}
        isLastUser={isLastUser}
        isStreaming={isStreaming}
        resendBlocked={resendBlocked}
        editRequestSignal={editRequestSignal}
        onResend={onResend}
        onResendMessage={onResendMessage}
        composerRef={composerRef}
      />
      <MessageTime at={sentAt} align="end" />
      {/* Below the bubble because that is where it sat in the prompt: fleet
          appends its context after the user's text. Renders nothing at all
          when the turn has none — including every row written before
          migration 056, whose blocks are still inside `message.content` and
          therefore still render inside the bubble. We do not try to parse
          them back out: a half-parsed historical bubble is worse than an
          honest one. */}
      <InjectedContextNote text={message.injectedContext} />
    </>
  );
});

// ── User bubble with inline edit ─────────────────────────────────────────
//
// The most-recent user message gets an "Edit" affordance. Editing submits
// a replacement and truncates the prior turn on the server so the assistant
// regenerates from the edit. Older user turns are read-only to keep the
// transcript coherent.

function UserBubble({
  message,
  isLastUser,
  isStreaming,
  resendBlocked,
  editRequestSignal,
  onResend,
  onResendMessage,
  composerRef,
}: {
  message: Message;
  isLastUser: boolean;
  isStreaming: boolean;
  // The resend would be refused (the selected model is unavailable, the
  // viewer is not loaded yet, a turn is running). Closing the editor then
  // would lose the edit: leaving edit mode restores message.content.
  resendBlocked: boolean;
  // Keyboard `e` shortcut (#306): a bumped nonce asks this bubble to enter edit
  // mode. Only the last user message ever receives a non-zero value. 0 = no
  // request.
  editRequestSignal: number;
  onResend?: (edited: string) => void;
  onResendMessage?: (messageId: number, edited: string) => void | Promise<void>;
  composerRef?: RefObject<HTMLTextAreaElement | null>;
}) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(message.content);
  const [expanded, setExpanded] = useState(false);
  const bubbleId = useId();
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);

  // Keep the draft in sync with the canonical message content whenever we're
  // NOT actively editing. This is the classic "reset local state when a prop
  // changes" case. React's recommended fix is to adjust state *during render*
  // (tracking the values that should trigger a reset) rather than in an
  // effect — that avoids the extra render an effect-driven setState costs and
  // keeps it off the synchronous effect phase. We watch both `editing` (so
  // leaving edit mode restores the canonical text) and `message.content` (so
  // an out-of-band update to a not-being-edited message resyncs). In-progress
  // edits are never clobbered because the reset only fires while not editing.
  const [lastSyncedContent, setLastSyncedContent] = useState(message.content);
  const [wasEditing, setWasEditing] = useState(editing);
  if (!editing && (message.content !== lastSyncedContent || wasEditing)) {
    if (message.content !== lastSyncedContent) {
      setExpanded(false);
    }
    setDraft(message.content);
    setLastSyncedContent(message.content);
    setWasEditing(false);
  } else if (editing !== wasEditing) {
    setWasEditing(editing);
  }

  // On enter into edit mode: focus + cursor at end so a long message
  // is ready to extend, not select-all. Width/height auto-sizing is
  // handled below by the invisible text mirror in the edit-mode JSX
  // — no JS height math needed.
  useEffect(() => {
    if (!editing) return;
    const el = textareaRef.current;
    if (!el) return;
    el.focus();
    el.setSelectionRange(el.value.length, el.value.length);
  }, [editing]);

  const startEdit = () => setEditing(true);
  // Ended from the keyboard or its own buttons, the editor hands the focus
  // back to Edit: it goes, and the focus would go with it, to the page
  // (focusAfterEdit.ts). A resend starts a new turn, which hides Edit until
  // it is done: from the keyboard (Enter, or Resend pressed with a key), the
  // focus goes on to the composer, for what comes next. A tap or a click on
  // Resend leaves it, so a phone's keyboard does not open for nothing.
  const editButtonRef = useRef<HTMLButtonElement | null>(null);
  const editFocusBack = useFocusBackAfterEdit(editing, () => editButtonRef.current);
  const composerFocusAfter = useFocusBackAfterEdit(editing, () => composerRef?.current);

  // React to the keyboard `e` shortcut: enter edit mode when the parent bumps
  // editRequestSignal. Gated the same way the Edit button is (last user turn,
  // not mid-stream). We compare against the last-seen nonce *during render* —
  // the same "reset state when a prop changes" pattern used for draft above —
  // so it fires once per request without a setState-in-effect cascade.
  const [seenEditSignal, setSeenEditSignal] = useState(editRequestSignal);
  if (editRequestSignal !== seenEditSignal) {
    setSeenEditSignal(editRequestSignal);
    if (editRequestSignal > 0 && isLastUser && !isStreaming && !editing) {
      setEditing(true);
    }
  }

  // An editor held open while a newer turn ran is no longer on the last
  // prompt, and Edit re-sends only that one (the server deletes the last
  // user turn), so it can no longer go; the edit stays to copy or cancel.
  const resendRefused = resendBlocked || !isLastUser;

  const cancelEdit = () => {
    editFocusBack();
    setEditing(false);
    setDraft(message.content);
  };
  const saveEdit = (byKeyboard: boolean) => {
    if (!draft.trim() || draft === message.content) {
      cancelEdit();
      return;
    }
    // Refused where it is asked: the edit stays open, as the composer keeps
    // its text behind a disabled Send, and goes once sending is allowed.
    if (resendRefused) return;
    if (byKeyboard) composerFocusAfter();
    setEditing(false);
    if (onResendMessage) {
      void onResendMessage(message.id, draft);
    } else if (onResend) {
      onResend(draft);
    }
  };

  if (editing) {
    return (
      // items-end keeps both the bubble AND the action row right-anchored
      // inside the parent's max-w-[88%] cap, matching the idle bubble's
      // right alignment.
      <div className="flex flex-col items-end gap-1.5">
        {/* Bubble. inline-grid + invisible text mirror sizes the wrapper */}
        {/* to whichever child is wider/taller — so the bubble hugs its  */}
        {/* content the way an idle bubble does, but with a live         */}
        {/* React-controlled textarea overlaid on top. As you type, the  */}
        {/* mirror's text grows and the wrapper grows with it; the       */}
        {/* textarea fills the same grid cell so the user only ever sees */}
        {/* one bubble.                                                  */}
        <div className="relative inline-grid min-w-0 max-w-full rounded-[1.1rem] bg-[var(--chat-bubble-user)] px-3 py-2.5 text-[0.875rem] leading-[1.55] ring-1 ring-[var(--color-accent)] sm:rounded-[1.25rem] sm:px-4 sm:py-3 sm:text-[0.9375rem] sm:leading-[1.65]">
          <span
            aria-hidden="true"
            // Trailing space matters: when the draft ends with '\n', the
            // mirror would otherwise collapse its last line and the
            // textarea's cursor would render outside the bubble.
            // overflow-wrap:anywhere mirrors the idle bubble's wrap rule.
            className="invisible whitespace-pre-wrap [overflow-wrap:anywhere] [grid-area:1/1]"
          >
            {draft + " "}
          </span>
          <textarea
            ref={textareaRef}
            // What a background reload of the chat waits for (catchUp in
            // chat-experience.tsx).
            data-prompt-editor=""
            // m-0 + border-0 + p-0 strip the textarea's UA defaults so it
            // aligns pixel-for-pixel with the mirror. Padding/font/leading
            // live on the wrapper; both children inherit them.
            className="m-0 block w-full resize-none border-0 bg-transparent p-0 leading-[inherit] text-inherit text-[var(--color-text-primary)] outline-none placeholder:text-[var(--color-text-muted)] [grid-area:1/1]"
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && !e.shiftKey) {
                e.preventDefault();
                saveEdit(true);
              } else if (e.key === "Escape") {
                e.preventDefault();
                cancelEdit();
              }
            }}
          />
        </div>
        <div className="flex items-center gap-2">
          {/* Keyboard hint — desktop only; phones don't have these  */}
          {/* keys and the row is tight on width.                    */}
          <span className="hidden text-[0.65rem] text-[var(--color-text-muted)] sm:inline">
            {/* "↵" is for the eye; a screen reader is told the key's name. */}
            {rich("{0} to send", (
              <kbd className="font-mono">
                <span aria-hidden="true">↵</span>
                <span className="sr-only">{tr("Enter")}</span>
              </kbd>
            ))}
            <span className="opacity-60"> · </span>
            {rich("{0} to cancel", <kbd className="font-mono">{tr("Esc")}</kbd>)}
          </span>
          <button
            type="button"
            className="text-[0.72rem] text-[var(--color-text-muted)] transition hover:text-[var(--color-text-primary)]"
            onClick={cancelEdit}
          >
            {tr("Cancel")}</button>
          <button
            type="button"
            className="inline-flex items-center gap-1 rounded-[var(--radius-md)] bg-[var(--color-text-primary)] px-3 py-1 text-[0.72rem] font-medium text-[var(--color-surface-1)] transition hover:opacity-80 disabled:cursor-not-allowed disabled:opacity-30"
            disabled={resendRefused || !draft.trim() || draft === message.content}
            // A click a key made (Enter, Space) has no pointer count.
            onClick={(e) => saveEdit(e.detail === 0)}
          >
            {tr("Resend")}
          </button>
        </div>
      </div>
    );
  }

  const isCollapsible = message.content.length > USER_BUBBLE_COLLAPSE_CHARS;
  const displayedContent =
    isCollapsible && !expanded
      ? truncateUserPreview(message.content)
      : message.content;

  return (
    <div>
      {message.senderEmail ? (
        <div
          data-testid="user-message-sender"
          className="mb-1 flex justify-end text-[0.68rem] font-medium text-[var(--color-text-muted)]"
        >
          <span>{message.senderEmail}</span>
        </div>
      ) : null}
      {/* [overflow-wrap:anywhere] (not Tailwind's break-words = break-word)
          lets the bubble's intrinsic min-width drop to a single character,
          so a pasted long URL/token wraps inside the max-w-[88%] cap
          instead of pushing the bubble past the chat column on mobile. */}
      <div
        // The sender's words, and nothing else. The testid exists so that
        // invariant is assertable: injected context must never be inside this
        // element (QA finding #6).
        id={bubbleId}
        dir="auto"
        data-testid="user-message-bubble"
        className="user-bubble min-w-0 [overflow-wrap:anywhere] rounded-[1.1rem] bg-[var(--chat-bubble-user)] px-3 py-2.5 text-[0.875rem] leading-[1.55] text-[var(--color-text-primary)] sm:rounded-[1.25rem] sm:px-4 sm:py-3 sm:text-[0.9375rem] sm:leading-[1.65]"
      >
        <MessageMarkdown content={displayedContent} />
      </div>
      {isCollapsible || (isLastUser && !isStreaming) ? (
        // "Edit" (and "Show full message" for huge pastes) in an in-flow
        // footer row, mirroring the assistant side's Copy / Regenerate footer
        // (same text-[0.7rem] + touch-target style). justify-end keeps it
        // right-anchored under the right-aligned user bubble. Being in normal
        // flow — not absolute — is deliberate: the old absolute pencil drifted
        // over the next message on mobile because its offset competed with the
        // inter-message gap. A flow element just sits under its own bubble at
        // every viewport. The 40px touch-target min-height gives a reliable
        // tap area on phones.
        // aria-label is the bare verb "Edit" so the accessible name stays a
        // single canonical token (e2e tests + screen readers).
        <div className="mt-1.5 flex items-center justify-end gap-3 text-[0.7rem]">
          {isCollapsible ? (
            <button
              type="button"
              data-testid="user-message-expand"
              aria-expanded={expanded}
              aria-controls={bubbleId}
              className="touch-target font-medium text-[var(--color-accent)] hover:underline"
              onClick={() => setExpanded((prev) => !prev)}
            >
              {expanded
                ? tr("Show less")
                // never-one: collapsible past USER_BUBBLE_COLLAPSE_CHARS (4000).
                : tr("Show full message ({0} chars)", [message.content.length.toLocaleString(getLanguage())])}
            </button>
          ) : null}
          {isLastUser && !isStreaming ? (
            <button
              ref={editButtonRef}
              type="button"
              aria-label={tr("Edit")}
              title={tr("Edit message")}
              className="touch-target text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)]"
              onClick={startEdit}
            >
              {tr("Edit")}
            </button>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

// ── Reasoning block ──────────────────────────────────────────────────────
//
// Renders the model's streamed reasoning — and, labelled "Working notes", a
// live turn's narration between tool calls. Only mounted when the global
// "Show details" toggle (showStats) is on — so the user opted into seeing
// the thinking, and we default to expanded. Users can still click the
// header to collapse a noisy block manually.

function ReasoningBlock({ text, label = tr("Thinking") }: { text: string; label?: string }) {
  const [expanded, setExpanded] = useState(true);

  return (
    <div className="rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[color-mix(in_srgb,var(--color-overlay-soft)_68%,transparent)] px-3 py-2 text-[0.78rem] leading-[1.55] text-[var(--color-text-secondary)] sm:text-[0.82rem]">
      <button
        type="button"
        className="flex w-full items-center justify-between gap-3 text-start"
        onClick={() => setExpanded((v) => !v)}
        aria-expanded={expanded}
      >
        <span className="text-[0.68rem] font-medium uppercase tracking-[0.08em] text-[var(--color-text-muted)]">
          {label}
        </span>
        <span className="text-[0.68rem] text-[var(--color-text-muted)]">
          {expanded ? tr("Hide") : tr("Show")}
        </span>
      </button>
      {expanded ? (
        <div dir="auto" className="mt-2">
          <MessageMarkdown content={text} />
        </div>
      ) : null}
    </div>
  );
}

// SummarizeProgressCard renders during compaction so the user sees
// the model's summary materialize in real-time instead of staring at
// a frozen spinner. Compaction can take 30-60s on a long chat (it's
// a single large completion across the whole history) — without a
// visible signal of progress, the wait reads as "broken UI".
//
// Three pieces of state-of-mind UX:
//   - Animated logo + label so it's obvious the system is working.
//   - Elapsed-time counter ticking up so the user can gauge how long
//     they've been waiting (and see that progress is actually happening
//     vs. a hung request).
//   - The streaming summary text appears in the body of the card,
//     same as a normal assistant message — turns the wait into "the
//     model is writing, watch it write".
function SummarizeProgressCard({
  startedAt,
  streamingText,
}: {
  startedAt: number | null;
  streamingText: string;
}) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (startedAt === null) return;
    const id = window.setInterval(() => setNow(Date.now()), 500);
    return () => window.clearInterval(id);
  }, [startedAt]);
  const elapsedSeconds = startedAt ? Math.max(0, Math.floor((now - startedAt) / 1000)) : 0;

  return (
    <div className="rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[color-mix(in_srgb,var(--color-overlay-soft)_72%,transparent)] px-4 py-3 text-[var(--color-text-primary)]">
      <div className="flex items-center gap-3">
        <LoadingLogo size={22} />
        <div className="flex min-w-0 flex-1 flex-col">
          <span className="text-[0.78rem] font-medium uppercase tracking-[0.08em] text-[var(--color-text-muted)]">
            {tr("Summarizing earlier messages")}
          </span>
          <span className="text-[0.72rem] text-[var(--color-text-muted)]">
            {tr("Replacing earlier messages with a short summary so the chat can keep going.")}
          </span>
        </div>
        <span
          className="shrink-0 rounded-full bg-[var(--color-overlay-strong)] px-2 py-0.5 text-[0.7rem] tabular-nums text-[var(--color-text-secondary)]"
          aria-live="polite"
        >
        {rich("{0}s", elapsedSeconds)}
      </span>
      </div>
      {streamingText ? (
        <div dir="auto" className="mt-3 grid gap-2 border-t border-[var(--color-border)] pt-3 text-[0.85rem] leading-[1.55] text-[var(--color-text-primary)]">
          <MessageMarkdown content={streamingText} />
        </div>
      ) : null}
    </div>
  );
}


// ── The reply footer's secondary actions ─────────────────────────────────
//
// Copy and Regenerate are what a reader reaches for on every reply; Retry
// with, Branch, Save as workflow and Save to memory are occasional. On a
// desktop they all sit in one row and this wrapper adds nothing. On a phone
// six text actions wrapped over two rows, so there the occasional ones move
// into a menu: a "more actions" button beside Copy / Regenerate opens a sheet
// (the same surface the composer's own More options menu uses), where each
// action is a row with an icon, its label and a line saying what it does — a
// phone has no tooltips to say it otherwise. The sheet opens ABOVE the reply
// it belongs to, so the reply stays readable while its actions are chosen
// (placeReplyMenu has the fallbacks).
//
// The sheet is portalled to <body>: a transcript row is positioned with a
// transform, which would capture a position:fixed child. It stays mounted
// (hidden) while closed, so an action's own state — "Saved ✓" — survives
// reopening. Renders nothing when no secondary action applies (a streaming or
// cancelled reply).

// placeReplyMenu picks the sheet's top edge (viewport px). In order:
//   1. above the reply, when the whole sheet fits between the transcript's
//      top edge and the reply — the reply and its action row stay uncovered;
//   2. otherwise below the reply's action row, when it fits above the composer;
//   3. otherwise (a reply taller than the screen, its actions at the bottom)
//      above the action row, kept inside the transcript — the one case where
//      the end of the reply is covered, because nowhere else is on screen.
export function placeReplyMenu(m: {
  messageTop: number;
  rowTop: number;
  rowBottom: number;
  menuHeight: number;
  limitTop: number;
  limitBottom: number;
  gap: number;
}): number {
  const above = m.messageTop - m.gap - m.menuHeight;
  if (above >= m.limitTop) return above;
  const below = m.rowBottom + m.gap;
  if (below + m.menuHeight <= m.limitBottom) return below;
  return Math.max(m.limitTop, Math.min(m.rowTop - m.gap - m.menuHeight, m.limitBottom - m.menuHeight));
}

export function ReplyMoreActions({ children }: { children: ReactNode }) {
  const narrowScreen = useNarrowScreen();
  const count = Children.toArray(children).length;
  // Off a phone the actions sit inline while the row holds them, and fold
  // into the same menu when it does not: a small window, or a mid-sized one
  // with the sidebar open, has a column too narrow for six labels (longer
  // still in Spanish, or with a long model name). The row never wraps
  // (.reply-actions), so "does not fit" is simply the row overflowing; the
  // width it needed is kept, and the actions return inline once the row is
  // that wide again.
  const [neededWidth, setNeededWidth] = useState<number | null>(null);
  const probeRef = useRef<HTMLSpanElement | null>(null);
  // A different set of actions needs a different width: measure afresh.
  // (Render-time reset, so the stale verdict never paints.)
  const [seenCount, setSeenCount] = useState(count);
  if (count !== seenCount) {
    setSeenCount(count);
    setNeededWidth(null);
  }
  useLayoutEffect(() => {
    if (narrowScreen) return;
    const row = probeRef.current?.closest<HTMLElement>(".reply-actions");
    if (!row) return;
    // Decided when the row's WIDTH changes, never when its content does: an
    // action that answers in place (Save to memory's destination choice, its
    // "Save failed" label) must not send itself into the menu, which would
    // remount it and lose that state.
    let lastWidth = -1;
    const check = () => {
      const width = row.clientWidth;
      if (width === 0 || width === lastWidth) return;
      lastWidth = width;
      if (neededWidth === null) {
        if (row.scrollWidth > width + 1) setNeededWidth(row.scrollWidth);
      } else if (width >= neededWidth) {
        setNeededWidth(null);
      }
    };
    check();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(check);
    observer.observe(row);
    return () => observer.disconnect();
  }, [narrowScreen, neededWidth, count]);
  const narrow = narrowScreen || neededWidth !== null;
  const [open, setOpen] = useState(false);
  // The menu belongs to the folded row. When the actions go back inline (the
  // phone turned sideways, the window widened) an open menu closes with it;
  // left open it came back unplaced, at the top of the page, the next time
  // the row folded. (Render-time, like the reset above.)
  if (!narrow && open) setOpen(false);
  const toggleRef = useRef<HTMLButtonElement | null>(null);
  const menuRef = useRef<HTMLDivElement | null>(null);
  const menuId = useId();

  // Position before paint, so the sheet never flashes somewhere else first.
  useLayoutEffect(() => {
    if (!open) return;
    const menu = menuRef.current;
    const toggle = toggleRef.current;
    if (!menu || !toggle) return;
    const gap = 8;
    const bounds = toggle.closest("section")?.getBoundingClientRect();
    const limitTop = (bounds?.top ?? 0) + gap;
    const limitBottom = (bounds?.bottom ?? window.innerHeight) - gap;
    menu.style.maxHeight = `${Math.max(120, Math.round(limitBottom - limitTop))}px`;
    // Sideways: over the reply's own column. On a phone that is the whole
    // screen less a margin; in a wider window the sheet keeps a menu's width
    // and starts at the reply's left edge instead of spanning the window.
    const article = (toggle.closest("article") ?? toggle).getBoundingClientRect();
    const width = Math.min(window.innerWidth - 2 * gap, 416);
    const left = Math.max(gap, Math.min(article.left - gap, window.innerWidth - gap - width));
    menu.style.left = `${Math.round(left)}px`;
    menu.style.width = `${Math.round(width)}px`;
    const row = toggle.getBoundingClientRect();
    const top = placeReplyMenu({
      messageTop: (toggle.closest("article") ?? toggle).getBoundingClientRect().top,
      rowTop: row.top,
      rowBottom: row.bottom,
      menuHeight: menu.offsetHeight,
      limitTop,
      limitBottom,
      gap,
    });
    menu.style.top = `${Math.round(top)}px`;
  }, [open]);

  useEffect(() => {
    if (!open) return;
    menuRef.current?.querySelector<HTMLElement>(".reply-action")?.focus({ preventScroll: true });
    // Closing without a key (a press elsewhere, the transcript scrolling):
    // if focus is on one of the menu's items it would fall to <body> when
    // they are hidden, so it goes back to the button first. A press on
    // something focusable then takes it from there as usual.
    const closeFromOutside = () => {
      if (menuRef.current?.contains(document.activeElement)) toggleRef.current?.focus({ preventScroll: true });
      setOpen(false);
    };
    const onPointerDown = (event: PointerEvent) => {
      const target = event.target as Node;
      if (menuRef.current?.contains(target) || toggleRef.current?.contains(target)) return;
      closeFromOutside();
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        // The sheet owns this Escape: the page's own shortcut for the key
        // (stop the turn, close a panel) must not fire as well.
        event.preventDefault();
        event.stopPropagation();
        setOpen(false);
        toggleRef.current?.focus();
        return;
      }
      if (event.key !== "Tab") return;
      // The sheet is portalled to <body>, so Tab from its last item would
      // carry on to the top of the page and leave it open behind. Tabbing
      // off either end closes it and returns to the button that opened it,
      // from where Tab continues through the transcript.
      const menuEl = menuRef.current;
      const active = document.activeElement;
      if (!menuEl || !active) return;
      if (!menuEl.contains(active)) {
        // Focus fell out of the open sheet: an action that answers in place
        // (Save to memory) replaces its own button with a "Saved" note, and
        // the focus it held drops to <body>. Tab from there closes the sheet
        // and lands on the button that opened it, the same as tabbing off
        // either end.
        if (active === document.body) {
          event.preventDefault();
          setOpen(false);
          toggleRef.current?.focus();
        }
        return;
      }
      const stops = Array.from(
        menuEl.querySelectorAll<HTMLElement>("button, [href], input, select, textarea, [tabindex]"),
      ).filter((el) => !el.hasAttribute("disabled") && el.tabIndex >= 0 && el.offsetParent !== null);
      const edge = event.shiftKey ? stops[0] : stops[stops.length - 1];
      if (stops.length > 0 && active !== edge) return;
      event.preventDefault();
      setOpen(false);
      toggleRef.current?.focus();
    };
    // Choosing an action closes the sheet — except one that answers in place
    // (Save to memory: its destination choice, then "Saved ✓").
    const menu = menuRef.current;
    const onMenuClick = (event: MouseEvent) => {
      const action = (event.target as HTMLElement).closest(".reply-action");
      if (!action || action.hasAttribute("data-keep-open")) return;
      // Focus goes back to the button before the sheet hides, or it would
      // fall to <body> with the hidden item. An action that opens a dialog
      // moves focus on from here, and gets it returned here on close.
      toggleRef.current?.focus({ preventScroll: true });
      setOpen(false);
    };
    // The sheet is placed against where the reply sits now; once the
    // transcript scrolls it would be pointing at the wrong place.
    const scroller = toggleRef.current?.closest("section");
    const onScroll = closeFromOutside;
    document.addEventListener("pointerdown", onPointerDown);
    // Capture phase: ahead of the page's own document-level key handlers.
    document.addEventListener("keydown", onKeyDown, true);
    menu?.addEventListener("click", onMenuClick);
    scroller?.addEventListener("scroll", onScroll, { passive: true });
    return () => {
      document.removeEventListener("pointerdown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown, true);
      menu?.removeEventListener("click", onMenuClick);
      scroller?.removeEventListener("scroll", onScroll);
    };
  }, [open]);

  if (Children.toArray(children).length === 0) return null;
  if (!narrow) {
    return (
      <>
        <span ref={probeRef} hidden />
        {children}
      </>
    );
  }
  return (
    <>
      <span ref={probeRef} hidden />
      <button
        ref={toggleRef}
        type="button"
        className="reply-action reply-more-toggle"
        aria-label={tr("More actions")}
        aria-expanded={open}
        aria-controls={menuId}
        onClick={() => setOpen((o) => !o)}
      >
        <Icon name="dots" className="size-4 rotate-90" />
      </button>
      {createPortal(
        <div
          ref={menuRef}
          id={menuId}
          role="group"
          aria-label={tr("More actions")}
          className="reply-menu"
          data-testid="reply-more-menu"
          hidden={!open}
        >
          {children}
        </div>,
        document.body,
      )}
    </>
  );
}

// ReplyActionBody is what a secondary action puts inside its button: on a
// desktop only the label shows (the stylesheet hides the rest); in the phone
// menu the icon tile and the hint line show too. The hint is aria-hidden
// because the button's title already carries the same sentence as its
// description, and it must not become part of the button's name.
export function ReplyActionBody({
  icon,
  label,
  hint,
}: {
  icon: string;
  label: ReactNode;
  hint?: string;
}) {
  return (
    <>
      <span className="reply-action-icon" aria-hidden="true">
        <Icon name={icon} className="size-3.5" />
      </span>
      <span className="reply-action-text">
        <span className="reply-action-label">{label}</span>
        {hint ? (
          <span className="reply-action-hint" aria-hidden="true">
            {hint}
          </span>
        ) : null}
      </span>
    </>
  );
}

// ── "Save" under a reply (Item D1, second path) ──────────────────────────────
//
// The approval card only appears when the MODEL proposes a memory. This is the
// other direction: the reader decides a line is worth keeping and says so, from
// where they already are. It opens the same destination picker as the card —
// one model for both paths — and only when the chat is in a project; outside
// one there is a single destination and no choice worth showing, so the button
// saves straight to personal memory.
export function SaveToMemoryAction({
  content,
  project,
  onSaved,
}: {
  content: string;
  project: MemoryProject | null;
  onSaved: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [destination, setDestination] = useMemoryDestination(project);
  const [state, setState] = useState<"idle" | "saving" | "saved" | "error">(
    "idle",
  );
  // The server's default may allow it in team chats (ADR-0129): say so.
  const [inTeamChats, setInTeamChats] = useState(false);

  const save = async (dest: MemoryDestination) => {
    if (state === "saving") return;
    setState("saving");
    try {
      const url =
        dest === "project" && project
          ? `/api/projects/${encodeURIComponent(project.id)}/memories`
          : "/api/memories";
      const res = await fetch(url, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ content, kind: "fact" }),
      });
      if (!res.ok) {
        setState("error");
        return;
      }
      const saved = (await res.json().catch(() => null)) as { team_chats?: boolean } | null;
      setInTeamChats(dest === "personal" && saved?.team_chats === true);
      setState("saved");
      setOpen(false);
      onSaved();
    } catch {
      setState("error");
    }
  };

  if (state === "saved") {
    return (
      <span className="reply-action-note">
        <ReplyActionBody
          icon="brain"
          label={inTeamChats ? tr("Saved to memories, for team chats too.") : tr("Saved ✓")}
        />
      </span>
    );
  }

  if (!project) {
    return (
      <button
        type="button"
        className="reply-action"
        data-keep-open=""
        title={tr("Save this answer to your memory")}
        onClick={() => void save("personal")}
      >
        <ReplyActionBody
          icon="brain"
          label={state === "saving" ? tr("Saving…") : state === "error" ? tr("Save failed") : tr("Save to memory")}
          hint={tr("Save this answer to your memory")}
        />
      </button>
    );
  }

  return (
    <span className="reply-save inline-flex flex-wrap items-center gap-2">
      <button
        type="button"
        aria-expanded={open}
        className="reply-action"
        data-keep-open=""
        title={tr("Save this answer as a memory")}
        onClick={() => setOpen((o) => !o)}
      >
        <ReplyActionBody
          icon="brain"
          label={state === "error" ? tr("Save failed — retry") : tr("Save to memory")}
          hint={tr("Save this answer as a memory")}
        />
      </button>
      {open ? (
        <span className="reply-save-picker inline-flex flex-wrap items-center gap-2 rounded-[0.75rem] border border-[var(--color-border)] px-2 py-1">
          <MemoryDestinationPicker
            project={project}
            value={destination}
            onChange={setDestination}
            disabled={state === "saving"}
          />
          <button
            type="button"
            className="rounded-[var(--radius-md)] bg-[var(--color-text-primary)] px-2.5 py-1 text-[0.7rem] font-medium text-[var(--color-surface-1)] transition hover:opacity-80 disabled:opacity-40"
            disabled={state === "saving"}
            onClick={() => void save(destination)}
          >
            {state === "saving" ? tr("Saving…") : tr("Save")}
          </button>
        </span>
      ) : null}
    </span>
  );
}
