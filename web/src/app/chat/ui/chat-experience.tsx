import { localizeConnector } from "@/app/lib/i18n/bundle";
import { localizeError } from "@/app/lib/i18n/errors";
import { entryHomeEligible, markEntryHomeUsed, resolveEntryHome } from "@/app/shared/sidebar/home";
import { prepareShortcut, shortcutHref } from "@/app/shared/sidebar/RailNav";
import { writeDashboardView } from "./dashboard/prefs";
import type { SidebarItem } from "@/app/shared/sidebar/layout";
import { rich } from "@/app/lib/i18n/rich";
import { t as tr, tCount } from "@/app/lib/i18n";
// NOTE (lint hygiene): this large component used to disable three React
// Compiler rules file-wide (react-hooks/set-state-in-effect,
// react-hooks/purity, react-hooks/immutability). Those disables hid real
// hook smells, so they were removed and the underlying patterns fixed
// instead: wall-clock reads go through the module-level `nowMs()` helper
// (purity); the three bootstrap mount effects were hoisted below the
// callbacks they call and call mutually-recursive callbacks through
// latest-refs (immutability + exhaustive-deps); and the few effect-phase
// setStates were moved off the synchronous render path (lazy init,
// derive-in-render, handler-side resets, or a deferred microtask). Keep this
// component clean — prefer those patterns over re-adding a rule disable.
import { signOut } from "@/app/shared/signOut";
import { getBootstrap } from "@/app/lib/bootstrap";
import type { Dispatch, SetStateAction } from "react";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { deriveConversationTitle } from "@/app/lib/title";
import {
  currentDefaultModel,
  currentTierModels,
  DEFAULT_MODEL as FALLBACK_DEFAULT_MODEL,
  labelForModel,
  pinnedLabelFor,
  pinnedPrices,
} from "@/app/lib/modelAliases";
import { computeContextUsage, type ContextUsage } from "@/app/lib/contextUsage";
import { createSSEParser } from "@/app/lib/sse";
import { conversationApiUrl } from "@/app/lib/conversationApiUrl";
import {
  createSchedule,
  deleteSchedule,
  listSchedules,
  PatrolApiError,
  runScheduleNow,
  setScheduleAction,
  updateSchedule,
  type PatrolResponse,
  type UpdateScheduleBody,
} from "@/app/shared/lib/patrolApi";
import { decideSpreadsheetNudge } from "@/app/lib/spreadsheetNudge";
import {
  DEFAULT_UPLOAD_MAX_BYTES,
  largeUploadWarning,
  screenFilesForUpload,
} from "@/app/lib/uploadLimits";
import { refreshClientConfig, useClientConfig } from "@/app/lib/useClientConfig";
import {
  filterConversations,
  visibleConversationOrder,
  PINNED_ORDER_SCOPE,
  RECENT_SORT_ITEM,
  isRecentSort,
  type RecentSort,
} from "./conversationOrganization";
import {
  useKeyboardShortcuts,
  type KeyboardShortcut,
} from "@/app/shared/hooks/useKeyboardShortcuts";
import {
  KeyboardShortcutsOverlay,
  type ShortcutHelpGroup,
} from "@/app/shared/ui/KeyboardShortcutsOverlay";
import {
  historyToMessages,
  hydrateResolvedApproval,
  awaitsDecision,
  isAssistantReply,
  isStaleScheduleList,
  parseApprovalCardData,
  parseApprovalCardSha256,
  parseApprovalNarrowable,
  resolveApprovalMode,
  type Approval,
  type ApprovalStatus,
  type ChatSchedule,
  type ConversationApprovalMode,
  type HistoryEntry,
  type MemoryProposal,
  type Message,
} from "./history";
import { parseEmailEditable } from "./emailEdit";
import { parseEmailGrantOffer } from "./emailGrant";
import { type ModelPrices } from "@/app/shared/lib/modelCost";
import {
  mcpAccountOverrides,
  parseAccountChoices,
  sameAccounts,
  selectedAccounts,
  withSelectedAccounts,
} from "./mcpAccounts";
import {
  advanceHeldMark,
  cardsMoved,
  historyMoved,
  parseHistoryMark,
  parseStoredState,
  type StoredState,
  type HistoryMark,
} from "./catchUp";
import { allocMessageIds } from "./messageIds";
import { askingAfterSends, mergeReload, parseSentInputs, splitUnsent } from "./tabOnly";
import {
  attachDeferredApprovals,
  attachTranscriptCards,
  earlierPageQuery,
  historyReadQuery,
  parseHistoryPage,
  preludeMessages,
  preludeRetiredCount,
  withEarlierPage,
  type HistoryWindow,
} from "./historyWindow";
import {
  droppedOptionalMcpServerNames,
  setOptionalMcpServersEnabled,
  enabledOptionalMcpServerNames,
  reconcileMcpAccounts,
  reconcileMcpSelection,
} from "./mcpSelection";
import { isToggleable, type PickerCategory } from "./toolsPicker";
import { useIsAdmin } from "@/app/settings/useIsAdmin";
import { bootstrapFailureDestination } from "./bootstrapFailure";
import { notifySessionExpired, recordSessionDeadlines } from "@/app/shared/sessionExpiry";
import {
  AUTONOMOUS_ACCEPTED_EVENT,
  AutonomousRiskModal,
} from "./AutonomousRiskModal";
import type { AutoSubmitPauseResult, UIAutoSubmitState } from "./genui/model";
import { isPendingKey, PENDING_CONV_KEY, realConvId } from "./workspaceHref";
import { DialogShell } from "@/app/shared/ui/DialogShell";
import { StatusChip } from "@/app/shared/ui/StatusChip";
import { Icon } from "./Icon";
import { budgetHolds, QueuedInputs } from "./QueuedInputs";
import { RunningTurnBar } from "./RunningTurnBar";
import { sentRunningTurn } from "./transcriptRows";
import {
  PatrolBanner,
  formatScheduleCadence,
  liveSchedules,
} from "./PatrolBanner";
import { noteReplyShown, refreshReadyReplies, useSeeOpenReply } from "@/app/shared/lib/readyReplies";
import { formatCountdown } from "@/app/shared/lib/timeLeft";
import { PatrolsDialog, type CreatePatrolInput } from "./PatrolsDialog";
import { readPatrolBarHidden, writePatrolBarHidden } from "./patrolBarPrefs";
import { ProjectsModal, type Project } from "./ProjectsModal";
import { ProjectHome } from "./ProjectHome";
import {
  ConversationTotalsChip,
  type PendingAttachment,
} from "./ChatChips";
import { ConversationSidebar } from "./ConversationSidebar";
import { SavePromptDialog } from "./SavePromptDialog";
import { ChatShareControls, ShareDialog } from "./ShareDialog";
import { TransferChatDialog } from "./TransferChatDialog";
import { OutputShareContext } from "./OutputShareMarkers";
import { useOutputShareStates } from "./useOutputShareStates";
import {
  fetchConversationOutputs,
  fetchTeamLinkStatus,
  isBareRequestFailure,
  shareChatWithTeam,
  sharedToast,
  teamLinkRoute,
  type BranchOrigin,
  type OutputChecklist,
  type ShareWithTeamResult,
  type TeamLinkStatus,
} from "./teamSharing";
import { TeamChatViewer } from "./TeamChatViewer";
// Team links (B22/B23), branch banners (B20) and a branch's withheld files.
import { TeamLinkNotice, type TeamLinkNoticeState } from "./TeamLinkNotice";
import { BranchOriginBanner } from "./TeamBranchBanners";
import { ExpiringChatBanner } from "./ExpiringChatBanner";
import { AdminNoteBanner, type AdminNoteState } from "./AdminNoteBanner";
import { useVisibleInterval } from "@/app/shared/hooks/useVisibleInterval";

// How often an open chat re-reads the note an administrator may have pinned.
const ADMIN_NOTE_POLL_MS = 60_000;
// How often an open chat re-reads its patrols and timers, so a change made
// anywhere else (another tab or device, the Patrols page, an administrator,
// the scheduler finishing a timer) reaches the Patrol bar without a reload.
// Between the two other open-chat polls: the team viewer's 12 s is for a
// reply someone sits waiting for, the admin note's 60 s for a note that
// rarely changes. A schedule is usually changed by the same person in
// another tab, who then looks here, so a minute is long; half a minute is a
// tenth of the shortest patrol cadence (5 minutes) for one small read per
// open, visible chat. A tab shown again reads at once.
export const SCHEDULE_POLL_MS = 30_000;
// How often an open chat with messages a budget holds looks whether they went
// on. The scheduler lets them go on its own pass, so this need not be faster.
const BUDGET_HOLD_POLL_MS = 30_000;

/** How often an idle, visible chat asks whether it moved on without this tab
 * (catchUp): a teammate's turn in a Multiplayer chat, where people wait for
 * each other's messages, or a patrol's. Any chat asks when the tab is shown
 * again. */
export const MULTIPLAYER_POLL_MS = 5_000;
export const OUTSIDE_TURN_POLL_TIMEOUT_MS = 10_000;
export const PATROL_TURN_POLL_MS = 15_000;
// Showing a tab again fires visibilitychange and focus together; the events
// of one return share one refresh. `online` is news of its own.
export const TAB_RETURN_ONCE_MS = 1_000;
// A return whose catch-up has to wait for the person (an edit is open) looks
// again this often. It asks the server nothing until they are done.
export const CATCH_UP_WAIT_MS = 2_000;
// One whose request failed (a phone's radio is often not up yet when its page
// wakes) tries again after these, then leaves it to the next return.
export const CATCH_UP_RETRY_MS = [2_000, 5_000, 15_000, 30_000];

// Whether the signed-in person has a team, as this tab knows it: "loading"
// until the account read (or the team list's own answer) says.
type TeamMembership = "loading" | "no_team" | "has_team";

// How a shared/team list is read. Only one read of each is out at a time, so
// one that never answers (a dead connection) is given up, not waited on.
const TEAM_LIST_TIMEOUT_MS = 30_000;
// How long the team list waits for the account read to say whether there is a
// team. That read has no timeout of its own and is shared, so waiting on a
// stalled one would hold up every later refresh too.
const TEAM_LOOKUP_WAIT_MS = 5_000;
const teamListRequest = (): RequestInit => ({
  cache: "no-store",
  ...(typeof AbortSignal !== "undefined" && typeof AbortSignal.timeout === "function"
    ? { signal: AbortSignal.timeout(TEAM_LIST_TIMEOUT_MS) }
    : {}),
});
// What the rail's patrol marks depend on in a chat's schedule list: which
// patrols there are, their state, cadence and health, not the countdown that
// moves on with every run.
function scheduleListKey(list: ChatSchedule[]): string {
  return JSON.stringify(
    list.map((s) => [
      s.id, s.status, s.title, s.cron_expr ?? s.cron ?? "", s.timezone ?? "", s.duration_seconds ?? 0,
      s.last_result ?? "", s.last_cause ?? "", s.pause_reason ?? "",
    ]),
  );
}
// How long to wait before each retry of a failed re-read of a chat this tab
// just archived (the request errored or the server answered non-2xx). Past
// the last one it is left to the chat's next open or reload.
const ARCHIVE_REREAD_RETRY_MS = [2_000, 5_000, 15_000];
import { expiresInDays, retentionPolicy, useNowSeconds } from "./chatRetention";
import { WithheldFilesContext } from "./LockedFiles";
import { DownloadChatDialog, type DownloadOptions } from "./DownloadChatDialog";
import { useRailCollapse, keepFocusForDrawerShortcut, sidebarIsPhoneDrawer, type RailCollapse } from "@/app/shared/ui/NavRail";
import { isInteractiveTarget } from "@/app/shared/ui/interactiveTarget";
import { useFocusBackAfterEdit } from "@/app/shared/ui/focusAfterEdit";
import { loadWorkspaceModelCatalog } from "@/app/shared/lib/workspaceModels";
import {
  catalogModelSlug,
  modelIsAvailable,
  unavailableModelMessage,
  type ModelRouting,
} from "@/app/shared/lib/modelRouting";
import { PageTopBar } from "@/app/shared/ui/PageTopBar";
import { BulkDeleteConfirmModal, type BulkSharedLoss } from "./BulkDeleteConfirmModal";
import { bulkDeleteStopsSchedulesText, chatScheduleCount, deleteStopsSchedulesText, type ChatScheduleCount } from "./chatDeleteSchedules";
import { bulkDeleteStopsRepliesText, deleteStopsReplyText } from "./chatDeleteReplies";
import {
  isReplying,
  participantReplyStopsText,
  participantReplying,
  useRunningReplies,
} from "./runningReplies";
import { ChatSchedulesContext } from "./chatPatrolCard";
import { DeleteProjectConfirmDialog } from "./DeleteProjectConfirmDialog";
import {
  decideMoveConfirm,
  MoveChatConfirmDialog,
  SharedChatLossConfirmDialog,
  type MoveConfirm,
} from "./MoveChatConfirmDialog";
// Project settings / New project (B26–B31, B27) and the move toast (B11).
import { NewProjectDialog, type NewProjectInput } from "./NewProjectDialog";
import { ProjectSettingsDialog } from "./ProjectSettingsDialog";
import { useChatToast } from "./ChatToasts";
import { RailErrorNotice, type RailErrorNoticeHandle } from "./RailErrorNotice";
import { pushCoverLayer } from "@/app/shared/ui/dialogStack";
import { useChatModelCatalog } from "./useChatModelCatalog";
import {
  afterDeleteAllUnpinned,
  countDeletedByDeleteAllUnpinned,
  deletedByDeleteAllUnpinned,
  isTemporaryChat,
} from "./deleteAllUnpinnedScope";
import { Composer } from "./Composer";
import { applyGroupRows, type AccountGroups } from "./accountGroups";
import { LINK_GROUP_RETRY_MS, linkGroupOutcome, parseLinkGroup } from "./linkAccountGroup";
import { mergeComposerSkills, type SkillInfo } from "./skillSlash";
import { ChatTranscript } from "./ChatTranscript";
import {
  ConnectorNamesContext,
  DefaultAccountLabelsContext,
  connectorNames,
  defaultAccountLabels,
} from "./approvalToolLabel";
import { usePerConvComposerState } from "./usePerConvComposerState";
import { useTurnStreamState } from "./useTurnStreamState";
import {
  approvalResumeFollowExecutingMs,
  approvalResumeFollowSettledMs,
  useTurnStream,
  type TurnStreamDeps,
  type UseTurnStream,
} from "./useTurnStream";
import { readChatSession, writeChatSession } from "./chatSessionStore";
import { takeChatHandoff, type ChatHandoff } from "@/app/shared/sidebar/chatHandoff";
import { useSidebar } from "@/app/shared/sidebar/store";
import { useOnePaneScreen } from "./useNarrowScreen";
import { rememberSidebarLibrary } from "@/app/shared/sidebar/useSidebarLibrary";
import { markPatrolsSeen, patrolsChanged } from "@/app/shared/sidebar/targets";
import { boardManifest } from "./dashboard/board";
import { DashboardTranscriptContext } from "./dashboard/context";
import { DashboardBoard, DashboardHud } from "./dashboard/DashboardView";
import { useDashboardViewState } from "./dashboard/useDashboardViewState";
import { SidePanelContext } from "./sidepanel/context";
import { SidePanel } from "./sidepanel/SidePanel";
import { useSidePanel } from "./sidepanel/useSidePanel";
import type { UserPersonaOption } from "./userPersonas";
import { personaLabel } from "./userPersonas";
import { readPref, writePref } from "@/app/shared/lib/storage";
import { copyRichText, copyText } from "@/app/shared/lib/clipboard";
import { serializeElementForClipboard } from "@/app/shared/lib/cleanCopy";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { filenameFrom, saveBlob } from "@/app/shared/lib/downloadFile";
import { startVisibleInterval } from "@/app/shared/lib/visibleInterval";
import { fetchMe, invalidateMe } from "@/app/shared/lib/account";
import { createCoalescer } from "@/app/shared/lib/coalesce";
import { prefersReducedMotion, requestFollowBottom } from "./stickToBottom";
import { keepLiveNotes, patchAutoSavedMemory, patchMemoryProposal } from "./transcriptCards";
import { useChatMemories } from "./useChatMemories";
import { MemoryManagerDialog, MemoryPromoteDialog } from "./MemoryManagerDialog";
import { isAbortError } from "@/app/shared/hooks/useCancellableFetch";

// Wall-clock read, isolated in a module-level helper. The async stream
// handlers below run during a render pass (the React Compiler's lint rules
// treat their bodies as render-reachable), so a bare `Date.now()` there
// trips react-hooks/purity. Routing the read through a named module-scope
// function keeps the impurity out of the component body without changing
// behavior — these timestamps are only used for elapsed-time math and as
// monotonic-ish local message ids, never as render-affecting derived state.
const nowMs = (): number => Date.now();

const hasAcceptedMessages = (msgs: readonly Message[] | undefined): boolean =>
  Boolean(
    msgs &&
      (msgs.some(
        (m) => (m.role === "user" && !m.notSent) || m.dbId !== undefined,
      ) ||
        (msgs.length > 0 && !msgs.some((m) => m.role === "user"))),
  );

// ── types ────────────────────────────────────────────────────────────────
//
// Core message types live in ./history.ts so they can be unit-tested under
// vitest without pulling in React. We re-use them here.

export type ConversationSummary = {
  id: string;
  title: string;
  persona: string;
  model: string;
  pinned: boolean;
  updated_at: number;
  // When the chat was started (unix seconds); the rail's "Newest first" sort reads it.
  created_at?: number;
  // Lockdown is set once at conversation creation. When true, the
  // backend forces a per-turn container sandbox and restricts model
  // slugs to the server's lockdown allow-list. Drives the lock-icon
  // badge in the sidebar + chat header and filters the model picker.
  lockdown?: boolean;
  // archived_at is null for active conversations and a unix timestamp for
  // archived ones (#282). Archived conversations live in the collapsed
  // "Archived" sidebar section, not the main list.
  archived_at?: number | null;
  // labels is the conversation's tag set (#279) — up to 10, 32 chars each,
  // colored by name-hash. Undefined/empty = unlabeled.
  labels?: string[];
  // pending_approval_count is the count of non-expired pending approval cards
  // waiting on the signed-in user in this conversation.
  pending_approval_count?: number;
  // share_token is the public read-only share token (#226). Empty/undefined =
  // not shared; non-empty = a link badge shows in the sidebar and the Share
  // dialog offers Copy link / Stop sharing. The owner's own GET
  // /conversations carries it.
  share_token?: string;
  // team_visible is the OTHER share scope (ADR-0013 / ADR-0057): the owner
  // opted this chat into read-only visibility for their team. Independent of
  // share_token — a chat can be link-shared, team-shared, both, or neither,
  // and the rail badges them distinctly because the audiences differ.
  team_visible?: boolean;
  // has_schedule: an armed or paused patrol or timer keeps this chat from the
  // retention sweep (the owner's own listing only).
  has_schedule?: boolean;
  // multiplayer opts this chat into live collaborative multiplayer mode where
  // teammates and explicitly added participants can send messages directly.
  multiplayer?: boolean;
  multiplayer_participants?: string[];
  multiplayer_excluded?: string[];
  user_email?: string;
  // project_id binds the conversation to a project/space (#509). Set at
  // creation or by re-filing (drag onto a rail project / kebab "Move to
  // project"). In the rail a project conversation lives only under its
  // project, not in Pinned/Chats.
  project_id?: string;
  // auto_approve / approval_mode set this conversation's tool approval posture.
  auto_approve?: boolean;
  approval_mode?: ConversationApprovalMode;
};

export type ServerConfig = {
  // lockdownAvailable: lockdown UI should be exposed (sandbox image
  // configured on the server). When false, no lockdown button at all.
  lockdownAvailable: boolean;
  // lockdownOnly: every chat is forcibly lockdown — hide the regular
  // "+" button, only show the lockdown one. For sensitive deploys.
  lockdownOnly: boolean;
  lockdownAllowedModels: string[];
  // uploadMaxBytes: the server's per-file /attachments cap
  // (FLEET_UPLOAD_MAX_BYTES). The composer screens picked files against
  // it so oversize files are refused immediately with an explanation
  // instead of failing after a full upload round-trip.
  uploadMaxBytes: number;
  // conversationTtlDays: days of inactivity before a temporary chat is
  // deleted (CONVERSATION_TTL_DAYS), for the rail's wording. Absent on an
  // older server, where the rail states the default.
  conversationTtlDays?: number;
  // conversationExpiryWarningDays: how many days before that deletion a chat
  // is flagged (0 = no warning). conversationUnpinnedCap: the most temporary
  // chats one person keeps. Both for the rail's and the chat's notices
  // (chatRetention.ts); absent on a server that does not say.
  conversationExpiryWarningDays?: number;
  conversationUnpinnedCap?: number;
  teamChatsSharedByDefault?: boolean;
  autonomousAccepted?: boolean;
  autonomousPolicyVersion?: number;
  // The reader has linked a chat app (docs/SLACK-APPROVALS.md), so a card on
  // screen can be answered outside every browser.
  approvalMessengers?: boolean;
};

// parseServerConfigPayload maps GET /api/server-config onto ServerConfig.
// Shared by the mount-time fetch and the live refreshes (tab return, network
// return, a model-tier change), so every path reads the payload identically.
export function parseServerConfigPayload(cfg: {
  lockdown_available?: boolean;
  lockdown_only?: boolean;
  lockdown_allowed_models?: string[] | null;
  upload_max_bytes?: number;
  conversation_ttl_days?: number;
  conversation_expiry_warning_days?: number;
  conversation_unpinned_cap?: number;
  team_chats_shared_by_default?: boolean;
  autonomous_accepted?: boolean;
  autonomous_policy_version?: number;
  approval_messengers?: boolean;
}): ServerConfig {
  return {
    lockdownAvailable: cfg.lockdown_available === true,
    lockdownOnly: cfg.lockdown_only === true,
    lockdownAllowedModels: cfg.lockdown_allowed_models ?? [],
    conversationTtlDays:
      typeof cfg.conversation_ttl_days === "number" && cfg.conversation_ttl_days > 0
        ? cfg.conversation_ttl_days
        : undefined,
    // 0 is a real value here (the warning is off), so only a missing or
    // negative number falls back to the client default.
    conversationExpiryWarningDays:
      typeof cfg.conversation_expiry_warning_days === "number" && cfg.conversation_expiry_warning_days >= 0
        ? cfg.conversation_expiry_warning_days
        : undefined,
    conversationUnpinnedCap:
      typeof cfg.conversation_unpinned_cap === "number" && cfg.conversation_unpinned_cap > 0
        ? cfg.conversation_unpinned_cap
        : undefined,
    // Older servers don't advertise the cap — keep the client-side default
    // rather than treating it as 0.
    uploadMaxBytes:
      typeof cfg.upload_max_bytes === "number" && cfg.upload_max_bytes > 0
        ? cfg.upload_max_bytes
        : DEFAULT_UPLOAD_MAX_BYTES,
    teamChatsSharedByDefault: cfg.team_chats_shared_by_default === true,
    autonomousAccepted: cfg.autonomous_accepted === true,
    autonomousPolicyVersion:
      typeof cfg.autonomous_policy_version === "number"
        ? cfg.autonomous_policy_version
        : undefined,
    approvalMessengers: cfg.approval_messengers === true,
  };
}

export type PendingDeleteConversation = {
  id: string;
  title: string;
};

// What "Save as workflow…" is aimed at. Both entry points — the conversation
// kebab and the action under a finished reply — save the WHOLE chat: the value
// of a good session is the procedure it worked out, and a single exchange
// keeps the answer while losing the method.
export type PromptSaveTarget = {
  id: string;
  title: string;
};

type PersonasResponse = {
  personas: string[];
  default: string;
  // The caller's own active personas (docs/USER-PERSONAS.md), selected by
  // their ref ("user:<name>"). Absent on an older server.
  user_personas?: UserPersonaOption[];
};

export type RankedModel = {
  slug: string;
  name: string;
  // Total context window from the OpenRouter catalog. Optional —
  // /api/model-rankings does not include it (its response is the raw
  // ranking page, no catalog join), but /api/model-catalog does. Used
  // by the context-usage indicator next to total cost when the user
  // has Show details on.
  contextLength?: number;
  // Unix timestamp (seconds) the model was first listed on OpenRouter.
  // Drives the "✨ new" pill in the picker — entries within
  // NEW_MODEL_WINDOW_DAYS get the badge.
  created?: number;
  // OpenRouter per-token prices. Both /api/model-catalog and
  // /api/model-rankings carry them; workspace-provider models do not, and the
  // cost indicator renders nothing rather than guessing for those.
  pricePrompt?: number;
  priceCompletion?: number;
  // True for models served by an admin-configured workspace provider
  // ("<provider>/<model>" explicit-routing slugs). Drives the picker's
  // "workspace" pill.
  workspace?: boolean;
  // Operator pin presentation (FLEET_PINNED_MODELS), carried on the row so it
  // survives the explicit-route rewrite ("<provider>/<slug>"): `pinTag` is
  // the pill, `relabelled` marks a row shown under an operator label whose
  // slug the picker neither prints nor matches searches on.
  pinTag?: string;
  relabelled?: boolean;
  // Operator pin marked free: the cost band reads "Free".
  free?: boolean;
};

// Connector rows shown in chat's Tools picker. Optional and remote rows carry
// per-conversation controls; non-optional bundle rows are locked status only.
// Their enabled state reports live discovery availability, not a choice.
// Exported (and hoisted to module scope) so the extracted Composer can type
// its mcpServers prop without re-declaring the shape.
export type MCPServerInfo = {
  name: string;
  /** Prettified label rendered in the picker. Falls back to `name`. */
  display_name?: string;
  description: string;
  tools: string[];
  tool_count: number;
  enabled: boolean;
  /** Server is in beta — UI renders a "BETA" badge next to display_name. */
  beta?: boolean;
  /** Server starts ON for a brand-new chat (the user can still turn it
   *  off). Used to seed the empty-state toggle when resetting to a fresh
   *  conversation. */
  enabled_by_default?: boolean;
  /** Labeled credential seats the user can pick for this server (#988):
   *  remote connections list their extra logins, bundled connectors their
   *  provisioned account names. Empty/absent = nothing to pick. */
  accounts?: string[];
  /** Label of the seat used when no override is chosen ("" = the unlabeled
   *  "primary" login). Rendered inside the "Default" option. */
  default_account?: string;
  /** This conversation's explicit seat override ("" / absent = default).
   *  Pre-chat it lives only in local state and rides on the first POST
   *  /api/chat as `mcp_accounts`. */
  account?: string;
  /** The whole choice when a bundled connector runs as several accounts in
   *  this conversation (docs/MULTI-ACCOUNT-CHATS.md): default ("") first,
   *  `account` its first entry. Absent on one account. */
  selected_accounts?: string[];
  /** A per-user remote (hosted) connection rather than a bundled connector. */
  remote?: boolean;
  /** A non-optional bundle connector. Informational and never persisted in
   *  the conversation's enabled_optional selection. */
  always_on?: boolean;
  /** Tools-picker category ID ("ssps", "deal-management", …); absent or
   *  unknown groups under Misc Tools. */
  category?: string;
  /** "needs_setup": declared but its credentials are not set on this box;
   *  "unavailable": no tools reachable. Neither has a switch. Absent =
   *  available. */
  status?: "available" | "needs_setup" | "unavailable";
};

// NEW_MODEL_WINDOW_DAYS + isNewlyReleased moved into ./Composer alongside
// their only caller (the model-picker rows) during the #169 decomposition.

// ── streaming helpers ────────────────────────────────────────────────────
// minimumThinkingMs / streamIdleTimeoutMs moved into ./useTurnStream alongside
// the turn loop that is their only consumer.

// Composer textarea height cap (~8 lines at the composer's font/leading;
// the design's autosize clamp). This is the single source of truth: the
// textarea's Tailwind classes intentionally omit any `max-h-*` so this JS
// clamp is the only one that fires. `overflow-y-auto` on the element lets
// it scroll internally once capped. See the autosize `useEffect` near
// `promptRef`.
const MAX_COMPOSER_HEIGHT_PX = 180;

// How often the stream watchdog looks at the attached conversation. The check
// itself is nearly free on a healthy stream (a ref read behind a silence
// gate), so this is chosen to bound how long a dead socket can go unnoticed
// while the tab sits open and visible, not to pace network traffic.
const STREAM_WATCHDOG_INTERVAL_MS = 10000;

// shortcutHelpGroups is the single source of truth for the "?" help overlay
// (#306). It documents only the shortcuts the shell actually wires through
// useKeyboardShortcuts below — keep the two in step. Chips render
// platform-aware (⌘ on macOS, Ctrl elsewhere) in the overlay.
const shortcutHelpGroups: ShortcutHelpGroup[] = [
  {
    title: tr("Global"),
    entries: [
      { chips: [{ mod: true }, { label: tr("K") }], description: tr("Focus search") },
      {
        chips: [{ mod: true }, { shift: true }, { label: tr("O") }],
        description: tr("New conversation"),
      },
      {
        chips: [{ shift: true }, { label: tr("Esc") }],
        description: tr("Focus the message composer"),
      },
      {
        chips: [{ label: "?" }],
        description: tr("Show this keyboard-shortcut help"),
      },
      {
        chips: [{ label: tr("Esc") }],
        description: tr("Close help or the sidebar"),
      },
    ],
  },
  {
    title: tr("Conversation list"),
    entries: [
      { chips: [{ label: tr("J") }], description: tr("Focus next conversation") },
      { chips: [{ label: tr("K") }], description: tr("Focus previous conversation") },
      {
        chips: [{ label: tr("Enter") }],
        description: tr("Open the focused conversation"),
      },
      {
        chips: [{ label: tr("P") }],
        description: tr("Pin / unpin the focused conversation"),
      },
      {
        chips: [{ label: tr("A") }],
        description: tr("Archive the focused conversation"),
      },
      {
        chips: [{ label: tr("R") }],
        description: tr("Rename the focused conversation"),
      },
      {
        chips: [{ label: "#" }],
        description: tr("Delete the focused conversation"),
      },
    ],
  },
  {
    title: tr("Composer"),
    entries: [
      { chips: [{ label: tr("Enter") }], description: tr("Send the message") },
      {
        chips: [{ mod: true }, { label: tr("Enter") }],
        description: tr("Send the message"),
      },
      {
        chips: [{ shift: true }, { label: tr("Enter") }],
        description: tr("Insert a newline"),
      },
    ],
  },
  {
    title: tr("Current conversation"),
    entries: [
      { chips: [{ label: tr("Y") }], description: tr("Copy the last response") },
      { chips: [{ label: tr("E") }], description: tr("Edit your last message") },
      { chips: [{ label: tr("D") }], description: tr("Turn dashboard view on or off") },
    ],
  },
];

// ── component ────────────────────────────────────────────────────────────

// PENDING_CONV_KEY is the sentinel for messages that belong to a brand-new
// chat whose server id we haven't received yet. submitPrompt drops the
// user/assistant placeholder pair under this key; streamTurn renames it
// to the real conversation id when the "conversation" SSE event arrives.
// The constant lives in ./workspaceHref.ts so the rewrite helpers can
// share it with no React dependency.

// initialUserEmail: the session email the Go gateway already resolved for
// this request (the index.html bootstrap, see chat/page.tsx) — passing it down removes a serial /api/session
// round-trip from the cold-boot critical path (session THEN conversations →
// just conversations). Optional so other mounts keep the fetch fallback; the
// warm-return revalidation still re-checks the session on every return.
export function ChatExperience({
  initialUserEmail = null,
}: {
  initialUserEmail?: string | null;
} = {}) {
  // Cross-navigation rehydration. /chat and /settings are separate lazy
  // routes (src/App.tsx), so leaving chat fully unmounts this component. The module
  // store (./chatSessionStore) keeps the conversation state alive across that
  // unmount; `restoredSession` is its snapshot captured once at mount. Non-null
  // means we're returning to chat with a warm cache and can paint instantly +
  // revalidate in the background; null is a genuine cold start (or a hard
  // reload) that runs the full blocking bootstrap below. Captured via a lazy
  // useState initializer so the impure module read happens once, off the render
  // path, and every state below can seed from the same stable value.
  const [restoredSession] = useState(() => readChatSession());
  // Keep messages keyed by conversation id (plus the PENDING sentinel
  // for brand-new chats). This lets users navigate between chats during
  // an in-flight stream without losing the streaming UI state — the
  // stream events keep landing in the originating conv's slot whether
  // it's currently displayed or not.
  // A Map rather than a Record keyed by conv id: the key is server-issued,
  // so writing it as an object property name is remote property injection
  // (CodeQL js/remote-property-injection, security-severity 7.5) and a conv
  // id of `__proto__` would reach Object.prototype. A Map entry is just an
  // entry, so the sink is gone rather than reasoned about.
  const [messagesByConv, setMessagesByConv] = useState<Map<string, Message[]>>(
    () => new Map(restoredSession?.messagesByConv ?? []),
  );
  // The conversations held only in part (docs/CHAT-HISTORY-WINDOW.md): opening
  // a long chat loads its newest turns, and "Load earlier messages" pages
  // back. A conversation with no entry here is held whole. The ref mirrors
  // the state for the closures (loads, recovery) that must read the window
  // as it is now, not as it was when they were created.
  const [historyWindows, setHistoryWindows] = useState<Map<string, HistoryWindow>>(
    () => new Map(restoredSession?.historyWindowByConv ?? []),
  );
  const historyWindowsRef = useRef<ReadonlyMap<string, HistoryWindow>>(
    new Map(restoredSession?.historyWindowByConv ?? []),
  );
  const setHistoryWindow = (convId: string, next: HistoryWindow | undefined) => {
    setHistoryWindows((prev) => {
      if (!next && !prev.has(convId)) return prev;
      const merged = new Map(prev);
      if (next) merged.set(convId, next);
      else merged.delete(convId);
      historyWindowsRef.current = merged;
      return merged;
    });
  };
  // How far the stored history each conversation's transcript reflects goes
  // (catchUp.ts): set by every load, moved by the turns this tab follows. No
  // entry: not known, and the next look reads the chat.
  const heldMarksRef = useRef(new Map<string, HistoryMark>());
  // What the server said about each conversation when catchUp last read it. A
  // difference that survives that read (a card the chat read does not serve)
  // is not one another read can settle. Dropped when the transcript moves in
  // any other way: the server may then come back to the same answer (a turn
  // of this tab's, deleted elsewhere).
  const caughtUpToRef = useRef(new Map<string, string>());
  // How often Edit or Retry deleted a turn of each conversation, so that a
  // read of the chat begun before that is not put on screen after it.
  const removalsRef = useRef(new Map<string, number>());
  // The "Load earlier messages" request of the conversation it was pressed
  // in: in flight, or failed (the control then offers it again).
  const [earlierLoad, setEarlierLoad] = useState<{
    convId: string;
    state: "loading" | "failed";
  } | null>(null);
  const earlierLoadingRef = useRef<Set<string>>(new Set());
  // True once the initial bootstrap (cold start) or the rehydration (warm
  // return) has established a snapshot worth persisting. Gates the mirror
  // effect below so a mid-cold-start unmount never saves a half-empty snapshot
  // that a return would mistake for a warm cache.
  const [bootstrapped, setBootstrapped] = useState(
    () => restoredSession !== null,
  );
  // Per-conversation composer state — drafts, queued attachments, attachment
  // errors, and in-flight upload marks — lives in usePerConvComposerState,
  // keyed by currentConvKey (real conv id or the PENDING sentinel for the
  // empty new-chat view). The hook is instantiated below, once
  // currentConvKey is in scope. See ./usePerConvComposerState.
  const [sidebarOpen, setSidebarOpen] = useState(false);
  // Desktop rail collapse (icon strip) + the ≤900px auto-collapse/overlay
  // behavior. Owned here so the sidebar content and the select-mode exit
  // below share one source of truth.
  const railCollapse = useRailCollapse();
  // shortcutsOpen gates the "?" keyboard-shortcut help overlay (#306).
  const [shortcutsOpen, setShortcutsOpen] = useState(false);
  // Theme bootstrap + toggle are owned by the shared shell: the <ThemeToggle/>
  // in this view's header self-manages light/dark via useTheme, the same way
  // the orchestrator header and login card do.
  // showStats gates the whole per-turn "details" block: the cost /
  // latency / tokens / model chip, the conversation-wide totals chip,
  // AND the execution trail (tool pills + python stream output). One
  // switch for every technical surface so non-developers get a clean
  // chat and power users can flip everything on at once. Persisted to
  // localStorage so the preference survives reloads.
  const [showStats, setShowStats] = useState(false);
  // Per-conversation turn/SSE transport state — the streaming set (sidebar
  // "working" dots) plus abort controllers, attached/reattach tracking, and
  // the SSE dedup counters — lives in useTurnStreamState, keyed by conv
  // slot. Instantiated below once currentConvKey is in scope. See
  // ./useTurnStreamState.
  const [crossfadingMessageIds, setCrossfadingMessageIds] = useState<number[]>(
    [],
  );
  const [userEmail, setUserEmail] = useState(
    () => restoredSession?.userEmail ?? "",
  );
  const [conversations, setConversations] = useState<ConversationSummary[]>(
    () => restoredSession?.conversations ?? [],
  );
  // Archived conversations (#282): fetched separately, shown in a collapsed
  // "Archived" section at the bottom of the sidebar.
  const [archivedConversations, setArchivedConversations] = useState<
    ConversationSummary[]
  >(() => restoredSession?.archivedConversations ?? []);
  const [showArchived, setShowArchived] = useState(false);
  const [activeConversationId, setActiveConversationId] = useState<
    string | null
  >(() => restoredSession?.activeConversationId ?? null);
  // The slot identifier the rest of the UI hangs off of: the active
  // conv id when one is loaded, the PENDING sentinel when the user is
  // on the empty new-chat view, or a per-submission pending key during
  // the brief window between submit and the server's "conversation"
  // SSE event. messagesByConv plus the per-conv composer and turn-stream
  // state (in usePerConvComposerState / useTurnStreamState below) all key
  // on this string.
  const currentConvKey = activeConversationId ?? PENDING_CONV_KEY;
  // Per-conversation turn/SSE transport state, keyed by conv slot. The
  // derived `isStreaming` is true when the conv the user is currently
  // looking at has a turn in flight (drives composer disabled states, Stop
  // button visibility, auto-scroll). Other conversations may stream
  // simultaneously — the sidebar reads `streamingConvs` for its dots. See
  // ./useTurnStreamState. `renameStreamingKey` is intentionally not pulled
  // out: its only caller is promoteStreamKey, inside the hook.
  const {
    streamingConvs,
    streamingConvsRef,
    isStreaming,
    markConvStreaming,
    markConvIdle,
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
  } = useTurnStreamState(currentConvKey);
  // Per-conversation composer state — drafts, queued attachments, attachment
  // errors, in-flight upload marks — keyed by currentConvKey. The
  // dispatch-compatible setters (setPrompt / setPendingAttachments /
  // setAttachmentError) capture currentConvKey at *render* time, so an async
  // submit in conv A keeps writing to A's slot even after the user navigates
  // to conv B. See ./usePerConvComposerState.
  const {
    prompt,
    pendingAttachments,
    attachmentError,
    isUploadingAttachments,
    setPrompt,
    setPendingAttachments,
    setAttachmentError,
    setPromptForKey,
    restorePromptForKey,
    setPendingAttachmentsForKey,
    setAttachmentErrorForKey,
    markConvUploading,
    markConvUploadDone,
    getPendingAttachmentsForKey,
    promoteComposerKey,
    recoveredConvKey,
  } = usePerConvComposerState(currentConvKey);
  // Per-submission pending keys: every brand-new chat submission gets
  // its own `__pending__:<n>` key so two new chats in flight at the
  // same time can't collide on the singleton PENDING_CONV_KEY. The
  // conversation event renames the per-submission key → real conv id
  // when the server confirms the slot. The PENDING_CONV_KEY singleton
  // is reserved for the *empty* new-chat view's composer state.
  const pendingKeyCounterRef = useRef(0);
  const nextPendingKey = (): string => {
    pendingKeyCounterRef.current += 1;
    return `${PENDING_CONV_KEY}:${pendingKeyCounterRef.current}`;
  };
  // Cold start shows the full blocking spinner; a warm return (restoredSession
  // present) paints the cached transcript immediately and never blocks.
  const [isLoadingHistory, setIsLoadingHistory] = useState(
    () => restoredSession === null,
  );
  // Cold bootstrap could not reach the backend (502/503/504 from the proxy
  // routes, or the fetch itself threw). Renders a full-page retry notice; it
  // must NOT redirect to /login — the session cookie is still valid there, so
  // the middleware bounces straight back and the two pages reload in a loop.
  const [backendUnreachable, setBackendUnreachable] = useState(false);
  const [pendingDeleteConversation, setPendingDeleteConversation] =
    useState<PendingDeleteConversation | null>(null);
  // "Save as workflow…" target: while set, SavePromptDialog turns this
  // conversation into an editable workflow-template draft.
  const [promptSaveTarget, setPromptSaveTarget] =
    useState<PromptSaveTarget | null>(null);
  // "Download chat…" target: while set, DownloadChatDialog offers the formats.
  const [downloadTarget, setDownloadTarget] =
    useState<ConversationSummary | null>(null);
  // Header title click-to-edit. Holds the draft string while the input is
  // open; null means the static label is shown.
  const [renamingTitleDraft, setRenamingTitleDraft] = useState<string | null>(
    null,
  );
  const [isSavingTitle, setIsSavingTitle] = useState(false);
  // Focus the rename input when (and only when) the click-to-edit opens.
  // autoFocus was removed: as a JSX attribute it fires on every mount React
  // performs, which is exactly the "focus moved without the user asking"
  // failure mode jsx-a11y/no-autofocus guards against. Driving focus from the
  // renaming/not-renaming transition keeps the intended UX — the user clicked
  // the title, so moving focus there is user-initiated — while leaving focus
  // alone for any other remount of the header.
  const renameTitleInputRef = useRef<HTMLInputElement | null>(null);
  const isRenamingTitle = renamingTitleDraft !== null;
  useEffect(() => {
    if (isRenamingTitle) renameTitleInputRef.current?.focus();
  }, [isRenamingTitle]);
  // And back to the title when Enter or Escape ends it: the field goes, and
  // the focus would otherwise go with it, to the page (focusAfterEdit.ts).
  const titleButtonRef = useRef<HTMLButtonElement | null>(null);
  const titleFocusBack = useFocusBackAfterEdit(isRenamingTitle, () => titleButtonRef.current);
  const [confirmBulkDelete, setConfirmBulkDelete] = useState(false);
  const [confirmSummarize, setConfirmSummarize] = useState(false);
  // Multi-select bulk operations (#279). selectedIds is the set of checked
  // conversation rows in the sidebar. bulkDeleteConfirm opens the 3-second
  // countdown confirm modal for a targeted bulk delete of the selection.
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set());
  // Select mode (#279, redesigned per the unified-shell handoff): entered only
  // via a row kebab's "Select…" item; rows then show leading checkboxes and the
  // bulk bar appears. Escape, Cancel, collapsing the rail, or completing a bulk
  // action all exit.
  const [selectMode, setSelectMode] = useState(false);
  const [bulkDeleteConfirm, setBulkDeleteConfirm] = useState(false);
  const [showJumpToLatest, setShowJumpToLatest] = useState(false);
  const [personas, setPersonas] = useState<string[]>(
    () => restoredSession?.personas ?? [],
  );
  const [defaultPersona, setDefaultPersona] = useState<string>(
    () => restoredSession?.defaultPersona ?? "",
  );
  const [selectedPersona, setSelectedPersona] = useState<string>(
    () => restoredSession?.selectedPersona ?? "",
  );
  // Seeded from the rehydrated snapshot so closure reads on the very first
  // render (streamTurn callbacks, the visibility-refresh listener) see the
  // warm cache immediately, not empty values that the sync effects further down only
  // catch up to after the first commit. Declared here, ahead of the first
  // callback that reads them (selectPersonaExplicitly).
  const messagesByConvRef = useRef<ReadonlyMap<string, Message[]>>(
    new Map(restoredSession?.messagesByConv ?? []),
  );
  const activeConversationIdRef = useRef<string | null>(
    restoredSession?.activeConversationId ?? null,
  );
  // Per-conversation persona choice made while a materialized conversation still
  // has 0 messages (e.g. after Project "New chat" or opening Share on an empty
  // draft), so navigating away and returning before the first turn preserves the
  // user's choice across both sidebar switches and route unmounts (/settings).
  const pendingPersonaByConvRef = useRef<Map<string, string>>(
    new Map(restoredSession?.pendingPersonaByConv ?? []),
  );
  const selectPersonaExplicitly = useCallback<Dispatch<SetStateAction<string>>>(
    (value) => {
      setSelectedPersona((prev) => {
        const next = typeof value === "function" ? value(prev) : value;
        const convId = activeConversationIdRef.current;
        if (
          convId &&
          !isPendingKey(convId) &&
          !hasAcceptedMessages(messagesByConvRef.current.get(convId))
        ) {
          pendingPersonaByConvRef.current.set(convId, next);
          setConversations((curr) =>
            curr.map((c) => (c.id === convId ? { ...c, persona: next } : c)),
          );
        }
        return next;
      });
    },
    [setConversations],
  );
  // The user's own personas for the composer picker (Settings → Personas).
  // Refetched on every mount with the bundle roster, so not snapshotted.
  const [userPersonas, setUserPersonas] = useState<UserPersonaOption[]>([]);
  // Which empty-state protocol pill the user has opened into its form/intake
  // panel (null = show the card grid). Only meaningful on the empty new-chat
  // view; reset whenever we return to a clean slate.
  const [activePillId, setActivePillId] = useState<string | null>(null);
  // Runtime client config: branding strings + the empty-state quick-start
  // cards, fetched from the member-gated /api/client-config so the UI is
  // client-agnostic. Falls back to neutral defaults on error / while loading.
  const {
    branding,
    pills,
    models: workspaceModelTiers,
    teamChatsSharedByDefault = false,
  } = useClientConfig();
  // Visibility only (the Tools library's admin-only links); the server
  // authorizes every admin action on its own.
  const adminState = useIsAdmin();
  // selectedModel is the routed model slug for the active conversation.
  // Every turn requires a non-empty choice. It can be edited mid-chat;
  // submitPrompt forwards the current value with every turn so the backend
  // persists changes against the conversation row. The two tier slots
  // (default = fast tier, advanced = strong tier) live in ../lib/modelAliases
  // so other surfaces (nudge banners, tests) share a single source of truth;
  // since #1187 they are admin-configurable and arrive with /api/client-config.
  const [selectedModel, setSelectedModel] = useState<string>(
    () => restoredSession?.selectedModel ?? currentDefaultModel(),
  );
  // The live default this shell last installed, so a pristine draft can be
  // moved off it when the admin changes the tiers again (see below).
  const lastLiveDefaultRef = useRef<string | null>(null);
  // Whether the user has chosen a model for the chat being composed. Intent
  // cannot be inferred from the value: someone who deliberately picks the
  // model that happens to BE the current default means it, and a tier change
  // must not silently move them off it. Set by every explicit selection
  // (picker, nudge, the transcript's switch card), cleared when a new chat
  // resets the composer.
  const modelTouchedRef = useRef(false);
  // Tracks the model slug passively hydrated from the server for each
  // conversation. When the user explicitly picks a model, the entry is cleared
  // so submitPrompt omits `base_model` and overrides conv.Model on the server;
  // when untouched, submitPrompt includes `base_model` so an open tab does not
  // accidentally revert a server-side model rollout on the next message.
  const serverModelByConvRef = useRef<Map<string, string>>(
    new Map(restoredSession?.serverModelByConv ?? []),
  );
  const syncServerModelSnapshot = useCallback(() => {
    const prevSession = readChatSession();
    if (prevSession) {
      writeChatSession({
        ...prevSession,
        serverModelByConv: new Map(serverModelByConvRef.current),
      });
    }
  }, []);
  const selectModelExplicitly = useCallback<Dispatch<SetStateAction<string>>>(
    (value) => {
      modelTouchedRef.current = true;
      const convId = activeConversationIdRef.current;
      if (convId && !isPendingKey(convId)) {
        serverModelByConvRef.current.delete(convId);
        syncServerModelSnapshot();
      }
      setSelectedModel(value);
    },
    [syncServerModelSnapshot],
  );
  const [modelRouting, setModelRouting] = useState<ModelRouting>(null);
  const [personaPickerOpen, setPersonaPickerOpen] = useState(false);
  // modelError includes local routing and /api/model-check rejections. When set,
  // submitPrompt refuses to send and the composer shows the error.
  const [checkedModelError, setModelError] = useState<{
    slug: string;
    message: string;
    modelsUrl: string;
  } | null>(null);
  // Keep saved selections visible instead of silently changing the provider of
  // an existing conversation. The user repairs it by picking a workspace row.
  const modelError = !modelIsAvailable(
    selectedModel,
    modelRouting,
    currentTierModels().some((tier) => tier.slug === selectedModel),
  )
    ? {
        message: unavailableModelMessage(selectedModel),
        modelsUrl: "/settings/admin/providers",
      }
    : checkedModelError?.slug === selectedModel.trim()
      ? checkedModelError
      : null;
  // Optional MCP servers the user can toggle on per-conversation. The
  // MCPServerInfo shape is declared at module scope (and exported) so the
  // extracted Composer can type its prop against it.
  const [mcpServers, setMcpServers] = useState<MCPServerInfo[]>([]);
  // The connectors' human names, so an approval card says "Index Exchange"
  // rather than a raw tool id (approvalToolLabel.ts).
  // Keyed on the names themselves: a toggle gives mcpServers a new identity
  // without changing a name, and must not re-render every card.
  const connectorNameKey = JSON.stringify(mcpServers.map((s) => [s.name, s.display_name ?? ""]));
  const connectorNameMap = useMemo(
    () => connectorNames((JSON.parse(connectorNameKey) as [string, string][]).map(([name, display_name]) => ({ name, display_name }))),
    [connectorNameKey],
  );
  // Connectors this chat runs as several accounts: their approval cards name
  // the default account too (approvalToolLabel.ts). Keyed on the names, for
  // the same reason as above; empty for a chat with one account each.
  const severalAccountsKey = JSON.stringify(
    [...defaultAccountLabels(mcpServers, branding.app_name).keys()],
  );
  const defaultAccountLabelMap = useMemo(
    () => new Map((JSON.parse(severalAccountsKey) as string[]).map((name) => [name, branding.app_name])),
    [severalAccountsKey, branding.app_name],
  );
  // The Tools picker's category headings, in order, from the same catalog
  // responses (empty until the first one answers; the picker falls back).
  const [mcpCategories, setMcpCategories] = useState<PickerCategory[]>([]);
  // The bundle's account groups (the picker's chips), from the same catalog
  // responses as the rows they act on; null when the bundle supplies none.
  const [mcpAccountGroups, setMcpAccountGroups] = useState<AccountGroups | null>(null);
  const [mcpPickerOpen, setMcpPickerOpen] = useState(false);
  // Bundle + user skill roster for the composer "/" autocomplete (#513).
  const [skills, setSkills] = useState<SkillInfo[]>(
    () => restoredSession?.skills ?? [],
  );
  const refreshSkills = useCallback(async () => {
    try {
      const sr = await fetch("/api/skills", { cache: "no-store" });
      if (sr.ok) {
        const sd = (await sr.json()) as {
          skills?: SkillInfo[];
          user_skills?: SkillInfo[];
        };
        setSkills(mergeComposerSkills(sd.skills ?? [], sd.user_skills));
      }
    } catch {
      // Optional nicety — plain "/text" messages still send fine.
    }
  }, []);
  // Server-exposed capability flags. Fetched once on mount from
  // /api/server-config. Drives the lockdown affordance: when
  // lockdownAvailable is false the +button stays a plain "+"
  // (matches the UI-as-it-is-now contract for operators who haven't
  // opted into lockdown opt-in mode).
  // Generation counters for /api/server-config, so a superseded response
  // cannot install an obsolete lockdown allow-list (see refreshServerConfig).
  const serverConfigFetchSeqRef = useRef(0);
  const serverConfigAppliedSeqRef = useRef(0);
  const [serverConfig, setServerConfig] = useState<ServerConfig>(
    () =>
      restoredSession?.serverConfig ?? {
        lockdownAvailable: false,
        lockdownOnly: false,
        lockdownAllowedModels: [],
        uploadMaxBytes: DEFAULT_UPLOAD_MAX_BYTES,
      },
  );
  const [autonomousAccepted, setAutonomousAccepted] = useState<boolean>(
    () =>
      getBootstrap().session?.autonomous_accepted === true ||
      restoredSession?.serverConfig?.autonomousAccepted === true,
  );
  // Monotonic epoch bumped on local acceptance or 409 invalidation so an
  // already-in-flight /api/server-config, /api/conversations/{id}, or
  // /api/session read cannot overwrite the newer acceptance state.
  const autonomousAcceptedEpochRef = useRef(0);
  const applyLocalAutonomousAccepted = useCallback((accepted: boolean) => {
    autonomousAcceptedEpochRef.current += 1;
    setAutonomousAccepted(accepted);
    setServerConfig((prev) => ({ ...prev, autonomousAccepted: accepted }));
  }, []);
  const [autonomousRiskOpen, setAutonomousRiskOpen] = useState(false);
  const pendingAutonomousConfirmRef = useRef<(() => void) | null>(null);
  const requireAutonomousAccept = useCallback((onAccepted: () => void) => {
    pendingAutonomousConfirmRef.current = onAccepted;
    setAutonomousRiskOpen(true);
  }, [setAutonomousRiskOpen]);
  useEffect(() => {
    const onAccepted = () => applyLocalAutonomousAccepted(true);
    window.addEventListener(AUTONOMOUS_ACCEPTED_EVENT, onAccepted);
    return () => window.removeEventListener(AUTONOMOUS_ACCEPTED_EVENT, onAccepted);
  }, [applyLocalAutonomousAccepted]);
  const [uiAutoSubmitsByConv, setUiAutoSubmitsByConv] = useState<
    Map<string, Map<string, UIAutoSubmitState>>
  >(() => new Map());
  const autoSubmitBroadcastRef = useRef<BroadcastChannel | null>(null);
  const broadcastAutoSubmitSync = useCallback(
    (
      msg:
        | { type: "item"; convId: string; item: UIAutoSubmitState }
        | { type: "cancel_all"; convId: string },
    ) => {
      try {
        autoSubmitBroadcastRef.current?.postMessage(msg);
      } catch {
        // Ignore cross-tab channel errors in restricted environments.
      }
    },
    [],
  );
  useEffect(() => {
    if (typeof BroadcastChannel === "undefined") return;
    let bc: BroadcastChannel | null = null;
    try {
      bc = new BroadcastChannel("fleet.autosubmit");
      autoSubmitBroadcastRef.current = bc;
      bc.onmessage = (ev: MessageEvent) => {
        const data = ev.data as
          | { type: "item"; convId: string; item: UIAutoSubmitState }
          | { type: "cancel_all"; convId: string }
          | null;
        if (!data || typeof data.convId !== "string") return;
        if (data.type === "cancel_all") {
          setUiAutoSubmitsByConv((prev) => {
            const cur = prev.get(data.convId);
            if (!cur || cur.size === 0) return prev;
            let changed = false;
            const nextByCall = new Map(cur);
            for (const [callId, row] of nextByCall) {
              if (row.status === "pending" || row.status === "paused") {
                nextByCall.set(callId, { ...row, status: "cancelled" });
                changed = true;
              }
            }
            if (!changed) return prev;
            const next = new Map(prev);
            next.set(data.convId, nextByCall);
            return next;
          });
        } else if (data.type === "item" && data.item?.call_id) {
          setUiAutoSubmitsByConv((prev) => {
            const next = new Map(prev);
            const byCall = new Map(next.get(data.convId) ?? []);
            byCall.set(data.item.call_id, data.item);
            next.set(data.convId, byCall);
            return next;
          });
        }
      };
    } catch {
      autoSubmitBroadcastRef.current = null;
    }
    return () => {
      autoSubmitBroadcastRef.current = null;
      try {
        bc?.close();
      } catch {
        // Ignore close errors.
      }
    };
  }, []);
  const cancelLocalPendingAutoSubmits = useCallback(
    (convKey: string) => {
      if (!convKey) return;
      setUiAutoSubmitsByConv((prev) => {
        const cur = prev.get(convKey);
        if (!cur || cur.size === 0) return prev;
        let changed = false;
        const nextByCall = new Map(cur);
        for (const [callId, row] of nextByCall) {
          if (row.status === "pending" || row.status === "paused") {
            nextByCall.set(callId, { ...row, status: "cancelled" });
            changed = true;
          }
        }
        if (!changed) return prev;
        const next = new Map(prev);
        next.set(convKey, nextByCall);
        return next;
      });
      broadcastAutoSubmitSync({ type: "cancel_all", convId: convKey });
    },
    [broadcastAutoSubmitSync],
  );
  // refreshServerConfig re-reads the capability payload. Besides mount it runs
  // on tab/network return and whenever the workspace model tiers change: with
  // FLEET_LOCKDOWN_ALLOWED_MODELS unset the lockdown allow-list IS the live
  // tiers, so an admin moving a tier changes what the server accepts for
  // lockdown chats immediately — a stale snapshot here would keep offering a
  // now-refused model and hide the newly allowed one until a reload.
  // Best-effort: a 404 / network error means an older server or a blip, so
  // the current snapshot stays.
  const refreshServerConfig = useCallback(async () => {
    // Overlapping refreshes (a focus/visibility one and the tier-triggered
    // one) can both be in flight. Without a generation the request that saw
    // the OLD allow-list can land last and win, leaving the picker offering
    // models the backend now rejects and hiding newly allowed ones until some
    // later refresh happens to fix it. Same rule as client-config.
    serverConfigFetchSeqRef.current += 1;
    const seq = serverConfigFetchSeqRef.current;
    const acceptEpoch = autonomousAcceptedEpochRef.current;
    try {
      const cfgRes = await fetch("/api/server-config", { cache: "no-store" });
      if (!cfgRes.ok) return;
      const cfg = (await cfgRes.json()) as Parameters<typeof parseServerConfigPayload>[0];
      if (seq <= serverConfigAppliedSeqRef.current) return;
      serverConfigAppliedSeqRef.current = seq;
      const parsedCfg = parseServerConfigPayload(cfg);
      if (acceptEpoch === autonomousAcceptedEpochRef.current) {
        setServerConfig(parsedCfg);
        if (typeof cfg.autonomous_accepted === "boolean") {
          setAutonomousAccepted(cfg.autonomous_accepted);
        }
      } else {
        setServerConfig((prev) => ({
          ...parsedCfg,
          autonomousAccepted: prev.autonomousAccepted,
        }));
      }
    } catch {
      // Optional capability — leave the snapshot as it is.
    }
  }, []);
  // The lockdown allow-list follows the live tiers server-side (see
  // refreshServerConfig); re-read it whenever a tier payload lands.
  useEffect(() => {
    if (!workspaceModelTiers) return;
    // queueMicrotask pushes the fetch (and its setState) out of the effect's
    // synchronous phase, like the other mount-time reads here.
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) void refreshServerConfig();
    });
    return () => {
      cancelled = true;
    };
  }, [workspaceModelTiers, refreshServerConfig]);
  // pendingLockdown is set when the user clicks "New lockdown chat"
  // and cleared once the conversation is actually created. The flag
  // rides along on the first /api/chat POST as `lockdown: true`.
  const [pendingLockdown, setPendingLockdown] = useState(false);
  // pendingAutoApproveByKey tracks the composer's Auto-approve toggle per
  // unpromoted draft / pending submission key, and rides along on the first
  // /api/chat POST.
  const [draftKey, setDraftKey] = useState("__draft_0__");
  const draftKeyRef = useRef("__draft_0__");
  const [pendingAutoApproveByKey, setPendingAutoApproveByKey] = useState<
    Record<string, boolean>
  >({});
  const pendingAutoApproveRef = useRef<Map<string, boolean>>(new Map());
  const [pendingApprovalModeByKey, setPendingApprovalModeByKey] = useState<
    Record<string, ConversationApprovalMode>
  >({});
  const pendingApprovalModeRef = useRef<Map<string, ConversationApprovalMode>>(
    new Map(),
  );
  const setPendingAutoApproveForKey = useCallback(
    (key: string, val: boolean) => {
      pendingAutoApproveRef.current.set(key, val);
      setPendingAutoApproveByKey((prev) =>
        prev[key] === val ? prev : { ...prev, [key]: val },
      );
      if (!val) {
        pendingApprovalModeRef.current.set(key, "manual");
        setPendingApprovalModeByKey((prev) =>
          (prev[key] ?? "manual") === "manual" ? prev : { ...prev, [key]: "manual" },
        );
      } else if ((pendingApprovalModeRef.current.get(key) ?? "manual") === "manual") {
        pendingApprovalModeRef.current.set(key, "auto");
        setPendingApprovalModeByKey((prev) =>
          prev[key] === "auto" ? prev : { ...prev, [key]: "auto" },
        );
      }
    },
    [],
  );
  const setPendingApprovalModeForKey = useCallback(
    (key: string, mode: ConversationApprovalMode) => {
      pendingApprovalModeRef.current.set(key, mode);
      setPendingApprovalModeByKey((prev) =>
        prev[key] === mode ? prev : { ...prev, [key]: mode },
      );
      const val = mode !== "manual";
      pendingAutoApproveRef.current.set(key, val);
      setPendingAutoApproveByKey((prev) =>
        prev[key] === val ? prev : { ...prev, [key]: val },
      );
    },
    [],
  );
  const newChatDraftGenRef = useRef(0);
  // Bumped by every navigation (not background, adopt or restore)
  // loadConversation: the navigation that started LAST owns the view. Opening A (slow) and then B used
  // to let A's late response switch the active chat back to A — persona,
  // model and Tools catalog with it — and A's `finally` cleared B's loading
  // spinner (#2043). A superseded load still merges its transcript and rail
  // row; only the view-moving half is gated on this.
  const loadConversationGenRef = useRef(0);
  // The generation of the last navigation that finished. Behind
  // loadConversationGenRef while a navigation is still in flight, which is
  // how the tab-return refresh knows to stay out of its way.
  const loadConversationSettledGenRef = useRef(0);
  // True from a click that opens another chat until that chat is on screen
  // (or the open is given up). All that time the composer still belongs to
  // the chat being left, so sends pause (sendsPaused): a message typed in
  // that window went to the old chat, with its persona and model.
  const [openingChat, setOpeningChat] = useState(false);

  // The very first mount of a session races the client-config fetch: state
  // seeds from the compiled-in fallback before the workspace's tier pair is
  // known. When the pair lands, move ONLY a not-yet-started chat still sitting
  // on that fallback — an open conversation keeps the model its row carries,
  // and any other pick stays because the values differ. Picking the fallback
  // slug itself pre-fetch was picking "recommended", which this resolves.
  useEffect(() => {
    if (!workspaceModelTiers) return;
    const previousLiveDefault = lastLiveDefaultRef.current;
    lastLiveDefaultRef.current = workspaceModelTiers.defaultModel;
    if (activeConversationId !== null) return;
    // Deferred to a microtask so the adoption lands outside the effect's
    // synchronous phase (no cascading render off the effect body); the guard
    // cancels it if the deps change before the microtask runs.
    let cancelled = false;
    queueMicrotask(() => {
      if (cancelled) return;
      if (modelTouchedRef.current) return;
      // A lockdown draft may only run models the operator allows. When that
      // list is explicit it does not move with the tiers, so adopting a new
      // default blindly would leave the draft on a model the server refuses.
      // Adopt only what the list permits; otherwise take its first entry.
      if (pendingLockdown || serverConfig.lockdownOnly) {
        const allowed = serverConfig.lockdownAllowedModels;
        if (allowed.length > 0 && !allowed.includes(workspaceModelTiers.defaultModel)) {
          const firstAllowed = allowed.find((slug) => !slug.includes("*"));
          if (firstAllowed) setSelectedModel(firstAllowed);
          return;
        }
      }
      setSelectedModel((cur) =>
        // Untouched means "still on whatever we last put there": the
        // compiled-in fallback before any config landed, or the live default
        // from the previous payload. Moving only off the fallback left a
        // blank composer sitting on a superseded admin default, which in a
        // lockdown chat the server then refuses.
        cur === FALLBACK_DEFAULT_MODEL || (previousLiveDefault !== null && cur === previousLiveDefault)
          ? workspaceModelTiers.defaultModel
          : cur,
      );
    });
    return () => {
      cancelled = true;
    };
  }, [
    workspaceModelTiers,
    activeConversationId,
    pendingLockdown,
    serverConfig.lockdownOnly,
    serverConfig.lockdownAllowedModels,
  ]);
  // activeConversation tracks the currently-active conversation
  // record (or null for a brand-new pending chat). Used so the chat
  // header can render the lockdown badge without re-walking the
  // conversation list.
  // Search both lists: a conversation archived while it is the open one (#282)
  // moves out of `conversations` into `archivedConversations`, but the chat view
  // stays on it — so the header title, lockdown badge, and tab title must still
  // resolve it rather than going blank.
  const [teamSharedConversations, setTeamSharedConversations] = useState<
    ConversationSummary[]
  >([]);
  const activeConversation = useMemo(
    () =>
      conversations.find((c) => c.id === activeConversationId) ??
      archivedConversations.find((c) => c.id === activeConversationId) ??
      teamSharedConversations.find((c) => c.id === activeConversationId) ??
      null,
    [
      conversations,
      archivedConversations,
      teamSharedConversations,
      activeConversationId,
    ],
  );
  const isActiveConversationOwner =
    !activeConversationId ||
    isPendingKey(activeConversationId) ||
    conversations.some((c) => c.id === activeConversationId) ||
    archivedConversations.some((c) => c.id === activeConversationId) ||
    !activeConversation?.user_email ||
    !userEmail.trim() ||
    activeConversation.user_email.toLowerCase() ===
      userEmail.trim().toLowerCase();
  // Lockdown state for the current view:
  //   - Active conversation flagged lockdown → use that
  //   - Pending new chat that the user clicked "+ Lockdown" for → true
  //   - LockdownOnly server mode → every new chat is implicitly
  //     lockdown (header badge + filtered model picker + the badge in
  //     the empty state all light up by default)
  const isLockdown =
    activeConversation?.lockdown === true ||
    ((activeConversationId === null || isPendingKey(activeConversationId)) &&
      (pendingLockdown || serverConfig.lockdownOnly));
  // The model picker's lists, open/search state, loaders and ordered rows
  // (useChatModelCatalog.ts). The workspace-provider list is filled by the
  // mount effect further down, which also installs modelRouting.
  const modelCatalog = useChatModelCatalog({
    modelRouting,
    workspaceModelTiers,
    isLockdown,
    lockdownAllowedModels: serverConfig.lockdownAllowedModels,
  });
  const {
    rankedModels,
    catalogModels,
    workspaceModels,
    setWorkspaceModels,
    modelPickerOpen,
    setModelPickerOpen,
    setModelSearchQuery,
    loadRankedModels,
    loadCatalogModels,
  } = modelCatalog;
  const activePendingKey =
    activeConversationId === null
      ? draftKey
      : isPendingKey(activeConversationId)
        ? activeConversationId
        : null;
  const approvalMode: ConversationApprovalMode = activeConversation
    ? resolveApprovalMode(
        activeConversation.approval_mode,
        activeConversation.auto_approve,
      )
    : activePendingKey !== null
      ? resolveApprovalMode(
          pendingApprovalModeByKey[activePendingKey],
          pendingAutoApproveByKey[activePendingKey] === true,
        )
      : "manual";
  const isAutoApprove = approvalMode !== "manual";
  const autoApproveSeqRef = useRef<Map<string, number>>(new Map());
  const autoApproveChainRef = useRef<Map<string, Promise<void>>>(new Map());
  const autoApproveValueRef = useRef<Map<string, ConversationApprovalMode>>(new Map());
  const autoApproveDisplayedRef = useRef<Map<string, ConversationApprovalMode>>(new Map());
  const autoApproveCommittedRef = useRef<Map<string, ConversationApprovalMode>>(new Map());
  const autoApproveInFlightRef = useRef<Map<string, number>>(new Map());
  // Resolves when the server has answered: "ok" (committed, or nothing to
  // send), "prompted" (409: the risk prompt is open again) or "failed" (the
  // mode was rolled back). Most callers fire and forget; a patrol edit's
  // Save waits so a refused mode isn't reported as saved.
  const changeApprovalMode = useCallback(
    // Named so the 409 path below can ask again through this same callback
    // without reading the const while it is still being initialized.
    function changeApprovalModeTo(
      next: ConversationApprovalMode,
    ): Promise<"ok" | "prompted" | "failed"> {
      if (!activeConversationId || isPendingKey(activeConversationId)) {
        const key = activeConversationId ?? draftKeyRef.current;
        setPendingApprovalModeForKey(key, next);
        return Promise.resolve("ok");
      }
      const convId = activeConversationId;
      // With none of this tab's changes still out, the mode the chat shows
      // is the server's, and it may have moved since this tab last set it:
      // another tab or a teammate changed it and the schedule poll, a patrol
      // turn or a re-read of the chat brought it here. Start from it, or
      // choosing this tab's earlier mode again would look like no change and
      // send nothing.
      if ((autoApproveInFlightRef.current.get(convId) ?? 0) === 0) {
        autoApproveCommittedRef.current.set(convId, approvalMode);
        autoApproveValueRef.current.set(convId, approvalMode);
      }
      const currentDesired = autoApproveValueRef.current.get(convId) ?? approvalMode;
      if (currentDesired === next) return Promise.resolve("ok");
      const seq = (autoApproveSeqRef.current.get(convId) ?? 0) + 1;
      autoApproveSeqRef.current.set(convId, seq);
      autoApproveValueRef.current.set(convId, next);
      autoApproveInFlightRef.current.set(
        convId,
        (autoApproveInFlightRef.current.get(convId) ?? 0) + 1,
      );
      const applyState = (mode: ConversationApprovalMode) => {
        const aa = mode !== "manual";
        setConversations((curr) =>
          curr.map((c) =>
            c.id === convId ? { ...c, auto_approve: aa, approval_mode: mode } : c,
          ),
        );
        setArchivedConversations((curr) =>
          curr.map((c) =>
            c.id === convId ? { ...c, auto_approve: aa, approval_mode: mode } : c,
          ),
        );
      };
      const rank = (m: ConversationApprovalMode) =>
        m === "autonomous" ? 2 : m === "auto" ? 1 : 0;
      if (rank(next) > rank(approvalMode)) {
        autoApproveDisplayedRef.current.set(convId, next);
        applyState(next);
      } else {
        // Keep showing the higher approval tier until the downgrade POST
        // commits on the server so the header never claims approval is required
        // while a streaming turn still sees the higher live tier.
        autoApproveDisplayedRef.current.set(convId, approvalMode);
      }
      const url = conversationApiUrl(convId, "/auto-approve");
      if (!url) {
        autoApproveInFlightRef.current.set(
          convId,
          Math.max(0, (autoApproveInFlightRef.current.get(convId) ?? 1) - 1),
        );
        return Promise.resolve("failed");
      }
      const prev = autoApproveChainRef.current.get(convId) ?? Promise.resolve();
      let outcome: "ok" | "prompted" | "failed" = "failed";
      const run = prev.then(async () => {
        try {
          const res = await fetch(url, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({
              approval_mode: next,
              auto_approve: next !== "manual",
            }),
          });
          if (res.status === 409) {
            applyLocalAutonomousAccepted(false);
            requireAutonomousAccept(() => void changeApprovalModeTo("autonomous"));
            outcome = "prompted";
            throw new Error(tr("HTTP {0}", [res.status]));
          }
          if (!res.ok) throw new Error(tr("HTTP {0}", [res.status]));
          let committed: ConversationApprovalMode = next;
          try {
            const body = (await res.json()) as {
              auto_approve?: boolean;
              approval_mode?: ConversationApprovalMode;
            };
            if (body?.approval_mode || typeof body?.auto_approve === "boolean") {
              committed = resolveApprovalMode(
                body.approval_mode,
                body.auto_approve ?? next !== "manual",
              );
            }
          } catch {
            // ignore empty/non-JSON body (204 No Content)
          }
          autoApproveCommittedRef.current.set(convId, committed);
          if (committed !== "autonomous") {
            cancelLocalPendingAutoSubmits(convId);
          }
          if (autoApproveSeqRef.current.get(convId) === seq) {
            autoApproveDisplayedRef.current.set(convId, committed);
            autoApproveValueRef.current.set(convId, committed);
            applyState(committed);
          }
          outcome = "ok";
        } catch {
          if (autoApproveSeqRef.current.get(convId) === seq) {
            const fallback = autoApproveCommittedRef.current.get(convId) ?? "manual";
            autoApproveDisplayedRef.current.set(convId, fallback);
            autoApproveValueRef.current.set(convId, fallback);
            applyState(fallback);
          }
        } finally {
          autoApproveInFlightRef.current.set(
            convId,
            Math.max(0, (autoApproveInFlightRef.current.get(convId) ?? 1) - 1),
          );
        }
      });
      autoApproveChainRef.current.set(convId, run);
      return run.then(() => outcome);
    },
    [
      applyLocalAutonomousAccepted,
      approvalMode,
      activeConversationId,
      cancelLocalPendingAutoSubmits,
      requireAutonomousAccept,
      setPendingApprovalModeForKey,
      setConversations,
      setArchivedConversations,
    ],
  );
  const requestApprovalModeChange = useCallback(
    (next: ConversationApprovalMode) => {
      if (next === "autonomous" && approvalMode !== "autonomous") {
        requireAutonomousAccept(() => changeApprovalMode("autonomous"));
        return;
      }
      changeApprovalMode(next);
    },
    [approvalMode, changeApprovalMode, requireAutonomousAccept],
  );
  const toggleAutoApprove = useCallback(() => {
    changeApprovalMode(approvalMode !== "manual" ? "manual" : "auto");
  }, [approvalMode, changeApprovalMode]);
  const [isLoadingMcpServers, setIsLoadingMcpServers] = useState(false);
  const [schedulesByConv, setSchedulesByConv] = useState<
    Map<string, ChatSchedule[]>
  >(() => new Map());
  // The note an administrator pinned to each chat this page has read
  // (ADR-0117); absent when the chat has none.
  const [adminNoteByConv, setAdminNoteByConv] = useState<
    Map<string, AdminNoteState>
  >(() => new Map());
  // For the rail's patrol and temporary marks: what each chat's schedules,
  // where this page has read them, amount to.
  const scheduleKindByConv = useMemo(() => {
    const kinds = new Map<string, "patrol" | "timer" | "none">();
    for (const [id, schedules] of schedulesByConv) {
      const live = liveSchedules(schedules);
      kinds.set(id, live.some((sc) => sc.kind !== "timer") ? "patrol" : live.length > 0 ? "timer" : "none");
    }
    return kinds;
  }, [schedulesByConv]);
  // The open chat, when it is one of the person's own temporary chats inside
  // its warning window (docs/CHAT-RETENTION.md): the chat itself then says
  // how long it has left. Read from the owner's own listing, so a teammate's
  // chat, an archived chat and a chat that something keeps never show it.
  const retention = retentionPolicy(serverConfig);
  const retentionNow = useNowSeconds();
  const expiringActiveChat = useMemo(() => {
    const conversation = conversations.find((c) => c.id === activeConversationId);
    if (!conversation || !isTemporaryChat(conversation, scheduleKindByConv)) return null;
    const daysLeft = expiresInDays(
      conversation.updated_at,
      { ttlDays: retention.ttlDays, warningDays: retention.warningDays },
      retentionNow,
    );
    return daysLeft === null ? null : { conversation, daysLeft };
  }, [conversations, activeConversationId, scheduleKindByConv, retention.ttlDays, retention.warningDays, retentionNow]);
  // The memory manager's state and actions (useChatMemories, #2008).
  const memories = useChatMemories(
    activeConversationId,
    serverConfig.teamChatsSharedByDefault || teamChatsSharedByDefault,
  );
  // Projects modal state: null = closed; {} = open on the list; create opens
  // straight into the new-project form (the rail's +); selectId opens with
  // that project selected (the rail kebab's "Edit project…").
  const [projectsModal, setProjectsModal] = useState<null | {
    create?: boolean;
    selectId?: string;
  }>(null);
  // Project home (#509 follow-up): the page a project's rail row opens —
  // chats, sources, instructions, per-project settings. null = normal chat
  // view. settings=true opens straight into the settings dialog (the rail
  // kebab's "Project settings…").
  // A Home (docs/SIDEBAR.md) the boot could not open in its own place,
  // opened once the boot settles.
  const pendingHomeRef = useRef<SidebarItem | null>(null);
  const [projectHome, setProjectHome] = useState<null | {
    id: string;
    settings?: boolean;
    // "Share project first" (B14): open with the share-the-project confirm
    // up, naming the chat the owner came from.
    shareFirst?: { conversationId: string; title: string };
    // "Manage in Sources" / a toast's "Manage": open at this chat's group.
    sourcesFocus?: string;
  }>(null);
  // New project (B27): null = closed. teamPreselected / moveChat are the
  // share dialog's A1b path ("Create shared project"): the team starts
  // selected, and on create the chat moves in and is shared.
  const [newProjectDialog, setNewProjectDialog] = useState<null | {
    teamPreselected?: boolean;
    moveChat?: { id: string; title: string };
  }>(null);
  // The dialog that is open NOW, for a create that resolves later: the
  // dialog can be dismissed (or replaced by another) while its request is
  // in flight, and that completion must not act on — or close — the new one.
  const newProjectDialogRef = useRef(newProjectDialog);
  useEffect(() => {
    newProjectDialogRef.current = newProjectDialog;
  }, [newProjectDialog]);
  // A shared chat staged for archiving while B34's confirm is up.
  const [pendingSharedArchive, setPendingSharedArchive] =
    useState<ConversationSummary | null>(null);
  // Toasts with one action (ChatToasts): the move toast's "Share with
  // <team>", and the confirmations the project flows end with.
  const { notify } = useChatToast();
  // A teammate's team-shared chat, open in the read-only viewer (ADR-0057).
  // The conversation id alone: the viewer is always opened FROM a project
  // home, which stays set underneath, so Back is just "close me".
  const [teamChatView, setTeamChatView] = useState<string | null>(null);
  // A team link (`/chat?team=<id>`) that did not open: B22 (signed in, not
  // on the chat's team) or B23 (not shared anymore). A full-page dead end
  // like the viewer; opening any conversation dismisses it.
  const [teamLinkNotice, setTeamLinkNotice] =
    useState<TeamLinkNoticeState | null>(null);
  // This page was opened by a team link the server has not answered yet: the
  // chat drawn meanwhile is not the one the person came for.
  const [teamLinkPending, setTeamLinkPending] = useState(
    () => typeof window !== "undefined" && new URLSearchParams(window.location.search).has("team"),
  );
  // branch_origin from GET /conversations/{id}, per conversation: present
  // only on a teammate's branch, it drives the B20 banner and which files
  // the branch transcript renders as locked names.
  // A Map, not an object: the keys are conversation ids from the server,
  // and a plain object would let a key like "__proto__" write a prototype.
  const [branchOrigins, setBranchOrigins] = useState<
    ReadonlyMap<string, BranchOrigin>
  >(() => new Map());

  const [sidebarQuery, setSidebarQuery] = useState("");
  // Rail organization filters (#258/#279): a set of
  // labels (AND). Driving the sectioned-vs-filtered view in the rail.
  const [filterLabels, setFilterLabels] = useState<string[]>([]);
  const [filterNeedsApproval, setFilterNeedsApproval] = useState(false);
  // pendingAttachments holds files the user has picked but not yet sent.
  // We upload them to the server on submit, get back metadata with a
  // server-trusted path, and forward that in the /api/chat body. The
  // backing per-conv records live in usePerConvComposerState (destructured
  // above as pendingAttachments / isUploadingAttachments).
  const [isDraggingOver, setIsDraggingOver] = useState(false);
  const dragCounterRef = useRef(0);
  // spreadsheetNudgeDismissed gates the "switch to advanced model"
  // banner that appears when a heavy .xlsx is queued on the default
  // model. Cleared automatically when the attachment list empties so
  // the next upload re-arms the suggestion.
  const [spreadsheetNudgeDismissed, setSpreadsheetNudgeDismissed] =
    useState(false);
  // Compaction state. isSummarizing gates the Summarize button (and
  // disables it while the network call is in flight). summarizeStream
  // accumulates the streaming summary text as the model generates it
  // — feeds the progress card so the user sees the summary materialize
  // instead of staring at a frozen spinner for 30-60s. summaryExpanded
  // reveals pre-summary messages — collapsed by default so the
  // freshly-compacted chat reads as a clean phase boundary; reset on
  // conversation switch.
  const [isSummarizing, setIsSummarizing] = useState(false);
  const [summarizeError, setSummarizeError] = useState<string | null>(null);
  const [summarizeStream, setSummarizeStream] = useState("");
  const [summarizeStartedAt, setSummarizeStartedAt] = useState<number | null>(
    null,
  );
  const [summaryExpanded, setSummaryExpanded] = useState(false);
  // The chat a summarize stream belongs to, and its abort handle (#1999).
  const [summarizeConvId, setSummarizeConvId] = useState<string | null>(null);
  const summarizeAbortRef = useRef<AbortController | null>(null);
  // Unmounting (closing or leaving the app) ends a summarize stream in
  // flight. Switching chats does NOT: the server finishes the summary only
  // while the request is open, so the stream is read to completion and its
  // summary lands; only the reload and the progress card stay with the
  // summarized chat.
  useEffect(
    () => () => {
      summarizeAbortRef.current?.abort();
    },
    [],
  );
  const spreadsheetNudge = useMemo(
    () =>
      decideSpreadsheetNudge({
        attachments: pendingAttachments.map((a) => ({
          name: a.name,
          size: a.size,
        })),
        selectedModel,
        dismissed: spreadsheetNudgeDismissed,
      }),
    [pendingAttachments, selectedModel, spreadsheetNudgeDismissed],
  );
  // Informational banner when the queued attachments are big enough that
  // the send will noticeably stall on upload. Purely derived — it appears
  // with the files and disappears when they're removed or sent.
  const uploadSizeWarning = useMemo(
    () =>
      largeUploadWarning(
        pendingAttachments.reduce((sum, a) => sum + a.size, 0),
      ),
    [pendingAttachments],
  );
  const promptRef = useRef<HTMLTextAreaElement | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const streamEndRef = useRef<HTMLDivElement | null>(null);
  const conversationRef = useRef<HTMLElement | null>(null);
  // When a send_email approval is appended via SSE, the new card may land
  // below the fold (especially after a preview_email card has expanded an
  // iframe and pushed the send card off-screen). Queue its id so the
  // scroll effect below brings it into view minimally on the next render.
  const pendingApprovalScrollRef = useRef<string | null>(null);
  const pendingHistoryScrollRef = useRef<string | null>(null);
  const searchRef = useRef<HTMLInputElement | null>(null);
  const modelPickerRef = useRef<HTMLDivElement | null>(null);
  // Direct ref on the model <input> so an option-pick handler can blur
  // it explicitly. Without an explicit blur the input keeps focus
  // (because option onMouseDown preventDefault is what stops the picker
  // from re-opening), and on touch that means the keyboard stays up
  // and the wrapper's `focus-within` keeps it expanded long after the
  // user is done picking.
  const modelInputRef = useRef<HTMLInputElement | null>(null);
  const personaPickerRef = useRef<HTMLDivElement | null>(null);
  const mcpPickerRef = useRef<HTMLDivElement | null>(null);
  const fadeTimeoutsRef = useRef<number[]>([]);
  useEffect(() => {
    messagesByConvRef.current = messagesByConv;
  }, [messagesByConv]);

  useEffect(() => {
    activeConversationIdRef.current = activeConversationId;
  }, [activeConversationId]);

  // Mirror the cross-navigation slice of chat state into the module store on
  // every change, so leaving /chat (which unmounts this component) always
  // leaves a fresh snapshot for the next mount to rehydrate from. Gated on
  // `bootstrapped` so a mid-cold-start unmount can't persist a half-empty
  // snapshot that a return would then treat as a warm cache. See
  // ./chatSessionStore.
  useEffect(() => {
    if (!bootstrapped) return;
    writeChatSession({
      messagesByConv,
      historyWindowByConv: historyWindows,
      conversations,
      archivedConversations,
      activeConversationId,
      personas,
      defaultPersona,
      selectedPersona,
      pendingPersonaByConv: new Map(pendingPersonaByConvRef.current),
      serverModelByConv: new Map(serverModelByConvRef.current),
      selectedModel,
      skills,
      serverConfig,
      userEmail,
    });
  }, [
    bootstrapped,
    messagesByConv,
    historyWindows,
    conversations,
    archivedConversations,
    activeConversationId,
    personas,
    defaultPersona,
    selectedPersona,
    selectedModel,
    skills,
    serverConfig,
    userEmail,
  ]);

  // Keyboard shortcuts are registered declaratively through the shared
  // useKeyboardShortcuts hook below (search the comment "shortcut catalog"),
  // placed after the callbacks they invoke (clearConversation etc.) are in
  // scope. The two ad-hoc window keydown listeners that used to live here — the
  // #308 search palette binding and an older sidebar-search focus binding — were
  // folded into that one registration so every shortcut is discoverable in the
  // "?" help overlay (#306).

  useEffect(() => {
    const onPointerDown = (event: MouseEvent) => {
      const target = event.target;
      if (!(target instanceof Node)) return;
      if (modelPickerRef.current?.contains(target)) return;
      setModelPickerOpen(false);
    };
    window.addEventListener("mousedown", onPointerDown);
    return () => window.removeEventListener("mousedown", onPointerDown);
    // setModelPickerOpen is a state setter (stable), listed for exhaustive-deps.
  }, [setModelPickerOpen]);

  useEffect(() => {
    const onPointerDown = (event: MouseEvent) => {
      const target = event.target;
      if (!(target instanceof Node)) return;
      if (personaPickerRef.current?.contains(target)) return;
      setPersonaPickerOpen(false);
    };
    window.addEventListener("mousedown", onPointerDown);
    return () => window.removeEventListener("mousedown", onPointerDown);
  }, []);

  // Close the MCP Tools picker on any click outside its container. Separate
  // effect from the model-picker handler so each picker has its own ref
  // check (both can be open at once in principle, though the UI nudges
  // users to one at a time).
  useEffect(() => {
    const onPointerDown = (event: MouseEvent) => {
      const target = event.target;
      if (!(target instanceof Node)) return;
      if (mcpPickerRef.current?.contains(target)) return;
      // A row's account menu is portalled to <body>; choosing from it is
      // still inside the picker.
      if (target instanceof Element && target.closest("[data-seat-menu]")) return;
      setMcpPickerOpen(false);
    };
    window.addEventListener("mousedown", onPointerDown);
    return () => window.removeEventListener("mousedown", onPointerDown);
  }, []);

  // ── per-conversation message helpers ────────────────────────────────────

  // setConvMessages writes the array (or applies an updater) for ONE
  // conversation's slot, leaving every other slot untouched. The state
  // setter immediately mirrors into messagesByConvRef so subsequent
  // closure reads (in streamTurn callbacks etc.) see the fresh value
  // before the next render.
  const setConvMessages = (
    convId: string,
    updater: Message[] | ((prev: Message[]) => Message[]),
  ) => {
    setMessagesByConv((prev) => {
      const cur = prev.get(convId) ?? [];
      const next =
        typeof updater === "function"
          ? (updater as (p: Message[]) => Message[])(cur)
          : updater;
      const merged = new Map(prev).set(convId, next);
      messagesByConvRef.current = merged;
      return merged;
    });
  };

  // getConvMessages is a closure-safe read for callers that need the
  // CURRENT value (post-recent-setConvMessages) without going through
  // React state.
  const getConvMessages = (convId: string): Message[] =>
    messagesByConvRef.current.get(convId) ?? [];

  // renameConvKey moves a slot's array from one key to another. Used to
  // promote PENDING_CONV_KEY → the real conversation id once the server
  // emits the "conversation" event.
  const renameConvKey = (oldKey: string, newKey: string) => {
    // A chat this tab just started: nothing of it is stored but what the
    // stream goes on to name.
    if (isPendingKey(oldKey) && !heldMarksRef.current.has(newKey)) {
      heldMarksRef.current.set(newKey, { lastId: 0, rows: 0, idSum: 0 });
    }
    setMessagesByConv((prev) => {
      const slot = prev.get(oldKey);
      if (oldKey === newKey || slot === undefined) return prev;
      const next = new Map(prev);
      next.set(newKey, slot);
      next.delete(oldKey);
      messagesByConvRef.current = next;
      return next;
    });
    setUiAutoSubmitsByConv((prev) => {
      const slot = prev.get(oldKey);
      if (oldKey === newKey || slot === undefined) return prev;
      const next = new Map(prev);
      next.set(newKey, slot);
      next.delete(oldKey);
      return next;
    });
  };

  // clearConvSlot drops a single conversation's messages from memory.
  // Called by the Clear button and by deleteConversationById so
  // long-lived sessions don't accumulate slots forever.
  const clearConvSlot = (convId: string) => {
    setMessagesByConv((prev) => {
      if (!prev.has(convId)) return prev;
      const next = new Map(prev);
      next.delete(convId);
      messagesByConvRef.current = next;
      return next;
    });
    heldMarksRef.current.delete(convId);
    caughtUpToRef.current.delete(convId);
    // Nothing of the conversation is held any more, so no part of it is.
    setHistoryWindow(convId, undefined);
    setUiAutoSubmitsByConv((prev) => {
      if (!prev.has(convId)) return prev;
      const next = new Map(prev);
      next.delete(convId);
      return next;
    });
  };

  // What's currently visible? Active conversation's messages, or the
  // PENDING slot if we're in the middle of submitting a brand-new chat.
  // (currentConvKey is declared up top so the per-conv composer derivations
  // can use it.)
  const messages = useMemo(() => {
    return messagesByConv.get(currentConvKey) ?? [];
  }, [currentConvKey, messagesByConv]);
  // Set while only the newest part of this conversation is loaded.
  const heldWindow = historyWindows.get(currentConvKey);
  // What card state and the dashboard board are derived from: the loaded
  // messages, preceded by the cards older than them. Never drawn as rows.
  const cardMessages = useMemo(
    () =>
      heldWindow && heldWindow.prelude.length > 0
        ? [...heldWindow.prelude, ...messages]
        : messages,
    [heldWindow, messages],
  );

  // Context-usage signal. Hoisted up here so both the conversation
  // totals chip (in the stats panel) and the composer-side compact
  // ring share one computation. We want the FINAL step's input size
  // of the most recent turn — that's the honest "what's in the
  // model's context window right now" number. The summed
  // promptTokens field would overcount on multi-step agentic turns
  // (9 tool calls × 200k average input per call = 1.8M reported,
  // even though no single step ever sent more than 200k of context).
  // Production incident: that overcounting drove an impossible
  // "200%" context indicator on a heavy fast.io discovery turn
  // (conv 3460d911).
  //
  // Compaction marker (`kind === "summary"`) acts as a hard reset:
  // when we hit one before finding a newer turn, return 0 so the
  // ring clears immediately. The summary marker's OWN prompt_tokens
  // is large (it fed the whole pre-compact history to the model that
  // produced the summary), but that reflects compaction's cost, not
  // the next turn's context fill — the next user turn will only send
  // the summary + new message, dropping prompt_tokens back to low.
  const latestPromptTokens = useMemo(() => {
    for (let i = messages.length - 1; i >= 0; i--) {
      const m = messages[i];
      if (m.kind === "summary") return 0;
      if (m.summary) {
        // Prefer the last-step value when the server provided it
        // (added in the "200%" bugfix). Fall back to the summed
        // promptTokens for older persisted summaries so legacy
        // conversations still get SOME indicator; the renderer's
        // 100%+ clamp keeps that fallback from showing an
        // impossible percentage.
        const lastStep = m.summary.promptTokensLastStep;
        if (typeof lastStep === "number" && lastStep > 0) return lastStep;
        if (m.summary.promptTokens > 0) return m.summary.promptTokens;
      }
    }
    return 0;
  }, [messages]);
  const selectedCatalogSlug = catalogModelSlug(selectedModel, modelRouting);
  const selectedCatalogModel = useMemo(
    () =>
      catalogModels.find((m) => m.slug === selectedCatalogSlug) ??
      rankedModels.find((m) => m.slug === selectedCatalogSlug),
    [catalogModels, rankedModels, selectedCatalogSlug],
  );
  const contextLength =
    selectedCatalogModel?.contextLength ??
    workspaceModels.find((m) => m.slug === selectedModel.trim())?.contextLength;
  // Display label for the model chip: tier alias ("default"/"advanced") >
  // catalog/ranked display name > the raw slug (or in-progress typed text).
  // Keeps the chip showing the same string as the model's menu row rather
  // than the OpenRouter slug.
  const selectedModelLabel = useMemo(() => {
    // An operator pin label wins; read from the client-config snapshot so the
    // chip re-labels when that payload lands after the catalog did.
    const pinLabel = workspaceModelTiers?.pinned.find(
      (p) => p.slug === selectedModel,
    )?.label;
    if (pinLabel) return pinLabel;
    const alias = labelForModel(selectedModel);
    if (alias !== selectedModel) return alias;
    const slug = selectedModel.trim();
    if (!slug) return selectedModel;
    if (selectedCatalogModel && selectedCatalogSlug !== slug) {
      const name =
        pinnedLabelFor(selectedCatalogSlug) ?? selectedCatalogModel.name;
      return `${slug.slice(0, slug.indexOf("/"))}: ${name}`;
    }
    const known =
      selectedCatalogModel ?? workspaceModels.find((m) => m.slug === slug);
    return known?.name ?? selectedModel;
  }, [
    selectedModel,
    selectedCatalogModel,
    selectedCatalogSlug,
    workspaceModels,
    workspaceModelTiers,
  ]);
  // Prices for the currently selected slug, feeding the cost indicator on the
  // composer's model chip. Unknown slugs (a half-typed custom slug, a
  // workspace-provider model) resolve to null and the chip shows no tier.
  // An operator pin's displayed price (FLEET_PINNED_MODELS) overrides the
  // catalog's, matching the row the user picked it from.
  const selectedPin = workspaceModelTiers?.pinned.find(
    (p) => p.slug === selectedModel.trim() || p.slug === selectedCatalogSlug,
  );
  const selectedModelFree = selectedPin?.free === true;
  const selectedModelPrices = useMemo<ModelPrices | null>(() => {
    const known = selectedCatalogModel;
    const override = pinnedPrices(selectedPin);
    if (!known && override.pricePrompt === undefined && override.priceCompletion === undefined) {
      return null;
    }
    return {
      pricePrompt: override.pricePrompt ?? known?.pricePrompt,
      priceCompletion: override.priceCompletion ?? known?.priceCompletion,
    };
  }, [selectedCatalogModel, selectedPin]);
  const contextUsage = useMemo<ContextUsage | null>(
    () =>
      computeContextUsage({
        promptTokens: latestPromptTokens,
        contextLength,
      }),
    [latestPromptTokens, contextLength],
  );

  // One-shot "you should compact" toast. Fires for 3s the moment the
  // active conversation's context first crosses into the danger band
  // (≥90%). Deliberately not a persistent pill — that read as a
  // permanent scold; this is a single brief nudge and then gets out of
  // the way. Switching conversations resets the latch without firing
  // so loading an already-full chat doesn't blast a toast.
  const [compactToastVisible, setCompactToastVisible] = useState(false);
  const compactToastStateRef = useRef<{
    severity: string;
    convId: string | null;
  }>({
    severity: "ok",
    convId: null,
  });
  useEffect(() => {
    const currentSeverity = contextUsage?.severity ?? "ok";
    const currentConvId = activeConversationId;
    const prev = compactToastStateRef.current;
    compactToastStateRef.current = {
      severity: currentSeverity,
      convId: currentConvId,
    };

    // Conversation just changed → snapshot the new state without
    // firing. Otherwise opening a long chat that's already at 95%
    // would always pop the toast.
    if (prev.convId !== currentConvId) return;

    if (currentSeverity === "danger" && prev.severity !== "danger") {
      setCompactToastVisible(true);
      const id = window.setTimeout(() => setCompactToastVisible(false), 3000);
      return () => window.clearTimeout(id);
    }
  }, [contextUsage?.severity, activeConversationId]);

  // Theme bootstrap + toggle (read the persisted/system pref, apply
  // data-theme, follow the OS until the user chooses) live in the shared
  // useTheme hook, consumed by the <ThemeToggle/> in this view's header.

  // showStats boot: read once from localStorage. Kept in its own effect
  // (not merged with theme) so SSR hydration doesn't flicker the chip on
  // for a frame before the persisted pref wins. The read happens
  // post-mount (window is only available client-side); the setState is
  // deferred to a microtask so it lands outside the effect's synchronous
  // phase — it patches React state from an external system (localStorage)
  // rather than synchronously cascading a render off the effect body.
  useEffect(() => {
    const stored = readPref("chat-show-stats");
    if (stored !== "1") return;
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) setShowStats(true);
    });
    return () => {
      cancelled = true;
    };
  }, []);

  // NOTE: the catalog-load, visibility-refresh, and initial-load mount
  // effects that used to live here reference callbacks (loadCatalogModels,
  // reattachToConv, refreshConversations, loadConversation,
  // loadMcpServerCatalogPreview) declared further down. They have been
  // moved to just after those declarations (search "mount effects, hoisted
  // below their callback dependencies") so the effect bodies never read a
  // callback before it is declared. Their relative order is preserved.

  // Textarea autosize — clamp at MAX_COMPOSER_HEIGHT_PX (the single source
  // of truth; the textarea's Tailwind classes omit any `max-h-*` so this
  // JS clamp is the only one). `overflow-y-auto` + `transition-[height]`
  // on the element handle the scroll + smooth-growth once capped.
  useEffect(() => {
    const textarea = promptRef.current;
    if (!textarea) return;
    textarea.style.height = "auto";
    textarea.style.height = `${Math.min(textarea.scrollHeight, MAX_COMPOSER_HEIGHT_PX)}px`;
  }, [prompt]);

  const updateJumpToLatestVisibility = () => {
    const scrollParent = conversationRef.current;
    if (!scrollParent) {
      setShowJumpToLatest(false);
      return;
    }
    const distanceFromBottom =
      scrollParent.scrollHeight -
      scrollParent.scrollTop -
      scrollParent.clientHeight;
    setShowJumpToLatest(distanceFromBottom > 240);
  };

  // ChatTranscript owns content-follow scrolling. This separate effect only
  // positions a newly loaded history; scroll events update the jump control.

  useEffect(() => {
    const conversationId = activeConversationId;
    if (
      !conversationId ||
      pendingHistoryScrollRef.current !== conversationId ||
      isLoadingHistory
    )
      return;

    let frameId = 0;
    let timeoutId: number | null = null;
    const scrollToBottom = () => {
      const scrollParent = conversationRef.current;
      if (!scrollParent) return;
      scrollParent.scrollTop = scrollParent.scrollHeight;
      updateJumpToLatestVisibility();
    };

    frameId = window.requestAnimationFrame(() => {
      scrollToBottom();
      timeoutId = window.setTimeout(scrollToBottom, 80);
    });
    pendingHistoryScrollRef.current = null;

    return () => {
      window.cancelAnimationFrame(frameId);
      if (timeoutId !== null) window.clearTimeout(timeoutId);
    };
  }, [activeConversationId, isLoadingHistory, messages.length]);

  // Bring a freshly-staged send_email approval card into view. The SSE
  // handler queues the approval id; this effect runs after React commits
  // the new card to the DOM and uses block:"nearest" so users already
  // viewing the card aren't re-scrolled.
  useEffect(() => {
    const id = pendingApprovalScrollRef.current;
    if (!id) return;
    const el = document.querySelector(`[data-approval-id="${id}"]`);
    if (el) {
      el.scrollIntoView({ block: "nearest", behavior: "smooth" });
      pendingApprovalScrollRef.current = null;
    }
  }, [messages]);

  useEffect(() => {
    const scrollParent = conversationRef.current;
    if (!scrollParent) return;
    updateJumpToLatestVisibility();
    const handleScroll = () => updateJumpToLatestVisibility();
    scrollParent.addEventListener("scroll", handleScroll, { passive: true });
    return () => scrollParent.removeEventListener("scroll", handleScroll);
  }, [isLoadingHistory, messages.length]);

  useEffect(() => {
    // Capture refs into locals so the cleanup doesn't read a "stale" ref
    // by lint rules. The Map/array is mutated in place across the
    // component's lifetime — `controllers` and `fades` both point at the
    // same live container we just want to drain on unmount.
    const controllers = abortControllersRef.current;
    const fades = fadeTimeoutsRef.current;
    return () => {
      for (const controller of controllers.values()) {
        controller.abort();
      }
      fades.forEach((t) => window.clearTimeout(t));
    };
    // abortControllersRef is a stable ref from useTurnStreamState — listing
    // it keeps exhaustive-deps honest without changing the mount-once run.
  }, [abortControllersRef]);

  // Keep the tab's client config current. Tiers and the lockdown list they
  // drive are re-read on mount, on coming back into view, focus, online, and
  // a 5-minute interval while visible, so a long-lived tab picks up an operator's change
  // without a reload. (Deploy detection used to ride on these same events
  // here; it is app-wide now — shared/deployDrift.ts, surfaced by
  // shared/UpdateNotice.tsx — so every page notices a deploy, not just chat.)
  useEffect(() => {
    const handle = () => {
      // Tiers and the lockdown list they drive move as ONE snapshot: refresh
      // client-config first (it publishes the live tiers module-wide), and
      // only install the new allow-list if that succeeded. Taking the new
      // list against the old tiers is the divergence itself — the tab would
      // start a lockdown chat on a default the server had stopped accepting.
      // Both stale is consistent; the next tick tries again.
      void refreshClientConfig().then((ok) => {
        if (ok) void refreshServerConfig();
      });
    };
    handle();
    // The interval rests while the tab is hidden and re-reads once as it
    // comes back into view — not as it is hidden (#2004).
    const stopInterval = startVisibleInterval(handle, 5 * 60 * 1000);
    window.addEventListener("focus", handle);
    window.addEventListener("online", handle);
    return () => {
      stopInterval();
      window.removeEventListener("focus", handle);
      window.removeEventListener("online", handle);
    };
  }, [refreshServerConfig]);

  // (Initial-load mount effect moved below its callback dependencies — see
  // "mount effects, hoisted below their callback dependencies".)

  const [approvalClockSec, setApprovalClockSec] = useState(() => Math.floor(Date.now() / 1000));
  const earliestPendingApprovalExpiry = useMemo(() => {
    let earliest = 0;
    for (const m of messages) {
      for (const a of m.approvals ?? []) {
        if (a.status === "pending" && !a.executing && a.expiresAt && a.expiresAt > approvalClockSec) {
          if (earliest === 0 || a.expiresAt < earliest) earliest = a.expiresAt;
        }
      }
    }
    return earliest;
  }, [messages, approvalClockSec]);
  useEffect(() => {
    if (earliestPendingApprovalExpiry === 0) return;
    const now = Math.floor(Date.now() / 1000);
    if (earliestPendingApprovalExpiry <= approvalClockSec) return;
    const delayMs = Math.max(0, (earliestPendingApprovalExpiry - now) * 1000) + 250;
    const timer = window.setTimeout(() => setApprovalClockSec(Math.floor(Date.now() / 1000)), delayMs);
    return () => window.clearTimeout(timer);
  }, [earliestPendingApprovalExpiry, approvalClockSec]);

  const activePendingApprovalCount = useMemo(() => {
    let n = 0;
    for (const m of messages) {
      for (const a of m.approvals ?? []) {
        if (awaitsDecision(a) && !a.executing && (!a.expiresAt || a.expiresAt > approvalClockSec)) {
          n += 1;
        }
      }
    }
    return n;
  }, [messages, approvalClockSec]);

  const effectiveConversations = useMemo(() => {
    if (!activeConversationId || messages.length === 0) return conversations;
    const cur = conversations.find((c) => c.id === activeConversationId);
    if (!cur || (cur.pending_approval_count ?? 0) === activePendingApprovalCount) return conversations;
    return conversations.map((c) =>
      c.id === activeConversationId ? { ...c, pending_approval_count: activePendingApprovalCount } : c,
    );
  }, [conversations, activeConversationId, messages.length, activePendingApprovalCount]);

  // The flat filtered list (labels + title query + needs-approval). When no
  // filter is active this is the full active list, so "select all visible"
  // stays correct.
  const filteredConversations = useMemo(
    () =>
      filterConversations(effectiveConversations, {
        labels: filterLabels,
        query: sidebarQuery,
        needsApproval: filterNeedsApproval,
      }),
    [effectiveConversations, filterLabels, sidebarQuery, filterNeedsApproval],
  );

  // Keyboard list-navigation (#306). visibleOrder is the exact top-to-bottom
  // order the sidebar renders (shared helper so nav and rendering can't drift):
  // filtered results when a filter is active, otherwise pinned-unfiled then
  // recent-unfiled. j/k move `focusedConversationId` through this list; Enter
  // opens it; p/a/#/r act on it. The cursor is separate from
  // activeConversationId (the open conversation).
  const [focusedConversationId, setFocusedConversationId] = useState<
    string | null
  >(null);
  // Rename request to the sidebar (it owns the inline-edit state). The `r`
  // shortcut bumps the nonce; the sidebar opens its editor for that id.
  const [renameSignal, setRenameSignal] = useState<{
    id: string;
    nonce: number;
  } | null>(null);
  // Edit-last-user-message request to the transcript (it owns the edit state).
  // The `e` shortcut bumps the nonce paired with the target message id. Pairing
  // with the id (rather than a bare counter) means a message that merely
  // *becomes* the last user turn later — e.g. after a rollback — never
  // spuriously enters edit mode: only an explicit request for its id does.
  const [editLastUserSignal, setEditLastUserSignal] = useState<{
    id: number;
    nonce: number;
  } | null>(null);
  // Projects for the rail section (#509 follow-up): the sidebar shows the
  // top few most-recently-updated projects as drag targets / dropdowns. The
  // ProjectsModal still owns its own fetching (it's self-contained); this
  // list only feeds the rail, refreshed on boot and when the modal closes
  // (the modal is where projects get created/renamed). Declared here, above
  // visibleOrder, because that memo needs the set of projects the viewer can
  // see to decide which chats are "unfiled".
  const [projects, setProjects] = useState<Project[]>([]);
  // Whether the projects list has loaded once: an empty list then means "no
  // projects", not "not read yet" (the sidebar's project shortcuts use it).
  const [projectsLoaded, setProjectsLoaded] = useState(false);
  // Whether the shared/multiplayer conversation list has loaded once (the
  // sidebar tells "not available" from "not read yet" by it).
  const [teamSharedLoaded, setTeamSharedLoaded] = useState(false);
  // Whether the archived conversation list has loaded once (it is read after
  // the boot, not with it).
  const [archivedLoaded, setArchivedLoaded] = useState(false);
  // The person's own chat orders by scope — "pinned", and "project:<id>" for
  // their chats in a project (docs/CHAT-ORDER.md) — set in the rail's
  // reorder mode and saved per user on the server. Empty until read (or for a
  // scope never ordered): those chats keep the server's most-recent-first
  // order. Declared here because visibleOrder reads the pinned one.
  const [chatOrders, setChatOrders] = useState<Record<string, string[]>>({});
  // How Temporary chats are sorted. A view preference, remembered on this
  // device (browser storage), not an order: those chats expire with
  // inactivity, so a hand-placed one would keep being displaced.
  const [recentSort, setRecentSortState] = useState<RecentSort>(() => {
    const saved = readPref(RECENT_SORT_ITEM);
    return isRecentSort(saved) ? saved : "activity";
  });
  const setRecentSort = useCallback((next: RecentSort) => {
    setRecentSortState(next);
    // Storage unavailable: the choice lasts for this page only.
    writePref(RECENT_SORT_ITEM, next);
  }, []);
  const projectChatsInChats = useSidebar().layout.project_chats;
  const visibleOrder = useMemo(
    () =>
      visibleConversationOrder({
        all: conversations,
        filtered: filteredConversations,
        filtering: filterLabels.length > 0 || sidebarQuery.trim().length > 0 || filterNeedsApproval,
        // Must mirror ConversationSidebar's own set, or j/k walks rows the
        // sidebar isn't rendering.
        knownProjectIds:
          projects.length > 0 ? new Set(projects.map((p) => p.id)) : undefined,
        pinOrder: chatOrders[PINNED_ORDER_SCOPE],
        recentSort,
        projectChats: projectChatsInChats,
      }),
    [
      conversations,
      filteredConversations,
      filterLabels,
      sidebarQuery,
      filterNeedsApproval,
      projects,
      chatOrders,
      recentSort,
      projectChatsInChats,
    ],
  );

  // Validate the current model slug against /api/model-check whenever it
  // changes. Debounced so a burst of commits (a row pick, then a typed slug a
  // moment later) costs one request; the picker's search text is a draft that
  // never reaches selectedModel until Enter or a row pick, so this does not
  // fire per keystroke. A definite routing/catalog rejection blocks submission;
  // a failed check is unknown, not evidence that the chosen route is invalid.
  useEffect(() => {
    const slug = selectedModel.trim();
    if (!slug) {
      // Empty slug: drop any stale remote validation error. Deferred
      // to a microtask so the clear lands outside the effect's synchronous
      // phase (no cascading render off the effect body); a guard cancels
      // it if the slug changes again before the microtask runs.
      let cancelled = false;
      queueMicrotask(() => {
        if (!cancelled) setModelError(null);
      });
      return () => {
        cancelled = true;
      };
    }
    const controller = new AbortController();
    const timer = window.setTimeout(async () => {
      try {
        const res = await fetch(
          `/api/model-check?slug=${encodeURIComponent(slug)}`,
          {
            cache: "no-store",
            signal: controller.signal,
          },
        );
        if (!res.ok) {
          if (!controller.signal.aborted) setModelError(null);
          return;
        }
        const data = (await res.json()) as {
          allowed?: boolean;
          reason?: string;
          message?: string;
          models_url?: string;
        };
        if (controller.signal.aborted) return;
        if (data.allowed === false && data.message) {
          setModelError({
            slug,
            message: localizeError(data.message),
            modelsUrl: data.models_url ?? "https://openrouter.ai/models",
          });
        } else {
          setModelError(null);
        }
      } catch {
        // Aborted or network error — leave prior state untouched on abort;
        // on true failures fail open so an OpenRouter outage doesn't block
        // the user.
        if (!controller.signal.aborted) setModelError(null);
      }
    }, 300);
    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [selectedModel, modelRouting]);

  // Catalog loads race: opening chat A then chat B (or a new chat's preview
  // landing after a conversation's catalog) used to let whichever response
  // arrived LAST paint the Tools picker, so B could show A's connectors. Every
  // load takes a generation; a response is applied only while it is the
  // latest one AND the conversation it was fetched for is still the open one
  // (no real conversation, for the preview). The spinner follows the latest
  // load.
  const mcpCatalogGenRef = useRef(0);
  const mcpCatalogIsCurrent = (gen: number, conversationId: string | null) =>
    gen === mcpCatalogGenRef.current &&
    (conversationId === null
      ? realConvId(activeConversationIdRef.current) === null
      : activeConversationIdRef.current === conversationId);

  // loadMcpServerCatalog fetches Optional connector controls plus locked
  // always-on status for the given conversation. Safe to call repeatedly —
  // the backend is a cheap JSON read, and a superseded load is ignored.
  const loadMcpServerCatalog = async (conversationId: string) => {
    const url = conversationApiUrl(conversationId, "/mcp-servers");
    if (!url) return;
    const gen = ++mcpCatalogGenRef.current;
    setIsLoadingMcpServers(true);
    try {
      const response = await fetch(url, { cache: "no-store" });
      if (!response.ok) return;
      const data = (await response.json()) as {
        servers?: MCPServerInfo[];
        categories?: PickerCategory[];
        account_groups?: AccountGroups;
      };
      if (!mcpCatalogIsCurrent(gen, conversationId)) return;
      setMcpServers((data.servers ?? []).map(localizeConnector));
      if (data.categories?.length) setMcpCategories(data.categories);
      setMcpAccountGroups(data.account_groups ?? null);
    } catch {
      /* non-fatal — picker just stays empty */
    } finally {
      if (gen === mcpCatalogGenRef.current) setIsLoadingMcpServers(false);
    }
  };

  // The server-computed seed state per connector from the last catalog
  // preview: /api/mcp-servers resolves the user's Settings → Connections
  // prefs into each server's `enabled` (available AND "on for new chats",
  // else the operator's enabled_by_default). Cached in a ref so resetting to
  // a fresh chat can re-seed synchronously without duplicating pref logic
  // client-side.
  const seededEnabledRef = useRef<Map<string, boolean>>(new Map());

  const seedServerEnabled = (s: MCPServerInfo): boolean =>
    seededEnabledRef.current.get(s.name) ?? s.enabled_by_default ?? false;

  // A new-chat link's ?group= (linkAccountGroup.ts): the account group to
  // switch on in the fresh chat the link opened, once a catalog preview lists
  // it. Bound to that chat's draft key, so it never reaches a conversation
  // that exists or a later new chat, and cleared once it is applied or given
  // up on. `tries` counts the extra catalog reads spent waiting for it.
  const linkGroupRef = useRef<{
    id: string | null;
    draftKey: string;
    tries: number;
  } | null>(null);

  // The rows a catalog preview puts in the picker, with the link's group
  // switched on when one is waiting for this chat: the chip's own change
  // (linkGroupOutcome → toggleAccountGroupIn) laid over the rows as a chip
  // press is (applyGroupRows), so the first POST /api/chat carries the same
  // enabled_optional and mcp_accounts a press before Send would have set.
  const withLinkGroup = (
    rows: MCPServerInfo[],
    groups: AccountGroups | null,
    gen: number,
  ): MCPServerInfo[] => {
    const pending = linkGroupRef.current;
    if (!pending) return rows;
    if (
      pending.draftKey !== draftKeyRef.current ||
      activeConversationIdRef.current !== null
    ) {
      // The link's chat was sent or left: never apply it anywhere else.
      linkGroupRef.current = null;
      return rows;
    }
    const outcome = linkGroupOutcome(rows, groups, pending.id);
    if (
      outcome.kind === "missing" &&
      pending.id !== null &&
      pending.tries < LINK_GROUP_RETRY_MS.length
    ) {
      // Not listed yet: a live group source may answer a later read. Read
      // again only while nothing has touched the picker since this read (a
      // local change or a newer load moves the gen), so a fresh preview never
      // replaces a choice the user made in the meantime.
      linkGroupRef.current = { ...pending, tries: pending.tries + 1 };
      window.setTimeout(() => {
        if (
          linkGroupRef.current?.draftKey === pending.draftKey &&
          mcpCatalogGenRef.current === gen &&
          activeConversationIdRef.current === null
        ) {
          void loadMcpServerCatalogPreviewRef.current();
        }
      }, LINK_GROUP_RETRY_MS[pending.tries]);
      return rows;
    }
    linkGroupRef.current = null;
    switch (outcome.kind) {
      case "apply":
        return applyGroupRows(rows, outcome.rows) ?? rows;
      case "on":
        return rows;
      case "unusable":
        notify({
          tone: "warning",
          message: tr(
            "{0} has nothing that can be switched on here, so this chat opened without it.",
            [outcome.group.name],
          ),
        });
        return rows;
      case "missing":
        notify({
          tone: "warning",
          message: tr(
            "The account group in this link isn't available here, so this chat opened without it.",
          ),
        });
        return rows;
    }
  };

  // loadMcpServerCatalogPreview fetches the catalog with no per-conversation
  // opt-in state so the Tools picker can render before a conversation row
  // exists (brand-new chat, or zero prior conversations). Called at startup
  // and on new-chat resets — per-conversation state takes over once a
  // conversation loads. The backend has already merged the user's connector
  // prefs into `enabled`, so the response IS the seed state.
  const loadMcpServerCatalogPreview = async () => {
    const gen = ++mcpCatalogGenRef.current;
    try {
      const response = await fetch("/api/mcp-servers", { cache: "no-store" });
      if (!response.ok) return;
      const data = (await response.json()) as {
        servers?: MCPServerInfo[];
        categories?: PickerCategory[];
        account_groups?: AccountGroups;
      };
      const servers = data.servers ?? [];
      // The seed is the user's saved prefs, not any chat's state: always
      // refresh it. The picker rows only while no conversation took over.
      seededEnabledRef.current = new Map(
        servers.map((s) => [s.name, s.enabled]),
      );
      if (!mcpCatalogIsCurrent(gen, null)) return;
      setMcpServers(
        withLinkGroup(
          servers.map(localizeConnector),
          data.account_groups ?? null,
          gen,
        ),
      );
      if (data.categories?.length) setMcpCategories(data.categories);
      setMcpAccountGroups(data.account_groups ?? null);
    } catch {
      /* non-fatal */
    } finally {
      // A preview that supersedes an in-flight conversation load takes over
      // its spinner too: that load's own finally no longer owns the flag.
      if (gen === mcpCatalogGenRef.current) setIsLoadingMcpServers(false);
    }
  };

  // A local selection change retires every catalog load already in flight:
  // its response was read before the change, so applying it would switch the
  // row the user just flipped back (#2046). The retired load's finally no
  // longer owns the spinner, so it is cleared here; a later load sets it again.
  const supersedeMcpCatalogLoads = () => {
    mcpCatalogGenRef.current += 1;
    setIsLoadingMcpServers(false);
  };

  // toggleMcpServer optimistically flips the local enabled flag for a
  // server and POSTs the FULL enabled set to the backend. The server is
  // the source of truth for which names are valid optional servers — we
  // just compute the new set from current state and send it. On failure
  // the picker re-reads the catalog so it doesn't claim a change the
  // backend rejected (postMcpServerState).
  //
  // conversationId === null is the pre-chat case: no row exists yet, so
  // we skip the POST and keep the toggles in local state. They get
  // flushed to the server as part of the first POST /chat body.
  //
  // The body is the FULL per-conversation MCP state — `enabled_optional` AND
  // the `accounts` seat overrides (#988) — because the backend replaces both
  // wholesale; sending only the toggles would wipe every seat choice.
  const toggleMcpServer = async (
    conversationId: string | null,
    name: string,
  ) => {
    const prev = mcpServers;
    const row = prev.find((server) => server.name === name);
    // Always-on, needs-setup and unavailable rows have no switch.
    if (!row || !isToggleable(row)) return;
    const nextServers = prev.map((s) =>
      s.name === name ? { ...s, enabled: !s.enabled } : s,
    );
    supersedeMcpCatalogLoads();
    setMcpServers(nextServers);
    if (!conversationId) return;
    await postMcpServerState(conversationId, nextServers, prev);
  };

  // setMcpServersEnabled is the picker's "All on" / "All off": the rows the
  // popover or library is showing (`names`) flipped in one optimistic update
  // and one full-state POST, so a user with a dozen connectors is not
  // clicking twelve rows and the server sees one selection change, not
  // twelve. Rows with no switch are untouched. Same pre-chat rule as the
  // toggle: no conversation yet, no POST.
  const setMcpServersEnabled = async (
    conversationId: string | null,
    names: string[],
    enabled: boolean,
  ) => {
    const prev = mcpServers;
    const nextServers = setOptionalMcpServersEnabled(prev, names, enabled);
    // The helper keeps the identity of rows it does not change, so a flip
    // that changes nothing (the bar marks the button aria-disabled, but a
    // keyboard user can still activate it) neither re-renders nor POSTs.
    if (nextServers.every((row, i) => row === prev[i])) return;
    supersedeMcpCatalogLoads();
    setMcpServers(nextServers);
    if (!conversationId) return;
    await postMcpServerState(conversationId, nextServers, prev);
  };

  // setMcpServerAccount records which credential seats (logins) a server
  // should use in this conversation: one account, or several for a bundled
  // connector ("" = the user's default seat). Same optimistic-update +
  // full-state POST + re-read-on-failure shape as the toggle above; pre-chat
  // the choice stays local and rides on the first POST /chat body as
  // `mcp_accounts`.
  const setMcpServerAccount = async (
    conversationId: string | null,
    name: string,
    accounts: string[],
  ) => {
    const prev = mcpServers;
    const nextServers = prev.map((s) =>
      s.name === name ? withSelectedAccounts(s, accounts) : s,
    );
    supersedeMcpCatalogLoads();
    setMcpServers(nextServers);
    if (!conversationId) return;
    await postMcpServerState(conversationId, nextServers, prev);
  };

  // applyMcpServerRows is a click on an account-group chip: several rows'
  // switches and accounts changed at once (accountGroups.ts computed them).
  // One optimistic update and one full-state POST, like "All on"; `rows` are
  // the picker's rows with those changes applied.
  const applyMcpServerRows = async (
    conversationId: string | null,
    rows: { name: string; enabled: boolean; account?: string; selected_accounts?: string[] }[],
  ) => {
    const prev = mcpServers;
    // Row for row: the chips were given these very rows, in this order. If
    // the catalog changed under the click, do nothing.
    const nextServers = applyGroupRows(prev, rows);
    if (!nextServers || nextServers.every((row, i) => row === prev[i])) return;
    supersedeMcpCatalogLoads();
    setMcpServers(nextServers);
    if (!conversationId) return;
    await postMcpServerState(conversationId, nextServers, prev);
  };

  // Reconciling the picker against what the server actually PERSISTED, not
  // against the fact that it answered.
  //
  // handleConversationMCPServersSet intersects the requested names with its own
  // catalog and drops anything it does not recognize — silently, and with a
  // 200, by design ("the server's catalog is the authoritative whitelist"). It
  // returns the surviving set as `enabled_optional`. Treating 2xx as success
  // and keeping the optimistic state is how a connector ends up reading ON in
  // the Tools picker while every turn runs without it: the system prompt's MCP
  // roster has no `mcp_<name>_*` entry, so the agent correctly reports it has
  // no such tools and tells the user to enable a connector they can see is
  // already enabled. Both are truthful about different state, and nothing
  // reconciles them short of a reload.
  //
  // The reconciliation itself lives in mcpSelection.ts with the rest of the
  // selection rules, and is unit-tested there.
  //
  // Saves are chained per conversation (the autoApproveChainRef pattern,
  // #2046). Each POST replaces the whole selection, so two in flight at once
  // could land out of order — and the earlier one's response, applied last,
  // turned off a connector the user had just turned on.
  //
  // Each save sends exactly ITS edit: the rows that edit changed, laid over
  // what the server holds after the save ahead of it in the chain (that
  // save's persisted answer, or — if it failed — what it started from). So
  // request N carries edit N and nothing later, and a failure tells us
  // exactly which edit the server did not take.
  //
  // Only the newest save touches the picker: on success it reconciles the
  // current rows with the persisted answer; on failure it re-reads the
  // catalog rather than guessing which rows to put back. An older save's
  // outcome is folded into the newer save's request and answer instead.
  const mcpSaveChainRef = useRef<
    Map<string, Promise<MCPServerInfo[] | null>>
  >(new Map());
  const mcpSaveSeqRef = useRef<Map<string, number>>(new Map());
  const mcpSavePendingRef = useRef<Map<string, number>>(new Map());
  const postMcpServerState = async (
    conversationId: string,
    next: MCPServerInfo[],
    prev: MCPServerInfo[],
  ): Promise<void> => {
    const seq = (mcpSaveSeqRef.current.get(conversationId) ?? 0) + 1;
    mcpSaveSeqRef.current.set(conversationId, seq);
    const pending = mcpSavePendingRef.current.get(conversationId) ?? 0;
    mcpSavePendingRef.current.set(conversationId, pending + 1);
    // A chain whose saves have all settled starts over from the picker:
    // its last answer may be older than a catalog read since.
    const ahead =
      pending > 0
        ? (mcpSaveChainRef.current.get(conversationId) ??
          Promise.resolve(null))
        : Promise.resolve(null);
    const run = ahead.then(async (held) => {
      try {
        return await sendMcpServerState(
          conversationId,
          seq,
          next,
          prev,
          held,
        );
      } finally {
        mcpSavePendingRef.current.set(
          conversationId,
          Math.max(0, (mcpSavePendingRef.current.get(conversationId) ?? 1) - 1),
        );
      }
    });
    mcpSaveChainRef.current.set(conversationId, run);
    await run;
  };
  // Returns the rows the server holds after this save: the persisted answer,
  // or the base it started from when the save failed.
  const sendMcpServerState = async (
    conversationId: string,
    seq: number,
    next: MCPServerInfo[],
    prev: MCPServerInfo[],
    held: MCPServerInfo[] | null,
  ): Promise<MCPServerInfo[] | null> => {
    // This edit: the rows whose switch or seat it changed.
    const before = new Map(prev.map((row) => [row.name, row]));
    const edited = new Set<string>();
    for (const row of next) {
      const old = before.get(row.name);
      if (old && (old.enabled !== row.enabled || !sameAccounts(old, row))) {
        edited.add(row.name);
      }
    }
    // …laid over what the server holds now (the picker before this edit when
    // no earlier save is in the chain).
    const base = new Map((held ?? prev).map((row) => [row.name, row]));
    const sent = next.map((row) => {
      if (edited.has(row.name)) return row;
      const b = base.get(row.name);
      return b
        ? withSelectedAccounts({ ...row, enabled: b.enabled }, selectedAccounts(b))
        : row;
    });
    const requested = enabledOptionalMcpServerNames(sent);
    const baseRows = held ?? prev;
    const stillShown = () => activeConversationIdRef.current === conversationId;
    const isLatest = () => mcpSaveSeqRef.current.get(conversationId) === seq;
    const failed = () => {
      // Show what the server actually holds. A newer save queued behind this
      // one is built on baseRows and reconciles the picker itself.
      if (isLatest() && stillShown()) void loadMcpServerCatalog(conversationId);
      return baseRows;
    };
    const url = conversationApiUrl(conversationId, "/mcp-servers");
    if (!url) return failed();
    try {
      const response = await fetch(url, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          enabled_optional: requested,
          accounts: mcpAccountOverrides(sent),
        }),
      });
      if (!response.ok) return failed();
      const body = (await response.json()) as {
        enabled_optional?: unknown;
        accounts?: unknown;
      };
      if (!Array.isArray(body.enabled_optional)) {
        // No authoritative list came back (an older server, or a proxy that
        // rewrote the body). Leave the optimistic state alone rather than
        // clearing every toggle off a shape we did not understand.
        return sent;
      }
      const persisted = body.enabled_optional.filter(
        (n): n is string => typeof n === "string",
      );
      // Seats too: a catalog read (reopening the picker) that landed while
      // this save was in flight carries the seats from before it. The
      // response's `accounts` is what was persisted; an older server that
      // omits it is trusted to have taken what was sent.
      const persistedAccounts =
        parseAccountChoices(body.accounts) ?? mcpAccountOverrides(sent);
      // Reconciling the CURRENT rows (not this request's snapshot) keeps
      // anything a catalog load put there meanwhile.
      if (isLatest() && stillShown()) {
        setMcpServers((curr) =>
          reconcileMcpAccounts(
            reconcileMcpSelection(curr, persisted),
            persistedAccounts,
          ),
        );
      }
      const dropped = droppedOptionalMcpServerNames(requested, persisted);
      if (dropped.length > 0) {
        // The toggle visibly springing back is the user-facing signal; this is
        // the operator's. A name reaching here is one the catalog does not
        // know — a connector added or renamed in the bundle since boot is the
        // usual cause, and `fleet mcp reload` is the usual fix.
        console.error(
          "connector selection was not persisted (unknown to the server catalog):",
          dropped,
        );
      }
      return reconcileMcpAccounts(
        reconcileMcpSelection(sent, persisted),
        persistedAccounts,
      );
    } catch {
      return failed();
    }
  };

  // Keep the browser tab title in sync with the active conversation. The
  // base document title is set by app/layout.tsx; we prepend the active
  // conversation title when there is one so tab switchers show the chat
  // name instead of the bare app name. The base name comes from the runtime
  // client config (branding.app_name) so it's client-agnostic.
  useEffect(() => {
    const base = branding.app_name;
    if (!activeConversationId) {
      document.title = base;
      return;
    }
    const name = activeConversation?.title?.trim();
    document.title = name ? `${name} — ${base}` : base;
  }, [activeConversationId, activeConversation, branding.app_name]);

  // Prefer the server's (possibly auto-summarized) title for the active
  // conversation. Falls back to a first-user-message derivation for brand
  // new / unsaved chats.
  const title = useMemo(() => {
    if (activeConversationId && activeConversation?.title)
      return activeConversation.title;
    return deriveConversationTitle(messages);
  }, [activeConversationId, activeConversation, messages]);
  // Show ⌘K only to mac users; everyone else gets Ctrl+K. The SPA has no
  // server rendering, so reading navigator at render time is safe — no
  // hydration mismatch.
  const searchShortcut = useMemo(() => {
    if (typeof navigator === "undefined") return tr("Ctrl+K");
    return /Mac|iPhone|iPad|iPod/i.test(navigator.platform) ? "⌘K" : tr("Ctrl+K");
  }, []);
  // Sealed chats get the design's sandbox placeholder; everything else the
  // branded default the e2e specs match (/message .* ai/i).
  const promptPlaceholder = isLockdown
    ? tr("Message your sealed sandbox…")
    : tr("Message {0} AI...", [branding.app_name]);

  // patchAssistantMessage updates a specific message inside a specific
  // conversation's slot. The convId is required because stream events
  // can arrive after the user has navigated to a different chat — we
  // want them to land in the originating conversation, not whatever's
  // currently visible.
  const patchAssistantMessage = (
    convId: string,
    assistantId: number,
    updater: (message: Message) => Message,
  ) => {
    setConvMessages(convId, (current) =>
      current.map((m) => (m.id === assistantId ? updater(m) : m)),
    );
  };

  const deletedConvIdsRef = useRef<Set<string>>(new Set());
  const deleteAllUnpinnedSeqRef = useRef(0);
  const conversationsRefreshSeqRef = useRef(0);
  const conversationsRefreshAppliedSeqRef = useRef(0);
  const shareCreatedSummariesRef = useRef<
    Map<
      string,
      { summary: ConversationSummary; seq: number; deleteAllSeq: number }
    >
  >(new Map());
  // The conversation Share just created from the blank slot, for the
  // dashboard view's switch out of that slot. State rather than a read of
  // shareCreatedSummariesRef, because it is read during render; it is set in
  // the same batch that opens the conversation and dropped once the open chat
  // moves off it (a later visit is ordinary navigation).
  const [shareCreatedConvId, setShareCreatedConvId] = useState<string | null>(null);
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  // Per-project counts of chats teammates shared into it — what the rail's
  // per-project empty state quotes so it stops telling a teammate a project
  // is empty while its home lists two shared chats (QA #7).
  //
  // ONE read for every project, not one per project: `?scope=team` already
  // returns every team-visible chat the caller may read, carrying project_id
  // and user_email, gated on `team_visible AND team_shared_with = my team`
  // (store.ListTeamConversations). Reducing that list is exactly the
  // population each project home's Team section shows, minus the caller's own
  // chats — which that section also excludes, because they already render in
  // "your chats" with the team badge.
  //
  // `undefined` means NOT KNOWN (unread, or the read failed) and the rail then
  // asserts no number. A loaded map omits projects with none, so a missing key
  // there is a real zero — the two cases must stay distinguishable.
  const [teamSharedChatCounts, setTeamSharedChatCounts] = useState<
    Record<string, number> | undefined
  >(undefined);
  // The rail's "Team chats" never lists the user's own chats. The fetch
  // below filters them, but it can resolve before the session email has (a
  // reload), when it cannot tell whose a chat is: so the rail filters again
  // at render against the email as it is now, and shows none until known.
  const railTeamSharedConversations = useMemo(() => {
    const mine = userEmail.trim().toLowerCase();
    if (!mine) return [];
    const base = teamSharedConversations.filter(
      (c) => (c.user_email ?? "").trim().toLowerCase() !== mine,
    );
    if (!activeConversationId || messages.length === 0) return base;
    const cur = base.find((c) => c.id === activeConversationId);
    if (!cur || !cur.multiplayer || (cur.pending_approval_count ?? 0) === activePendingApprovalCount) {
      return base;
    }
    return base.map((c) =>
      c.id === activeConversationId ? { ...c, pending_approval_count: activePendingApprovalCount } : c,
    );
  }, [teamSharedConversations, userEmail, activeConversationId, messages.length, activePendingApprovalCount]);
  // The caller's own team (#1157). Sharing a project requires one, so the
  // project-home settings dialog needs to know whether the toggle can work —
  // and, when it can, which team it shares with. undefined = not read yet
  // (the dialog stays neutral rather than claiming "no team").
  const [myTeam, setMyTeam] = useState<string | undefined>(undefined);
  // Whether the caller is a fleet admin, from the same read. The Share
  // dialog's no-team state branches on it: an admin can add themselves to a
  // team, a member has to ask. undefined until the read lands, so neither
  // pointer is claimed prematurely.
  const [myTeamAdmin, setMyTeamAdmin] = useState<boolean | undefined>(
    undefined,
  );
  // What is known about the caller's team, for the reads that need one:
  // `?scope=team` answers 400 to a caller without a team, so it is asked only
  // while there may be one (loadTeamChatCounts). `epoch` moves with the
  // team, so a read sent under the old one is not applied. A ref: a load
  // that awaited the account read must see its answer, not its own render's.
  const teamMembershipRef = useRef<{ status: TeamMembership; team?: string; epoch: number }>({
    status: "loading",
    epoch: 0,
  });
  const applyMyTeam = useCallback((team: string) => {
    const known = teamMembershipRef.current;
    teamMembershipRef.current = {
      status: team ? "has_team" : "no_team",
      team,
      epoch: known.team === team ? known.epoch : known.epoch + 1,
    };
    setMyTeam(team);
  }, []);
  // From the shared account read (shared/lib/account); `fresh` skips its
  // short cache. Best-effort: an unreadable record leaves both unknown.
  const loadMyTeam = useCallback(async (fresh = false) => {
    const me = await fetchMe({ fresh });
    if (!me) return;
    applyMyTeam(me.team_id);
    setMyTeamAdmin(me.admin);
  }, [applyMyTeam]);
  // Bumped around every pin of a teammate's chat (togglePin): a shared-list
  // read that overlapped one is stale and is read again instead of applied.
  const teamSharedGenRef = useRef(0);
  // The rail's shared list (`?scope=shared`): Multiplayer and team-visible
  // chats. It needs no team, so it loads whatever the team read says.
  const loadSharedList = useCallback(async () => {
    try {
      for (;;) {
        const gen = teamSharedGenRef.current;
        const res = await fetch("/api/conversations?scope=shared", teamListRequest());
        // The body is read before the generation is checked: a pin made while
        // it was still arriving makes this answer stale too.
        const data = res.ok
          ? ((await res.json()) as { conversations?: ConversationSummary[] })
          : null;
        if (gen !== teamSharedGenRef.current) continue;
        if (!data) return;
        const mine = userEmail.trim().toLowerCase();
        setTeamSharedConversations(
          (data.conversations ?? []).filter(
            (c) => !mine || (c.user_email ?? "").trim().toLowerCase() !== mine,
          ),
        );
        setTeamSharedLoaded(true);
        return;
      }
    } catch {
      // Keep the list already shown.
    }
  }, [userEmail, setTeamSharedConversations]);
  // The per-project counts (`?scope=team`), skipped for a caller known to
  // have no team: theirs are a KNOWN empty, not an unknown.
  const loadTeamChatCounts = useCallback(async function load(): Promise<void> {
    const noTeam = () =>
      setTeamSharedChatCounts((cur) => (cur && Object.keys(cur).length === 0 ? cur : {}));
    try {
      // Not known yet: the account read says (one request, shared with every
      // other caller). If it cannot be read, or not soon enough, the list's
      // own answer does; a late account answer is still applied.
      if (teamMembershipRef.current.status === "loading") {
        let timer: ReturnType<typeof setTimeout> | undefined;
        const waited = new Promise<void>((resolve) => {
          timer = setTimeout(resolve, TEAM_LOOKUP_WAIT_MS);
        });
        try {
          await Promise.race([loadMyTeam(), waited]);
        } finally {
          clearTimeout(timer);
        }
      }
      const asked = teamMembershipRef.current;
      if (asked.status === "no_team") {
        noTeam();
        return;
      }
      const res = await fetch("/api/conversations?scope=team", teamListRequest());
      const data = res.ok
        ? ((await res.json()) as { conversations?: { project_id?: string; user_email?: string }[] })
        : null;
      // The team changed while this was out: the change reads again. Not when
      // it was only learned meanwhile (a slow account read), so this does.
      if (teamMembershipRef.current.epoch !== asked.epoch) {
        if (asked.status === "loading") await load();
        return;
      }
      if (res.status === 400) {
        // "no team": they left it, or were removed, since it was read. The
        // cached account record still names the old one.
        invalidateMe();
        applyMyTeam("");
        noTeam();
        return;
      }
      if (!data) return;
      if (asked.status === "loading") teamMembershipRef.current = { ...asked, status: "has_team" };
      const mine = userEmail.trim().toLowerCase();
      const counts: Record<string, number> = {};
      for (const c of data.conversations ?? []) {
        if (!c.project_id) continue;
        if (mine && (c.user_email ?? "").trim().toLowerCase() === mine)
          continue;
        counts[c.project_id] = (counts[c.project_id] ?? 0) + 1;
      }
      setTeamSharedChatCounts(counts);
    } catch {
      // Leave it unknown rather than claiming zero.
    }
  }, [userEmail, loadMyTeam, applyMyTeam]);
  // One read of each list at a time: a turn's end, a pin, a focus and a rail
  // refresh often ask together (shared/lib/coalesce). The two settle on their
  // own, so neither waits for, or is lost with, the other.
  const [teamListReads] = useState(() => ({ shared: createCoalescer(), team: createCoalescer() }));
  // Declared ahead of refreshConversations, which calls it.
  const loadTeamSharedChatCounts = useCallback(async () => {
    await Promise.all([
      teamListReads.shared(loadSharedList),
      teamListReads.team(loadTeamChatCounts),
    ]);
  }, [teamListReads, loadSharedList, loadTeamChatCounts]);

  const refreshConversations = async () => {
    void refreshReadyReplies();
    conversationsRefreshSeqRef.current += 1;
    const refreshSeq = conversationsRefreshSeqRef.current;
    const seqAtStart = new Map(autoApproveSeqRef.current);
    const reconcileAutoApprove = (list: ConversationSummary[]) =>
      list
        .filter((c) => !deletedConvIdsRef.current.has(c.id))
        .map((c) => {
          const curSeq = autoApproveSeqRef.current.get(c.id) ?? 0;
          const startSeq = seqAtStart.get(c.id) ?? 0;
          const inFlight = (autoApproveInFlightRef.current.get(c.id) ?? 0) > 0;
          if (
            (inFlight || curSeq !== startSeq) &&
            autoApproveDisplayedRef.current.has(c.id)
          ) {
            const displayed = autoApproveDisplayedRef.current.get(c.id) ?? "manual";
            return {
              ...c,
              auto_approve: displayed !== "manual",
              approval_mode: displayed,
            };
          }
          const serverMode = resolveApprovalMode(c.approval_mode, c.auto_approve);
          autoApproveCommittedRef.current.set(c.id, serverMode);
          return { ...c, approval_mode: serverMode };
        });
    try {
      // Active and archived lists in parallel (#282). The archived fetch is
      // best-effort — a failure leaves the previous archived list in place
      // rather than blanking the section.
      const [activeRes, archivedRes] = await Promise.all([
        fetch("/api/conversations", { cache: "no-store" }),
        fetch("/api/conversations?archived=true", { cache: "no-store" }),
      ]);
      if (activeRes.status === 401 || archivedRes.status === 401) {
        notifySessionExpired();
        return;
      }
      if (refreshSeq <= conversationsRefreshAppliedSeqRef.current) return;
      conversationsRefreshAppliedSeqRef.current = refreshSeq;
      let nextArchived: ConversationSummary[] | null = null;
      if (archivedRes.ok) {
        const data = (await archivedRes.json()) as {
          conversations: ConversationSummary[] | null;
        };
        nextArchived = reconcileAutoApprove(data.conversations ?? []);
        setArchivedConversations(nextArchived);
        setArchivedLoaded(true);
      }
      if (activeRes.ok) {
        const data = (await activeRes.json()) as {
          conversations: ConversationSummary[] | null;
        };
        const reconciledActive = reconcileAutoApprove(data.conversations ?? []);
        const activeIds = new Set(reconciledActive.map((c) => c.id));
        const archivedIds = new Set((nextArchived ?? []).map((c) => c.id));
        setConversations((curr) => {
          const preserved: ConversationSummary[] = [];
          for (const [id, entry] of shareCreatedSummariesRef.current) {
            if (
              deletedConvIdsRef.current.has(id) ||
              deleteAllUnpinnedSeqRef.current !== entry.deleteAllSeq ||
              refreshSeq > entry.seq ||
              activeIds.has(id) ||
              archivedIds.has(id)
            ) {
              shareCreatedSummariesRef.current.delete(id);
              continue;
            }
            const existing = curr.find((c) => c.id === id) ?? entry.summary;
            preserved.push(existing);
          }
          return preserved.length > 0
            ? [...preserved, ...reconciledActive]
            : reconciledActive;
        });
      }
      void loadTeamSharedChatCounts();
    } catch {
      // non-fatal
    }
  };

  // loadConversation hands on to the turn loop (useTurnStream, further down),
  // which itself takes loadConversation; so it calls the loop through these
  // refs, synced once the hook has run, instead of reading the hook's results
  // before they are declared.
  const reattachToConvRef = useRef<UseTurnStream["reattachToConv"]>(async () => false);
  const followOpenReplyRef = useRef<UseTurnStream["followOpenReply"]>(async () => {});
  const refreshQueueRef = useRef<UseTurnStream["refreshQueue"]>(async () => null);
  const followApprovalResumeRef = useRef<UseTurnStream["followApprovalResume"]>(async () => {});
  const loadConversation = async (
    conversationId: string,
    options: {
      preserveScroll?: boolean;
      background?: boolean;
      restore?: boolean;
      // Set ONLY by the recovery reconciler, which is deliberately swapping
      // in the canonical copy. Every other load leaves a recovery-owned
      // conversation alone (#1584).
      adopt?: boolean;
      // Retires the request itself on a timeout. Recovery bounds its WAIT on
      // this load, and without a signal the request lives on: a long outage
      // at the steady 30 s beat would pile up history fetches until the
      // browser's per-origin pool is full and no probe or stream could get
      // out at all (#1584).
      signal?: AbortSignal;
      // When opening a team-shared chat that was marked multiplayer, fall back
      // to the read-only TeamChatViewer if the owner has since turned off
      // multiplayer or excluded this viewer (HTTP 403/404 on the live chat).
      fallbackToTeamChatView?: boolean;
      // Called once this load has put its transcript on screen. A load can
      // end without doing so (a stream attached while it was in flight, a
      // failed request), and a caller that must see fresh history keeps its
      // own retry until this fires.
      onApplied?: () => void;
      // Asked once the response is in, just before any of it is applied:
      // false drops it. For a load the person did not ask for, which must not
      // land on what they began while it was in flight.
      mayApply?: () => boolean;
    } = {},
  ) => {
    // Opening a conversation dismisses a project home overlaying the chat
    // pane — every USER entry point (rail rows, search hits, keyboard nav)
    // funnels through here. Non-navigations leave the home alone: background
    // (SSE reattach) and restore (boot's auto-load of the latest chat,
    // tab-return staleness refetch) — otherwise the boot load resolving a
    // beat after the user opens a project home would silently close it.
    const prevProjectHome = projectHome;
    // Claimed before the attach short-circuit below, which switches the view
    // synchronously: an older load still in flight must not move it back.
    // Background, adopt and restore loads only read the generation, so any
    // navigation after them wins — a boot or tab-return restore must never
    // take the view from a chat the user opened while it ran.
    const claimsView =
      !options.background && !options.adopt && !options.restore;
    if (claimsView) loadConversationGenRef.current += 1;
    const loadGenAtStart = loadConversationGenRef.current;
    // A load that claimed nothing must also wait out a navigation still in
    // flight when it started: it reads that navigation's generation, and a
    // restore landing first would otherwise move the view and clear the
    // spinner the navigation still owns.
    const isCurrentLoad = () =>
      loadConversationGenRef.current === loadGenAtStart &&
      (claimsView ||
        loadConversationSettledGenRef.current === loadGenAtStart);
    const settleNavigation = () => {
      if (claimsView && isCurrentLoad()) {
        loadConversationSettledGenRef.current = loadGenAtStart;
      }
    };
    if (!options.background && !options.restore) {
      setProjectHome(null);
      // The team-chat viewer is a full-page overlay too, and it hid the chat
      // pane entirely. Leaving it up while a conversation loaded behind it
      // made every rail click look like the app had frozen: the only way out
      // was the viewer's own back arrow.
      setTeamChatView(null);
      setTeamLinkNotice(null);
    }
    // If this conversation is currently streaming, the local in-memory
    // copy has the in-flight UI updates that the server hasn't
    // persisted yet. Re-fetching would replace those with whatever's
    // in Postgres (which is empty until the stream completes), so we just
    // re-show what we already have.
    //
    // A conversation recovery OWNS is in the same position, and is not in the
    // attach set: its stream is gone, but the partial answer on screen is
    // still newer than the database, and its slot id is what the chain is
    // holding. Reopening that chat from the sidebar used to replace both,
    // after which the chain found its slot missing, released ownership, and
    // any trailing reattach opened a blank slot while keeping the old
    // Last-Event-ID — so the text already received was skipped from the
    // replay. Only the reconciler's own `adopt` load may make that swap
    // (#1584).
    const recoveryHoldsIt =
      !options.adopt && isRecoveringConvRef.current(conversationId);
    // A card still executing whose tool resumes after approval
    // (docs/RESUME-AFTER-APPROVAL.md): fleet starts a turn once its result
    // lands, so keep following the conversation for it after this load.
    let followResume = false;
    if (attachedConvIdsRef.current.has(conversationId) || recoveryHoldsIt) {
      setActiveConversationId(conversationId);
      const conv =
        conversations.find((c) => c.id === conversationId) ??
        archivedConversations.find((c) => c.id === conversationId) ??
        teamSharedConversations.find((c) => c.id === conversationId);
      if (conv) {
        setSelectedPersona(
          pendingPersonaByConvRef.current.get(conversationId) ||
            conv.persona ||
            defaultPersona,
        );
        const hydratedModel = conv.model || currentDefaultModel();
        if (!options.background || serverModelByConvRef.current.has(conversationId)) {
          serverModelByConvRef.current.set(conversationId, hydratedModel);
          syncServerModelSnapshot();
          setSelectedModel(hydratedModel);
        }
      }
      if (!options.background && !options.restore) setSidebarOpen(false);
      // This navigation just superseded any load still in flight, whose
      // finally no longer owns the spinner — and it fetches nothing itself.
      // Without this, opening a live chat while another was loading left
      // "Loading conversation..." up for good.
      if (claimsView) {
        setIsLoadingHistory(false);
        setOpeningChat(false);
      }
      settleNavigation();
      return;
    }

    // Who owns this conversation's slot RIGHT NOW, to be compared once the
    // response lands. A reload that outlives its own bound keeps running, and
    // in the meantime a successor can attach, lose its socket and be picked up
    // by a NEW recovery chain — which is deliberately absent from the attach
    // set, so attachment alone cannot see it. Applying a response older than
    // that chain replaces its slot, after which the chain finds its slot
    // missing and lets go (#1584).
    const recoveryTokenAtStart = recoveryTokenRef.current(conversationId);
    const removalsAtStart = removalsRef.current.get(conversationId);
    const deleteAllSeqAtStart = deleteAllUnpinnedSeqRef.current;
    const draftGenAtStart = newChatDraftGenRef.current;
    // background: a warm-return revalidation already has the cached transcript
    // on screen, so it must NOT flash the blocking spinner — it swaps in the
    // fresh server copy underneath the rendered messages.
    if (!options.background) setIsLoadingHistory(true);
    // A navigation to another chat pauses sends until that chat is on
    // screen; reloading the open chat leaves the composer as it is.
    if (claimsView) {
      setOpeningChat(conversationId !== activeConversationIdRef.current);
    }
    try {
      // A navigation starts over with the newest window; any other load
      // re-reads exactly what is held (historyReadQuery).
      const held = messagesByConvRef.current.get(conversationId) ?? [];
      const readUrl = conversationApiUrl(
        conversationId,
        historyReadQuery(historyWindowsRef.current.get(conversationId), {
          startOver: claimsView,
          heldWhole: held.length > 0,
        }),
      );
      // A re-read keeps what only this tab has (mergeReload).
      const url = readUrl && !claimsView ? askingAfterSends(readUrl, held) : readUrl;
      if (!url) throw new Error(tr("Unable to load conversation."));
      const acceptEpoch = autonomousAcceptedEpochRef.current;
      const response = await fetch(url, {
        cache: "no-store",
        signal: options.signal,
      });
      if (!response.ok) {
        if (response.status === 401) {
          notifySessionExpired();
          return;
        }
        if (
          options.fallbackToTeamChatView &&
          (response.status === 404 || response.status === 403)
        ) {
          // The viewer is a view switch too: a superseded load opens nothing.
          if (!isCurrentLoad()) return;
          if (prevProjectHome) setProjectHome(prevProjectHome);
          setTeamChatView(conversationId);
          return;
        }
        throw new Error(tr("Unable to load conversation."));
      }
      const data = (await response.json()) as {
        conversation: ConversationSummary & {
          branch_origin?: BranchOrigin | null;
        };
        // A teammate's branch only (B20); read from either level so the
        // banner does not depend on where the handler nests it.
        branch_origin?: BranchOrigin | null;
        history: HistoryEntry[] | null;
        history_mark?: unknown;
        // Present on a windowed read with older entries behind it.
        history_page?: unknown;
        pending_approvals?: Array<{
          approval_id: string;
          tool: string;
          summary: Approval["summary"];
          expires_at?: number;
          mcp_server?: string;
          mcp_account?: string;
          tool_call_id?: string;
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
        }>;
        resolved_approvals?: Array<{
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
          recorded?: boolean;
          record_running?: boolean;
          card?: unknown;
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
        }>;
        pending_memory_proposals?: Array<{
          proposal_id: string;
          content: string;
          kind?: string;
          supersedes_content?: string;
          team_chats?: boolean;
        }>;
        schedules?: ChatSchedule[] | null;
        admin_note?: AdminNoteState | null;
        ui_autosubmits?: UIAutoSubmitState[] | null;
        autonomous_accepted?: boolean;
        sent?: unknown;
      };
      // The attach check at the top ran BEFORE the fetch. A reload that took
      // long enough for recovery to give up waiting on it — and for a queued
      // successor to attach in the meantime — must touch NOTHING: not the
      // transcript, and not the view state either. Everything below is
      // derived from a response that is now stale, and applying any of it
      // would yank the user back to this conversation and reset the persona,
      // the model and the summary UI under them (#1584).
      if (attachedConvIdsRef.current.has(conversationId)) return;
      if (recoveryTokenRef.current(conversationId) !== recoveryTokenAtStart)
        return;
      if (deletedConvIdsRef.current.has(conversationId)) return;
      // Read before Retry or Edit deleted a turn: it would bring that turn back.
      if (removalsRef.current.get(conversationId) !== removalsAtStart) return;
      if (options.mayApply && !options.mayApply()) return;
      // A BACKGROUND reload must not move the user. Recovery reconciles
      // conversations that are not on screen, and one finishing after the
      // user has navigated elsewhere would otherwise switch the active
      // conversation back and reset that chat's persona, model, summary and
      // connector state under them. The transcript below still applies:
      // adopting an answer for a background conversation is the point of the
      // reload (#1584).
      const hasHistoryEntries = (data.history ?? []).length > 0;
      if (hasHistoryEntries) {
        pendingPersonaByConvRef.current.delete(data.conversation.id);
      }
      const effectiveConvPersona =
        (!hasHistoryEntries &&
          pendingPersonaByConvRef.current.get(data.conversation.id)) ||
        data.conversation.persona ||
        defaultPersona;
      const hydratedConversation: ConversationSummary & {
        branch_origin?: BranchOrigin | null;
      } = effectiveConvPersona
        ? { ...data.conversation, persona: effectiveConvPersona }
        : data.conversation;
      const movesTheUser =
        isCurrentLoad() &&
        newChatDraftGenRef.current === draftGenAtStart &&
        (!options.background ||
          activeConversationIdRef.current === conversationId);
      const canInsertMissingRow =
        movesTheUser &&
        deleteAllUnpinnedSeqRef.current === deleteAllSeqAtStart;
      if (
        hydratedConversation.user_email &&
        userEmail.trim() &&
        hydratedConversation.user_email.toLowerCase() !==
          userEmail.trim().toLowerCase()
      ) {
        setTeamSharedConversations((prev) => {
          const idx = prev.findIndex((c) => c.id === hydratedConversation.id);
          if (idx >= 0) {
            const next = [...prev];
            next[idx] = { ...prev[idx], ...hydratedConversation };
            return next;
          }
          return [hydratedConversation, ...prev];
        });
      } else if (hydratedConversation.archived_at != null) {
        setConversations((prev) =>
          prev.some((c) => c.id === hydratedConversation.id)
            ? prev.filter((c) => c.id !== hydratedConversation.id)
            : prev,
        );
        setArchivedConversations((prev) => {
          const idx = prev.findIndex((c) => c.id === hydratedConversation.id);
          if (idx >= 0) {
            const next = [...prev];
            next[idx] = { ...prev[idx], ...hydratedConversation };
            return next;
          }
          if (!canInsertMissingRow) return prev;
          return [hydratedConversation, ...prev];
        });
      } else {
        setArchivedConversations((prev) =>
          prev.some((c) => c.id === hydratedConversation.id)
            ? prev.filter((c) => c.id !== hydratedConversation.id)
            : prev,
        );
        setConversations((prev) => {
          const idx = prev.findIndex((c) => c.id === hydratedConversation.id);
          if (idx >= 0) {
            const next = [...prev];
            next[idx] = { ...prev[idx], ...hydratedConversation };
            return next;
          }
          if (!canInsertMissingRow) return prev;
          return [hydratedConversation, ...prev];
        });
      }
      // Read again under the reader's eyes, not opened: what they have open
      // in it stays as it is.
      const alreadyOpen =
        options.background === true &&
        activeConversationIdRef.current === hydratedConversation.id;
      if (movesTheUser) {
        // The ref moves with the state synchronously (as the new-chat and
        // stream paths do) so the catalog load below, which checks it when
        // its response lands, never compares against the previous chat.
        activeConversationIdRef.current = hydratedConversation.id;
        setActiveConversationId(hydratedConversation.id);
        // Opening a conversation clears the keyboard focus cursor (#306): the
        // cursor is a transient nav aid, and letting it linger would keep the
        // Enter-to-open shortcut armed after the user has already landed somewhere.
        if (!alreadyOpen) setFocusedConversationId(null);
        setSelectedPersona(effectiveConvPersona);
        const hydratedModel = hydratedConversation.model || currentDefaultModel();
        if (!options.background || serverModelByConvRef.current.has(hydratedConversation.id)) {
          serverModelByConvRef.current.set(hydratedConversation.id, hydratedModel);
          syncServerModelSnapshot();
          setSelectedModel(hydratedModel);
        }
        // Reset compaction UI state so the freshly-loaded conversation
        // starts with pre-summary turns collapsed (when present) and
        // any prior error from another chat does not leak into this one.
        if (!alreadyOpen) {
          setSummaryExpanded(false);
          setSummarizeError(null);
        }
        // Refresh the MCP-server catalog for this conversation so the
        // Tools picker reflects the correct per-conversation opt-in state.
        // Fire-and-forget: the picker shows its own spinner while the
        // fetch is in flight and the conversation body doesn't block on it.
        void loadMcpServerCatalog(data.conversation.id);
      }
      // Checked again: the catalog refresh above is fire-and-forget and the
      // state setters are not instantaneous, so a stream can still claim the
      // conversation in between. The transcript is the one thing that must
      // never be painted over live text.
      if (attachedConvIdsRef.current.has(conversationId)) return;
      if (recoveryTokenRef.current(conversationId) !== recoveryTokenAtStart)
        return;
      {
        const origin =
          data.branch_origin ?? data.conversation.branch_origin ?? null;
        setBranchOrigins((prev) => {
          if (!origin && !prev.has(conversationId)) return prev;
          const nextOrigins = new Map(prev);
          if (origin) nextOrigins.set(conversationId, origin);
          else nextOrigins.delete(conversationId);
          return nextOrigins;
        });
      }
      if (
        typeof data.autonomous_accepted === "boolean" &&
        acceptEpoch === autonomousAcceptedEpochRef.current
      ) {
        setAutonomousAccepted(data.autonomous_accepted);
      }
      setSchedulesByConv((prev) => {
        const nextSchedules = new Map(prev);
        nextSchedules.set(data.conversation.id, data.schedules ?? []);
        return nextSchedules;
      });
      setAdminNoteByConv((prev) => {
        const note = data.admin_note ?? null;
        if (!note && !prev.has(data.conversation.id)) return prev;
        const next = new Map(prev);
        if (note) next.set(data.conversation.id, note);
        else next.delete(data.conversation.id);
        return next;
      });
      const receivedAtMs = Date.now();
      setUiAutoSubmitsByConv((prev) => {
        const nextAuto = new Map(prev);
        const prevByCall = prev.get(data.conversation.id);
        const byCall = new Map<string, UIAutoSubmitState>();
        for (const item of data.ui_autosubmits ?? []) {
          if (item && typeof item.call_id === "string") {
            const existing = prevByCall?.get(item.call_id);
            const keepClientDeadline =
              existing &&
              typeof existing.client_deadline_ms === "number" &&
              existing.id === item.id &&
              existing.deadline_ms === item.deadline_ms
                ? existing.client_deadline_ms
                : typeof item.remaining_ms === "number"
                  ? receivedAtMs + Math.max(0, item.remaining_ms)
                  : item.deadline_ms;
            byCall.set(item.call_id, {
              ...item,
              client_deadline_ms: keepClientDeadline,
            });
          }
        }
        nextAuto.set(data.conversation.id, byCall);
        return nextAuto;
      });
      const historyPage = parseHistoryPage(data.history_page);
      const loaded = historyToMessages(data.history ?? []);

      // Re-attach approval cards + memory proposals so a page reload (or the
      // visibilitychange/focus auto-refetch) keeps the transcript's live
      // shape. Resolved approvals re-hydrate too — the "Email sent ✓"
      // outcome, a timed-out card, and notify-mode "ran without asking"
      // records whose undo hint has no other durable delivery (#1153). Each
      // card anchors to the message holding its tool_call; cards with no
      // matching call (older rows, mock turns, promote cards) fall back to
      // the last assistant message, the previous behavior — except a settled
      // card whose call is older than the loaded window, which waits for its
      // page (attachTranscriptCards).
      const pendingApprovals = data.pending_approvals ?? [];
      const resolvedApprovals = data.resolved_approvals ?? [];
      followResume = resolvedApprovals.some(
        (p) => p.executing === true && p.resume_after_approval === true,
      );
      const pendingMemoryProposals = data.pending_memory_proposals ?? [];
      // Server order is oldest-first per list, and resolutions precede
      // anything still pending, so resolved-then-pending keeps cards in
      // rough chronological order within a message.
      const approvalCards: Approval[] = [
        ...resolvedApprovals.map((p): Approval => hydrateResolvedApproval(p)),
        ...pendingApprovals.map((p): Approval => ({
          id: p.approval_id,
          tool: p.tool,
          summary: p.summary,
          status: "pending",
          expiresAt: p.expires_at,
          mcpServer: p.mcp_server,
          mcpAccount: p.mcp_account,
          toolCallId: p.tool_call_id,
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
        })),
      ];
      const memoryCards: MemoryProposal[] = pendingMemoryProposals.map((p) => ({
        id: p.proposal_id,
        content: p.content,
        kind: p.kind,
        supersedesContent: p.supersedes_content,
        teamChats: p.team_chats,
        status: "pending",
      }));
      const attached = attachTranscriptCards(loaded, approvalCards, memoryCards, {
        moreNotLoaded: historyPage !== null,
        placeholderId: allocMessageIds,
      });
      const next = attached.messages;

      // Snap-to-bottom on next render is an "I just opened this chat"
      // affordance. When the caller is a background refresh (tab return
      // via visibilitychange), the user is already in the chat and may
      // have been reading older messages — preserve their scroll
      // position instead of yanking them to the latest reply.
      if (!options.preserveScroll && isCurrentLoad()) {
        pendingHistoryScrollRef.current = data.conversation.id;
      }
      // A reload the reader did not ask for keeps their rows (mergeReload). A
      // navigation starts the chat over, and recovery's adoption replaces the
      // slot it was holding. The ids are drawn here, not in the updater,
      // which must stay pure.
      const keepRows = !claimsView && !options.adopt;
      const freshIds = keepRows ? allocMessageIds(next.length + 1) : 0;
      setConvMessages(data.conversation.id, (before) => {
        if (claimsView) return keepLiveNotes(before, next);
        return mergeReload(before, next, {
          sent: parseSentInputs(data.sent),
          freshId: keepRows ? freshIds : undefined,
          adopt: options.adopt,
        });
      });
      const mark = parseHistoryMark(data.history_mark);
      if (mark) {
        heldMarksRef.current.set(data.conversation.id, mark);
        noteReplyShown(data.conversation.id, mark.lastId);
      } else heldMarksRef.current.delete(data.conversation.id);
      caughtUpToRef.current.delete(data.conversation.id);
      // What is held of the conversation now: its newest window with more
      // behind it, or (no page) all of it.
      setHistoryWindow(
        data.conversation.id,
        historyPage
          ? {
              startId: historyPage.nextBefore,
              prelude: preludeMessages(historyPage.earlierCards),
              earlierTotals: historyPage.earlierTotals,
              earlierSummaryId: historyPage.earlierSummaryId,
              deferredApprovals: attached.deferred,
            }
          : undefined,
      );
      options.onApplied?.();
      // A boot restore or background revalidation must not close navigation
      // the reader opened while that request was in flight.
      if (!options.background && !options.restore) setSidebarOpen(false);
    } finally {
      // A superseded load leaves the spinner to the load that replaced it.
      if (!options.background && isCurrentLoad()) setIsLoadingHistory(false);
      if (claimsView && isCurrentLoad()) setOpeningChat(false);
      settleNavigation();
    }

    // Pull the authoritative pending-input snapshot (#785). Queue chips only
    // ever arrived on the live stream's `queue.updated`, so a page reload — or
    // simply switching to another chat and back — showed an EMPTY strip even
    // with inputs still queued, and the boot-recovery contract that restored
    // rows "are visible in the queue UI and run on send-now"
    // (docs/INPUT-QUEUE.md) had no UI to be visible in. A stale strip failed
    // the same way in reverse: chips for rows that had long since drained.
    void refreshQueueRef.current(conversationId);

    // After the DB-backed history is rendered, check whether a turn
    // is currently in-flight for this conv and, if so, attach a live
    // SSE stream so the user sees new tokens land as the agent keeps
    // working. Handles the page-refresh-mid-turn scenario: history is
    // empty (server hasn't persisted yet), but /inflight reports
    // inflight:true and /stream replays the complete event sequence.
    //
    // NOT for a recovery adoption. That caller is following one particular
    // turn and binds its own attach to it; this probe takes whatever the
    // server reports, so a successor starting between the history response
    // and this call would be attached here, unbound, and its replay rendered
    // under the previous turn's prompt (#1584). The recovery caller attaches
    // itself, with the id it means.
    if (!options.adopt) void followOpenReplyRef.current(conversationId);
    if (!options.adopt && followResume) {
      void followApprovalResumeRef.current(conversationId, approvalResumeFollowExecutingMs);
    }
  };

  // "Load earlier messages": fetches the page older than what is held and
  // puts it in front of the loaded messages (docs/CHAT-HISTORY-WINDOW.md).
  const loadEarlierMessages = async (conversationId: string) => {
    const held = historyWindowsRef.current.get(conversationId);
    if (!held || earlierLoadingRef.current.has(conversationId)) return;
    const url = conversationApiUrl(conversationId, earlierPageQuery(held));
    if (!url) return;
    earlierLoadingRef.current.add(conversationId);
    setEarlierLoad({ convId: conversationId, state: "loading" });
    try {
      const response = await fetch(url, { cache: "no-store" });
      if (!response.ok) throw new Error("earlier messages");
      const data = (await response.json()) as {
        history?: HistoryEntry[] | null;
        history_page?: unknown;
      };
      // The held part moved while this page was in flight (a navigation
      // started the chat over, it was cleared or deleted): the page no
      // longer adjoins it, so it is dropped rather than put in front of
      // messages it does not precede.
      const now = historyWindowsRef.current.get(conversationId);
      if (!now || now.startId !== held.startId) {
        setEarlierLoad((cur) => (cur?.convId === conversationId ? null : cur));
        return;
      }
      const page = parseHistoryPage(data.history_page);
      const older = historyToMessages(data.history ?? []);
      // The cards still waiting for an older page. One the stream has put on
      // screen since may stay in this list: withEarlierPage skips a card the
      // transcript holds, against the transcript as it is when the page lands.
      const placed = attachDeferredApprovals(older, now.deferredApprovals);
      setConvMessages(conversationId, (prev) =>
        withEarlierPage(prev, older, now.deferredApprovals, { first: !page }),
      );
      setHistoryWindow(
        conversationId,
        page
          ? {
              startId: page.nextBefore,
              prelude: preludeMessages(page.earlierCards),
              earlierTotals: page.earlierTotals,
              earlierSummaryId: page.earlierSummaryId,
              deferredApprovals: placed.deferred,
            }
          : undefined,
      );
      setEarlierLoad((cur) => (cur?.convId === conversationId ? null : cur));
    } catch {
      setEarlierLoad({ convId: conversationId, state: "failed" });
    } finally {
      earlierLoadingRef.current.delete(conversationId);
    }
  };

  // A teammate's chat opens in the same place whichever door the viewer used
  // (a Team chats row, a search hit, the branch banner's link back, a team
  // link; docs/TEAM-SHARING.md): live in the chat view when it is a
  // Multiplayer chat they may take part in, the read-only viewer otherwise.
  // `live` comes from the server (the row's multiplayer flag, the branch
  // origin's source_multiplayer, the team link's status); the live load
  // falls back to the viewer if the server refuses it — the owner turned
  // Multiplayer off or removed this viewer since.
  const openTeammateChat = (conversationId: string, live: boolean) => {
    setProjectHome(null);
    if (live) {
      setTeamChatView(null);
      void loadConversation(conversationId, { fallbackToTeamChatView: true });
    } else {
      setTeamChatView(conversationId);
    }
  };

  // deleteAllUnpinned / bulkDeleteConversations / deleteConversationById are
  // the three delete paths. Each surfaces its own failure through the rail
  // toast and returns false instead of throwing: their callers used to close
  // the confirm dialog and then `await` a function that threw on a non-2xx or
  // a dropped connection, so the failure was an unhandled rejection — the
  // dialog vanished, the chat stayed in the rail, and nothing said why. None
  // of the three touches local state before the server has answered, so a
  // failure leaves the rail (and, for bulk delete, the selection) exactly as
  // it was.
  const deleteAllUnpinned = async (): Promise<boolean> => {
    let response: Response;
    try {
      response = await fetch("/api/conversations", { method: "DELETE" });
    } catch (err) {
      console.error("delete all unpinned error:", err);
      showRailError(tr("Couldn't delete the chats — network error."));
      return false;
    }
    if (!response.ok) {
      console.error("delete all unpinned failed:", response.status);
      showRailError(tr("Couldn't delete the chats (HTTP {0}).", [response.status]));
      return false;
    }
    // Mirror the server's predicate exactly: pinned rows are kept AND so are
    // project rows (store.DeleteAllUnpinned exempts project_id IS NOT NULL).
    // Dropping everything but the pinned rows here made every project chat
    // disappear from the rail for as long as the page stayed open — the
    // deletion looked like it had taken the projects with it, which is exactly
    // the moment a user would panic. The predicate lives in one module shared
    // with the confirm dialog's count, so the two cannot disagree.
    deleteAllUnpinnedSeqRef.current += 1;
    const remaining = afterDeleteAllUnpinned(conversations, scheduleKindByConv);
    setConversations(remaining);
    const active = activeConversationId
      ? remaining.find((c) => c.id === activeConversationId)
      : undefined;
    if (!active) {
      clearConversation();
    }
    // …and then re-read the list, so the server stays the authority if its
    // filter ever gains a clause this file doesn't know about.
    void refreshConversations();
    return true;
  };

  // ── Multi-select bulk operations (#279) ─────────────────────────────────
  //
  // Select mode is explicit (the design's selectMode): a row kebab's "Select…"
  // enters it with that row selected, rows show leading checkboxes, and the
  // bulk bar appears. Escape exits; Delete/Backspace opens the bulk-delete
  // confirm (3-second countdown enforced inside the modal component).

  const toggleConversationSelection = (id: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  // Entered from the Chats menu ("Select chats…") with nothing selected, or
  // with one chat already ticked.
  const enterSelectMode = (id?: string) => {
    setSelectMode(true);
    setSelectedIds(new Set(id ? [id] : []));
  };

  const exitSelectMode = () => {
    setSelectMode(false);
    setSelectedIds(new Set());
  };

  // Collapsing the rail exits select mode (the design's setCollapsed
  // behavior) — the icon strip has no rows to act on, and a hidden selection
  // would leave the Delete/Backspace bulk shortcut armed invisibly.
  // Render-time adjustment (not an effect) per the React "adjusting state
  // when a prop changes" pattern.
  const [prevRailCollapsed, setPrevRailCollapsed] = useState(
    railCollapse.collapsed,
  );
  if (railCollapse.collapsed !== prevRailCollapsed) {
    setPrevRailCollapsed(railCollapse.collapsed);
    if (railCollapse.collapsed) {
      setSelectMode(false);
      setSelectedIds(new Set());
    }
  }

  // bulkDeleteConversations issues a targeted DELETE /conversations with the
  // selected IDs. On success it drops them from local state (and the archived
  // list) and clears the selection. The active conversation, if deleted, is
  // replaced by the first survivor. On failure the selection stays armed so
  // the user can retry from the bulk bar.
  const bulkDeleteConversations = async (): Promise<boolean> => {
    const ids = Array.from(selectedIds);
    if (ids.length === 0) return true;
    let response: Response;
    try {
      response = await fetch("/api/conversations", {
        method: "DELETE",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ conversation_ids: ids, confirm: true }),
      });
    } catch (err) {
      console.error("bulk delete error:", err);
      showRailError(tr("Couldn't delete the selected chats — network error."));
      return false;
    }
    if (!response.ok) {
      console.error("bulk delete failed:", response.status);
      showRailError(
        tr("Couldn't delete the selected chats (HTTP {0}).", [response.status]),
      );
      return false;
    }
    const removed = new Set(ids);
    for (const id of ids) {
      deletedConvIdsRef.current.add(id);
    }
    const remaining = conversations.filter((c) => !removed.has(c.id));
    setConversations(remaining);
    setArchivedConversations((current) =>
      current.filter((c) => !removed.has(c.id)),
    );
    setSelectMode(false);
    setSelectedIds(new Set());
    if (activeConversationId && removed.has(activeConversationId)) {
      const next = remaining[0];
      if (!next) {
        clearConversation();
      } else {
        await loadConversation(next.id);
      }
    }
    return true;
  };

  // patchConversationIds applies pinned/labels to the given conversation
  // IDs via the live PATCH /conversations/bulk endpoint (#279) and reflects the
  // change locally so the rail updates without a refetch. Undefined fields are
  // dropped by JSON.stringify, so the backend leaves them untouched (COALESCE);
  // labels is a full replace.
  //
  // Every caller fires this with `void`, so it never throws (#1998): a
  // refused or failed PATCH is reported through the rail toast and leaves
  // the rail as it was, instead of surfacing as an unhandled rejection that
  // made pinning or labelling fail silently.
  const patchConversationIds = async (
    ids: string[],
    changes: { pinned?: boolean; labels?: string[] },
  ) => {
    if (ids.length === 0) return;
    const what = tCount(ids.length, "the chat", "the chats");
    let response: Response;
    try {
      response = await fetch("/api/conversations/bulk", {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ conversation_ids: ids, changes }),
      });
    } catch {
      showRailError(tr("Couldn't update {0} — network error.", [what]));
      return;
    }
    if (!response.ok) {
      showRailError(tr("Couldn't update {0} (HTTP {1}).", [what, response.status]));
      return;
    }
    const idSet = new Set(ids);
    setConversations((current) =>
      current.map((c) => {
        if (!idSet.has(c.id)) return c;
        const next = { ...c };
        if (changes.pinned !== undefined) next.pinned = changes.pinned;
        if (changes.labels !== undefined) next.labels = changes.labels;
        return next;
      }),
    );
  };

  // bulkPatchConversations targets the current multi-select set.
  const bulkPatchConversations = (changes: {
    pinned?: boolean;
    labels?: string[];
  }) => patchConversationIds(Array.from(selectedIds), changes);

  // setConversationLabels replaces a single conversation's label set. The bulk
  // endpoint replaces (not appends), so the rail computes the next full set
  // (add/remove) before calling.
  const setConversationLabels = (conversationId: string, labels: string[]) => {
    void patchConversationIds([conversationId], { labels });
  };

  // signOut posts the logout form (preserving the prior <form> POST semantics:
  // the browser navigates to /api/auth/logout, clearing the session cookie).

  const deleteConversationById = async (
    conversationId: string,
  ): Promise<boolean> => {
    const url = conversationApiUrl(conversationId);
    if (!url) {
      showRailError(tr("Couldn't delete the chat — it has an invalid id."));
      return false;
    }
    let response: Response;
    try {
      response = await fetch(url, {
        method: "DELETE",
      });
    } catch (err) {
      console.error("delete conversation error:", err);
      showRailError(tr("Couldn't delete the chat — network error."));
      return false;
    }
    if (!response.ok) {
      console.error("delete conversation failed:", response.status);
      showRailError(tr("Couldn't delete the chat (HTTP {0}).", [response.status]));
      return false;
    }
    deletedConvIdsRef.current.add(conversationId);
    const remaining = conversations.filter((c) => c.id !== conversationId);
    setConversations(remaining);
    // Also drop it from the archived list (#282): delete is reachable from the
    // Archived section, and the two lists are disjoint, so filtering both is
    // safe — it's a no-op on whichever list didn't hold the row.
    setArchivedConversations((current) =>
      current.filter((c) => c.id !== conversationId),
    );
    clearConvSlot(conversationId);
    if (activeConversationId !== conversationId) return true;
    const nextConversation = remaining[0];
    if (!nextConversation) {
      clearConversation();
      return true;
    }
    // From here the delete HAS succeeded — the row is gone on the server and
    // out of both lists — so nothing below may make it read as a failure.
    // loadConversation throws on a non-2xx, and letting that escape left the
    // confirm open over a chat that no longer existed (a second Delete then
    // 404'd) plus an unhandled rejection. Fall back to the empty pane and say
    // what actually happened.
    try {
      await loadConversation(nextConversation.id);
    } catch (err) {
      console.error("load next conversation after delete error:", err);
      clearConversation();
      showRailError(tr("Deleted the chat, but couldn't open the next one."));
    }
    return true;
  };

  // A chat handed to someone else is no longer this person's: it leaves
  // every list, and the pane moves on if it was the open chat. (An admin who
  // moved a teammate's chat only loses the Team chats row.)
  // The list as of the latest render, for a callback that runs after a
  // request and must not act on the list it was created with.
  const latestConversationsRef = useRef(conversations);
  useEffect(() => {
    latestConversationsRef.current = conversations;
  }, [conversations]);
  const dropTransferredConversation = async (conversationId: string) => {
    // The lists may have changed while the transfer request was in flight,
    // so each is filtered as it is now, and the next chat is picked from the
    // current list too.
    const remaining = latestConversationsRef.current.filter((c) => c.id !== conversationId);
    setConversations((current) => current.filter((c) => c.id !== conversationId));
    setArchivedConversations((current) => current.filter((c) => c.id !== conversationId));
    setTeamSharedConversations((current) => current.filter((c) => c.id !== conversationId));
    // An admin may have been reading it in the read-only team view: that
    // access went with the transfer, so the view closes now, not on its
    // next poll.
    setTeamChatView((current) => (current === conversationId ? null : current));
    clearConvSlot(conversationId);
    if (activeConversationId !== conversationId) return;
    const next = remaining[0];
    if (!next) {
      clearConversation();
      return;
    }
    try {
      await loadConversation(next.id);
    } catch (err) {
      console.error("load next conversation after transfer error:", err);
      clearConversation();
    }
  };

  // The "Delete chat?" dialog stays open until the server has actually
  // deleted the chat: a failure (toasted by deleteConversationById) leaves the
  // user exactly where they were — same chat, same confirm, Delete re-enabled
  // to retry — instead of a dialog that closed over a chat that is still
  // there. isDeletingConversation disables the button meanwhile so a slow
  // server doesn't collect a second DELETE.
  const [isDeletingConversation, setIsDeletingConversation] = useState(false);
  const confirmDeleteConversation = async () => {
    if (!pendingDeleteConversation || isDeletingConversation) return;
    const id = pendingDeleteConversation.id;
    setIsDeletingConversation(true);
    try {
      if (await deleteConversationById(id)) setPendingDeleteConversation(null);
    } finally {
      setIsDeletingConversation(false);
    }
  };

  // summaryIndex is the position of the (at most one) summary
  // message in the active conversation. Recomputed on every messages
  // change. -1 when no summary exists. Drives the collapse-pre-summary
  // expander and the SummaryBanner positioning in the render loop.
  const summaryIndex = useMemo(() => {
    for (let i = 0; i < messages.length; i++) {
      if (messages[i].kind === "summary") return i;
    }
    return -1;
  }, [messages]);

  // Precompute last message IDs to avoid an O(N²) bottleneck in the render loop
  // where we previously searched backwards for *each* message.
  const lastUserMessageId = useMemo(() => {
    for (let i = messages.length - 1; i >= 0; i--) {
      if (messages[i].role === "user") return messages[i].id;
    }
    return null;
  }, [messages]);

  const lastAssistantMessageId = useMemo(() => {
    for (let i = messages.length - 1; i >= 0; i--) {
      if (isAssistantReply(messages[i])) return messages[i].id;
    }
    return null;
  }, [messages]);

  // The last turn the server can run again (Regenerate, Edit). An unsent
  // message below it has its own Retry and Edit and does not take them away.
  const lastTurn = useMemo(() => {
    const { rest } = splitUnsent(messages);
    return {
      userId: rest.findLast((m) => m.role === "user")?.id ?? null,
      replyId: rest.findLast(isAssistantReply)?.id ?? null,
    };
  }, [messages]);

  // summarizeConversation triggers the user-initiated "summarize and
  // continue" flow. POSTs to the new endpoint, optimistic-disables
  // the button, and on success reloads the conversation so the new
  // summary message is in messages with everything around it
  // collapsed by default. Replace semantics on the backend mean
  // calling this twice produces a single replacement, never a chain.
  //
  // The stream belongs to the chat it summarizes (#1999). Switching chats
  // lets it run on to completion (the server stops summarizing if the
  // request goes away), but the progress card shows only on that chat
  // (summarizeConvId), and the reload after it completes runs only while that
  // chat is still the open one — it used to load the summarized chat over
  // whichever chat the user had moved to. A chat left mid-summary needs no
  // refresh: opening it again loads it from the server. Unmounting aborts the
  // stream (summarizeAbortRef).
  const summarizeConversation = async () => {
    if (!activeConversationId) return;
    if (isStreaming || isSummarizing) return;
    const convId = activeConversationId;
    const summarizeUrl = conversationApiUrl(convId, "/summarize");
    if (!summarizeUrl) return;
    summarizeAbortRef.current?.abort();
    const controller = new AbortController();
    summarizeAbortRef.current = controller;
    const stillActive = () =>
      !controller.signal.aborted && activeConversationIdRef.current === convId;
    setIsSummarizing(true);
    setSummarizeConvId(convId);
    setSummarizeError(null);
    setSummarizeStream("");
    setSummarizeStartedAt(nowMs());
    try {
      const response = await fetch(summarizeUrl, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ model: selectedModel }),
        signal: controller.signal,
      });
      if (!response.ok) {
        if (response.status === 409) {
          throw new Error(
            tr("A reply is still running. Wait for it to finish, then summarize."),
          );
        }
        const text = await response.text();
        throw new Error(text || tr("Compact failed (HTTP {0}).", [response.status]));
      }
      if (!response.body) {
        throw new Error(tr("Compact stream missing body."));
      }
      // Drain the SSE stream. summary.delta events feed the progress
      // card; summary.completed signals success and we reload the
      // canonical history; summary.error surfaces a mid-stream model
      // failure (rare — pre-stream errors come back as HTTP codes).
      const reader = response.body.getReader();
      const decoder = new TextDecoder();
      let streamErr: string | null = null;
      let completed = false;
      const feed = createSSEParser((event) => {
        if (completed) return;
        if (event.event === "summary.delta") {
          try {
            const p = JSON.parse(event.data) as { text?: string };
            // Accumulated even while another chat is open, so the card is
            // whole again if the user comes back before it finishes.
            if (p.text) setSummarizeStream((prev) => prev + p.text);
          } catch {
            /* malformed delta — drop */
          }
        } else if (event.event === "summary.completed") {
          completed = true;
        } else if (event.event === "summary.error") {
          try {
            const p = JSON.parse(event.data) as { message?: string };
            streamErr = p.message ?? tr("Summarizing failed.");
          } catch {
            streamErr = tr("Summarizing failed.");
          }
          completed = true;
        }
      });
      while (!completed) {
        const { done, value } = await reader.read();
        if (done) break;
        feed(decoder.decode(value, { stream: true }));
      }
      // The server may hold the stream open past its last event; let go of
      // it rather than leaving the connection to time out.
      if (completed) void reader.cancel().catch(() => {});
      if (streamErr) throw new Error(streamErr);
      // Reload from the source of truth so the summary message and
      // any side-effects (updated_at bump, etc.) land cleanly. The
      // collapsed-range UI defaults to closed on each load, so the
      // user sees "+ N earlier turns" right after the summarize call
      // returns. Only while the summarized chat is still the open one.
      if (stillActive()) await loadConversation(convId);
    } catch (err) {
      // An abort is the page going away, not a failure to report; a failure
      // for a chat the user has left is not the open chat's either.
      if (!isAbortError(err) && stillActive()) {
        setSummarizeError(errorMessage(err, tr("Summarizing failed.")));
      }
    } finally {
      if (summarizeAbortRef.current === controller) summarizeAbortRef.current = null;
      setIsSummarizing(false);
      setSummarizeConvId(null);
      setSummarizeStream("");
      setSummarizeStartedAt(null);
    }
  };

  // Resolves true when the pin stuck. The boolean exists for "Pin it and
  // remove", where the pin is the half that keeps a promise the copy makes out
  // loud ("it will expire unless pinned") — a caller that cannot tell success
  // from failure cannot tell the user the promise was not kept.
  const togglePin = async (
    conversation: ConversationSummary,
  ): Promise<boolean> => {
    const pinUrl = conversationApiUrl(conversation.id, "/pin");
    if (!pinUrl) return false;
    const nextPinned = !conversation.pinned;
    // A teammate's chat (a Team chats row): the pin is the person's own —
    // the server keeps it per viewer and nothing changes for the owner — and
    // the row lives in the shared list, not in the person's own.
    const mine = userEmail.trim().toLowerCase();
    const owner = (conversation.user_email ?? "").trim().toLowerCase();
    if (owner && mine && owner !== mine) {
      // A read of the shared list that started before this pin was saved
      // carries the old flag: bumped now and again when the save answers,
      // the counter makes any such read discard its answer and read again.
      teamSharedGenRef.current++;
      setTeamSharedConversations((current) =>
        current
          .map((c) => (c.id === conversation.id ? { ...c, pinned: nextPinned } : c))
          // As the server lists them: pinned first, each group most recent first.
          .sort((a, b) => Number(Boolean(b.pinned)) - Number(Boolean(a.pinned)) || b.updated_at - a.updated_at),
      );
      let ok = false;
      let full = false;
      try {
        const response = await fetch(pinUrl, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ pinned: nextPinned }),
        });
        ok = response.ok;
        // 409: the Pinned group already holds as many chats as one order can.
        full = response.status === 409;
      } catch {
        ok = false;
      }
      teamSharedGenRef.current++;
      if (!ok) {
        // Say so: the row is about to go back where it was, and a click
        // that seems to do nothing teaches nobody to unpin something first.
        notify({
          tone: full ? "warning" : "error",
          message: full
            ? tr("Your pinned chats are full. Unpin one to pin “{0}”.", [conversation.title])
            : nextPinned
              ? tr("Couldn’t pin “{0}”. Try again.", [conversation.title])
              : tr("Couldn’t unpin “{0}”. Try again.", [conversation.title]),
        });
        // The optimistic row is a lie until the list is read again.
        await loadTeamSharedChatCounts();
      }
      return ok;
    }
    // Optimistic update. The server counts a pin or an unpin as activity
    // (it bumps updated_at), so the row's timestamp moves with it: a chat
    // unpinned back into Temporary starts a full window, and its countdown
    // must not be worked out from the time before it was pinned.
    const touchedAt = Math.floor(Date.now() / 1000);
    setConversations((current) =>
      current
        .map((c) =>
          c.id === conversation.id
            ? { ...c, pinned: nextPinned, updated_at: Math.max(c.updated_at, touchedAt) }
            : c,
        )
        .sort((a, b) => {
          if (a.pinned !== b.pinned) return a.pinned ? -1 : 1;
          return b.updated_at - a.updated_at;
        }),
    );
    try {
      const response = await fetch(pinUrl, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ pinned: nextPinned }),
      });
      if (!response.ok) {
        // revert on failure
        await refreshConversations();
        return false;
      }
      return true;
    } catch {
      // A thrown fetch is the same outcome as a rejected one: the optimistic
      // row is a lie until the refresh corrects it.
      await refreshConversations();
      return false;
    }
  };

  // claimViewForNewChat starts the navigation to a chat that does not exist
  // yet (a branch, a project's New chat) at the click: the pane says it is
  // loading and sends pause (openingChat) while the chat is created, set up
  // and listed, not only once loadConversation runs. The old chat's composer
  // used to stay live through those requests, so a message typed right after
  // the click went to the old chat. stillCurrent() is false once the user
  // has gone somewhere else meanwhile (another chat, New chat), and the new
  // chat is then not opened over them; release() hands the pane back when
  // nothing was opened, and does nothing once a newer navigation owns it.
  const claimViewForNewChat = () => {
    loadConversationGenRef.current += 1;
    const gen = loadConversationGenRef.current;
    const draftGen = newChatDraftGenRef.current;
    setIsLoadingHistory(true);
    setOpeningChat(true);
    return {
      stillCurrent: () =>
        loadConversationGenRef.current === gen &&
        newChatDraftGenRef.current === draftGen,
      release: () => {
        if (loadConversationGenRef.current !== gen) return;
        loadConversationSettledGenRef.current = gen;
        setIsLoadingHistory(false);
        setOpeningChat(false);
      },
    };
  };

  // branchFromMessage forks the active conversation at a chosen PERSISTED message
  // into a new independent thread (#454), then opens it. The Branch button only
  // renders for messages carrying a dbId (persisted), so message.dbId is present
  // here; we still guard defensively. On success we refresh the sidebar (so the
  // new branch appears) and load it; failures mirror the other conversation
  // actions (log + no-op — the user simply stays put).
  const branchFromMessage = async (message: Message) => {
    const parentId = activeConversationId;
    if (!parentId || !message.dbId) return;
    const branchUrl = conversationApiUrl(parentId, "/branch");
    if (!branchUrl) return;
    const view = claimViewForNewChat();
    try {
      const response = await fetch(branchUrl, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        // The branch is named here, in the interface language, as a
        // teammate's branch is (TeamChatViewer): left to the server, it was
        // "<title> (branch)" in English.
        body: JSON.stringify({
          branch_point_message_id: message.dbId,
          title: tr("{0} (branch)", [activeConversation?.title?.trim() || tr("Untitled chat")]),
        }),
      });
      if (!response.ok) {
        console.error("branch failed:", response.status, await response.text());
        return;
      }
      const branch = (await response.json()) as { id?: string };
      if (!branch.id) return;
      await refreshConversations();
      if (view.stillCurrent()) await loadConversation(branch.id);
    } catch (err) {
      console.error("branch error:", err);
    } finally {
      view.release();
    }
  };

  // savePromptFromMessage backs the "Save as workflow" action under a
  // finished assistant reply. Someone decides a session was worth keeping the
  // moment they finish reading a good answer — so the affordance lives there,
  // not only in a hover-revealed sidebar kebab. It saves the WHOLE chat, same
  // as the kebab item: the reply is where the user is standing, not the scope
  // of what gets saved.
  const savePromptFromMessage = () => {
    const id = activeConversationId;
    if (!id) return;
    setPromptSaveTarget({
      id,
      title: conversations.find((c) => c.id === id)?.title ?? tr("this chat"),
    });
  };

  // startProjectChat creates a conversation bound to a project (#509) — the
  // server validates membership and inherits the project's defaults +
  // curated connector selection — then opens it.
  // afterCreate runs once the conversation exists and before it opens — the
  // project home's "New chat · Shared with <team>" shares it there. The view
  // is claimed at the click (claimViewForNewChat), so nothing typed before
  // the new chat is open can go to the chat that was open before.
  const startProjectChat = async (
    projectID: string,
    afterCreate?: (conversationId: string) => Promise<void>,
  ) => {
    const view = claimViewForNewChat();
    try {
      const response = await fetch("/api/conversations", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          title: tr("New conversation"),
          project_id: projectID,
        }),
      });
      if (!response.ok) {
        console.error(
          "project chat failed:",
          response.status,
          await response.text(),
        );
        return;
      }
      const conv = (await response.json()) as { id?: string };
      if (!conv.id) return;
      setProjectsModal(null);
      // A chat the user stopped waiting for is listed as it was created
      // (Only you): sharing it with the team, and saying so, is for one they
      // are about to open.
      if (afterCreate && view.stillCurrent()) await afterCreate(conv.id);
      await refreshConversations();
      if (view.stillCurrent()) await loadConversation(conv.id);
    } catch (err) {
      console.error("project chat error:", err);
    } finally {
      view.release();
    }
  };

  const loadProjects = useCallback(async () => {
    try {
      const res = await fetch("/api/projects", { cache: "no-store" });
      if (!res.ok) return;
      const data = (await res.json()) as { projects?: Project[] };
      setProjects(data.projects ?? []);
      setProjectsLoaded(true);
    } catch {
      // Rail projects are best-effort — a failed load keeps the previous list.
    }
  }, []);
  // queueMicrotask pushes the fetch (and its setState) out of the effect's
  // synchronous phase — the same pattern as the loadCatalogModels mount
  // effect below; the guard skips the call if we unmount first.
  useEffect(() => {
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) void loadProjects();
    });
    return () => {
      cancelled = true;
    };
  }, [loadProjects]);
  // The chat orders: read once on boot (best-effort — a failed read leaves
  // every scope most recent first), saved on every move. Saves run one after
  // another so a quick run of moves lands in the order it was made; a refused
  // save re-reads the server's orders so the rail never shows an order that
  // was not kept. Every read and every local move takes a generation, and a
  // read applies only if nothing newer happened since it left, so a slow boot
  // read cannot overwrite a move made while it was in flight.
  const chatOrderGen = useRef(0);
  const loadChatOrders = useCallback(async () => {
    const gen = ++chatOrderGen.current;
    try {
      const res = await fetch("/api/conversations/order", { cache: "no-store" });
      if (!res.ok) return;
      const data = (await res.json()) as { orders?: Record<string, string[]> };
      if (gen === chatOrderGen.current && data.orders && typeof data.orders === "object") {
        setChatOrders(data.orders);
      }
    } catch {
      // Best-effort, like the rail's projects.
    }
  }, []);
  // A read-only viewer cannot save an order (every write is refused for the
  // role), so the rail offers the mode only once the role is KNOWN not to be
  // a viewer: undefined until /api/me answers, and an unreadable role stays
  // unknown (no mode) rather than defaulting to writable.
  const [accountRole, setAccountRole] = useState<string | undefined>(undefined);
  useEffect(() => {
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) void loadChatOrders();
    });
    // An unreadable record leaves the role unknown: no reorder mode.
    void fetchMe().then((me) => {
      if (!cancelled && me?.role) setAccountRole(me.role);
    });
    return () => {
      cancelled = true;
    };
  }, [loadChatOrders]);
  // Saves run in a queue. Each PUT carries a scope's WHOLE list, so after the
  // queue drains the server holds, per scope, whatever the last save that
  // succeeded sent. The rail and the server can therefore only disagree if
  // the LAST save for some scope failed, and only then is the server's order
  // re-read — once the queue is empty, so a recovery read can never land
  // between a failed save and a later queued one and overwrite that move.
  const chatOrderSaves = useRef<Promise<unknown>>(Promise.resolve());
  const chatOrderQueued = useRef(0);
  const chatOrderLastFailed = useRef(new Map<string, boolean>());
  const reorderChats = useCallback(
    (scope: string, ids: string[]) => {
      chatOrderGen.current++;
      setChatOrders((cur) => ({ ...cur, [scope]: ids }));
      chatOrderQueued.current++;
      chatOrderSaves.current = chatOrderSaves.current.then(async () => {
        // "ok" means the server stored exactly what was sent. It drops IDs
        // that left the scope meanwhile (unpinned or moved in another tab),
        // and then the rail is showing an order it did not keep: that also
        // reconciles, by the same guarded re-read once the queue drains.
        let ok = false;
        try {
          const res = await fetch("/api/conversations/order", {
            method: "PUT",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ scope, conversation_ids: ids }),
          });
          if (res.ok) {
            const kept = ((await res.json()) as { conversation_ids?: string[] }).conversation_ids;
            ok = Array.isArray(kept) && kept.length === ids.length && kept.every((id, i) => id === ids[i]);
          }
        } catch {
          ok = false;
        }
        chatOrderLastFailed.current.set(scope, !ok);
        chatOrderQueued.current--;
        if (chatOrderQueued.current === 0 && [...chatOrderLastFailed.current.values()].some(Boolean)) {
          chatOrderLastFailed.current.clear();
          await loadChatOrders();
        }
      });
    },
    [loadChatOrders],
  );
  useEffect(() => {
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) void loadMyTeam();
    });
    return () => {
      cancelled = true;
    };
  }, [loadMyTeam]);

  useEffect(() => {
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) void loadTeamSharedChatCounts();
    });
    return () => {
      cancelled = true;
    };
  }, [loadTeamSharedChatCounts]);

  // Joining, leaving or changing team (Settings → Team in another tab, an
  // administrator) reaches this tab when it is shown or focused again;
  // fetchMe's short cache keeps repeated focus events to one read. The first
  // answer is not a change: the load above waited for it, or asked without it.
  useEffect(() => {
    const reread = () => {
      if (document.visibilityState === "visible") void loadMyTeam();
    };
    window.addEventListener("focus", reread);
    document.addEventListener("visibilitychange", reread);
    return () => {
      window.removeEventListener("focus", reread);
      document.removeEventListener("visibilitychange", reread);
    };
  }, [loadMyTeam]);
  const listedTeamRef = useRef<string | undefined>(undefined);
  useEffect(() => {
    const before = listedTeamRef.current;
    listedTeamRef.current = myTeam;
    if (before === undefined || before === myTeam) return;
    void loadTeamSharedChatCounts();
  }, [myTeam, loadTeamSharedChatCounts]);

  const projectHomeProject = projectHome
    ? (projects.find((p) => p.id === projectHome.id) ?? null)
    : null;
  // The read-only viewer takes the same slot as the project home (it is opened
  // FROM it), so exactly one of the two renders and the live chat stays
  // mounted-but-hidden underneath either.
  const fullPageOverlay =
    Boolean(projectHomeProject) ||
    Boolean(teamChatView) ||
    Boolean(teamLinkNotice);

  // ── Dashboard view (docs/DASHBOARD-VIEW.md) ──────────────────────────
  // The chat as a live board; the state lives in useDashboardViewState.
  // Share before the first message creates the conversation straight from
  // the blank slot (openShareFromComposer); that is still this draft.
  const dashboardConvId = realConvId(currentConvKey);
  if (shareCreatedConvId !== null && dashboardConvId !== shareCreatedConvId) {
    setShareCreatedConvId(null);
  }
  const dashboardJustCreated =
    dashboardConvId !== null && dashboardConvId === shareCreatedConvId;
  const {
    dashboardActive,
    dashboardPane,
    setDashboardPane,
    dashboardFocus,
    setDashboardFocus,
    updateBoardPrefs,
    dashboardGenUi,
    board,
    dashboardStatus,
    toggleDashboardView,
    dashboardTranscript,
    showDashboardApprovals,
  } = useDashboardViewState({
    currentConvKey,
    fullPageOverlay,
    dashboardConvId,
    dashboardJustCreated,
    messages,
    cardMessages,
    isStreaming,
    setSidebarOpen,
  });

  // ── Side panel (docs/SIDE-PANEL.md) ──────────────────────────────────
  // One email, chart or file beside the chat. Not in dashboard view, whose
  // board already draws the charts beside it.
  const focusComposer = useCallback(() => promptRef.current?.focus(), []);
  const sidePanel = useSidePanel({
    enabled: !dashboardActive && !fullPageOverlay,
    currentConvKey,
    messages,
    cardMessages,
    earlierApprovals: heldWindow?.deferredApprovals,
    isStreaming,
    focusComposer,
  });

  // In dashboard view the sidebar stays beside the board as its icon strip
  // (docs/SIDEBAR.md), so there is always a way back to a chat; opening it
  // slides the whole sidebar in over the board. Neither touches the person's
  // own collapsed/expanded choice, which is for the chat view: here "expand"
  // and "collapse" open and close the slide-over, and it has no edge to drag.
  const dashboardCollapse = useMemo<RailCollapse>(
    () => ({
      ...railCollapse,
      collapsed: !sidebarOpen,
      isNarrow: false,
      // The width animates only while the sidebar opens, out of the page's
      // flow, over the board. Closing puts it back in the flow: animating
      // from its full width there would push the board right and slide it
      // back, so the strip comes back at once and the board never moves.
      railReady: railCollapse.railReady && sidebarOpen,
      setCollapsed: (next: boolean) => setSidebarOpen(!next),
      setWidth: undefined,
    }),
    [railCollapse, sidebarOpen, setSidebarOpen],
  );

  // The sidebar slid in over a dashboard is a modal
  // drawer: focus moves into it, Tab stays inside it, Escape closes it, and
  // closing hands focus back to what opened it. Its Escape is a shortcut
  // below (search "the drawer over a dashboard"), not this listener's: this
  // one runs in the capture phase, before a menu, popover or panel opened
  // from the drawer has had the key, so it could not tell an Escape that
  // layer will use from one that is the drawer's.
  const dashboardRailRef = useRef<HTMLDivElement | null>(null);
  const dashboardRailOpen = dashboardActive && sidebarOpen;
  useEffect(() => {
    if (!dashboardRailOpen) return;
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const railEl = dashboardRailRef.current;
    const focusables = () =>
      Array.from(
        dashboardRailRef.current?.querySelectorAll<HTMLElement>(
          'button:not([disabled]), input:not([disabled]), select:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])',
        ) ?? [],
      ).filter((el) => el.offsetParent !== null);
    // A frame later, once the open sidebar has drawn its controls, the first
    // one takes the focus. Only if the focus is still where it was when the
    // drawer opened, or nowhere: a focus moved in that frame (a quick Tab, a
    // voice-control or macro tool's keys, a script) is the person's, and
    // taking it back would send their next key to the wrong control. As
    // NavRail's phone drawer and focusRescue.ts do.
    const frame = requestAnimationFrame(() => {
      const at = document.activeElement;
      if (at !== null && at !== document.body && at !== document.documentElement && at !== opener) return;
      focusables()[0]?.focus();
    });
    const onKey = (e: KeyboardEvent) => {
      const rail = dashboardRailRef.current;
      if (!rail) return;
      if (e.key !== "Tab") return;
      // A menu or dialog opened from the rail is portaled out of it and runs
      // its own trap.
      const active = document.activeElement;
      if (
        active instanceof Element &&
        !rail.contains(active) &&
        active.closest('[role="menu"], [role="dialog"], [role="alertdialog"], [role="listbox"]')
      )
        return;
      const items = focusables();
      if (items.length === 0) return;
      const first = items[0];
      const last = items[items.length - 1];
      if (!(active instanceof Element) || !rail.contains(active)) {
        e.preventDefault();
        (e.shiftKey ? last : first).focus();
      } else if (e.shiftKey && active === first) {
        e.preventDefault();
        last.focus();
      } else if (!e.shiftKey && active === last) {
        e.preventDefault();
        first.focus();
      }
    };
    document.addEventListener("keydown", onKey, true);
    return () => {
      cancelAnimationFrame(frame);
      document.removeEventListener("keydown", onKey, true);
      // Hand focus back when it was in the drawer (or fell to <body> as the
      // drawer hid); a choice that left the view took it somewhere else.
      const now = document.activeElement;
      if (now !== document.body && !(railEl?.contains(now) ?? false)) return;
      if (opener?.isConnected) {
        opener.focus();
        return;
      }
      // The opener left the page (a control that only the open sidebar
      // draws): the strip's own expand button is where the keyboard resumes.
      requestAnimationFrame(() => {
        const at = document.activeElement;
        if (at === document.body || (railEl?.contains(at) ?? false)) {
          railEl?.querySelector<HTMLElement>('[data-testid="rail-expand"]')?.focus();
        }
      });
    };
  }, [dashboardRailOpen]);
  // It holds the keyboard like a dialog, so a toast already up when it
  // opens waits behind it, as behind NavRail's floating sidebar
  // (dialogStack.ts).
  useEffect(() => (dashboardRailOpen ? pushCoverLayer(dashboardRailRef) : undefined), [dashboardRailOpen]);

  // A teammate's branch (B20): the banner, and the outputs its transcript
  // names that were NOT shared at branch time — those render as locked names,
  // because the branch's workspace does not have them.
  const activeBranchOrigin = activeConversationId
    ? branchOrigins.get(activeConversationId)
    : undefined;
  // The branch's OWN current outputs (files its transcript presents that exist
  // in its workspace), re-read as the chat gains messages or a turn settles.
  // They override the withheld list: a path withheld at branch time that the
  // branch later creates and presents is the branch's own file, so it renders
  // live rather than locked forever.
  //
  // When the server's withheld list was TRUNCATED (a transcript with more
  // file references than it records), a reference in neither list may be a
  // file the branch does not have. Then only what the branch provably has
  // renders live: its copied files plus those outputs. Until that read lands,
  // unknown references render locked — never a live link that 404s.
  const branchTruncated = Boolean(activeBranchOrigin?.withheld_truncated);
  const branchHasWithheld = Boolean(
    activeBranchOrigin?.withheld_files?.length || branchTruncated,
  );
  const [branchAvailable, setBranchAvailable] = useState<{
    id: string;
    paths: ReadonlySet<string>;
  } | null>(null);
  const lastMessageState = messages[messages.length - 1]?.state;
  useEffect(() => {
    if (!branchHasWithheld || !activeConversationId) return;
    let cancelled = false;
    const id = activeConversationId;
    fetchConversationOutputs(id)
      .then((res) => {
        if (!cancelled) {
          setBranchAvailable({ id, paths: new Set(res.outputs.map((o) => o.path)) });
        }
      })
      .catch(() => {
        // Fail closed: drop this chat's earlier list too, so withheld (and,
        // truncated, unknown) references stay locked — an older list could
        // still name a file the branch has since deleted or stopped
        // presenting.
        if (!cancelled) setBranchAvailable((prev) => (prev?.id === id ? null : prev));
      });
    return () => {
      cancelled = true;
    };
  }, [branchHasWithheld, activeConversationId, messages.length, lastMessageState]);
  const withheldFiles = useMemo(() => {
    if (!activeConversationId || !activeBranchOrigin || !branchHasWithheld) return null;
    const outputs =
      branchAvailable?.id === activeConversationId ? branchAvailable.paths : null;
    return {
      conversationId: activeConversationId,
      withheld: new Set(activeBranchOrigin.withheld_files ?? []),
      outputs,
      available: branchTruncated
        ? new Set([
            ...(activeBranchOrigin.copied_files ?? []).map((f) => f.path),
            ...(outputs ?? []),
          ])
        : null,
    };
  }, [
    activeConversationId,
    activeBranchOrigin,
    branchHasWithheld,
    branchTruncated,
    branchAvailable,
  ]);

  // The team-shared projects this user can promote a personal memory into
  // (Item D5). A personal project has no team to learn anything, so it is not
  // a promotion target.
  const teamSharedProjects = projects.filter((p) => Boolean(p.team_id));

  // The open chat's project, in the shape the memory destination picker needs
  // (Item D1). null outside a project — then there is one destination and no
  // choice worth showing.
  const activeProjectForMemory = (() => {
    const p = activeConversation?.project_id
      ? projects.find((x) => x.id === activeConversation.project_id)
      : undefined;
    return p
      ? { id: p.id, name: p.name, teamShared: Boolean(p.team_id) }
      : null;
  })();

  // A shared chat in no project has no team learnings of its own, so what is
  // learned in it can go to any of the user's team projects (ADR-0129).
  const memoryTeamProjects =
    activeConversation?.multiplayer && !activeConversation.project_id
      ? teamSharedProjects.map((p) => ({ id: p.id, name: p.name, teamShared: true }))
      : undefined;

  // The memory modal's live tab. memoryView survives closing the modal and
  // switching conversations, but the "team" tab only exists inside a project —
  // so reopening it from a project-less chat would leave NO tab highlighted
  // while the personal list rendered underneath. Hoisted out of the tab strip
  // because the modal's subtitle has to describe the same tab the strip
  // highlights (finding #18).
  const activeMemoryView =
    memories.memoryView === "team" && !activeProjectForMemory
      ? "list"
      : memories.memoryView;

  // The audience a team-shared chat is shared WITH, for the header chip. The
  // stamp lives on the conversation server-side (conversations.team_shared_with,
  // ADR-0057); what this surface holds is the chat's project's team, then the
  // caller's own team. "your team" is the honest fallback — never a guess at a
  // name.
  // The audience a chat is (or would be) shared WITH: its project's team,
  // then the caller's own team (the stamp lives server-side; ADR-0057). The
  // one rule every header chip, share toast and loss confirm names a team by.
  const audienceForChat = (c?: ConversationSummary | null): string | undefined =>
    (c?.project_id
      ? projects.find((p) => p.id === c.project_id)?.team_id
      : undefined) || myTeam;
  const activeChatTeamAudience = audienceForChat(activeConversation);

  const closeProjectsModal = () => {
    setProjectsModal(null);
    void loadProjects();
    // The modal can share a project with the caller's team, and Settings →
    // Team can change which team that is in another tab — re-read it so the
    // project-home dialog's copy agrees with what the modal just did.
    void loadMyTeam(true);
  };

  // Rail-action error toast (RailErrorNotice.tsx): one brief visible line
  // when an optimistic rail mutation fails.
  const railErrorNotice = useRef<RailErrorNoticeHandle | null>(null);
  const showRailError = (message: string) => railErrorNotice.current?.show(message);

  // The Share dialog's own failure line. Share/unshare/team-share failures
  // used to go through the rail toast AND be passed into the dialog as its
  // `error`, so an unrelated rail failure (a rename that 500ed behind the
  // modal) showed up inside Share as if the share had failed. Kept apart:
  // this is set only by the three share actions, and cleared on open/close.
  const [shareError, setShareError] = useState<string | null>(null);

  // Rail project management (#509 follow-up): rename inline (PATCH just the
  // name — the API's pointer-field patch leaves everything else untouched)
  // and delete with the same confirm + copy the modal uses. Both refresh the
  // rail's project list; delete also refreshes conversations, since the
  // server detaches the project's chats (they return to the main list).
  const renameProject = async (projectID: string, name: string) => {
    const trimmed = name.trim();
    if (!trimmed) return;
    const prev = projects;
    setProjects((ps) =>
      ps.map((p) => (p.id === projectID ? { ...p, name: trimmed } : p)),
    );
    try {
      const res = await fetch(
        `/api/projects/${encodeURIComponent(projectID)}`,
        {
          method: "PATCH",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ name: trimmed }),
        },
      );
      if (!res.ok) {
        console.error("rename project failed:", res.status, await res.text());
        showRailError(tr("Couldn't rename the project (HTTP {0}).", [res.status]));
        setProjects(prev);
        return;
      }
      void loadProjects();
    } catch (err) {
      console.error("rename project error:", err);
      showRailError(tr("Couldn't rename the project — network error."));
      setProjects(prev);
    }
  };

  // pinProject floats a project to the top of the rail's list (owner-only —
  // the kebab hides the item for non-owners and the store's owner-scoped
  // UPDATE enforces it). Optimistic with revert; the PATCH carries only
  // {pinned} so nothing else on the project is touched.
  const pinProject = async (projectID: string, pinned: boolean) => {
    const prev = projects;
    setProjects((ps) =>
      ps.map((p) => (p.id === projectID ? { ...p, pinned } : p)),
    );
    try {
      const res = await fetch(
        `/api/projects/${encodeURIComponent(projectID)}`,
        {
          method: "PATCH",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ pinned }),
        },
      );
      if (!res.ok) {
        console.error("pin project failed:", res.status, await res.text());
        showRailError(tr("Couldn't pin the project (HTTP {0}).", [res.status]));
        setProjects(prev);
        return;
      }
      void loadProjects();
    } catch (err) {
      console.error("pin project error:", err);
      showRailError(tr("Couldn't pin the project — network error."));
      setProjects(prev);
    }
  };

  // updateProject is the project home's mutation seam (instructions edits
  // and the per-project settings dialog): a bare PATCH passthrough that
  // reports success so the home keeps unsaved drafts on failure, refreshing
  // the rail's list on success. Failures surface on the rail-error toast
  // (the server's own message when it has one — e.g. the no-team guidance).
  const updateProject = async (
    projectID: string,
    patch: { name?: string; instructions?: string; team_shared?: boolean },
  ): Promise<boolean> => {
    try {
      const res = await fetch(
        `/api/projects/${encodeURIComponent(projectID)}`,
        {
          method: "PATCH",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(patch),
        },
      );
      if (!res.ok) {
        const detail = (await res.text()).trim();
        console.error("update project failed:", res.status, detail);
        showRailError(
          localizeError(detail) || tr("Couldn't update the project (HTTP {0}).", [res.status]),
        );
        return false;
      }
      await loadProjects();
      return true;
    } catch (err) {
      console.error("update project error:", err);
      showRailError(tr("Couldn't update the project — network error."));
      return false;
    }
  };

  // transferProject hands a project to another member (ADR-0057) — the fix for
  // "the owner left", which froze the definition and, on account deletion,
  // destroyed the project and its team learnings. Resolves null on success, or
  // the server's reason (which names the real constraint: no such user, or not
  // in the project's team).
  const transferProject = async (
    projectID: string,
    toEmail: string,
  ): Promise<string | null> => {
    try {
      const res = await fetch(
        `/api/projects/${encodeURIComponent(projectID)}/transfer`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ to_email: toEmail }),
        },
      );
      if (!res.ok) {
        const detail = (await res.text()).trim();
        return detail.length > 0 && detail.length <= 300
          ? localizeError(detail)
          : tr("Couldn't transfer the project (HTTP {0}).", [res.status]);
      }
      await loadProjects();
      return null;
    } catch {
      return tr("Couldn't reach the server — the project is unchanged.");
    }
  };

  // deleteProject does NOT confirm: its callers do, and they can say more than
  // a generic window.confirm can. The project home opens a dialog quoting real
  // counts — how many team learnings die with the project, how many chats from
  // how many members leave it and become temporary — and offers the export
  // (Item A6). The rail kebab has no page to load those counts on, so it
  // confirms with the same in-app dialog and the shorter copy, pointing at
  // the project home for the counts and the export.
  const deleteProject = async (projectID: string): Promise<boolean> => {
    try {
      const res = await fetch(
        `/api/projects/${encodeURIComponent(projectID)}`,
        { method: "DELETE" },
      );
      if (!res.ok) {
        console.error("delete project failed:", res.status, await res.text());
        showRailError(tr("Couldn't delete the project (HTTP {0}).", [res.status]));
        return false;
      }
      await loadProjects();
      await refreshConversations();
      return true;
    } catch (err) {
      console.error("delete project error:", err);
      showRailError(tr("Couldn't delete the project — network error."));
      return false;
    }
  };

  // openNewProjectDialog opens New project (B27). Every "create a project"
  // entry point lands here: the rail's +, the Projects modal, and the share
  // dialog's A1b "Create shared project" — which passes the chat to move in
  // and preselects the team.
  const openNewProjectDialog = (opts?: {
    teamPreselected?: boolean;
    moveChat?: { id: string; title: string };
  }) => {
    setProjectsModal(null);
    setNewProjectDialog({
      teamPreselected: opts?.teamPreselected,
      moveChat: opts?.moveChat,
    });
  };

  // createProjectFromDialog is New project's Create. Resolves null on
  // success, or the sentence the dialog shows.
  //
  // Plain create lands on the new project's home. From the share dialog
  // (moveChat set) the user STAYS on the chat: the chat moves in and, when
  // the project is shared, is shared with its outputs (the owner's earlier
  // per-file choices kept) — then one toast says all three happened. A move
  // that fails after the create keeps the project and says it is empty.
  const createProjectFromDialog = async (
    input: NewProjectInput,
  ): Promise<string | null> => {
    // The dialog this Create came from, captured BEFORE the request: what to
    // move (and share) belongs to it, not to whatever is open when it lands.
    const dialog = newProjectDialog;
    let created: Project;
    try {
      const res = await fetch("/api/projects", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          name: input.name,
          instructions: input.instructions,
          team_shared: input.teamShared,
        }),
      });
      if (!res.ok) {
        const detail = (await res.text()).trim();
        return detail && detail.length <= 300
          ? localizeError(detail)
          : tr("Couldn't create the project (HTTP {0}).", [res.status]);
      }
      created = (await res.json()) as Project;
    } catch {
      return tr("Couldn't reach the server — no project was created.");
    }
    const stillOpen = newProjectDialogRef.current === dialog;
    if (stillOpen) setNewProjectDialog(null);
    await loadProjects();
    if (!stillOpen) {
      // Dismissed (or replaced) while the create was in flight: the project
      // exists, but the person walked away from the move-and-share, so do
      // neither — and leave whatever dialog is open now alone.
      notify({
        message: tr("Created {0}.", [created.name]),
        action: {
          label: tr("Open {0}", [created.name]),
          onClick: () => {
            setTeamChatView(null);
            setProjectHome({ id: created.id });
          },
        },
      });
      return null;
    }
    const moveChat = dialog?.moveChat;
    if (!moveChat) {
      setTeamChatView(null);
      setProjectHome({ id: created.id });
      return null;
    }
    const conv =
      conversations.find((c) => c.id === moveChat.id) ??
      archivedConversations.find((c) => c.id === moveChat.id);
    const moved = await applyMoveToProject(moveChat.id, created.id);
    if (!moved) {
      // The project exists; only the move failed. Say exactly that — never
      // "done", and never delete the project behind the user's back (that
      // could fail too, and it throws away what they just typed). The user
      // stays on the chat, one click from the project they created.
      notify({
        tone: "warning",
        message: tr("Created {0}, but couldn’t move the chat into it. Move it from the chat’s menu.", [created.name]),
        action: {
          label: tr("Open {0}", [created.name]),
          onClick: () => {
            setTeamChatView(null);
            setProjectHome({ id: created.id });
          },
        },
      });
      return null;
    }
    const team = created.team_id;
    if (!team) {
      notify({
        message: tr("Created {0} and moved the chat in.", [created.name]),
      });
      return null;
    }
    if (!conv) {
      // The dialog promised the share too; never let it go silently missing.
      notify({
        tone: "warning",
        message: tr("Created {0} and moved the chat in, but couldn’t share it with {1}. Share it from the chat’s Share button.", [created.name, team]),
      });
      return null;
    }
    const shared = await setTeamShared(
      { ...conv, project_id: created.id },
      true,
    );
    notify({
      tone: shared?.team_visible ? undefined : "warning",
      message: shared?.team_visible
        ? tr("Created {0}, moved the chat in, and shared it with {1}.", [created.name, team])
        : tr("Created {0} and moved the chat in, but couldn’t share it with {1}. Share it from the chat’s Share button.", [created.name, team]),
    });
    return null;
  };

  // pendingProjectDelete holds the rail kebab's staged project deletion while
  // its confirmation is on screen (the project home owns the richer dialog).
  const [pendingProjectDelete, setPendingProjectDelete] = useState<
    string | null
  >(null);

  // pendingMove holds a staged re-filing while its confirmation is on screen.
  const [pendingMove, setPendingMove] = useState<{
    conversationId: string;
    projectID: string;
    confirm: MoveConfirm;
  } | null>(null);

  // Resolves true when the re-filing stuck, so a caller can chain a second
  // step onto it (the "Pin it and remove" path) without acting on a move the
  // server rejected.
  // expectedProjectID makes the move conditional (an undo): the server moves
  // the chat only while it is still filed there, else answers 409 — the
  // chat was moved elsewhere meanwhile, and "moved-elsewhere" is returned
  // with the newer location left alone (no rail error: nothing failed).
  const applyMoveToProject = async (
    conversationId: string,
    projectID: string,
    expectedProjectID?: string,
  ): Promise<boolean | "moved-elsewhere"> => {
    const projectUrl = conversationApiUrl(conversationId, "/project");
    if (!projectUrl) {
      showRailError(tr("Couldn't move the chat — it has an invalid id."));
      return false;
    }
    // An ARCHIVED chat can be moved too — the Share dialog reaches one, and it
    // resolves its conversation from either list. Updating only the active
    // list left the archived row (and the still-open dialog) showing the old
    // project until a reload, so both collections move together.
    const conv =
      conversations.find((c) => c.id === conversationId) ??
      archivedConversations.find((c) => c.id === conversationId);
    // A team-shared chat cannot exist outside a team-shared project — the
    // server clears the flag on the way out (ADR-0057) — so clear it locally
    // in the same update, rather than letting the rail claim a share the
    // server has already dropped.
    // Same rule as decideMoveConfirm: only a move into a project shared with
    // the SAME team keeps the share.
    const fromTeam = conv?.project_id
      ? projects.find((p) => p.id === conv.project_id)?.team_id
      : undefined;
    const leavingTeamShare =
      Boolean(conv?.team_visible) &&
      !projects.some(
        (p) =>
          p.id === projectID &&
          p.team_id &&
          (!fromTeam || p.team_id === fromTeam),
      );
    const refile = (c: ConversationSummary): ConversationSummary =>
      c.id === conversationId
        ? {
            ...c,
            project_id: projectID || undefined,
            team_visible: leavingTeamShare ? false : c.team_visible,
          }
        : c;
    const prev = conversations;
    const prevArchived = archivedConversations;
    setConversations((cs) => cs.map(refile));
    setArchivedConversations((cs) => cs.map(refile));
    try {
      const response = await fetch(projectUrl, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(
          expectedProjectID === undefined
            ? { project_id: projectID }
            : { project_id: projectID, expected_project_id: expectedProjectID },
        ),
      });
      if (response.status === 409 && expectedProjectID !== undefined) {
        setConversations(prev);
        setArchivedConversations(prevArchived);
        await refreshConversations();
        return "moved-elsewhere";
      }
      if (!response.ok) {
        console.error(
          "move to project failed:",
          response.status,
          await response.text(),
        );
        showRailError(
          response.status === 404
            ? tr("Couldn't move the chat (HTTP {0}) — the server may predate this feature; update the deployment.", [response.status])
            : tr("Couldn't move the chat (HTTP {0}).", [response.status]),
        );
        setConversations(prev);
        setArchivedConversations(prevArchived);
        return false;
      }
      return true;
    } catch (err) {
      console.error("move to project error:", err);
      showRailError(tr("Couldn't move the chat — network error."));
      setConversations(prev);
      setArchivedConversations(prevArchived);
      return false;
    }
  };

  // moveConversationToProject re-files a chat into a project ("" = unfile) —
  // the drag-and-drop / kebab path (#509 follow-up). Optimistic: the row
  // moves immediately; a failed POST restores the previous grouping.
  //
  // Two of the re-filings need a confirmation first (unsharing a team-shared
  // chat, and dropping a chat back into Temporary). Those were the app's only
  // native window.confirm() dialogs; they are now the app's own dialog, so the
  // project and the team render as chips and "expire unless pinned" has a
  // button (finding #13). The confirmation is asynchronous, so this function
  // stages the request and applyMoveToProject does the work — from here on the
  // confirm, or straight away when none is needed.
  const moveConversationToProject = async (
    conversationId: string,
    projectID: string,
  ) => {
    const conv =
      conversations.find((c) => c.id === conversationId) ??
      archivedConversations.find((c) => c.id === conversationId);
    const target = projects.find((p) => p.id === projectID);
    // The team the chat's CURRENT project is shared with: a move between two
    // projects shared with the same team keeps the chat shared (#25).
    const sourceTeam = conv?.project_id
      ? projects.find((p) => p.id === conv.project_id)?.team_id || undefined
      : undefined;
    const confirm = decideMoveConfirm({
      conversation: conv,
      projectID,
      target: target
        ? {
            id: target.id,
            name: target.name,
            teamShared: Boolean(target.team_id),
            team: target.team_id || undefined,
          }
        : null,
      sourceTeam,
      // The audience is the team the chat is stamped with: its project's
      // team, then the caller's own as the closest name this surface holds.
      team: sourceTeam || myTeam,
    });
    if (confirm) {
      setPendingMove({ conversationId, projectID, confirm });
      return;
    }
    const moved = await applyMoveToProject(conversationId, projectID);
    // B11 (#24): moving only moves — it never shares. Into a project shared
    // with the team, a private chat stays Only you, and the toast says so with
    // the one-click way to share it.
    if (
      moved &&
      conv &&
      !conv.team_visible &&
      target?.team_id &&
      conv.project_id !== projectID
    ) {
      notify({
        message: tr("Moved to {0}. Only you can see it.", [target.name]),
        action: {
          label: tr("Share with your team"),
          onClick: () => {
            void (async () => {
              const res = await setTeamShared(
                { ...conv, project_id: projectID },
                true,
              );
              if (res?.team_visible)
                notify(
                  sharedToast(conv.title, tr("your team"), res.shared_files, () => {
                    setTeamChatView(null);
                    setProjectHome({ id: projectID, sourcesFocus: conv.id });
                  }),
                );
              else
                showRailError(tr("Couldn't share “{0}” with your team.", [conv.title]));
            })();
          },
        },
      });
    }
  };

  // The Share dialog (#226 UX, extended by ADR-0057): one dialog, two
  // audiences — share by link (anyone with the URL) and share with the team
  // (your team, read-only, only inside a team-shared project). It holds the
  // conversation id only; the live state is read from `conversations` so a
  // toggle inside the dialog is reflected without re-plumbing a snapshot.
  // null = closed.
  const [shareDialog, setShareDialog] = useState<{ id: string } | null>(null);
  // The Transfer ownership dialog (docs/CHAT-TRANSFER.md). null = closed.
  const [transferDialog, setTransferDialog] = useState<{ id: string; title: string } | null>(null);
  const [shareLinkCopied, setShareLinkCopied] = useState(false);
  const [shareBusy, setShareBusy] = useState(false);

  // openShareDialog is the single entry point every surface uses (the row
  // kebab, and any badge that says a chat is shared). Opening no longer mints
  // a public link as a side effect: creating one is a deliberate click inside.
  const openShareDialog = (conversation: ConversationSummary) => {
    setShareLinkCopied(false);
    setShareError(null);
    setShareDialog({ id: conversation.id });
  };

  // openShareFromComposer lets the user open sharing from the composer toolbar
  // at any point — including at the very start of a brand-new chat before the
  // first message is sent. When no conversation row exists yet, it materializes
  // a draft conversation on the spot, promotes the composer draft onto it, and
  // opens the Share dialog immediately.
  const [creatingShareOrigin, setCreatingShareOrigin] = useState<{
    activeId: string | null;
    draftKey: string;
  } | null>(null);
  const creatingShareForCurrentView =
    creatingShareOrigin !== null &&
    activeConversationId === creatingShareOrigin.activeId &&
    draftKey === creatingShareOrigin.draftKey;
  // The composer and every other way to send (cards, starters, pills) pause
  // while the view is between two chats: this draft's conversation being
  // created for sharing, or another chat opening (openingChat).
  const sendsPaused = creatingShareForCurrentView || openingChat;
  const openShareFromComposer = async function openShareFromComposerNow(): Promise<void> {
    if (activeConversation) {
      openShareDialog(activeConversation);
      return;
    }
    if (activeConversationId !== null && !isPendingKey(activeConversationId)) {
      openShareDialog({
        id: activeConversationId,
        title: tr("Conversation"),
        persona: selectedPersona || "default",
        model: selectedModel || "",
        pinned: false,
        updated_at: Math.floor(Date.now() / 1000),
      });
      return;
    }
    if (creatingShareForCurrentView || isStreaming || isUploadingAttachments)
      return;
    if (
      (activeConversationId === null || isPendingKey(activeConversationId)) &&
      getConvMessages(currentConvKey).length > 0
    ) {
      showRailError(
        tr("Send or retry your first message before sharing this chat."),
      );
      return;
    }
    const originActiveId = activeConversationIdRef.current;
    const originDraftKey = draftKeyRef.current;
    const originConvKey = currentConvKey;
    const pendingKey = activePendingKey ?? originDraftKey;
    const pendingApprovalMode: ConversationApprovalMode = pendingKey
      ? resolveApprovalMode(
          pendingApprovalModeByKey[pendingKey],
          pendingAutoApproveByKey[pendingKey] === true,
        )
      : "manual";
    const hadPendingAutoApprove = pendingApprovalMode !== "manual";
    const draftText = prompt.trim();
    const initialTitle = draftText
      ? draftText.length > 80
        ? `${draftText.slice(0, 80)}…`
        : draftText
      : tr("New conversation");
    const enabledOptional =
      mcpServers.length > 0
        ? enabledOptionalMcpServerNames(mcpServers)
        : undefined;
    const mcpAccounts = mcpAccountOverrides(mcpServers);
    setCreatingShareOrigin({
      activeId: originActiveId,
      draftKey: originDraftKey,
    });
    try {
      const response = await fetch("/api/conversations", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          title: initialTitle,
          persona: selectedPersona || undefined,
          model: selectedModel || undefined,
          lockdown: isLockdown || undefined,
          enabled_optional: enabledOptional,
          mcp_accounts:
            Object.keys(mcpAccounts).length > 0 ? mcpAccounts : undefined,
          auto_approve: hadPendingAutoApprove || undefined,
          approval_mode:
            pendingApprovalMode === "autonomous" ? "autonomous" : undefined,
        }),
      });
      if (!response.ok) {
        if (!mountedRef.current) return;
        const errText = (await response.text().catch(() => "")).trim();
        if (
          response.status === 409 &&
          errText.includes("autonomous_acceptance_required")
        ) {
          applyLocalAutonomousAccepted(false);
          requireAutonomousAccept(() => {
            void openShareFromComposerNow();
          });
          return;
        }
        showRailError(
          localizeError(errText) ||
            tr("Couldn't open sharing for this chat (HTTP {0}).", [response.status]),
        );
        return;
      }
      const created = (await response.json()) as Partial<ConversationSummary> & {
        optional_mcp_servers_enabled?: unknown;
      };
      if (!created?.id) {
        if (mountedRef.current) {
          showRailError(tr("Couldn't open sharing for this chat."));
        }
        return;
      }
      const createdId = created.id;
      const isStillOnOriginDraft = (): boolean =>
        mountedRef.current &&
        activeConversationIdRef.current === originActiveId &&
        draftKeyRef.current === originDraftKey;
      const deleteStaleDraftWithRetry = async (attempt = 0): Promise<void> => {
        deletedConvIdsRef.current.add(createdId);
        const delUrl = conversationApiUrl(createdId);
        if (!delUrl) return;
        try {
          const delRes = await fetch(delUrl, { method: "DELETE" });
          if (delRes.ok || delRes.status === 404) {
            return;
          }
        } catch {
          // retry below
        }
        if (attempt < 2) {
          setTimeout(() => {
            void deleteStaleDraftWithRetry(attempt + 1);
          }, 1000 * (attempt + 1));
        }
      };
      if (!isStillOnOriginDraft()) {
        await deleteStaleDraftWithRetry();
        return;
      }
      let persistedMode: ConversationApprovalMode = resolveApprovalMode(
        created.approval_mode,
        created.auto_approve,
      );
      if (hadPendingAutoApprove && persistedMode !== pendingApprovalMode) {
        const autoUrl = conversationApiUrl(created.id, "/auto-approve");
        if (autoUrl) {
          try {
            const autoRes = await fetch(autoUrl, {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({
                approval_mode: pendingApprovalMode,
                auto_approve: true,
              }),
            });
            persistedMode = autoRes.ok ? pendingApprovalMode : "manual";
          } catch {
            persistedMode = "manual";
          }
        }
      }
      if (!isStillOnOriginDraft()) {
        await deleteStaleDraftWithRetry();
        return;
      }
      const summary: ConversationSummary = {
        id: created.id,
        title: created.title || initialTitle,
        persona: created.persona || selectedPersona || "default",
        model: created.model || selectedModel || "",
        pinned: Boolean(created.pinned),
        updated_at: created.updated_at || Math.floor(Date.now() / 1000),
        user_email: created.user_email || userEmail || undefined,
        project_id: created.project_id,
        team_visible: created.team_visible,
        multiplayer: created.multiplayer,
        share_token: created.share_token,
        lockdown: created.lockdown ?? (isLockdown || undefined),
        auto_approve: persistedMode !== "manual",
        approval_mode: persistedMode,
      };
      if (pendingKey && hadPendingAutoApprove) {
        setPendingApprovalModeForKey(pendingKey, "manual");
      }
      if (Array.isArray(created.optional_mcp_servers_enabled)) {
        const persisted = created.optional_mcp_servers_enabled.filter(
          (n): n is string => typeof n === "string",
        );
        setMcpServers((curr) => reconcileMcpSelection(curr, persisted));
      }
      shareCreatedSummariesRef.current.set(summary.id, {
        summary,
        seq: conversationsRefreshSeqRef.current,
        deleteAllSeq: deleteAllUnpinnedSeqRef.current,
      });
      setShareCreatedConvId(summary.id);
      setConversations((curr) => [
        summary,
        ...curr.filter((c) => c.id !== summary.id),
      ]);
      promoteComposerKey(originConvKey, summary.id);
      setPendingLockdown(false);
      activeConversationIdRef.current = summary.id;
      setActiveConversationId(summary.id);
      openShareDialog(summary);
    } catch {
      if (mountedRef.current) {
        showRailError(
          tr("Couldn't reach the server to open sharing for this chat."),
        );
      }
    } finally {
      if (mountedRef.current) {
        setCreatingShareOrigin((curr) =>
          curr &&
          curr.activeId === originActiveId &&
          curr.draftKey === originDraftKey
            ? null
            : curr,
        );
      }
    }
  };

  // buildShareUrl turns a share token into the absolute, copy-paste link a
  // recipient opens. window.origin is the deployment origin the user is on (#226).
  const buildShareUrl = (token: string) =>
    typeof window !== "undefined"
      ? `${window.location.origin}/shared/${token}`
      : `/shared/${token}`;

  // patchShareToken updates a conversation's share_token in BOTH the active and
  // archived lists so the 🔗 badge + Share/Unshare menu reflect reality whichever
  // section the row lives in.
  const patchShareToken = (id: string, token: string) => {
    const patch = (c: ConversationSummary) =>
      c.id === id ? { ...c, share_token: token } : c;
    setConversations((current) => current.map(patch));
    setArchivedConversations((current) => current.map(patch));
  };

  // shareConversation issues a public read-only link and copies it to the
  // clipboard (#226). Optimistic; reverts via refetch on backend failure.
  // Returns true only when the link was both created AND copied, so the sidebar
  // shows "Copied!" honestly (a blocked clipboard returns false → no flash, but
  // the 🔗 badge still appears as the share succeeded).
  const shareConversation = async (
    conversation: ConversationSummary,
  ): Promise<boolean> => {
    const shareUrl = conversationApiUrl(conversation.id, "/share");
    if (!shareUrl) {
      setShareError(tr("Couldn't create a link — this chat has an invalid id."));
      return false;
    }
    setShareBusy(true);
    setShareError(null);
    let response: Response;
    try {
      response = await fetch(shareUrl, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({}),
      });
    } catch {
      // A thrown fetch (offline, DNS, proxy reset) used to escape as an
      // unhandled rejection and leave the button silent: the user clicked
      // "Create link", nothing changed, and nothing said why.
      setShareError(tr("Couldn't reach the server — no link was created."));
      setShareBusy(false);
      return false;
    } finally {
      setShareBusy(false);
    }
    if (!response.ok) {
      setShareError(tr("Couldn't create the link (HTTP {0}).", [response.status]));
      await refreshConversations();
      return false;
    }
    const data = (await response.json()) as { token?: string };
    const token = data.token ?? "";
    patchShareToken(conversation.id, token);
    if (!token) return false;
    // The dialog is already open (this runs from its "Create link" button) and
    // re-renders with the URL from `conversations`. Pre-copying is a
    // convenience; the explicit Copy button is the honest path when the
    // clipboard write is blocked.
    setShareLinkCopied(false);
    // Clipboard may be blocked (no user gesture / insecure context); the link
    // is still reachable via the Copy-link action once the badge appears.
    return copyText(buildShareUrl(token));
  };

  // unshareConversation revokes the public link (#226).
  //
  // The catch is not optional here. The optimistic clear runs FIRST, so a
  // thrown fetch that skipped the reconcile left the UI saying the link was
  // revoked — badge gone, dialog back to "Create link" — while /shared/<token>
  // kept resolving for anyone holding the URL. Saying a link is dead when it
  // is live is the one failure this control must not have.
  const unshareConversation = async (conversation: ConversationSummary) => {
    const shareUrl = conversationApiUrl(conversation.id, "/share");
    if (!shareUrl) {
      setShareError(tr("Couldn't stop sharing — this chat has an invalid id."));
      return;
    }
    patchShareToken(conversation.id, "");
    setShareBusy(true);
    setShareError(null);
    try {
      const response = await fetch(shareUrl, { method: "DELETE" });
      if (!response.ok) {
        setShareError(
          tr("Couldn't stop sharing the link (HTTP {0}) — it is still live.", [response.status]),
        );
        await refreshConversations();
      }
    } catch {
      setShareError(tr("Couldn't reach the server — the link is still live."));
      await refreshConversations();
    } finally {
      setShareBusy(false);
    }
  };

  // setTeamShared flips the OTHER scope (ADR-0013's per-conversation opt-in,
  // surfaced by ADR-0057). Optimistic like the link path; a failed write
  // re-reads the truth rather than leaving the control lying. Resolves the
  // server's result — the shared-file count every share toast quotes — or
  // null on failure (shareError then carries the reason). `checklist` (the
  // dialog's) decides exactly the files it listed; omitted, the owner's
  // earlier file choices stand.
  const setTeamShared = async (
    conversation: ConversationSummary,
    visible: boolean,
    checklist?: OutputChecklist,
  ): Promise<ShareWithTeamResult | null> => {
    if (!conversationApiUrl(conversation.id, "/share-with-team")) {
      setShareError(tr("Couldn't change team sharing — this chat has an invalid id."));
      return null;
    }
    setShareBusy(true);
    setShareError(null);
    const patch = (c: ConversationSummary) =>
      c.id === conversation.id ? { ...c, team_visible: visible } : c;
    setConversations((current) => current.map(patch));
    setArchivedConversations((current) => current.map(patch));
    try {
      const stored = await shareChatWithTeam(
        conversation.id,
        visible,
        checklist,
      );
      // Trust the STORED state, not what we asked for.
      if (stored.team_visible !== visible) await refreshConversations();
      return stored;
    } catch (err) {
      // The server's 409 names a precondition the user can act on — no
      // team, or a chat with no team-shared project to appear in
      // (ADR-0057) — and shareChatWithTeam surfaces its body as the message.
      const reason = isBareRequestFailure(err) ? "" : errorMessage(err, "").trim();
      setShareError(
        reason
          ? reason
          : tr(visible ? "Couldn't share the chat with your team." : "Couldn't stop sharing the chat with your team."),
      );
      await refreshConversations();
      return null;
    } finally {
      setShareBusy(false);
    }
  };

  // moveAndShareWithTeam is the share dialog's A1 "Move and share": file the
  // chat into a project shared with the caller's team, then share it there.
  // Never a silent half: a failed move stops before the share, and the rail
  // toast already says why.
  const moveAndShareWithTeam = async (
    conversation: ConversationSummary,
    projectID: string,
  ): Promise<ShareWithTeamResult | null> => {
    const moved = await applyMoveToProject(conversation.id, projectID);
    if (!moved) return null;
    const shared = await setTeamShared(
      { ...conversation, project_id: projectID },
      true,
    );
    if (shared) return shared;
    // One button promised both halves. A share refused after the move landed
    // (the chat was archived, the owner's team changed, the project stopped
    // being shared) would otherwise leave the chat silently refiled and still
    // private, so put it back where it was and say so.
    // Conditional on the chat still being in projectID: if it was moved again
    // meanwhile (another tab), that newer choice stands.
    const restored = await applyMoveToProject(
      conversation.id,
      conversation.project_id ?? "",
      projectID,
    );
    setShareError((reason) =>
      [
        reason ?? tr("Couldn't share the chat."),
        restored === "moved-elsewhere"
          ? tr("It was moved again meanwhile, so it was left where it is now.")
          : restored
            ? tr("It was moved back where it was.")
            : tr("It stayed in the new project, still Only you."),
      ].join(" "),
    );
    return null;
  };

  // B17 (#40): in the owner's team-shared chat, each output chip carries a
  // "Shared" / "Not shared" marker that opens Sources. The per-file states
  // come from GET /conversations/{id}/outputs (useOutputShareStates), re-read
  // when the chat gains a message, when its turn settles (a reply may present
  // a new output, and the message count moves at send time — before the
  // reply exists), whenever the share dialog closes (its checklist may have
  // changed them), and whenever the project home closes (the markers' own
  // "open Sources" goes there, and its per-file toggles change them). Private
  // chats get no context at all, so their transcript renders exactly as
  // before.
  const activeTeamShared = Boolean(activeConversation?.team_visible);
  const activeSharedProjectId = activeConversation?.project_id ?? "";
  const shareDialogOpen = shareDialog !== null;
  const projectHomeOpen = projectHome !== null;
  // The chat on screen is looked at, so it is never "Ready" (docs/READY-REPLIES.md): not
  // under a project, a teammate's chat or a team link's notice, which cover the transcript,
  // nor while a team link is still being looked up.
  // On a phone, dashboard view shows either the board or the transcript.
  const onePane = useOnePaneScreen();
  const boardCoversChat = dashboardActive && dashboardPane === "board" && onePane;
  useSeeOpenReply(fullPageOverlay || teamLinkPending || boardCoversChat ? null : activeConversationId);
  const outputShares = useOutputShareStates({
    conversationId: activeConversationId,
    enabled: activeTeamShared,
    paused: shareDialogOpen || projectHomeOpen,
    turnActive: isStreaming,
    messageCount: messages.length,
  });
  const outputShareMarkers = useMemo(
    () =>
      activeTeamShared &&
      activeConversationId &&
      outputShares?.id === activeConversationId
        ? {
            conversationId: activeConversationId,
            shared: outputShares.shared,
            team: activeChatTeamAudience || tr("your team"),
            onOpenSources: () => {
              if (!activeSharedProjectId) return;
              setTeamChatView(null);
              setProjectHome({
                id: activeSharedProjectId,
                sourcesFocus: activeConversationId,
              });
            },
          }
        : null,
    [
      activeTeamShared,
      activeConversationId,
      outputShares,
      activeChatTeamAudience,
      activeSharedProjectId,
      setTeamChatView,
      setProjectHome,
    ],
  );

  // Open chats this tab archived whose re-read has not put the archive's
  // paused schedules and notice on screen yet, each with how many of its
  // reads have failed. A re-read is dropped while a stream is attached to the
  // chat (it was attached already, or one attached while the read was in
  // flight), and a normal turn end keeps the streamed copy, so the mark stays
  // until a re-read applies (onApplied); the effect beside loadConversationRef
  // reads again once the turn has settled. The server commits a turn's
  // history before its terminal event, so the reply is not lost.
  const pendingArchiveRereadsRef = useRef<Map<string, number>>(new Map());
  // Bumped to make that effect look again: when a chat is archived, and when
  // a failed re-read's retry falls due.
  const [archiveRereadTick, setArchiveRereadTick] = useState(0);
  // toggleArchive moves a conversation between the active and archived lists
  // (#282). Optimistic: the row hops sections immediately; on a backend error
  // or a dropped connection both lists snap back to the pre-hop snapshot and
  // the rail toast says why (a network error used to escape as an unhandled
  // rejection, leaving the row in the wrong section for good). Archiving also
  // clears the pin (the backend enforces this), so the optimistic copy drops
  // it too.
  const toggleArchive = async (
    conversation: ConversationSummary,
    archived: boolean,
  ) => {
    const archiveUrl = conversationApiUrl(conversation.id, "/archive");
    if (!archiveUrl) {
      showRailError(tr("Couldn't update the chat — it has an invalid id."));
      return;
    }
    const prev = conversations;
    const prevArchived = archivedConversations;
    if (archived) {
      setConversations((current) =>
        current.filter((c) => c.id !== conversation.id),
      );
      setArchivedConversations((current) =>
        [
          {
            ...conversation,
            pinned: false,
            // Archiving unshares server-side (#28); unarchiving brings the
            // chat back as Only you (#29), so the row stays unbadged.
            team_visible: false,
            archived_at: Math.floor(Date.now() / 1000),
          },
          ...current,
        ].sort((a, b) => b.updated_at - a.updated_at),
      );
    } else {
      setArchivedConversations((current) =>
        current.filter((c) => c.id !== conversation.id),
      );
      setConversations((current) =>
        [
          { ...conversation, team_visible: false, archived_at: null },
          ...current,
        ].sort((a, b) => {
          if (a.pinned !== b.pinned) return a.pinned ? -1 : 1;
          return b.updated_at - a.updated_at;
        }),
      );
    }
    const verb = archived ? "archive" : "unarchive";
    try {
      const response = await fetch(archiveUrl, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ archived }),
      });
      if (!response.ok) {
        console.error(`${verb} failed:`, response.status);
        showRailError(tr(archived ? "Couldn't archive the chat (HTTP {0})." : "Couldn't unarchive the chat (HTTP {0}).", [response.status]));
        setConversations(prev);
        setArchivedConversations(prevArchived);
        return;
      }
      // Archiving also paused the chat's patrols and timers and wrote a
      // notice saying so (store.SetArchived). The 204 carries neither, and
      // the server's patrol.updated reaches only a tab following a turn in
      // flight, so re-read the chat from the source of truth while it is
      // still the open one; otherwise the Patrol bar shows them armed until
      // the next slot or a reload. Background: no spinner, no scroll jump.
      // A chat following a turn gets the paused bar from that event, but
      // loadConversation leaves an attached chat alone, so its notice waits
      // for the turn to settle (pendingArchiveRereadsRef).
      if (archived && activeConversationIdRef.current === conversation.id) {
        pendingArchiveRereadsRef.current.set(conversation.id, 0);
        setArchiveRereadTick((n) => n + 1);
      }
    } catch (err) {
      console.error(`${verb} error:`, err);
      showRailError(tr(archived ? "Couldn't archive the chat — network error." : "Couldn't unarchive the chat — network error."));
      setConversations(prev);
      setArchivedConversations(prevArchived);
    }
  };

  // The live summary of a chat that is shared with the team right now, or
  // undefined — what decides whether a delete/archive needs the B33/B34
  // confirm.
  const sharedChatById = (id: string): ConversationSummary | undefined => {
    const c =
      conversations.find((x) => x.id === id) ??
      archivedConversations.find((x) => x.id === id);
    return c?.team_visible ? c : undefined;
  };

  // What deleting a chat stops (chatDeleteSchedules.ts): its patrols and
  // timers, as this page last read them, else the listing's has_schedule.
  const scheduleCountFor = (id: string): ChatScheduleCount => {
    const c =
      conversations.find((x) => x.id === id) ??
      archivedConversations.find((x) => x.id === id);
    const shared = Boolean(c?.multiplayer || (c?.multiplayer_participants?.length ?? 0) > 0);
    return chatScheduleCount(schedulesByConv.get(id), c?.has_schedule, shared);
  };
  const pendingDeleteScheduleNote = pendingDeleteConversation
    ? deleteStopsSchedulesText(scheduleCountFor(pendingDeleteConversation.id))
    : "";
  // What deleting a chat stops of a reply still being written in it
  // (chatDeleteReplies.ts). Each delete confirmation asks the server which of
  // the caller's chats are replying when it opens (runningReplies.ts), so it
  // also names a reply this page is not following: one started on another
  // device, or by a Multiplayer participant. The server's answer wins; when it
  // gives none, the chats this page follows a turn in (the rows' pulsing dot)
  // stand in. Until the answer lands (at most RUNNING_REPLIES_DEADLINE_MS) the
  // delete waits.
  const pendingDeleteReplies = useRunningReplies(Boolean(pendingDeleteConversation));
  const pendingDeleteReplyNote = pendingDeleteConversation
    ? deleteStopsReplyText(isReplying(pendingDeleteConversation.id, pendingDeleteReplies.running, streamingConvs))
    : "";
  // "Delete temporary chats": the replies still being written in the chats
  // it deletes (deleteAllUnpinnedScope.ts, the predicate its count uses).
  const deleteTemporaryReplies = useRunningReplies(confirmBulkDelete);
  const deleteTemporaryReplyNote = (() => {
    if (!confirmBulkDelete) return "";
    const doomed = conversations.filter((c) => deletedByDeleteAllUnpinned(c, scheduleKindByConv));
    return bulkDeleteStopsRepliesText(
      doomed.length,
      doomed.filter((c) => isReplying(c.id, deleteTemporaryReplies.running, streamingConvs)).length,
    );
  })();
  // "Delete selected": the same, over the selection.
  const bulkDeleteReplies = useRunningReplies(bulkDeleteConfirm);
  const bulkDeleteReplyNote = bulkDeleteConfirm
    ? bulkDeleteStopsRepliesText(
        selectedIds.size,
        [...selectedIds].filter((id) => isReplying(id, bulkDeleteReplies.running, streamingConvs)).length,
      )
    : "";
  // Archiving a Multiplayer chat ends its participants' access, which stops
  // a reply one of them started (enforceMultiplayerRevocation); the owner's
  // own reply keeps running. The archive confirmation asks whose reply is
  // running and names that participant.
  const archiveReplies = useRunningReplies(Boolean(pendingSharedArchive));
  const archiveReplyNote = pendingSharedArchive
    ? participantReplyStopsText(
        participantReplying(
          archiveReplies.running,
          pendingSharedArchive.id,
          pendingSharedArchive.user_email || userEmail,
        ),
      )
    : "";

  // bulkSharedLoss is the team-shared part of the multi-select: deleting
  // those ends each team's access just as a single delete does (B33), so the
  // bulk confirm names it. Grouped by audience (audienceForChat): a selection
  // can span projects shared with different teams, and the confirm must name
  // every team that loses access, not just the first chat's. Largest group
  // first, so the copy leads with the team most affected.
  const bulkSharedLoss = (): BulkSharedLoss[] | undefined => {
    const byTeam = new Map<string, BulkSharedLoss>();
    for (const id of selectedIds) {
      const c = sharedChatById(id);
      if (!c) continue;
      const team = audienceForChat(c);
      const key = team ?? "";
      const group = byTeam.get(key) ?? { conversationIds: [], team };
      group.conversationIds.push(c.id);
      byTeam.set(key, group);
    }
    if (byTeam.size === 0) return undefined;
    return [...byTeam.values()].sort(
      (a, b) => b.conversationIds.length - a.conversationIds.length,
    );
  };

  // requestArchive is what the rail and the `a` shortcut call. Archiving a
  // SHARED chat ends its teammates' access, so it asks first (B34) with the
  // shared-file count. A Multiplayer chat asks too, even one not shared with
  // a team (its owner has none): archiving turns Multiplayer off, its
  // participants lose access, and a reply one of them started stops. A
  // private chat archives straight away, as before, and unarchiving never
  // asks (it comes back as Only you).
  const requestArchive = async (
    conversation: ConversationSummary,
    archived: boolean,
  ) => {
    if (archived && (conversation.team_visible || conversation.multiplayer)) {
      setPendingSharedArchive(conversation);
      return;
    }
    await toggleArchive(conversation, archived);
  };

  const renameConversation = async (
    conversationId: string,
    nextTitle: string,
  ): Promise<boolean> => {
    const trimmed = nextTitle.trim();
    if (!trimmed) return false;
    const before = conversations.find((c) => c.id === conversationId);
    if (!before) return false;
    if (before.title === trimmed) return true;
    const renameUrl = conversationApiUrl(conversationId, "/rename");
    if (!renameUrl) return false;
    // Optimistic; rollback puts the old title back on that one row rather
    // than restoring a whole-list snapshot, so a conversation that landed in
    // the rail while the request was out is not lost with it.
    const setTitle = (title: string) =>
      setConversations((current) =>
        current.map((c) => (c.id === conversationId ? { ...c, title } : c)),
      );
    setTitle(trimmed);
    try {
      const response = await fetch(renameUrl, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ title: trimmed }),
      });
      if (!response.ok) {
        console.error("rename conversation failed:", response.status);
        showRailError(tr("Couldn't rename the chat (HTTP {0}).", [response.status]));
        setTitle(before.title);
        return false;
      }
      // A rename is activity on the server (updated_at is bumped), which
      // restarts a temporary chat's window; keep the row's timestamp, and so
      // its countdown, in step without waiting for the next list read.
      const renamedAt = Math.floor(Date.now() / 1000);
      setConversations((current) =>
        current.map((c) =>
          c.id === conversationId ? { ...c, updated_at: Math.max(c.updated_at, renamedAt) } : c,
        ),
      );
      return true;
    } catch (err) {
      // A thrown fetch used to escape here as an unhandled rejection, and the
      // header's await never reached its setIsSavingTitle(false).
      console.error("rename conversation error:", err);
      showRailError(tr("Couldn't rename the chat — network error."));
      setTitle(before.title);
      return false;
    }
  };

  // The kebab item opens the format chooser; runDownload does the fetch once
  // the user has picked one. Keeping the transfer here (rather than in the
  // dialog) means every entry point shares one download path.
  const downloadConversation = async (conversation: ConversationSummary) => {
    setDownloadTarget(conversation);
  };

  const runDownload = async (
    conversation: ConversationSummary,
    { format, includeWork }: DownloadOptions,
  ) => {
    const exportUrl = conversationApiUrl(conversation.id, "/export");
    if (!exportUrl) throw new Error(tr("This chat has an invalid id."));
    const query = new URLSearchParams({ format });
    if (format !== "json") {
      query.set("include", includeWork ? "full" : "conversation");
    }
    const response = await fetch(`${exportUrl}?${query.toString()}`, {
      method: "GET",
    });
    if (!response.ok) {
      const detail = await response.text();
      console.error("export failed", response.status, detail);
      throw new Error(
        detail.trim() || tr("Could not download this chat ({0})", [response.status]),
      );
    }
    // Prefer the filename chosen by the server (Content-Disposition, either
    // the plain or the RFC 5987 filename*= form), fall back to a client-side
    // slug if that header is stripped by a proxy somewhere.
    const extension = format === "markdown" ? "md" : format;
    const filename =
      filenameFrom(response.headers.get("Content-Disposition")) ??
      `${conversation.id}.${extension}`;
    saveBlob(await response.blob(), filename);
  };

  // promoteConversation asks the server to synthesize a recurring-task proposal
  // from this conversation and stage it as a schedule_task approval (#455). On
  // success it opens the conversation and re-hydrates, so the pre-filled
  // ScheduleTaskCard appears for the user to review and approve (or cancel) —
  // the task is created only on approve, via the existing #239 path.
  const promoteConversation = async (conversation: ConversationSummary) => {
    const promoteUrl = conversationApiUrl(conversation.id, "/promote-to-task");
    if (!promoteUrl) return;
    try {
      const response = await fetch(promoteUrl, {
        method: "POST",
      });
      if (!response.ok) {
        console.error(
          "promote-to-task failed",
          response.status,
          await response.text(),
        );
        return;
      }
      await loadConversation(conversation.id);
    } catch (err) {
      console.error("promote-to-task failed", err);
    }
  };

  const startThinkingCrossfade = (assistantId: number) => {
    setCrossfadingMessageIds((current) =>
      current.includes(assistantId) ? current : [...current, assistantId],
    );
    const timeoutId = window.setTimeout(() => {
      setCrossfadingMessageIds((current) =>
        current.filter((id) => id !== assistantId),
      );
      fadeTimeoutsRef.current = fadeTimeoutsRef.current.filter(
        (v) => v !== timeoutId,
      );
    }, 220);
    fadeTimeoutsRef.current.push(timeoutId);
  };

  const clearConversation = (opts?: { lockdown?: boolean }) => {
    // Starting a new chat likewise dismisses an open project home — and the
    // team-chat viewer, which is the other full-page overlay.
    setProjectHome(null);
    setTeamChatView(null);
    // The slot the user is staring at. Only tear it down when it's
    // idle — if a turn is in flight (including the brief window before
    // a per-submission pending key is promoted to a real conv id),
    // leave the slot intact so the stream finishes in the background.
    // The sidebar dot keeps marking the conv as working; the user can
    // navigate back later to see the result.
    const key = activeConversationIdRef.current;
    if (key !== null && !streamingConvsRef.current.has(key)) {
      abortControllersRef.current.get(key)?.abort();
      abortControllersRef.current.delete(key);
      markConvIdle(key);
      clearConvSlot(key);
    }
    // Composer state lives on the PENDING singleton for the empty
    // new-chat view; resetting it gives the user a clean slate for
    // the chat they're about to compose.
    setPromptForKey(PENDING_CONV_KEY, "");
    setPendingAttachmentsForKey(PENDING_CONV_KEY, []);
    setAttachmentErrorForKey(PENDING_CONV_KEY, null);
    fadeTimeoutsRef.current.forEach((t) => window.clearTimeout(t));
    fadeTimeoutsRef.current = [];
    setCrossfadingMessageIds([]);
    activeConversationIdRef.current = null;
    setActiveConversationId(null);
    setActivePillId(null);
    setSidebarOpen(false);
    // New chat = fresh opt-in state. Re-seed each toggle synchronously from
    // the last preview's server-computed state (the user's saved
    // Settings → Connections choices resolved against operator defaults) —
    // the previous conversation's selection is deliberately NOT inherited.
    // Then refresh the preview in the background so prefs changed since
    // startup are picked up.
    setMcpServers((prev) =>
      prev.map((s) => withSelectedAccounts({ ...s, enabled: seedServerEnabled(s) }, [""])),
    );
    void loadMcpServerCatalogPreviewRef.current();
    // Lockdown is set per-conversation. New regular chat clears it;
    // new lockdown chat sets it. In LockdownOnly server mode every
    // chat is implicitly lockdown — clicking the regular "Clear"
    // button or the (hidden) plain + still produces a lockdown chat.
    // The backend force-flags it server-side either way, but mirroring
    // it here keeps the UI honest (badge stays on, model picker stays
    // filtered).
    const explicit = opts?.lockdown === true;
    const lockdown =
      serverConfig.lockdownAvailable && (explicit || serverConfig.lockdownOnly);
    setPendingLockdown(lockdown);
    // The empty chat is the composer's own: a chat still opening (and not
    // opened over this one, since the draft generation moves) pauses nothing,
    // and its "Loading conversation..." goes too. Only while a navigation is
    // in flight (its generation not yet settled): before the first one, the
    // spinner is the cold boot's, which still has the lists to read.
    setOpeningChat(false);
    if (loadConversationGenRef.current !== loadConversationSettledGenRef.current) {
      setIsLoadingHistory(false);
    }
    newChatDraftGenRef.current += 1;
    const nextDraft = `__draft_${newChatDraftGenRef.current}__`;
    draftKeyRef.current = nextDraft;
    setDraftKey(nextDraft);
    setPendingApprovalModeForKey(nextDraft, "manual");
    // Lockdown chats are pinned to the allow-list. Default both modes
    // to the live default tier — for lockdown that's also the first
    // allowed slug, and for normal chat it's the workspace default.
    setSelectedModel(currentDefaultModel());
    modelTouchedRef.current = false;
    setPersonaPickerOpen(false);
    if (defaultPersona) {
      setSelectedPersona(defaultPersona);
    }
    promptRef.current?.focus();
  };

  // ── shortcut catalog ─────────────────────────────────────────────────
  //
  // One declarative list, registered through the shared useKeyboardShortcuts
  // hook (#306). Each global action here has an equivalent mouse affordance
  // elsewhere in the shell (the sidebar "New chat" button, the search button,
  // the composer) — no keyboard-only paths. The "?" overlay below is generated
  // from `shortcutHelpGroups`, keeping the documented keys in step with the
  // wired ones.
  //
  // Platform: shortcuts marked `mod: true` fire on ⌘ (macOS) / Ctrl (elsewhere).
  // Typing safety: bare-letter shortcuts (`?`) are suppressed while a text field
  // is focused so they don't eat keystrokes; ⌘/Ctrl combos opt in via
  // allowInInput so they still work from inside the composer. The composer's own
  // Enter / Shift+Enter handling lives on its textarea and is untouched.
  const closeOverlays = useCallback(() => {
    // Escape collapses whatever transient surface is open. The search and
    // shortcut overlays also carry their own focus-independent Escape listeners
    // (they're mounted-while-open), so this is the catch-all for the phone
    // drawer (its binding below says when).
    setShortcutsOpen(false);
    setSidebarOpen(false);
  }, [setShortcutsOpen, setSidebarOpen]);

  // ── list-navigation shortcut handlers (#306) ─────────────────────────────
  // The `focusedConv` cursor and the actions on it read `visibleOrder`, the
  // shared top-to-bottom order the sidebar renders — so what j/k walks always
  // matches what the user sees.
  const focusedConv = useMemo(
    () => conversations.find((c) => c.id === focusedConversationId) ?? null,
    [conversations, focusedConversationId],
  );

  // moveFocus walks the cursor by `delta` rows through visibleOrder, clamping at
  // the ends. From no selection, Down (+1) lands on the first row and Up (-1) on
  // the last. Opens the drawer so the cursor is visible on mobile. The scroll-
  // into-view is handled by the effect below (keyed on the new id) rather than
  // here, so the setState updater stays pure and the row is scrolled *after* it
  // has mounted/opened.
  const moveFocus = useCallback(
    (delta: number) => {
      // The person's own rows, top to bottom, exactly as the sidebar draws
      // them now: its chips, sort, date groups, folded sections and open
      // projects all decide that, so the rows themselves are asked. Only
      // until the sidebar has drawn its lists (not mounted, or still showing
      // its loading row) does the computed order stand in: once drawn, a
      // sidebar with none of the person's rows (Pinned and Chats hidden or
      // folded) has nothing to walk, and the cursor must never land on a row
      // nobody can see.
      const listsDrawn = document.querySelector("[data-rail-body] [data-lists-drawn]") !== null;
      const drawn = Array.from(
        document.querySelectorAll<HTMLElement>("[data-rail-body] [data-own-row][data-conversation-id]"),
      )
        .map((row) => row.dataset.conversationId ?? "")
        .filter(Boolean);
      const order = listsDrawn ? drawn : visibleOrder.map((c) => c.id);
      if (order.length === 0) return;
      if (!sidebarOpen) keepFocusForDrawerShortcut();
      setSidebarOpen(true);
      const idx = focusedConversationId ? order.indexOf(focusedConversationId) : -1;
      const next =
        idx === -1
          ? delta > 0
            ? 0
            : order.length - 1
          : Math.min(order.length - 1, Math.max(0, idx + delta));
      setFocusedConversationId(order[next] ?? null);
    },
    [visibleOrder, focusedConversationId, sidebarOpen, setSidebarOpen],
  );

  // Keep the focused row in view as the cursor moves (the drawer/rail may be
  // scrolled away from it). DOM read only — an effect is the right home for it;
  // no-op if the row isn't mounted (e.g. the rail is collapsed on desktop).
  useEffect(() => {
    if (!focusedConversationId || typeof document === "undefined") return;
    // A chat listed under its project and in Chats has two rows: the marked one.
    const rows = `[data-conversation-id="${CSS.escape(focusedConversationId)}"]`;
    const row = document.querySelector(`${rows}[data-focused]`) ?? document.querySelector(rows);
    row?.scrollIntoView({ block: "nearest" });
  }, [focusedConversationId]);

  // copyLastResponse copies the active conversation's last assistant message to
  // the clipboard (the `y` shortcut). No-op when there's nothing to copy.
  const copyLastResponse = useCallback(() => {
    if (!lastAssistantMessageId) return;
    const msg = messages.find((m) => m.id === lastAssistantMessageId);
    const text = msg?.content?.trim();
    if (!text) return;
    const body =
      typeof document !== "undefined"
        ? document.querySelector(
            `[data-assistant-reply-id="${CSS.escape(String(lastAssistantMessageId))}"]`,
          )
        : null;
    void copyRichText(text, body ? serializeElementForClipboard(body) : null);
  }, [lastAssistantMessageId, messages]);

  // Multi-select keyboard support (#279): Delete / Backspace (when not typing
  // in an input) opens the bulk-delete confirm modal. The 3-second countdown is
  // enforced inside the modal. Skipped when a transient overlay (search /
  // shortcuts / pending single-delete) is open so the keystroke is handled by
  // that surface instead. Escape, which leaves select mode, is a shortcut
  // below, so it takes its turn among chat's other Escapes.
  useEffect(() => {
    if (!selectMode) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Delete" || e.key === "Backspace") {
        if (selectedIds.size === 0) return;
        const target = e.target as HTMLElement | null;
        const tag = target?.tagName;
        if (tag === "INPUT" || tag === "TEXTAREA" || target?.isContentEditable)
          return;
        if (shortcutsOpen || pendingDeleteConversation) return;
        e.preventDefault();
        setBulkDeleteConfirm(true);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [selectMode, selectedIds.size, shortcutsOpen, pendingDeleteConversation]);

  // The list-navigation + per-conversation/transcript shortcuts (#306) are
  // suppressed whenever a transient surface owns the keyboard — the same
  // convention the multi-select handler above follows — so a bare key never
  // acts on a hidden conversation from behind an open overlay or dialog.
  const listNavActive =
    !shortcutsOpen &&
    !pendingDeleteConversation &&
    !confirmBulkDelete &&
    !bulkDeleteConfirm &&
    !selectMode;

  // The conversation-list shortcuts (j/k, Enter, P/A/R/#) act on the rail,
  // which dashboard view hides: off while it is on, so nothing moves or
  // archives a row the user cannot see.
  const railNavActive = listNavActive && !dashboardActive;
  const shortcuts = useMemo<KeyboardShortcut[]>(
    () => [
      {
        key: "k",
        mod: true,
        allowInInput: true,
        // The #308 palette merged into the rail's unified search bar — ⌘K
        // focuses it (opening the <sm drawer first so it's visible).
        handler: () => {
          // In dashboard view the rail is hidden: leave the view first so
          // the search bar is on screen (and stays in reach) when focused.
          if (dashboardActive) toggleDashboardView();
          setSidebarOpen(true);
          requestAnimationFrame(() =>
            requestAnimationFrame(() => searchRef.current?.focus()),
          );
        },
      },
      // Bindings deliberately NOT taken, so core browser features keep working:
      // ⌘/Ctrl+F (find-in-page — the natural way to search the visible
      // transcript), ⌘/Ctrl+N (new window — reserved in Chrome, a page can't
      // even intercept it, so a binding there silently fails AND pops a
      // window), ⌘/Ctrl+J (downloads). The replacements below follow ChatGPT's
      // chords, the closest muscle memory for an AI-chat app.
      {
        // New conversation: ⌘/Ctrl+Shift+O (the ChatGPT "new chat" chord).
        // Shadows the browser's rarely-used bookmarks-library chord, which is
        // interceptable — unlike the reserved ⌘N this replaces.
        key: "o",
        mod: true,
        shift: true,
        allowInInput: true,
        handler: () => clearConversation(),
      },
      // ── Escape: one press closes one layer, the nearest
      // (docs/WEB-UI-RULES.md, "Keyboard and focus"). A menu, popover, panel
      // or dialog open on top, or an inline editor, has used the key already
      // when it gets here (the hook skips a default-prevented key), so these
      // run only when nothing above them did, in this order: select mode, the
      // drawer over a dashboard, Shift+Esc, a focused dashboard panel then
      // the view itself, and the phone drawer.
      {
        // Escape leaves select mode (#279), clearing the selection. Its bar
        // is in the sidebar, so it goes before the sidebar does.
        key: "Escape",
        shift: false,
        allowInInput: true,
        enabled: selectMode,
        handler: () => {
          setSelectMode(false);
          setSelectedIds(new Set());
        },
      },
      {
        // The drawer over a dashboard (the effect above "the sidebar slid in
        // over a dashboard") closes on Escape, Shift held or not, and leaves
        // the view on: it goes before dashboard view's own Escape, which would
        // leave the view, and before Shift+Esc, whose composer is behind it.
        key: "Escape",
        allowInInput: true,
        enabled: dashboardRailOpen,
        handler: () => setSidebarOpen(false),
      },
      {
        // Focus the composer from anywhere: Shift+Esc (the ChatGPT chord —
        // ⌘J collided with the browser's downloads shortcut). Declared before
        // the bare-Escape binding; first match wins, and bare Escape sets
        // shift:false so the two never both claim one keystroke.
        key: "Escape",
        shift: true,
        allowInInput: true,
        handler: () => promptRef.current?.focus(),
      },
      {
        // "?" opens the help overlay. Bare key, so it's suppressed while typing.
        key: "?",
        handler: () => setShortcutsOpen(true),
      },
      // ── conversation list navigation (#306) — bare keys, suppressed while
      // typing and while a transient surface owns the keyboard (listNavActive).
      // j/k walk the cursor; the rest act on the focused row.
      {
        key: "j",
        enabled: railNavActive,
        handler: () => moveFocus(1),
      },
      {
        key: "k",
        enabled: railNavActive,
        handler: () => moveFocus(-1),
      },
      {
        // Enter opens the focused conversation. Two guards keep it from hijacking
        // Enter elsewhere: it's only enabled while a cursor is live, and `when`
        // declines the match (so no preventDefault) if the focused element is an
        // interactive control that owns Enter itself.
        key: "Enter",
        enabled: railNavActive && focusedConv !== null,
        when: () => !isInteractiveTarget(document.activeElement),
        handler: () => {
          if (focusedConv) void loadConversation(focusedConv.id);
        },
      },
      {
        // p pins / unpins the focused conversation.
        key: "p",
        enabled: railNavActive && focusedConv !== null,
        handler: () => {
          if (focusedConv) void togglePin(focusedConv);
        },
      },
      {
        // a archives the focused conversation (it leaves the main list).
        key: "a",
        enabled: railNavActive && focusedConv !== null,
        handler: () => {
          if (focusedConv) void requestArchive(focusedConv, true);
        },
      },
      {
        // r renames the focused conversation via the sidebar's inline editor.
        key: "r",
        enabled: railNavActive && focusedConv !== null,
        handler: () => {
          if (focusedConv)
            setRenameSignal((s) => ({
              id: focusedConv.id,
              nonce: (s?.nonce ?? 0) + 1,
            }));
        },
      },
      {
        // "#" (Gmail-style) deletes the focused conversation through the
        // existing confirm dialog — no silent destructive path.
        key: "#",
        enabled: railNavActive && focusedConv !== null,
        handler: () => {
          if (focusedConv)
            setPendingDeleteConversation({
              id: focusedConv.id,
              title: focusedConv.title,
            });
        },
      },
      {
        // y copies the active conversation's last assistant response.
        key: "y",
        enabled: listNavActive && lastAssistantMessageId !== null,
        handler: () => copyLastResponse(),
      },
      {
        // e edits the active conversation's last user message (transcript owns
        // the edit state; we bump a signal paired with the target id). Skipped
        // mid-stream, matching the Edit button's own availability.
        key: "e",
        enabled: listNavActive && lastUserMessageId !== null && !isStreaming,
        handler: () => {
          if (lastUserMessageId !== null) {
            setEditLastUserSignal((s) => ({
              id: lastUserMessageId,
              nonce: (s?.nonce ?? 0) + 1,
            }));
          }
        },
      },
      {
        // d turns dashboard view on or off (docs/DASHBOARD-VIEW.md).
        key: "d",
        enabled: listNavActive && !fullPageOverlay,
        // Not while a dialog or menu owns the keyboard (share, compaction,
        // memories, help…): the view must not change behind it.
        when: () =>
          !document.querySelector(
            '[role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"], [aria-modal="true"]',
          ),
        handler: () => toggleDashboardView(),
      },
      {
        // In dashboard view, Esc closes a focused panel, then leaves the
        // view. Not while typing (the composer keeps its own Escape), and
        // never for an Escape a dialog or menu on top has used: that one
        // closes, and the view stays. That is the hook's default-prevented
        // rule, not a look for an open [role=dialog] here: by the time this
        // runs, the layer the Escape closed is already gone from the page.
        key: "Escape",
        shift: false,
        enabled: dashboardActive && listNavActive,
        // Typing in a focused panel's input does not trap Esc: it closes the
        // panel. Typing in the message box keeps Esc for the composer (the
        // guide says so); there it never leaves the view.
        allowInInput: true,
        when: (e) => {
          const t = e.target;
          const typing =
            t instanceof HTMLElement &&
            (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.tagName === "SELECT" || t.isContentEditable);
          if (!typing) return true;
          return (
            dashboardFocus !== "" &&
            !!(t as HTMLElement).closest('[data-testid="dashboard-focus-layer"]')
          );
        },
        handler: () => {
          if (dashboardFocus) setDashboardFocus("");
          else toggleDashboardView();
        },
      },
      {
        // The phone drawer. Only while it is open and is a drawer: a binding
        // that claimed every Escape (as this one did) left none for the
        // 640–900px overlay sidebar's own Escape (NavRail), which yields to an
        // Escape something else has used.
        key: "Escape",
        shift: false,
        allowInInput: true,
        enabled: sidebarOpen,
        when: () => sidebarIsPhoneDrawer(),
        handler: closeOverlays,
      },
    ],
    // clearConversation / loadConversation / togglePin / toggleArchive are fresh
    // closures each render but stable in behavior; the list-nav handlers read
    // live cursor + message state, so those ARE listed so the array rebuilds
    // when they change. The hook reads the list through a ref, so rebuilding is
    // cheap and never re-subscribes the listener.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [
      closeOverlays,
      selectMode,
      dashboardRailOpen,
      sidebarOpen,
      listNavActive,
      focusedConv,
      moveFocus,
      copyLastResponse,
      lastAssistantMessageId,
      lastUserMessageId,
      isStreaming,
      fullPageOverlay,
      dashboardActive,
      dashboardFocus,
      toggleDashboardView,
      railNavActive,
    ],
  );
  useKeyboardShortcuts(shortcuts);

  // ── the streaming turn/SSE loop ───────────────────────────────────────
  //
  // The loop itself — applyStreamEvent / pumpStreamResponse / reattachToConv
  // / streamTurn / submitPrompt / retry / regenerate / resend — lives in
  // useTurnStream (issue #401 step 3 / #435). This is a behavior-preserving
  // relocation: the bodies are unchanged and read everything through this one
  // `deps` object. useTurnStreamState (transport state) and
  // usePerConvComposerState (composer state) stay instantiated above because
  // their values are also read during render and by component-level effects;
  // their members flow into the loop as deps. The `satisfies TurnStreamDeps`
  // annotation makes tsc flag any missing or mistyped dep at THIS assembly
  // site, not just inside a moved body.
  const turnStreamDeps = {
    dashboardView: dashboardActive,
    dashboardBoard: board ? boardManifest(board.panels) : undefined,
    openItem: sidePanel.openItem,
    setConvMessages,
    getConvMessages,
    renameConvKey,
    patchAssistantMessage,
    startThinkingCrossfade,
    refreshConversations,
    loadConversation,
    loadMemories: memories.loadMemories,
    loadRankedModels,
    loadCatalogModels,
    nextPendingKey,
    setPromptForKey,
    restorePromptForKey,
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
    heldHistoryQuery: (convId: string) =>
      historyReadQuery(historyWindowsRef.current.get(convId), {
        startOver: false,
        heldWhole: true,
      }),
    pendingApprovalScrollRef,
    serverModelByConvRef,
    selectedModel,
    selectedPersona,
    mcpServers,
    pendingLockdown,
    userEmail,
    modelError,
    markConvStreaming,
    markConvIdle,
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
    onPatrolUpdated: (convId, schedules, autoApprove, nextApprovalMode) => {
      if (isStaleScheduleList(schedules, schedulesByConvRef.current.get(convId) ?? [])) {
        // A replayed turn: the server has the current list and mode.
        refreshSchedules(convId);
        return;
      }
      setSchedulesByConv((prev) => {
        const next = new Map(prev);
        next.set(convId, schedules);
        return next;
      });
      if (nextApprovalMode || typeof autoApprove === "boolean") {
        const resolved = resolveApprovalMode(nextApprovalMode, autoApprove);
        const aa = resolved !== "manual";
        setConversations((curr) =>
          curr.map((c) =>
            c.id === convId
              ? { ...c, auto_approve: aa, approval_mode: resolved }
              : c,
          ),
        );
        setArchivedConversations((curr) =>
          curr.map((c) =>
            c.id === convId
              ? { ...c, auto_approve: aa, approval_mode: resolved }
              : c,
          ),
        );
      }
    },
    onMcpServersUpdated: (convId, enabledOptional) => {
      if (convId === activeConversationIdRef.current) {
        const enabledSet = new Set(enabledOptional.map((n) => n.toLowerCase()));
        setMcpServers((curr) =>
          curr.map((s) =>
            s.always_on ? s : { ...s, enabled: enabledSet.has(s.name.toLowerCase()) },
          ),
        );
      }
    },
    onUIAutoSubmitUpdated: (convId, item) => {
      const receivedAtMs = Date.now();
      setUiAutoSubmitsByConv((prev) => {
        const next = new Map(prev);
        const byCall = new Map(next.get(convId) ?? []);
        const existing = byCall.get(item.call_id);
        const clientDeadline =
          existing &&
          typeof existing.client_deadline_ms === "number" &&
          existing.id === item.id &&
          existing.deadline_ms === item.deadline_ms
            ? existing.client_deadline_ms
            : typeof item.remaining_ms === "number"
              ? receivedAtMs + Math.max(0, item.remaining_ms)
              : item.deadline_ms;
        byCall.set(item.call_id, {
          ...item,
          client_deadline_ms: clientDeadline,
        });
        next.set(convId, byCall);
        return next;
      });
    },
    onHistoryPersisted: (convId, ids) => {
      const held = heldMarksRef.current.get(convId);
      if (held) heldMarksRef.current.set(convId, advanceHeldMark(held, ids));
      noteReplyShown(convId, Math.max(0, ...ids));
      caughtUpToRef.current.delete(convId);
    },
    onHistoryRemoved: (convId) => {
      // Which rows went, or whether any did, only the server knows. A guess
      // would hide a turn this tab had missed, so the next look reads.
      removalsRef.current.set(convId, (removalsRef.current.get(convId) ?? 0) + 1);
      heldMarksRef.current.delete(convId);
      caughtUpToRef.current.delete(convId);
    },
    onAutonomousAcceptanceRequired: (convKey) => {
      applyLocalAutonomousAccepted(false);
      requireAutonomousAccept(() => {
        if (!isPendingKey(convKey)) {
          changeApprovalMode("autonomous");
        }
      });
    },
  } satisfies TurnStreamDeps;
  const {
    reattachToConv,
    followOpenReply,
    isRecoveringConv,
    recoveryToken,
    nudgeRecovery,
    cancelRecovery,
    sweepStreamLiveness,
    submitPrompt,
    resumeHeldCardSend,
    regenerateLastAssistant,
    resendBlocked,
    resendUserMessage,
    retryLastUserMessage,
    queuedInputs,
    refreshQueue,
    removeQueuedInput,
    sendNowQueuedInput,
    budgetNotices,
    dismissBudgetNotice,
    followQueueDrain,
    liveTurns,
    finishTurn,
    followApprovalResume,
  } = useTurnStream(turnStreamDeps);
  const liveTurn = activeConversationId ? liveTurns.get(activeConversationId) : undefined;
  // Who may ask the running turn to finish, as the server decides it: the
  // chat's owner, or whoever sent the turn.
  const finishableConvId =
    activeConversationId &&
    !isPendingKey(activeConversationId) &&
    (isActiveConversationOwner || sentRunningTurn(messages, userEmail))
      ? activeConversationId
      : null;
  // Messages a budget holds in the open chat (docs/BUDGETS.md) go on by
  // themselves once it opens, days later perhaps, and nothing tells an idle
  // chat so: look now and then while the page shows any, and follow the turn
  // the first one starts.
  const heldQueueConvId =
    activeConversationId && (queuedInputs.get(activeConversationId) ?? []).some(budgetHolds)
      ? activeConversationId
      : null;
  const heldQueuePollRef = useRef<(convId: string) => void>(() => {});
  useLayoutEffect(() => {
    heldQueuePollRef.current = (convId) =>
      void refreshQueue(convId).then((items) => {
        if (items && !items.some(budgetHolds)) void followQueueDrain(convId, { unseen: true });
      });
  });
  useEffect(() => {
    if (!heldQueueConvId) return;
    return startVisibleInterval(() => heldQueuePollRef.current(heldQueueConvId), BUDGET_HOLD_POLL_MS);
  }, [heldQueueConvId]);
  useLayoutEffect(() => {
    reattachToConvRef.current = reattachToConv;
    followOpenReplyRef.current = followOpenReply;
    refreshQueueRef.current = refreshQueue;
    followApprovalResumeRef.current = followApprovalResume;
  });

  const activeAdminNote =
    activeConversationId && !isPendingKey(activeConversationId)
      ? (adminNoteByConv.get(activeConversationId) ?? null)
      : null;
  // "Got it" on the pinned note: tell the server which text was read, and
  // show the note as it then stands (an administrator may have replaced it).
  const acknowledgeAdminNote = useCallback(
    async (convId: string, version: number): Promise<boolean> => {
      const url = conversationApiUrl(convId, "/admin-note");
      if (!url) return false;
      try {
        const res = await fetch(url, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ version }),
        });
        if (!res.ok) return false;
        const body = (await res.json()) as { admin_note?: AdminNoteState | null };
        setAdminNoteByConv((prev) => {
          const next = new Map(prev);
          if (body.admin_note) next.set(convId, body.admin_note);
          else next.delete(convId);
          return next;
        });
        return true;
      } catch {
        return false;
      }
    },
    [],
  );

  // A chat that is open and idle loads nothing, so a note pinned, replaced or
  // removed meanwhile would not appear until the next turn or a reload. The
  // note is one small read: do it every minute while the tab is visible, and
  // when the tab comes back into view.
  const refreshAdminNote = useCallback(() => {
    const convId = activeConversationId;
    if (!convId || isPendingKey(convId)) return;
    const url = conversationApiUrl(convId, "/admin-note");
    if (!url) return;
    fetch(url, { cache: "no-store" })
      .then(async (res) => {
        if (!res.ok) return;
        const body = (await res.json()) as { admin_note?: AdminNoteState | null };
        setAdminNoteByConv((prev) => {
          const note = body.admin_note ?? null;
          const had = prev.get(convId);
          if (!note && !had) return prev;
          if (note && had && note.version === had.version && note.seen_at === had.seen_at) return prev;
          const next = new Map(prev);
          if (note) next.set(convId, note);
          else next.delete(convId);
          return next;
        });
      })
      .catch(() => {
        // Display data: a failed re-read leaves the banner as it was.
      });
  }, [activeConversationId]);
  useVisibleInterval(refreshAdminNote, ADMIN_NOTE_POLL_MS);

  const activeSchedules = useMemo(() => {
    const id = activeConversationId;
    if (!id || isPendingKey(id)) return [];
    return schedulesByConv.get(id) ?? [];
  }, [activeConversationId, schedulesByConv]);
  const activePatrolCount = useMemo(
    () => activeSchedules.filter((s) => s.status === "active").length,
    [activeSchedules],
  );
  // Armed or paused: what the Patrol bar, the clock's badge and the Patrols
  // dialog list.
  const livePatrols = useMemo(() => liveSchedules(activeSchedules), [activeSchedules]);

  // Approval cards still waiting in the open conversation. A waiting card
  // brings a hidden Patrol bar back and turns the clock amber, since a patrol
  // run may be stopped on it.
  const pendingApprovalCount = activePendingApprovalCount;

  // The Patrols & timers dialog, and this browser's per-conversation choice
  // to hide the Patrol bar (patrolBarPrefs). patrolBarHiddenOverride holds
  // the choices made on this page; the stored value covers the rest.
  const [patrolsOpen, setPatrolsOpen] = useState(false);
  // A patrol action's failure while the dialog is open: the rail toast sits
  // under the dialog's scrim, so the dialog shows it (as Share does).
  const [patrolError, setPatrolError] = useState<string | null>(null);
  // Read when the request settles, not when it started: a dialog closed
  // meanwhile is gone, so its failure belongs on the rail again.
  const patrolsOpenRef = useRef(false);
  useEffect(() => {
    patrolsOpenRef.current = patrolsOpen;
  }, [patrolsOpen]);
  const reportPatrolError = (message: string) => {
    if (patrolsOpenRef.current) setPatrolError(message);
    else showRailError(message);
  };
  const [patrolBarHiddenOverride, setPatrolBarHiddenOverride] = useState<
    Record<string, boolean>
  >({});
  const [patrolHideHintConv, setPatrolHideHintConv] = useState<string | null>(null);
  const patrolHideHintTimerRef = useRef<number | null>(null);
  const patrolBarHidden = useMemo(() => {
    const id = activeConversationId;
    if (!id || isPendingKey(id)) return false;
    return patrolBarHiddenOverride[id] ?? readPatrolBarHidden(id);
  }, [activeConversationId, patrolBarHiddenOverride]);
  const setPatrolBarHidden = useCallback((convId: string, hidden: boolean) => {
    writePatrolBarHidden(convId, hidden);
    setPatrolBarHiddenOverride((prev) => ({ ...prev, [convId]: hidden }));
  }, []);
  const clearPatrolHideHint = useCallback(() => {
    if (patrolHideHintTimerRef.current !== null) {
      window.clearTimeout(patrolHideHintTimerRef.current);
      patrolHideHintTimerRef.current = null;
    }
    setPatrolHideHintConv(null);
  }, []);
  useEffect(() => clearPatrolHideHint, [clearPatrolHideHint]);
  const hidePatrolBar = useCallback(() => {
    const id = activeConversationId;
    if (!id || isPendingKey(id)) return;
    setPatrolBarHidden(id, true);
    clearPatrolHideHint();
    setPatrolHideHintConv(id);
    patrolHideHintTimerRef.current = window.setTimeout(() => {
      patrolHideHintTimerRef.current = null;
      setPatrolHideHintConv(null);
    }, 6000);
  }, [activeConversationId, clearPatrolHideHint, setPatrolBarHidden]);
  const undoHidePatrolBar = useCallback(() => {
    const id = activeConversationId;
    clearPatrolHideHint();
    if (id && !isPendingKey(id)) setPatrolBarHidden(id, false);
  }, [activeConversationId, clearPatrolHideHint, setPatrolBarHidden]);
  // A patrol fleet paused brings a hidden bar back once, since that is where
  // Resume is; the person can hide it again. A bar on screen shows what went
  // wrong, so it is no longer news in the sidebar (docs/PATROL-ALERTS.md).
  const unseenPatrols = useMemo(
    () => livePatrols.filter((s) => s.alert_unseen).map((s) => s.id).join(","),
    [livePatrols],
  );
  const pausedUnseen = livePatrols.some((s) => s.alert_unseen && s.pause_reason);
  useEffect(() => {
    const id = activeConversationId;
    if (!id || !unseenPatrols) return;
    if (patrolBarHidden) {
      // Saves the choice as well as showing the bar, so it cannot be derived.
      // oxlint-disable-next-line react/set-state-in-effect
      if (pausedUnseen) setPatrolBarHidden(id, false);
      return;
    }
    if (document.visibilityState === "visible") markPatrolsSeen(unseenPatrols.split(","));
  }, [activeConversationId, unseenPatrols, pausedUnseen, patrolBarHidden, setPatrolBarHidden]);
  // "Review": bring the first waiting approval card into view. The
  // transcript is virtualised, so the card's message may not be mounted:
  // ChatTranscript scrolls its row in first, then centres the card.
  const [approvalJumpRequest, setApprovalJumpRequest] = useState<
    { messageId: number; approvalId: string; nonce: number } | null
  >(null);
  // Never reset, so a request in the next chat can't repeat a nonce the
  // (still mounted) transcript already handled.
  const approvalJumpNonceRef = useRef(0);
  // A request belongs to the chat it was made in: drop it as the render
  // switches chats (adjusted during render, not in an effect afterwards).
  const [approvalJumpConvId, setApprovalJumpConvId] = useState(activeConversationId);
  if (approvalJumpConvId !== activeConversationId) {
    setApprovalJumpConvId(activeConversationId);
    setApprovalJumpRequest(null);
  }
  // The side panel's "Go to card": the same jump, to the card it names.
  const goToApprovalCard = (approvalId: string) => {
    const held = messages.find((m) => m.approvals?.some((a) => a.id === approvalId));
    if (!held) return;
    approvalJumpNonceRef.current += 1;
    setApprovalJumpRequest({ messageId: held.id, approvalId, nonce: approvalJumpNonceRef.current });
  };
  const reviewPendingApproval = () => {
    setPatrolsOpen(false);
    for (const m of messages) {
      const pending = m.approvals?.find(awaitsDecision);
      if (pending) {
        approvalJumpNonceRef.current += 1;
        setApprovalJumpRequest({
          messageId: m.id,
          approvalId: pending.id,
          nonce: approvalJumpNonceRef.current,
        });
        return;
      }
    }
    jumpToLatest();
  };
  // The clock's label carries a countdown, so it re-reads the time on a
  // tick while the chat has a patrol (as the bar's countdown does).
  const [patrolNowSec, setPatrolNowSec] = useState(() => Math.floor(Date.now() / 1000));
  useEffect(() => {
    if (livePatrols.length === 0) return;
    // The first read is deferred to a microtask so no state is set
    // synchronously inside the effect; the interval keeps it fresh.
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) setPatrolNowSec(Math.floor(Date.now() / 1000));
    });
    const id = window.setInterval(() => setPatrolNowSec(Math.floor(Date.now() / 1000)), 30_000);
    return () => {
      cancelled = true;
      window.clearInterval(id);
    };
  }, [livePatrols.length]);
  // The clock's name (and tooltip) is always the dialog it opens, "Patrols &
  // timers", then what is in it: the one patrol or timer by name and when it
  // runs next, or how many there are, and whether an approval waits (QA
  // #2102: one patrol read "<title> · in 4h 52m · Click to manage", several
  // "Patrols and timers: 2 in this chat").
  const patrolChipLabel = useMemo(() => {
    if (livePatrols.length === 0) return undefined;
    const waiting = pendingApprovalCount > 0;
    if (livePatrols.length === 1) {
      const sc = livePatrols[0];
      const when = sc.status === "paused" ? tr("paused") : formatCountdown(sc.next_run_at, patrolNowSec);
      if (when) {
        return waiting
          ? tr("Patrols & timers: {0}, {1}, an approval is waiting", [sc.title, when])
          : tr("Patrols & timers: {0}, {1}", [sc.title, when]);
      }
      return waiting
        ? tr("Patrols & timers: {0}, an approval is waiting", [sc.title])
        : tr("Patrols & timers: {0}", [sc.title]);
    }
    return waiting
      ? tr("Patrols & timers: {0} in this chat, an approval is waiting", [livePatrols.length])
      : tr("Patrols & timers: {0} in this chat", [livePatrols.length]);
  }, [livePatrols, pendingApprovalCount, patrolNowSec]);
  const activeUIAutoSubmits = useMemo(
    () => uiAutoSubmitsByConv.get(currentConvKey),
    [currentConvKey, uiAutoSubmitsByConv],
  );
  const refreshUIAutoSubmits = useCallback(async (convId: string) => {
    // omit_history alone: the countdowns ride the conversation read, and this
    // refresh needs none of its transcript. (approval_index answers with the
    // approval lists only, so it must not be named here.)
    const url = conversationApiUrl(convId, "?omit_history=1");
    if (!url) return;
    try {
      const res = await fetch(url, { cache: "no-store" });
      if (!res.ok) return;
      const data = (await res.json().catch(() => null)) as {
        ui_autosubmits?: UIAutoSubmitState[] | null;
      } | null;
      if (!data || !Array.isArray(data.ui_autosubmits)) return;
      const rows = data.ui_autosubmits;
      const receivedAtMs = Date.now();
      setUiAutoSubmitsByConv((prev) => {
        const nextAuto = new Map(prev);
        const prevByCall = prev.get(convId);
        const byCall = new Map<string, UIAutoSubmitState>();
        for (const item of rows) {
          if (item && typeof item.call_id === "string") {
            const existing = prevByCall?.get(item.call_id);
            const keepClientDeadline =
              existing &&
              typeof existing.client_deadline_ms === "number" &&
              existing.id === item.id &&
              existing.deadline_ms === item.deadline_ms
                ? existing.client_deadline_ms
                : typeof item.remaining_ms === "number"
                  ? receivedAtMs + Math.max(0, item.remaining_ms)
                  : item.deadline_ms;
            byCall.set(item.call_id, {
              ...item,
              client_deadline_ms: keepClientDeadline,
            });
          }
        }
        nextAuto.set(convId, byCall);
        return nextAuto;
      });
    } catch {
      // Ignore transient network errors; followApprovalResume retries reconciliation.
    }
  }, []);
  // Plain functions, not useCallback: refreshQueue and followApprovalResume
  // are new each render (useTurnStream does not memoize them), so a memo
  // keyed on them never held.
  const handleAutoSubmitDue = (_cardId: string) => {
    const convId = realConvId(currentConvKey);
    if (!convId) return;
    void refreshUIAutoSubmits(convId);
    void refreshQueue(convId);
    void followApprovalResume(convId, approvalResumeFollowSettledMs);
  };
  // Ensure virtualized off-screen cards still follow the server-enqueued turn
  // when their 10-second server countdown expires.
  useEffect(() => {
    const convId = realConvId(currentConvKey);
    if (!convId || !activeUIAutoSubmits || activeUIAutoSubmits.size === 0) return;
    const timers: number[] = [];
    const now = Date.now();
    for (const item of activeUIAutoSubmits.values()) {
      if (item.status !== "pending") continue;
      const targetMs =
        typeof item.client_deadline_ms === "number"
          ? item.client_deadline_ms
          : item.deadline_ms;
      const waitMs = Math.max(0, targetMs - now);
      timers.push(
        window.setTimeout(() => {
          void refreshUIAutoSubmits(convId);
          void refreshQueue(convId);
          void followApprovalResume(convId, approvalResumeFollowSettledMs);
        }, waitMs + 250),
      );
      timers.push(
        window.setTimeout(() => {
          void refreshUIAutoSubmits(convId);
          void refreshQueue(convId);
          void followApprovalResume(convId, approvalResumeFollowSettledMs);
        }, waitMs + 1250),
      );
    }
    return () => {
      for (const tid of timers) window.clearTimeout(tid);
    };
  }, [
    activeUIAutoSubmits,
    currentConvKey,
    followApprovalResume,
    refreshQueue,
    refreshUIAutoSubmits,
  ]);
  const handlePauseAutoSubmit = async (cardId: string): Promise<AutoSubmitPauseResult> => {
    const convId = realConvId(currentConvKey);
    const targetKey = convId ?? currentConvKey;
    let previousRow: UIAutoSubmitState | undefined;
    setUiAutoSubmitsByConv((prev) => {
      const cur = prev.get(targetKey);
      const existing = cur?.get(cardId);
      previousRow = existing;
      if (!cur || !existing || existing.status !== "pending") return prev;
      const pausedItem: UIAutoSubmitState = { ...existing, status: "paused" };
      const nextByCall = new Map(cur);
      nextByCall.set(cardId, pausedItem);
      const next = new Map(prev);
      next.set(targetKey, nextByCall);
      return next;
    });
    if (!convId) return "paused";
    try {
      const res = await fetch(
        `/api/chat/conversations/${encodeURIComponent(convId)}/autosubmit/pause`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ call_id: cardId }),
        },
      );
      if (!res.ok) {
        if (previousRow) {
          const restore = previousRow;
          setUiAutoSubmitsByConv((prev) => {
            const next = new Map(prev);
            const byCall = new Map(next.get(targetKey) ?? []);
            byCall.set(cardId, restore);
            next.set(targetKey, byCall);
            return next;
          });
        }
        return "error";
      }
      const body = (await res.json().catch(() => null)) as {
        ui_autosubmits?: UIAutoSubmitState[];
      } | null;
      const rows = Array.isArray(body?.ui_autosubmits) ? body.ui_autosubmits : [];
      const matched = rows.find((r) => r?.call_id === cardId) ?? rows[0];
      if (!matched) {
        return "cancelled";
      }
      const updatedItem: UIAutoSubmitState = {
        ...matched,
        client_deadline_ms:
          typeof matched.remaining_ms === "number"
            ? Date.now() + Math.max(0, matched.remaining_ms)
            : matched.deadline_ms,
      };
      setUiAutoSubmitsByConv((prev) => {
        const next = new Map(prev);
        const byCall = new Map(next.get(targetKey) ?? []);
        byCall.set(cardId, updatedItem);
        next.set(targetKey, byCall);
        return next;
      });
      broadcastAutoSubmitSync({ type: "item", convId: targetKey, item: updatedItem });
      if (matched.status === "fired") {
        void refreshQueue(convId);
        void followApprovalResume(convId, approvalResumeFollowSettledMs);
        return "fired";
      }
      if (matched.status === "paused") {
        return "paused";
      }
      return "cancelled";
    } catch {
      if (previousRow) {
        const restore = previousRow;
        setUiAutoSubmitsByConv((prev) => {
          const next = new Map(prev);
          const byCall = new Map(next.get(targetKey) ?? []);
          byCall.set(cardId, restore);
          next.set(targetKey, byCall);
          return next;
        });
      }
      return "error";
    }
  };

  const applyScheduleResponse = (
    convId: string,
    data: {
      schedules?: ChatSchedule[];
      auto_approve?: boolean;
      approval_mode?: ConversationApprovalMode;
    },
  ) => {
    if (Array.isArray(data.schedules)) {
      setSchedulesByConv((prev) => {
        const next = new Map(prev);
        next.set(convId, data.schedules ?? []);
        return next;
      });
    }
    if (data.approval_mode || typeof data.auto_approve === "boolean") {
      const resolved = resolveApprovalMode(
        data.approval_mode,
        data.auto_approve,
      );
      if (resolved !== "autonomous") {
        cancelLocalPendingAutoSubmits(convId);
      }
      const aa = resolved !== "manual";
      setConversations((curr) =>
        curr.map((c) =>
          c.id === convId
            ? { ...c, auto_approve: aa, approval_mode: resolved }
            : c,
        ),
      );
      setArchivedConversations((curr) =>
        curr.map((c) =>
          c.id === convId
            ? { ...c, auto_approve: aa, approval_mode: resolved }
            : c,
        ),
      );
    }
  };

  // Every reply carries the chat's whole schedule list, and applying one
  // replaces the list. Requests from different cards could otherwise
  // settle out of order, an older list landing on a newer one, so a chat's
  // patrol requests run one at a time, in the order they were made.
  const patrolQueueRef = useRef(new Map<string, Promise<unknown>>());
  const queuePatrolCall = <T,>(convId: string, call: () => Promise<T>): Promise<T> => {
    const prev = patrolQueueRef.current.get(convId) ?? Promise.resolve();
    const next = prev.then(call, call);
    const settled = next.then(
      () => undefined,
      () => undefined,
    );
    patrolQueueRef.current.set(convId, settled);
    void settled.then(() => {
      if (patrolQueueRef.current.get(convId) === settled) patrolQueueRef.current.delete(convId);
    });
    return next;
  };

  // `accepted`: the risk prompt was just accepted. Its retry runs this
  // render's closure, whose `autonomousAccepted` is still false, so without
  // the flag the precheck would reopen the prompt forever.
  const handleStartPatrol = async (
    input: CreatePatrolInput,
    opts: { accepted?: boolean } = {},
  ): Promise<boolean> => {
    // A viewer who can't set the chat's mode sends none (CreatePatrolInput).
    const setsMode = input.approvalMode !== undefined || input.autoApprove !== undefined;
    const requestedMode = resolveApprovalMode(
      input.approvalMode,
      input.autoApprove,
    );
    if (setsMode && requestedMode === "autonomous" && !autonomousAccepted && !opts.accepted) {
      requireAutonomousAccept(() => {
        void handleStartPatrol(input, { accepted: true });
      });
      return false;
    }
    const convId = activeConversationId;
    if (!convId || isPendingKey(convId)) {
      const key = convId ?? draftKeyRef.current;
      // The form's mode is what the first turn creates the chat in, Manual
      // included: the draft may still hold an earlier Auto-approve or
      // Autonomous from the composer, which the first turn would send.
      if (setsMode) {
        setPendingApprovalModeForKey(key, requestedMode);
      }
      const timezone = input.timezone || "UTC";
      const seconds = input.durationSeconds ?? 1800;
      const cadenceDesc = input.cron
        ? input.title
          ? tr("cron \"{0}\" (timezone \"{1}\", title \"{2}\")", [input.cron, timezone, input.title])
          : tr("cron \"{0}\" (timezone \"{1}\")", [input.cron, timezone])
        : input.title
          ? tCount(seconds, "a one-shot timer in 1 second (title \"{1}\")", "a one-shot timer in {0} seconds (title \"{1}\")", [seconds, input.title])
          : tCount(seconds, "a one-shot timer in 1 second", "a one-shot timer in {0} seconds");
      const synthesized = tr("{0}\n\nPlease also set up an in-chat patrol using `chat_patrol` ({1}) with those instructions so this chat keeps checking automatically.", [input.prompt, cadenceDesc]);
      await submitPrompt(synthesized);
      return true;
    }
    try {
      const data = await queuePatrolCall(convId, () => createSchedule(convId, {
        title: input.title,
        prompt: input.prompt,
        cron: input.cron,
        timezone: input.timezone,
        duration_seconds: input.durationSeconds,
        ...(setsMode
          ? { auto_approve: requestedMode !== "manual", approval_mode: requestedMode }
          : {}),
        allow_multiple: input.allowMultiple,
      }));
      applyScheduleResponse(convId, data);
      patrolsChanged();
      notify({
        message: data.schedule
          ? tr("Scheduled {0} ({1}).", [data.schedule.title, formatScheduleCadence(data.schedule)])
          : tr("Patrol scheduled."),
      });
      return true;
    } catch (e) {
      if (e instanceof PatrolApiError && e.status === 409) {
        applyLocalAutonomousAccepted(false);
        requireAutonomousAccept(() => {
          void handleStartPatrol(input, { accepted: true });
        });
        return false;
      }
      reportPatrolError(
        e instanceof PatrolApiError ? e.message : tr("Couldn't reach the server to schedule the patrol."),
      );
      return false;
    }
  };

  // mutatePatrol runs one Patrol-bar action against the open conversation's
  // schedule and applies the reply; a refusal shows the server's reason, an
  // unreachable server says so. A pending (not yet created) chat has no
  // schedules to act on. Resolves true when the server took the change.
  const mutatePatrol = async (
    verb: "trigger" | "resume" | "pause" | "cancel" | "save",
    call: (convId: string) => Promise<PatrolResponse>,
    after?: (convId: string) => void,
  ): Promise<boolean> => {
    const convId = activeConversationId;
    if (!convId || isPendingKey(convId)) return false;
    try {
      applyScheduleResponse(convId, await queuePatrolCall(convId, () => call(convId)));
      patrolsChanged();
      after?.(convId);
      return true;
    } catch (e) {
      reportPatrolError(
        e instanceof PatrolApiError ? e.message : tr(
          verb === "trigger" ? "Couldn't reach the server to trigger patrol."
            : verb === "resume" ? "Couldn't reach the server to resume patrol."
              : verb === "pause" ? "Couldn't reach the server to pause patrol."
                : verb === "save" ? "Couldn't reach the server to save patrol."
                  : "Couldn't reach the server to cancel patrol.",
        ),
      );
      return false;
    }
  };

  const handleRunPatrolNow = (scheduleId: string) =>
    mutatePatrol(
      "trigger",
      (convId) => runScheduleNow(convId, scheduleId),
      (convId) => {
        void refreshQueue(convId);
        void followApprovalResume(convId, approvalResumeFollowSettledMs);
      },
    );

  const handleTogglePausePatrol = (
    scheduleId: string,
    currentStatus: ChatSchedule["status"],
  ) => {
    const action = currentStatus === "paused" ? "resume" : "pause";
    return mutatePatrol(action, (convId) => setScheduleAction(convId, scheduleId, action));
  };

  // Chat cancels with DELETE (the Launchpad's rollback uses PATCH
  // {action:"cancel"}); both end the schedule server-side. Only the Patrols
  // dialog's two-click Remove reaches this: the bar has no stop control.
  const handleCancelPatrol = (scheduleId: string) =>
    mutatePatrol("cancel", (convId) => deleteSchedule(convId, scheduleId));

  // An edit from the Patrols dialog: the changed schedule fields, then the
  // conversation's approval mode when the form changed it.
  const handleSavePatrol = async (
    scheduleId: string,
    body: UpdateScheduleBody,
    mode: ConversationApprovalMode,
  ): Promise<boolean> => {
    if (Object.keys(body).length > 0) {
      const ok = await mutatePatrol("save", (convId) => updateSchedule(convId, scheduleId, body));
      if (!ok) return false;
    }
    // Not requestApprovalModeChange: the form already showed the risk
    // prompt when Autonomous was picked, so asking again here would be a
    // second prompt for one choice (a server that still refuses answers 409,
    // which asks once more).
    if (mode !== approvalMode && isActiveConversationOwner) {
      // Waited for: a refused mode is rolled back, so the edit is not done.
      const outcome = await changeApprovalMode(mode);
      if (outcome === "failed") {
        reportPatrolError(tr("Couldn't change the approval mode. Try again."));
        return false;
      }
      if (outcome === "prompted") return false;
    }
    return true;
  };

  // A scheduled run that cannot start (the previous run is still going, or
  // the chat's queue is full) is skipped without a turn, so nothing streams
  // to this tab and the poll above sees nothing. Re-read the schedules once
  // the next active slot has passed, so the bar's countdown moves on to the
  // slot after it instead of sticking at "due now".
  const queuePatrolCallRef = useRef(queuePatrolCall);
  const applyScheduleResponseRef = useRef(applyScheduleResponse);
  const schedulesByConvRef = useRef(schedulesByConv);
  // Synced after commit (not written during render), before any passive
  // effect or timer can call through them.
  useLayoutEffect(() => {
    queuePatrolCallRef.current = queuePatrolCall;
    applyScheduleResponseRef.current = applyScheduleResponse;
    schedulesByConvRef.current = schedulesByConv;
  });
  const [scheduleRefreshTick, setScheduleRefreshTick] = useState(0);
  const refreshSchedules = useCallback((convId: string) => {
    void queuePatrolCallRef.current(convId, () => listSchedules(convId))
      .then((data) => applyScheduleResponseRef.current(convId, data))
      .catch((err: unknown) => {
        // The chat is gone for this viewer (deleted, transferred, or they
        // were removed from it): it has no patrols they can see or act on.
        if (err instanceof PatrolApiError && err.status === 404) {
          applyScheduleResponseRef.current(convId, { schedules: [] });
        }
        /* Otherwise display data: the next slot or a reload tries again. */
      })
      .finally(() => setScheduleRefreshTick((n) => n + 1));
  }, []);
  // A change made anywhere else reaches this tab by a re-read: every
  // SCHEDULE_POLL_MS while the tab is visible, and once when it is shown
  // again (useVisibleInterval; nothing while hidden). That covers an
  // approved card or the Patrols & timers dialog in another tab or on
  // another device, the Patrols page, an administrator, the scheduler
  // finishing a timer, and the chat's approval mode, which the same reply
  // carries. A tick while the last read is still out is skipped. Something
  // newer that landed while a read was out wins over its reply: a list a
  // patrol turn's patrol.updated or a re-read of the chat put in drops it,
  // and a mode this tab chose keeps the reply's older mode out (as
  // refreshConversations does). A chat this viewer can no longer read (404:
  // deleted, transferred, removed from it; 403) clears its bar and is not
  // polled again until it is opened again. A read that changed the list
  // also moves the rail's patrol marks.
  const schedulePollRef = useRef<{ convId: string | null; seq: number; inFlight: boolean; stopped: boolean }>({
    convId: null,
    seq: 0,
    inFlight: false,
    stopped: false,
  });
  useEffect(() => {
    const poll = schedulePollRef.current;
    poll.convId = activeConversationId;
    poll.inFlight = false;
    poll.stopped = false;
  }, [activeConversationId]);
  const pollSchedules = () => {
    const convId = activeConversationId;
    const poll = schedulePollRef.current;
    if (!convId || isPendingKey(convId) || poll.convId !== convId) return;
    if (poll.inFlight || poll.stopped) return;
    const shownList = schedulesByConv.get(convId);
    const shown = shownList ?? [];
    const modeSeq = autoApproveSeqRef.current.get(convId) ?? 0;
    const seq = ++poll.seq;
    poll.inFlight = true;
    void queuePatrolCall(convId, () => listSchedules(convId))
      .then((data) => {
        if (schedulesByConvRef.current.get(convId) !== shownList) return;
        const modeBusy =
          (autoApproveInFlightRef.current.get(convId) ?? 0) > 0 ||
          (autoApproveSeqRef.current.get(convId) ?? 0) !== modeSeq;
        const next = Array.isArray(data.schedules) ? data.schedules : shown;
        const modeChanged =
          !modeBusy &&
          (data.approval_mode !== undefined || typeof data.auto_approve === "boolean") &&
          resolveApprovalMode(data.approval_mode, data.auto_approve) !== approvalMode;
        if (JSON.stringify(next) === JSON.stringify(shown) && !modeChanged) return;
        applyScheduleResponse(convId, modeBusy ? { schedules: next } : data);
        if (scheduleListKey(next) !== scheduleListKey(shown)) patrolsChanged();
      })
      .catch((err: unknown) => {
        if (err instanceof PatrolApiError && (err.status === 404 || err.status === 403)) {
          if (poll.convId === convId) poll.stopped = true;
          if (shown.length > 0) {
            applyScheduleResponse(convId, { schedules: [] });
            patrolsChanged();
          }
        }
        // Otherwise display data: the next tick tries again.
      })
      .finally(() => {
        if (poll.seq === seq) poll.inFlight = false;
      });
  };
  useVisibleInterval(pollSchedules, SCHEDULE_POLL_MS);
  // A run's result is written as its turn ends, just after the stream closes:
  // read it then rather than at the next tick.
  const hadStreamRef = useRef(isStreaming);
  useEffect(() => {
    const ended = hadStreamRef.current && !isStreaming;
    hadStreamRef.current = isStreaming;
    if (!ended || !activeConversationId || livePatrols.length === 0) return;
    const id = window.setTimeout(() => refreshSchedules(activeConversationId), 1_500);
    return () => window.clearTimeout(id);
    // Only the end of a turn matters, not a list or chat that changed since.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [isStreaming]);
  const nextPatrolSlotAt = useMemo(() => {
    let next = 0;
    for (const s of activeSchedules) {
      if (s.status !== "active" || !(s.next_run_at > 0)) continue;
      if (!next || s.next_run_at < next) next = s.next_run_at;
    }
    return next;
  }, [activeSchedules]);
  useEffect(() => {
    const convId = activeConversationId;
    if (!convId || isPendingKey(convId) || !nextPatrolSlotAt) return;
    // 20s after the slot leaves the scheduler time to settle the fire; a
    // slot already past (the scheduler is behind) is re-read every minute.
    const wait = nextPatrolSlotAt * 1000 + 20_000 - Date.now();
    const id = window.setTimeout(
      () => refreshSchedules(convId),
      Math.min(wait > 0 ? wait : 60_000, 2_147_483_647),
    );
    return () => window.clearTimeout(id);
  }, [activeConversationId, nextPatrolSlotAt, scheduleRefreshTick, refreshSchedules]);

  // Latest-callback refs for the two mount-once effects below. reattachToConv
  // and loadConversation are mutually recursive, so neither can be expressed
  // as a clean declared-before-use useCallback; refreshConversations and
  // loadMcpServerCatalogPreview are leaves but are recreated every render.
  // Rather than thread render-recreated identities into the effects' dep
  // arrays (which would re-subscribe/re-run them every render) or stale the
  // closures with empty deps, we keep their latest identities in refs and
  // call through the refs from inside the effects. The effects then depend
  // only on these stable refs, so their dep arrays are honest with no
  // suppression. Reading a ref *inside an effect or event handler* (never
  // during render) is the supported pattern. (reattachToConvRef is declared
  // above loadConversation, which calls through it.)
  const sweepStreamLivenessRef = useRef(sweepStreamLiveness);
  const loadConversationRef = useRef(loadConversation);
  // Read through a ref: the tab-return effect is mounted once and must see
  // the current predicate, not the one captured at mount.
  const isRecoveringConvRef = useRef(isRecoveringConv);
  const recoveryTokenRef = useRef(recoveryToken);
  const nudgeRecoveryRef = useRef(nudgeRecovery);
  // Synced after commit rather than written during render; a layout effect,
  // so they are current before any passive effect or timer reads them.
  useLayoutEffect(() => {
    isRecoveringConvRef.current = isRecoveringConv;
    recoveryTokenRef.current = recoveryToken;
    nudgeRecoveryRef.current = nudgeRecovery;
  });
  const refreshConversationsRef = useRef(refreshConversations);
  const loadMcpServerCatalogPreviewRef = useRef(loadMcpServerCatalogPreview);
  const clearConversationRef = useRef(clearConversation);
  const setPromptForKeyRef = useRef(setPromptForKey);
  useEffect(() => {
    clearConversationRef.current = clearConversation;
    setPromptForKeyRef.current = setPromptForKey;
    sweepStreamLivenessRef.current = sweepStreamLiveness;
    loadConversationRef.current = loadConversation;
    refreshConversationsRef.current = refreshConversations;
    loadMcpServerCatalogPreviewRef.current = loadMcpServerCatalogPreview;
  });
  // Re-reads an open chat this tab archived (pendingArchiveRereadsRef) once
  // no turn is streaming in it. A chat still attached (a queued turn picked
  // up straight after) waits for that one; one the person has left is
  // re-read when they come back to it. The mark clears only when a re-read
  // applies; a read that fails is retried after ARCHIVE_REREAD_RETRY_MS.
  useEffect(() => {
    const id = activeConversationId;
    const pending = pendingArchiveRereadsRef.current;
    if (!id || isStreaming || !pending.has(id)) return;
    if (attachedConvIdsRef.current.has(id)) return;
    loadConversationRef
      .current(id, {
        preserveScroll: true,
        background: true,
        onApplied: () => pending.delete(id),
      })
      .catch(() => {
        if (!pending.has(id)) return;
        const failures = (pending.get(id) ?? 0) + 1;
        const wait = ARCHIVE_REREAD_RETRY_MS[failures - 1];
        if (wait === undefined) {
          pending.delete(id);
          return;
        }
        pending.set(id, failures);
        window.setTimeout(() => setArchiveRereadTick((n) => n + 1), wait);
      });
  }, [activeConversationId, isStreaming, attachedConvIdsRef, archiveRereadTick]);
  // The rail's search looks in every list (docs/SIDEBAR-SEARCH.md), and the
  // archived one is not read with the boot: the first search reads it (the
  // same refresh re-reads the team lists, so one that failed gets another
  // try). Once per search, not per keystroke; a read that fails is retried
  // by the next search, and meanwhile the rail says what it could not see.
  const railSearching = sidebarQuery.trim().length > 0;
  useEffect(() => {
    if (railSearching && bootstrapped && !archivedLoaded) void refreshConversationsRef.current();
  }, [railSearching, bootstrapped, archivedLoaded]);

  // ── Actions handed over from another page's sidebar ──────────────────────
  // The same sidebar is on every page (docs/SIDEBAR.md). What a row's menu
  // offers there that needs one of this page's dialogs or confirmations is
  // noted, and this page carries it out with the same handlers a click in
  // its own sidebar runs (shared/sidebar/chatHandoff.ts). Taken once the
  // lists are in hand: on a warm return that is at once.
  const openPatrolsFor = (conversation: ConversationSummary) => {
    setProjectHome(null);
    setTeamChatView(null);
    if (activeConversationIdRef.current === conversation.id) {
      setPatrolsOpen(true);
      return;
    }
    void loadConversationRef.current(conversation.id).then(() => {
      if (activeConversationIdRef.current === conversation.id) setPatrolsOpen(true);
    });
  };
  const runHandoff = (h: ChatHandoff) => {
    switch (h.kind) {
      case "new-chat":
        clearConversation(h.sealed || serverConfig.lockdownOnly ? { lockdown: true } : undefined);
        return;
      case "new-project":
        openNewProjectDialog();
        return;
      case "select":
        enterSelectMode();
        return;
      case "delete-temporary":
        setConfirmBulkDelete(true);
        return;
      case "move":
        void moveConversationToProject(h.conversationId, h.projectId);
        return;
      case "project":
        if (h.action === "delete") {
          setPendingProjectDelete(h.projectId);
        } else {
          setTeamChatView(null);
          setProjectHome(null);
          void startProjectChat(h.projectId);
        }
        return;
      case "chat": {
        const c = h.conversation;
        if (h.action === "share") openShareDialog(c);
        else if (h.action === "download") void downloadConversation(c);
        else if (h.action === "transfer") setTransferDialog({ id: c.id, title: c.title });
        else if (h.action === "workflow") setPromptSaveTarget(c);
        else if (h.action === "task") void promoteConversation(c);
        else if (h.action === "patrol") openPatrolsFor(c);
        else if (h.action === "delete") setPendingDeleteConversation({ id: c.id, title: c.title });
        else void requestArchive(c, h.action === "archive");
      }
    }
  };
  const runHandoffRef = useRef(runHandoff);
  useEffect(() => {
    runHandoffRef.current = runHandoff;
  });
  useEffect(() => {
    if (!bootstrapped || isLoadingHistory) return;
    const handoff = takeChatHandoff();
    if (handoff) runHandoffRef.current(handoff);
  }, [bootstrapped, isLoadingHistory]);

  // What this page's sidebar lists, left for the next page's first paint
  // (useSidebarLibrary): leaving Chat for Background tasks or Settings shows
  // the same chats and projects at once, then reads them again.
  useEffect(() => {
    if (!bootstrapped) return;
    rememberSidebarLibrary({
      conversations,
      archivedConversations,
      serverConfig,
      ...(projectsLoaded ? { projects } : {}),
      ...(teamSharedLoaded ? { teamSharedConversations: railTeamSharedConversations } : {}),
      chatOrders,
    });
  }, [
    bootstrapped,
    conversations,
    archivedConversations,
    serverConfig,
    projects,
    projectsLoaded,
    railTeamSharedConversations,
    teamSharedLoaded,
    chatOrders,
  ]);

  // ── mount effects, hoisted below their callback dependencies ────────────
  // These three effects all kick off work via callbacks declared above
  // (loadCatalogModels, reattachToConv, refreshConversations,
  // loadConversation, loadMcpServerCatalogPreview). They originally sat near
  // the other mount effects at the top of the component, but reading a
  // callback before its declaration trips react-hooks/immutability ("Cannot
  // access variable before it is declared"). Placing them here — after every
  // callback they reference — keeps the lint gate honest without weakening
  // behavior. Their relative order (catalog → visibility-refresh →
  // initial-load) is unchanged from before.

  // Load the catalog once so the context-usage ring (next to the
  // composer) and the stats-panel chip can both resolve the selected
  // model's context window. Cheap — one fetch per session, server-side
  // cached for 24h — and a no-op when already loaded. Fires regardless
  // of showStats since the composer ring is always visible.
  //
  // The kickoff is deferred to a microtask: loadCatalogModels flips
  // setIsLoadingCatalog(true) synchronously, and calling it directly in
  // the effect body would run that setState in the effect's synchronous
  // phase (react-hooks/set-state-in-effect). Deferring moves the first
  // setState out of that phase; a guard skips the call if we unmount
  // before the microtask runs.
  useEffect(() => {
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) void loadCatalogModels();
    });
    return () => {
      cancelled = true;
    };
  }, [loadCatalogModels]);

  // Load on mount and picker transitions so an admin edit can repair a stale
  // selection without reloading the chat. The shared loader has a short TTL.
  useEffect(() => {
    let cancelled = false;
    queueMicrotask(() => {
      void loadWorkspaceModelCatalog().then(({ models, routing }) => {
        if (cancelled) return;
        setModelRouting(routing);
        setWorkspaceModels(
          models.map((m) => ({
            slug: m.id,
            name: m.name,
            contextLength: m.contextLength,
            workspace: true,
          })),
        );
      });
    });
    return () => {
      cancelled = true;
    };
    // setWorkspaceModels is a state setter (stable): only modelPickerOpen re-runs this.
  }, [modelPickerOpen, setWorkspaceModels]);

  // Conversations catchUp is looking at now, so a slow read is not started
  // twice by the poll and a tab return.
  const catchingUpRef = useRef(new Set<string>());
  // catchUp shows what the open chat missed: a turn started on another device,
  // by a teammate or by a patrol, one deleted elsewhere, a card settled
  // elsewhere (docs/CHAT-STREAM-RECOVERY.md, "Coming back to an idle chat").
  // One small request says whether there is anything (catchUp.ts); only then
  // is the chat read again, in the background, and loadConversation attaches
  // to a turn that is still running. History is read first even then, so a
  // turn missed before the running one is not skipped.
  //
  // Answers "settled" (nothing missing, shown, or not this tab's to do),
  // "waiting" (the person is in the middle of something a reload would take
  // away) or "failed" (the server could not be asked).
  const catchUp = useCallback(
    async (convId: string): Promise<"settled" | "waiting" | "failed"> => {
      if (catchingUpRef.current.has(convId)) return "settled";
      // Still the chat on screen, with no navigation begun or under way, and
      // neither a live stream nor the recovery chain on it.
      const navGenAtStart = loadConversationGenRef.current;
      const ours = () =>
        activeConversationIdRef.current === convId &&
        loadConversationGenRef.current === navGenAtStart &&
        loadConversationSettledGenRef.current === navGenAtStart &&
        !attachedConvIdsRef.current.has(convId) &&
        !isRecoveringConvRef.current(convId);
      // An older page in flight would no longer fit what is loaded, and new
      // turns under an open editor would refuse its Resend.
      const inUse = () =>
        earlierLoadingRef.current.has(convId) ||
        document.querySelector("[data-prompt-editor]") !== null;
      const url = conversationApiUrl(convId, "/inflight");
      if (!url || !ours()) return "settled";
      if (inUse()) return "waiting";
      catchingUpRef.current.add(convId);
      const controller = new AbortController();
      const timeoutId = window.setTimeout(() => controller.abort(), OUTSIDE_TURN_POLL_TIMEOUT_MS);
      try {
        const response = await fetch(url, { cache: "no-store", signal: controller.signal });
        if (response.status === 401) {
          notifySessionExpired();
          return "settled";
        }
        // Refused (403, 404): the chat is no longer this viewer's. What is on
        // screen stays, and the list says it is gone.
        if (!response.ok) return response.status >= 500 ? "failed" : "settled";
        const probe = (await response.json()) as { inflight?: boolean; turn_id?: string } | null;
        if (!ours()) return "settled";
        const stored = parseStoredState(probe);
        const running = Boolean(probe?.inflight);
        // The turn this tab last followed: running with no stream here (the
        // caller's own reattach is on its way), or the server's word for it
        // lags its end.
        if (running && probe?.turn_id && probe.turn_id === currentTurnIdByConvRef.current.get(convId)) {
          void reattachToConvRef.current(convId);
          return "settled";
        }
        // What was read, for the next look to compare with.
        const signature = (state: StoredState | null) => JSON.stringify(state);
        const moved =
          stored !== null &&
          signature(stored) !== caughtUpToRef.current.get(convId) &&
          (historyMoved(heldMarksRef.current.get(convId), stored.mark) ||
            cardsMoved(
              messagesByConvRef.current.get(convId) ?? [],
              stored.cards,
              historyWindowsRef.current.get(convId)?.deferredApprovals,
            ));
        if (!running && !moved) return "settled";
        if (inUse()) return "waiting";
        let applied = false;
        await loadConversationRef.current(convId, {
          background: true,
          preserveScroll: true,
          restore: true,
          signal: controller.signal,
          mayApply: () => ours() && !inUse(),
          onApplied: () => {
            applied = true;
            // The history as it was read, which may be newer than the probe's.
            const mark = heldMarksRef.current.get(convId) ?? stored?.mark;
            if (stored && mark) caughtUpToRef.current.set(convId, signature({ ...stored, mark }));
          },
        });
        if (applied || !ours()) return "settled";
        // Dropped by mayApply, or the chat could not be read.
        return inUse() ? "waiting" : "failed";
      } catch {
        return "failed";
      } finally {
        window.clearTimeout(timeoutId);
        catchingUpRef.current.delete(convId);
      }
    },
    [attachedConvIdsRef, currentTurnIdByConvRef],
  );

  // Refresh the active conversation when the tab/window becomes visible
  // again. The server keeps generating after the SSE connection drops, and a
  // chat goes on without this tab: on another device, by a patrol, by a
  // teammate. Without this, returning to a stale tab would still show what
  // was on screen when it was left.
  useEffect(() => {
    let lastReturnAt = -Infinity;
    let timer: number | undefined;
    let disposed = false;
    // Tab-return catch-up, seen through: an ordinary chat is not polled, so a
    // look that could not finish has to come back by itself.
    const catchUpOnReturn = async (convId: string, failures = 0): Promise<void> => {
      window.clearTimeout(timer);
      const outcome = await catchUp(convId);
      if (outcome === "settled" || disposed) return;
      const wait = outcome === "waiting" ? CATCH_UP_WAIT_MS : CATCH_UP_RETRY_MS[failures];
      if (wait === undefined) return;
      window.clearTimeout(timer);
      timer = window.setTimeout(() => {
        // Hidden again: the next return starts over.
        if (document.visibilityState !== "visible") return;
        if (activeConversationIdRef.current !== convId) return;
        void catchUpOnReturn(convId, outcome === "failed" ? failures + 1 : failures);
      }, wait);
    };
    const refreshOnReturn = async () => {
      const convId = activeConversationIdRef.current;
      if (!convId) return;
      // The navigation generation at the moment this refresh picked convId.
      const navGenAtStart = loadConversationGenRef.current;
      // "Attached" is not the same as "alive". A phone that locks mid-turn
      // leaves a zombie socket: the reader never delivers another chunk and
      // never rejects, so the conversation keeps looking attached while the
      // turn carries on server-side. Bailing out on "attached" is why coming
      // back to a long-running task showed a stuck thinking indicator — and
      // then, once the idle timeout finally fired, a bubble claiming the
      // assistant never replied. Check instead, across EVERY attached
      // conversation: adopt the persisted transcript where the turn finished,
      // reconnect the live stream where it is still generating.
      await sweepStreamLivenessRef.current({ force: true });
      if (attachedConvIdsRef.current.has(convId)) return;

      // A conversation the recovery chain owns is off limits to the rest of
      // this handler. The chain is mid-decision about one particular turn:
      // a generic reattach here would bind to whatever /inflight reports —
      // a queued successor, say — and pour its replay into the turn's slot,
      // and the reload below would swap the live prompt and partial answer
      // for an incomplete transcript. The chain re-probes on its own (#1584).
      if (isRecoveringConvRef.current(convId)) {
        // Leave the conversation to its chain — but wake it, because the
        // hidden-tab branch skips its probe on the understanding that this
        // handler does the work when the user comes back.
        nudgeRecoveryRef.current(convId);
        return;
      }

      // A message still in `streaming` / `thinking` with nothing attached: a
      // turn was in flight when the tab was left. Replay it into its slot
      // while the server still has its events; once those are gone Postgres
      // has the canonical reply to swap in. Every other chat is idle here,
      // and is read again only if it moved on (catchUp): refetching repaints
      // the conversation, costs a roundtrip, and on every tab flip made the
      // chat feel like it was reloading on every return.
      // Callbacks are read through latest-refs (see the ref bundle above)
      // so this mount-once listener never goes stale.
      const midTurn = messagesByConvRef.current
        .get(convId)
        ?.some((m) => m.state === "streaming" || m.state === "thinking");
      if (midTurn) {
        await reattachToConvRef.current(convId, undefined, { ownReplyOnly: true });
        if (attachedConvIdsRef.current.has(convId)) return;
      }

      // Refresh the sidebar list unconditionally — small payload, no
      // chat repaint, and titles/updated_at may have moved if turns
      // completed elsewhere.
      void refreshConversationsRef.current();
      if (!midTurn) {
        await catchUpOnReturn(convId);
        return;
      }
      // The awaits above can outlast a navigation: if the user opened another
      // chat since convId was picked (or one was still loading then), this
      // reload is for a chat they have left and must not compete with it.
      if (
        loadConversationGenRef.current !== navGenAtStart ||
        loadConversationSettledGenRef.current !== navGenAtStart ||
        activeConversationIdRef.current !== convId
      )
        return;

      // preserveScroll: the user was already on this conversation and may
      // have been mid-read. Even when we do refetch (turn dropped while
      // away), snap-to-bottom on tab return is jarring — keep their
      // scroll position and let the live "follow along" auto-scroll
      // handle anything they were already at the bottom of.
      void loadConversationRef.current(convId, {
        preserveScroll: true,
        restore: true,
      }).catch(() => followOpenReplyRef.current(convId));
    };
    const handle = (event: Event) => {
      if (document.visibilityState !== "visible") return;
      const now = nowMs();
      if (event.type !== "online" && now - lastReturnAt < TAB_RETURN_ONCE_MS) return;
      lastReturnAt = now;
      void refreshOnReturn();
    };
    document.addEventListener("visibilitychange", handle);
    // `focus` covers desktop window-focus changes inside the same
    // visible viewport; `online` covers network-restore events that
    // neither fire. Mobile lock/unlock goes through visibilitychange.
    window.addEventListener("focus", handle);
    window.addEventListener("online", handle);
    return () => {
      disposed = true;
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", handle);
      window.removeEventListener("focus", handle);
      window.removeEventListener("online", handle);
    };
    // Mount-once: the listeners are registered/torn down a single time and
    // call reattachToConv / refreshConversations / loadConversation through
    // their latest-refs, so there are no reactive dependencies to track.
    // attachedConvIdsRef (useTurnStreamState) and catchUp are stable —
    // listing them keeps exhaustive-deps honest without changing that.
  }, [attachedConvIdsRef, catchUp]);

  // While the open conversation is idle and the tab is visible, watch for
  // turns this tab did not start (catchUp): a patrol's, and in a
  // Multiplayer chat another person's. Multiplayer was missing here (QA
  // #2101): a teammate's message showed only after a reload. For a reader who
  // linked a chat app, a card on screen that waits is watched too: it may be
  // answered there (docs/SLACK-APPROVALS.md).
  const activeIsMultiplayer = Boolean(activeConversation?.multiplayer);
  const answerableElsewhere = useMemo(
    () =>
      Boolean(serverConfig.approvalMessengers) &&
      cardMessages.some((m) => m.approvals?.some((a) => a.status === "pending")),
    [serverConfig.approvalMessengers, cardMessages],
  );
  useEffect(() => {
    const convId = activeConversationId;
    if (
      !convId ||
      isPendingKey(convId) ||
      (activePatrolCount === 0 && !activeIsMultiplayer && !answerableElsewhere) ||
      isStreaming
    ) {
      return;
    }
    const id = window.setInterval(() => {
      if (typeof document !== "undefined" && document.visibilityState !== "visible") {
        return;
      }
      if (attachedConvIdsRef.current.has(convId)) return;
      void catchUp(convId);
    }, activeIsMultiplayer || answerableElsewhere ? MULTIPLAYER_POLL_MS : PATROL_TURN_POLL_MS);
    return () => window.clearInterval(id);
  }, [activeConversationId, activePatrolCount, activeIsMultiplayer, answerableElsewhere, isStreaming, attachedConvIdsRef, catchUp]);

  // Stream watchdog. The tab-return listener above only fires on a visibility
  // /focus/online transition, and a phone that unlocks straight back into the
  // chat may produce exactly one of those — before the turn it was watching
  // has finished. Without a recurring check, a socket that dies while the tab
  // stays open and visible is only noticed when the multi-minute idle timeout
  // trips.
  //
  // The sweep covers every attached conversation (chats stream in parallel)
  // and no-ops while the tab is hidden. It is nearly free on a healthy
  // stream: each conversation is behind a silence gate derived from the
  // cadence the server advertises, so a socket that has produced bytes within
  // one keepalive interval costs a ref read and no request. Overlapping runs
  // are self-guarded, so a tick landing on top of a tab return is a no-op.
  useEffect(() => {
    const tick = () => {
      void sweepStreamLivenessRef.current();
    };
    const id = window.setInterval(tick, STREAM_WATCHDOG_INTERVAL_MS);
    return () => window.clearInterval(id);
    // Mount-once: the sweep reads everything it needs through stable refs.
  }, []);

  // Initial load: session, conversations, most-recent conversation.
  //
  // Only the three fetches the conversation render actually needs sit on the
  // spinner's critical path — session, conversations, and loadConversation.
  // The nice-to-haves (personas, skills, server-config, MCP catalog preview)
  // fire concurrently and never gate `isLoadingHistory`, so returning to /chat
  // from /settings paints the conversation as soon as its history arrives
  // instead of after six serial round-trips.
  //
  // bootLinkRef holds the link this page was opened with (see bootLink
  // below). A ref, so React's development StrictMode replay of this effect —
  // whose second pass sees the URL the first pass already stripped — keeps it.
  const bootLinkRef = useRef<{ link: string | null } | null>(null);
  useEffect(() => {
    let cancelled = false;
    // The personas fetch races the critical path. loadConversation sets the
    // opened conversation's persona last, so if personas resolves afterwards
    // its default-persona write would clobber it. We only seed the default
    // when no conversation is being loaded, and flip this flag before awaiting
    // loadConversation so a late personas resolution skips the write.
    let willLoadConversation = false;
    // A real conversation id is anything that isn't the empty-new-chat
    // sentinel or a per-submission slot (the module-level isPendingKey, so
    // this mount-once effect keeps `[]` deps); narrowed to string for the
    // callers below.
    const isRealConvId = (id: string | null): id is string => !isPendingKey(id);

    // The link this page was opened with, kept before the blocks below
    // consume and strip its parameters: if the boot fetches then find the
    // session gone (revoked after the gateway let the page load), sign-in is
    // sent on to it, so the link survives (bootstrapFailure.ts). The whole
    // query is kept, not a list of known parameters, so a parameter added
    // later (?project=, ?view=, …) survives too; null for a plain /chat.
    // Read once per mount (bootLinkRef).
    bootLinkRef.current ??= {
      link: window.location.search ? window.location.pathname + window.location.search : null,
    };
    const bootLink = bootLinkRef.current.link;

    // Deep-link (?c=<conversation id>): open a specific conversation on boot.
    // Used by the orchestrator's "Discuss this run" bridge, which creates a
    // seeded conversation and navigates here. The param is consumed once and
    // stripped immediately so a reload or the warm-session snapshot never
    // re-applies a stale selection.
    let deepLinkConvId: string | null = null;
    {
      const params = new URLSearchParams(window.location.search);
      const c = params.get("c");
      // ?view=dashboard|chat (a sidebar shortcut's link): open the chat in
      // that view. Consumed and stripped with ?c=.
      const view = params.get("view");
      params.delete("view");
      if (isRealConvId(c) && (view === "dashboard" || view === "chat")) {
        writeDashboardView(c, view === "dashboard");
      }
      if (isRealConvId(c)) {
        deepLinkConvId = c;
        params.delete("c");
        const qs = params.toString();
        window.history.replaceState(
          null,
          "",
          window.location.pathname + (qs ? `?${qs}` : ""),
        );
      }
    }

    // New-chat link (?persona=<ref>&draft=<text>&group=<id>): Settings →
    // Personas opens a fresh chat on a chosen persona, optionally with a
    // message already in the composer (the digital-twin builder); an intake
    // app's "book in chat" link names the client's account group, which the
    // fresh chat starts with switched on (docs/ACCOUNT-GROUPS.md). Each part
    // is optional. Consumed and stripped like ?c=; the draft is only placed in
    // the composer — nothing is sent until the user presses Send.
    let newChatLink: {
      persona: string | null;
      draft: string;
      group: { id: string | null } | null;
    } | null = null;
    {
      const params = new URLSearchParams(window.location.search);
      const persona = params.get("persona");
      const draft = params.get("draft");
      const group = params.get("group");
      if (persona !== null || draft !== null || group !== null) {
        newChatLink = {
          persona: persona?.trim() || null,
          draft: draft ?? "",
          group: parseLinkGroup(group),
        };
        params.delete("persona");
        params.delete("draft");
        params.delete("group");
        const qs = params.toString();
        window.history.replaceState(
          null,
          "",
          window.location.pathname + (qs ? `?${qs}` : ""),
        );
      }
    }
    const openNewChatLink = () => {
      if (!newChatLink) return;
      clearConversationRef.current();
      if (newChatLink.persona) setSelectedPersona(newChatLink.persona);
      if (newChatLink.draft) setPromptForKeyRef.current(PENDING_CONV_KEY, newChatLink.draft);
      // The group waits for the catalog preview clearConversation just
      // started (withLinkGroup), bound to the draft key it just made.
      linkGroupRef.current = newChatLink.group
        ? { id: newChatLink.group.id, draftKey: draftKeyRef.current, tries: 0 }
        : null;
    };

    // Team link (?team=<conversation id>, "Copy link for <team>"): consumed
    // and stripped like ?c=, then resolved by the server, which alone knows
    // which page this viewer may see (docs/TEAM-SHARING.md, teamLinkRoute):
    //   owner       → the boot load below opens the chat normally;
    //   multiplayer → a Multiplayer chat this viewer takes part in: the boot
    //                 load below opens it live, as its Team chats row does
    //                 (read-only only if that changed since);
    //   open        → the read-only viewer (B19);
    //   not_on_team → B22, not_shared → B23 — dead ends that reveal nothing
    //                 about the chat beyond what the server sent.
    // A failed lookup falls back to the viewer, which reports its own error.
    let teamLinkId: string | null = null;
    let teamLink: Promise<TeamLinkStatus | null> | null = null;
    let teamLinkAnswered: Promise<unknown> = Promise.resolve();
    {
      const params = new URLSearchParams(window.location.search);
      const t = params.get("team");
      if (t !== null) {
        params.delete("team");
        const qs = params.toString();
        window.history.replaceState(
          null,
          "",
          window.location.pathname + (qs ? `?${qs}` : ""),
        );
      }
      if (isRealConvId(t) && conversationApiUrl(t)) {
        const id = t;
        teamLinkId = id;
        teamLink = fetchTeamLinkStatus(id).catch(() => null);
        teamLinkAnswered = teamLink;
        void teamLink.then((status) => {
          const route = teamLinkRoute(status);
          if (cancelled || route === "boot" || route === "live") return;
          setProjectHome(null);
          if (!status || route === "read_only") {
            setTeamLinkNotice(null);
            setTeamChatView(id);
            return;
          }
          setTeamChatView(null);
          setTeamLinkNotice(
            status.status === "not_on_team"
              ? {
                  kind: "not_on_team",
                  team: status.team_id || tr("this team"),
                  viewerEmail: status.viewer_email,
                }
              : { kind: "not_shared", project: status.project },
          );
        });
      }
      // After the handler above, so what it opened is drawn in the same step.
      void teamLinkAnswered.then(() => {
        if (!cancelled) setTeamLinkPending(false);
      });
    }

    // Project link (?project=<id>): a sidebar project shortcut followed from
    // another page (docs/SIDEBAR.md). Consumed and stripped like ?c=; the
    // project's home opens once the boot has settled.
    let projectLinkId: string | null = null;
    // &settings=1: open the project's settings with its home (the sidebar's
    // "Project settings…" and "Share…" from another page).
    let projectLinkSettings = false;
    {
      const params = new URLSearchParams(window.location.search);
      const proj = params.get("project");
      if (proj !== null) {
        projectLinkSettings = params.get("settings") === "1";
        params.delete("settings");
        params.delete("project");
        const qs = params.toString();
        window.history.replaceState(
          null,
          "",
          window.location.pathname + (qs ? `?${qs}` : ""),
        );
        if (proj.trim()) projectLinkId = proj.trim();
      }
    }

    // Home (docs/SIDEBAR.md): when this page load opened fleet itself (no
    // link asked for anything), the sidebar's Home item — a chat, a
    // dashboard, a project, a page — opens instead of the most recent chat.
    // The layout read started when the rail mounted; this waits for it only
    // briefly.
    const entryHome: Promise<SidebarItem | null> = entryHomeEligible()
      ? resolveEntryHome(900)
      : Promise.resolve(null);
    const openHomeElsewhere = (home: SidebarItem) => {
      if (home.kind === "chat" && home.ref) {
        prepareShortcut(home);
        void loadConversationRef.current(home.ref, { fallbackToTeamChatView: true });
      } else if (home.kind === "project" && home.ref) {
        setProjectHome({ id: home.ref });
      } else if (home.kind === "task" || home.kind === "page" || home.id === "tasks") {
        // Replace, not push: Back must not return to the bare /chat that
        // would send the person to Home again.
        window.location.replace(home.kind === "builtin" ? "/orchestrator" : shortcutHref(home));
      }
    };

    // Personas — nice-to-have; the server falls back to default. Sets the
    // roster always, and reconciles any draft or empty-chat pending persona
    // against the refreshed workspace/user roster so a deleted user persona
    // falls back cleanly to the default instead of 400ing on first send.
    const loadPersonas = async () => {
      try {
        const pr = await fetch("/api/personas", { cache: "no-store" });
        if (pr.ok) {
          const pd = (await pr.json()) as PersonasResponse;
          if (!cancelled) {
            const userRosterLoaded = Array.isArray(pd.user_personas);
            const validPersonas = new Set<string>([
              ...pd.personas,
              ...(pd.user_personas ?? []).map((up) => up.ref || `user:${up.name}`),
            ]);
            const isValidPersonaRef = (ref: string): boolean =>
              Boolean(ref) &&
              (validPersonas.has(ref) ||
                (!userRosterLoaded && ref.startsWith("user:")));
            for (const [convId, pending] of pendingPersonaByConvRef.current.entries()) {
              if (pending && !isValidPersonaRef(pending)) {
                pendingPersonaByConvRef.current.delete(convId);
              }
            }
            setPersonas(pd.personas);
            if (pd.default) setDefaultPersona(pd.default);
            setUserPersonas(pd.user_personas ?? []);
            if (!willLoadConversation) {
              setSelectedPersona((prev) =>
                newChatLink?.persona ??
                (isValidPersonaRef(prev) ? prev : pd.default),
              );
            } else {
              const activeId = activeConversationIdRef.current;
              if (
                activeId &&
                !hasAcceptedMessages(messagesByConvRef.current.get(activeId))
              ) {
                setSelectedPersona((prev) =>
                  prev && !isValidPersonaRef(prev) ? pd.default : prev,
                );
              }
            }
          }
        }
      } catch {
        // Personas are nice-to-have; the server falls back to default.
      }
    };

    // Bundle + user skill roster for the composer "/" autocomplete (#513).
    // Best-effort: an older server without /skills just leaves the
    // autocomplete empty.
    const loadSkills = async () => {
      if (cancelled) return;
      await refreshSkills();
    };

    // Capability fetch (lockdown availability, allow-list, upload cap) — the
    // same refresher the live paths use.
    const loadServerConfig = async () => {
      if (cancelled) return;
      await refreshServerConfig();
    };

    const loadInitialState = async () => {
      try {
        // The Go gateway already resolved the session for this very
        // request (the bootstrap); trust it and skip the round-trip. An
        // expired session is still caught: the conversations fetch below
        // 401s and redirects.
        if (initialUserEmail) {
          setUserEmail(initialUserEmail);
        } else {
          const acceptEpoch = autonomousAcceptedEpochRef.current;
          let sessionResponse: Response;
          try {
            sessionResponse = await fetch("/api/session", {
              cache: "no-store",
            });
          } catch {
            if (!cancelled) setBackendUnreachable(true);
            return;
          }
          if (!sessionResponse.ok) {
            const dest = bootstrapFailureDestination(
              sessionResponse.status,
              bootLink,
            );
            if (dest) {
              window.location.replace(dest);
            } else if (!cancelled) {
              setBackendUnreachable(true);
            }
            return;
          }
          const sessionData = (await sessionResponse.json()) as {
            email: string;
            autonomous_accepted?: boolean;
            expires_at?: number;
            idle_expires_at?: number;
          };
          if (cancelled) return;
          recordSessionDeadlines(sessionData);
          setUserEmail(sessionData.email);
          if (
            typeof sessionData.autonomous_accepted === "boolean" &&
            acceptEpoch === autonomousAcceptedEpochRef.current
          ) {
            setAutonomousAccepted(sessionData.autonomous_accepted);
          }
        }

        let conversationsResponse: Response;
        try {
          conversationsResponse = await fetch("/api/conversations", {
            cache: "no-store",
          });
        } catch {
          if (!cancelled) setBackendUnreachable(true);
          return;
        }
        if (!conversationsResponse.ok) {
          const dest = bootstrapFailureDestination(
            conversationsResponse.status,
            bootLink,
          );
          if (dest) {
            window.location.replace(dest);
          } else if (!cancelled) {
            setBackendUnreachable(true);
          }
          return;
        }
        const conversationsData = (await conversationsResponse.json()) as {
          conversations: ConversationSummary[] | null;
        };
        if (cancelled) return;
        const convs = conversationsData.conversations ?? [];
        setConversations(convs);

        // A deep-linked conversation outranks "most recent" — that's the
        // conversation the user was just sent to open.
        // A team link to the viewer's OWN chat opens it like ?c= does, and so
        // does one to a Multiplayer chat they take part in — that one falling
        // back to the read-only viewer if the owner turned Multiplayer off or
        // removed them since the server answered.
        const linkRoute = teamLink ? teamLinkRoute(await teamLink) : null;
        const ownerLink =
          linkRoute === "boot" || linkRoute === "live" ? teamLinkId : null;
        if (cancelled) return;
        // Back from a same-tab sign-in with an unsent draft: the chat it was
        // typed in opens, not Home or the most recent one. Its id is not in
        // the URL (?c= is stripped), so sign-in could not lead back to it.
        const recoveredChat =
          recoveredConvKey !== null &&
          (isPendingKey(recoveredConvKey) ||
            convs.some((c) => c.id === recoveredConvKey))
            ? recoveredConvKey
            : null;
        const home = recoveredChat === null ? await entryHome : null;
        if (cancelled) return;
        // A Home chat of the person's own opens in the boot's place; any other
        // Home (a teammate's chat, a project, a page) opens once it settles.
        const homeChat =
          home && home.kind === "chat" && convs.some((c) => c.id === home.ref)
            ? (home.ref ?? null)
            : null;
        if (home && homeChat) prepareShortcut(home);
        else if (home) pendingHomeRef.current = home;
        const target =
          deepLinkConvId ??
          ownerLink ??
          homeChat ??
          (newChatLink || isPendingKey(recoveredChat ?? convs[0]?.id ?? null)
            ? null
            : (recoveredChat ?? convs[0]?.id ?? null));
        if (!target) {
          setActiveConversationId(null);
          openNewChatLink();
          return;
        }
        // Flip before awaiting so a personas fetch that resolves after this
        // point does not overwrite the loaded conversation's persona.
        willLoadConversation = true;
        await loadConversationRef.current(target, {
          restore: true,
          fallbackToTeamChatView:
            linkRoute === "live" && target === teamLinkId,
        });
      } finally {
        if (!cancelled) {
          // The boot spinner is the bootstrap's only while no navigation has
          // claimed it: a chat the user opened while the restore ran is still
          // loading when the gens differ, and its own finally clears it.
          // Clearing it here showed that chat's composer before its transcript.
          if (
            loadConversationGenRef.current ===
            loadConversationSettledGenRef.current
          ) {
            setIsLoadingHistory(false);
          }
          // Bootstrap done — start mirroring state into the module store so a
          // later navigation to /settings leaves a warm snapshot to return to.
          setBootstrapped(true);
          markEntryHomeUsed();
          const pendingHome = pendingHomeRef.current;
          pendingHomeRef.current = null;
          if (projectLinkId) {
            setProjectHome({ id: projectLinkId, settings: projectLinkSettings || undefined });
          } else if (pendingHome) {
            openHomeElsewhere(pendingHome);
          }
        }
      }
    };

    // Warm return from another route (e.g. /settings). State was already
    // rehydrated from the module store via the lazy initializers above, so the
    // transcript is on screen. Refresh everything in the background and
    // reconcile — never toggling the blocking spinner — so nothing that landed
    // while we were away (a completed turn, a new conversation, a persona
    // change) is missed. See ./chatSessionStore.
    const revalidateInBackground = async () => {
      const activeId = activeConversationIdRef.current;
      // The unmount dropped the stream or the recovery of a reply that was in
      // progress. The reload below finds it an owner again; where there is no
      // reload (offline, a chat with no id yet), this does.
      const followHere = () => {
        if (!cancelled && activeId) void followOpenReplyRef.current(activeId);
      };
      try {
        const sessionResponse = await fetch("/api/session", {
          cache: "no-store",
        });
        if (!sessionResponse.ok) {
          // A backend-down status is NOT a sign-out — treat it like the
          // transient failures below and keep the cached transcript.
          const dest = bootstrapFailureDestination(
            sessionResponse.status,
            bootLink,
          );
          if (dest) {
            window.location.replace(dest);
          } else {
            followHere();
          }
          return;
        }
        const sessionData = (await sessionResponse.json()) as {
          email: string;
          expires_at?: number;
          idle_expires_at?: number;
        };
        if (cancelled) return;
        recordSessionDeadlines(sessionData);
        setUserEmail(sessionData.email);
      } catch {
        // Offline / transient: keep showing the cached session; the next
        // return (or the visibility-refresh listener) will try again.
        followHere();
        return;
      }
      // Refresh both sidebar lists (cheap, no chat repaint).
      void refreshConversationsRef.current();
      // Revalidate the conversation the user is looking at. preserveScroll so a
      // reconcile doesn't yank them off wherever the initial rehydration snap
      // (queued below) left them; background so it never flashes the spinner.
      // loadConversation also re-attaches to any turn that is still in flight
      // server-side, so a stream that was aborted on unmount resumes on return.
      const shownId = activeConversationIdRef.current;
      if (isRealConvId(shownId)) {
        void loadConversationRef.current(shownId, {
          preserveScroll: true,
          background: true,
        }).catch(followHere);
      } else {
        followHere();
      }
    };

    // Kick off the nice-to-haves concurrently — they set their own state when
    // they resolve but never block the spinner. loadMcpServerCatalogPreview
    // primes the Tools picker so it renders for new chats too; loadConversation
    // overwrites it with per-conversation enabled state once an existing
    // conversation opens. Both are called through their latest-refs so this
    // mount-once bootstrap keeps `[]` deps.
    // Read the module store directly (not the `restoredSession` state) so this
    // effect keeps `[]` deps. On a warm return the mirror effect has already
    // re-persisted the rehydrated snapshot, so this returns the same data the
    // lazy initializers seeded from; on a cold start it's still null (the
    // mirror effect is gated on `bootstrapped`, false until loadInitialState
    // finishes).
    const restored = readChatSession();
    const warm = restored !== null;
    // On a warm return the active conversation's persona is already restored;
    // flip the guard so a late personas resolution doesn't clobber it with the
    // default (mirrors the cold-start critical-path guard set in
    // loadInitialState).
    if (warm && restored?.activeConversationId) {
      willLoadConversation = true;
    }

    void loadPersonas();
    void loadSkills();
    void loadServerConfig();
    void loadMcpServerCatalogPreviewRef.current();

    if (warm) {
      // Snap the freshly-rehydrated transcript to the latest message on the
      // first commit — returning to chat should land on the newest reply, the
      // same "I just opened this chat" affordance a cold load gives.
      const activeId = restored?.activeConversationId ?? null;
      if (isRealConvId(activeId)) {
        pendingHistoryScrollRef.current = activeId;
      }
      // A persona link starts a fresh chat before the background revalidation
      // reads the active conversation, so it does not reload the old one.
      if (newChatLink && !deepLinkConvId) {
        willLoadConversation = true;
        openNewChatLink();
      }
      void revalidateInBackground();
      // A deep link overrides the rehydrated selection — the user was just
      // sent here to open this specific conversation.
      if (deepLinkConvId) {
        willLoadConversation = true;
        void loadConversationRef.current(deepLinkConvId, {});
      }
      if (teamLink && teamLinkId) {
        const id = teamLinkId;
        void teamLink.then((status) => {
          const route = teamLinkRoute(status);
          if (cancelled || (route !== "boot" && route !== "live")) return;
          willLoadConversation = true;
          void loadConversationRef.current(id, {
            fallbackToTeamChatView: route === "live",
          });
        });
      }
      // A project link followed from another page's sidebar arrives on a
      // warm session too: the same sidebar is on every page, and moving
      // between pages keeps this one's state. Deferred to a microtask so no
      // state is set synchronously inside the effect.
      if (projectLinkId) {
        queueMicrotask(() => {
          if (cancelled) return;
          setTeamChatView(null);
          setProjectHome({ id: projectLinkId, settings: projectLinkSettings || undefined });
        });
      }
    } else {
      void loadInitialState();
    }
    return () => {
      cancelled = true;
    };
    // Mount-once bootstrap: re-running it would re-fetch the session and
    // clobber the active conversation. It calls loadMcpServerCatalogPreview
    // and loadConversation through their latest-refs (see the ref bundle
    // above). initialUserEmail is a per-mount constant (the bootstrap
    // carries it per request) and recoveredConvKey is read once at mount, so
    // listing them keeps exhaustive-deps honest without changing the
    // mount-once behavior.
  }, [initialUserEmail, recoveredConvKey, refreshServerConfig, refreshSkills]);

  // The write sits outside the state updater: an updater must stay pure
  // (StrictMode runs it twice), and a storage that throws (#2002) must not
  // take the toggle down with it.
  const toggleShowStats = () => {
    const next = !showStats;
    setShowStats(next);
    writePref("chat-show-stats", next ? "1" : "0");
  };

  // To the scroller's true end, and the reader counts as at the end from
  // now. Scrolling the end marker into view stopped the transcript's bottom
  // padding short of it, which the follow rule reads as "still reading
  // further up": the next long message was then left below the screen.
  const jumpToLatest = () => {
    requestFollowBottom();
    const scroller = conversationRef.current;
    if (scroller && typeof scroller.scrollTo === "function") {
      scroller.scrollTo({
        top: scroller.scrollHeight,
        behavior: prefersReducedMotion() ? "auto" : "smooth",
      });
    } else {
      streamEndRef.current?.scrollIntoView({ block: "end", behavior: "smooth" });
    }
  };

  const addAttachmentFiles = (files: FileList | null) => {
    if (!files || files.length === 0) return;
    // Screen against the server's per-file cap at pick time so an
    // oversize file is refused with an explanation immediately, not
    // after a full upload round-trip ends in a 413. Files that fit
    // are still attached.
    // `|| DEFAULT` (not ??) also covers a session restored from before
    // this field existed, where the value deserializes as undefined/0.
    const { accepted, error } = screenFilesForUpload(
      Array.from(files),
      serverConfig.uploadMaxBytes || DEFAULT_UPLOAD_MAX_BYTES,
    );
    setAttachmentError(error);
    if (accepted.length === 0) return;
    const additions: PendingAttachment[] = accepted.map((file) => ({
      clientId: crypto.randomUUID(),
      file,
      status: "pending",
      name: file.name,
      size: file.size,
      mime: file.type || "",
    }));
    setPendingAttachments((prev) => [...prev, ...additions]);
  };

  const removePendingAttachment = (clientId: string) => {
    setPendingAttachments((prev) => {
      const next = prev.filter((a) => a.clientId !== clientId);
      // Re-arm the spreadsheet nudge once the composer empties so the
      // next heavy upload can surface the banner again. Previously a
      // synchronous effect watched pendingAttachments.length for this;
      // doing it in the handler keeps the reset off the render path.
      if (next.length === 0) setSpreadsheetNudgeDismissed(false);
      return next;
    });
    setAttachmentError(null);
  };

  // Backend down/restarting during cold bootstrap. The session is still valid
  // (auth is verified locally by the web tier), so this is a wait-and-retry
  // state, not a sign-out — see bootstrapFailure.ts for why redirecting to
  // /login here loops.
  if (backendUnreachable) {
    return (
      <main className="flex h-[100dvh] items-center justify-center px-6">
        <div className="w-full max-w-sm rounded-[1.5rem] border border-[var(--color-border)] bg-[var(--composer-surface)] p-6 text-center shadow-[var(--composer-shadow)]">
          <h1 className="text-[1.25rem] font-semibold text-[var(--color-text-primary)]">
            {tr("Can't reach the chat server")}
          </h1>
          <p className="mt-2 text-[0.875rem] text-[var(--color-text-secondary)]">
            {tr("You're still signed in — the server may be restarting. Try again in a moment.")}
          </p>
          <button
            type="button"
            onClick={() => window.location.reload()}
            className="mt-5 rounded-xl bg-[var(--color-primary-fill)] px-4 py-2.5 text-sm font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)]"
          >
            {tr("Retry")}
          </button>
        </div>
      </main>
    );
  }

  return (
    <div
      // No background of its own: the app-wide --gradient-bg painted on <body>
      // (globals.css) shows through, so rail + main share one continuous surface.
      className={`h-[100dvh] overflow-hidden text-[var(--color-text-primary)] ${sidebarOpen ? "lg:overflow-hidden" : ""}`}
    >
      {/* grid-cols-[minmax(0,1fr)] on mobile: without it the single implicit
          column auto-sizes to max-content of the main column, which can
          exceed the viewport when main's own overflow:hidden lets its grid
          track grow. Explicit minmax(0, 1fr) clamps it. sm: swaps in the
          two-column rail+main layout; the rail column is `auto` so it tracks
          the aside's own width (300px expanded / 4.25rem collapsed strip)
          continuously through the collapse transition. */}
      <div
        className={[
          "grid h-[100dvh] grid-cols-[minmax(0,1fr)] sm:grid-cols-[auto_minmax(0,1fr)]",
        ].join(" ")}
      >
        {/* Dashboard view keeps the sidebar beside the board as its icon
            strip (on a phone it is the drawer, as everywhere). Opened — the
            strip's own expand button, or the header's on a phone — it slides
            in over the board (docs/SIDEBAR.md), with a scrim to dismiss it. It
            takes the rail overlay's own layers (the sidebar layer and its
            scrim, as NavRail.tsx), below every menu and dialog the rail opens
            (the stacking layers in globals.css): above those, the account
            menu and the row menus opened behind it. */}
        {dashboardActive && sidebarOpen ? (
          <button
            type="button"
            aria-label={tr("Close navigation")}
            data-testid="dashboard-rail-scrim"
            className="fixed inset-0 z-(--layer-sidebar-scrim) hidden bg-[var(--color-overlay-strong)] sm:block"
            onClick={() => setSidebarOpen(false)}
          />
        ) : null}
        {/* The slid-in sidebar leaves the page's flow: this holds the strip's
            column so the board does not move under it. */}
        {dashboardActive && sidebarOpen ? (
          <div aria-hidden="true" className="hidden w-[3.75rem] shrink-0 sm:block" />
        ) : null}
        <div
          ref={dashboardRailRef}
          data-dashboard-rail-wrapper=""
          className={dashboardActive && sidebarOpen ? "fixed inset-y-0 left-0 z-(--layer-sidebar) flex" : "contents"}
        >
        <ConversationSidebar
          collapse={dashboardActive ? dashboardCollapse : railCollapse}
          sidebarOpen={sidebarOpen}
          setSidebarOpen={setSidebarOpen}
          branding={branding}
          serverConfig={serverConfig}
          userEmail={userEmail}
          onSignOut={signOut}
          clearConversation={clearConversation}
          sidebarQuery={sidebarQuery}
          setSidebarQuery={setSidebarQuery}
          searchRef={searchRef}
          filterLabels={filterLabels}
          setFilterLabels={setFilterLabels}
          filterNeedsApproval={filterNeedsApproval}
          setFilterNeedsApproval={setFilterNeedsApproval}
          isLoadingHistory={isLoadingHistory}
          conversations={effectiveConversations}
          filteredConversations={filteredConversations}
          activeConversationId={activeConversationId}
          focusedConversationId={focusedConversationId}
          renameSignal={renameSignal}
          loadConversation={loadConversation}
          streamingConvs={streamingConvs}
          togglePin={togglePin}
          chatOrders={chatOrders}
          onReorderChats={accountRole !== undefined && accountRole !== "viewer" ? reorderChats : undefined}
          canPinTeamChats={accountRole !== undefined && accountRole !== "viewer"}
          readOnly={accountRole === "viewer"}
          recentSort={recentSort}
          onRecentSortChange={setRecentSort}
          toggleArchive={requestArchive}
          renameConversation={renameConversation}
          downloadConversation={downloadConversation}
          promoteConversation={promoteConversation}
          savePromptFromConversation={setPromptSaveTarget}
          onOpenPatrols={openPatrolsFor}
          setPendingDeleteConversation={setPendingDeleteConversation}
          setConversationLabels={setConversationLabels}
          openShareDialog={openShareDialog}
          openTransferDialog={(c) => setTransferDialog({ id: c.id, title: c.title })}
          canTransferTeamChats={adminState === "admin"}
          archivedConversations={archivedConversations}
          showArchived={showArchived}
          setShowArchived={setShowArchived}
          setConfirmBulkDelete={setConfirmBulkDelete}
          selectMode={selectMode}
          selectedIds={selectedIds}
          onToggleSelection={toggleConversationSelection}
          onEnterSelectMode={enterSelectMode}
          onExitSelectMode={exitSelectMode}
          onBulkDelete={() => setBulkDeleteConfirm(true)}
          onBulkPin={() => {
            // Completing a bulk action exits select mode (the design's
            // behavior); bulkPatch snapshots the selection synchronously.
            void bulkPatchConversations({ pinned: true });
            exitSelectMode();
          }}
          onBulkAddLabel={(label) => {
            if (label === "") return;
            void bulkPatchConversations({ labels: [label] });
            exitSelectMode();
          }}
          searchShortcut={searchShortcut}
          onCreateProject={() => openNewProjectDialog()}
          onOpenProjectHome={(projectID, settings) => {
            setTeamChatView(null);
            setProjectHome({ id: projectID, settings });
          }}
          onPinProject={(projectID, pinned) =>
            void pinProject(projectID, pinned)
          }
          onNewChatInProject={(projectID) => {
            setTeamChatView(null);
            setProjectHome(null);
            void startProjectChat(projectID);
          }}
          onRenameProject={(projectID, name) =>
            void renameProject(projectID, name)
          }
          onDeleteProject={(projectID) => setPendingProjectDelete(projectID)}
          projects={projects}
          teamSharedChatCounts={teamSharedChatCounts}
          teamSharedConversations={railTeamSharedConversations}
          onSelectTeamSharedConversation={(c) =>
            openTeammateChat(c.id, Boolean(c.multiplayer))
          }
          onMoveToProject={(conversationId, projectID) =>
            void moveConversationToProject(conversationId, projectID)
          }
          activeProjectId={projectHome?.id ?? null}
          projectsLoaded={projectsLoaded}
          teamSharedLoaded={teamSharedLoaded}
          archivedLoaded={archivedLoaded}
          scheduleKindByConv={scheduleKindByConv}
          onSetDashboardView={(dashboard) => {
            if (dashboard !== dashboardActive) toggleDashboardView();
            setSidebarOpen(false);
          }}
        />
        </div>

        {shortcutsOpen ? (
          <KeyboardShortcutsOverlay
            groups={shortcutHelpGroups}
            onClose={() => setShortcutsOpen(false)}
          />
        ) : null}

        {confirmBulkDelete ? (
          <DialogShell
            label={tr("Delete all temporary chats?")}
            scrimLabel={tr("Close delete-all confirmation")}
            onDismiss={() => setConfirmBulkDelete(false)}
            describedBy="delete-temporary-body"
            className="max-w-[26rem] p-5"
          >
            <h2 className="mb-1 text-[1rem] font-semibold text-[var(--color-text-primary)]">
              {tr("Delete all temporary chats?")}
            </h2>
            <div id="delete-temporary-body">
            <p className="mb-4 text-[0.875rem] leading-[1.6] text-[var(--color-text-secondary)]">
              {/* Counts what the server actually deletes: unpinned chats
                  that are NOT filed in a project. Filing is a keep state —
                  a project chat is out of the Temporary list this action
                  clears, and the server exempts it (store.DeleteAllUnpinned)
                  — so counting one here would over-promise a deletion that
                  never happens. */}
              {tCount(
                countDeletedByDeleteAllUnpinned(conversations, scheduleKindByConv),
                "{0} temporary conversation will be deleted. Pinned chats, chats in a project, shared chats and chats with a patrol or timer are kept. This can't be undone.",
                "{0} temporary conversations will be deleted. Pinned chats, chats in a project, shared chats and chats with a patrol or timer are kept. This can't be undone.",
              )}
            </p>
            {/* Always there, and polite: the line arrives after the dialog
                opened (the server is asked then), and a live region that
                already exists is read out when its text lands. Empty, it
                takes no room. */}
            <p aria-live="polite" data-testid="delete-temporary-replying" className="mb-4 text-[0.875rem] leading-[1.6] text-[var(--color-text-secondary)] empty:mb-0">
              {deleteTemporaryReplyNote || null}
            </p>
            </div>
            <div className="flex items-center justify-end gap-2">
              <button
                type="button"
                className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-4 py-2 text-[0.8125rem] font-medium text-[var(--color-text-secondary)] transition hover:bg-[var(--color-overlay-soft)] hover:text-[var(--color-text-primary)]"
                onClick={() => setConfirmBulkDelete(false)}
              >
                {tr("Cancel")}</button>
              <button
                type="button"
                // Waits for the server to say which of the chats are still
                // replying (bounded by RUNNING_REPLIES_DEADLINE_MS), so the line
                // above is complete before anything is deleted.
                disabled={!deleteTemporaryReplies.settled}
                className="rounded-[var(--radius-md)] bg-[var(--color-danger)] px-4 py-2 text-[0.8125rem] font-medium text-[var(--color-surface-1)] transition enabled:hover:opacity-90 disabled:opacity-50"
                onClick={() => {
                  setConfirmBulkDelete(false);
                  // Reports its own failure via the rail toast (see
                  // deleteAllUnpinned); nothing to await here.
                  void deleteAllUnpinned();
                }}
              >
                {deleteTemporaryReplies.settled ? tr("Delete all") : tr("Checking…")}
              </button>
            </div>
          </DialogShell>
        ) : null}

        {/* Multi-select bulk delete confirmation (#279). Shows the exact
            selection count and disables the confirm button for 3 seconds (with
            a visible countdown) to discourage impulsive bulk wipes. Mounted
            only while open so the countdown resets on each invocation. */}
        {bulkDeleteConfirm ? (
          <BulkDeleteConfirmModal
            count={selectedIds.size}
            sharedLoss={bulkSharedLoss()}
            replyNote={bulkDeleteReplyNote}
            checkingReplies={!bulkDeleteReplies.settled}
            scheduleNote={bulkDeleteStopsSchedulesText([...selectedIds].map(scheduleCountFor))}
            onCancel={() => setBulkDeleteConfirm(false)}
            onConfirm={() => {
              setBulkDeleteConfirm(false);
              // Reports its own failure via the rail toast and leaves the
              // selection armed for a retry (see bulkDeleteConversations).
              void bulkDeleteConversations();
            }}
          />
        ) : null}

        {/* The two re-filing confirmations and the rail kebab's project
            deletion (finding #13). All three were window.confirm — the only
            native confirms on this surface: unstyled, titled with the browser
            origin, blocking the whole tab, unable to render the project or the
            team as anything but characters in a string, and unable to hold the
            second action their own copy promises. The copy is unchanged. */}
        {pendingMove ? (
          <MoveChatConfirmDialog
            confirm={pendingMove.confirm}
            ownerEmail={userEmail}
            onCancel={() => setPendingMove(null)}
            onConfirm={() => {
              const req = pendingMove;
              setPendingMove(null);
              void applyMoveToProject(req.conversationId, req.projectID);
            }}
            onPinAndConfirm={() => {
              const req = pendingMove;
              setPendingMove(null);
              // The escape hatch for the sentence's own promise: the chat
              // leaves the project (so retention can reach it) but is pinned
              // (so retention keeps it). Pinned only once the move actually
              // stuck — a rejected move leaves the chat exactly as it was,
              // rather than silently pinning a chat that never left. The
              // retention sweep is hourly, so the ordering costs nothing.
              // togglePin flips the current value, so a chat that is already
              // pinned is left alone.
              void (async () => {
                if (
                  !(await applyMoveToProject(req.conversationId, req.projectID))
                )
                  return;
                const conv = conversations.find(
                  (c) => c.id === req.conversationId,
                );
                if (!conv || conv.pinned) return;
                if (await togglePin(conv)) return;
                // The move committed and the pin did not, which is exactly the
                // expiring state this action promises to avoid. It cannot be
                // rolled back silently — re-filing the chat would undo what the
                // user asked for — so say which half happened and leave the
                // one-click fix in their hands.
                showRailError(
                  tr("Removed from the project, but pinning failed — this chat can expire. Pin it from its ⋮ menu."),
                );
              })();
            }}
          />
        ) : null}

        {pendingProjectDelete ? (
          <DeleteProjectConfirmDialog
            projectId={pendingProjectDelete}
            projectName={
              projects.find((x) => x.id === pendingProjectDelete)?.name
            }
            onCancel={() => setPendingProjectDelete(null)}
            onConfirm={() => {
              const id = pendingProjectDelete;
              setPendingProjectDelete(null);
              void deleteProject(id);
            }}
          />
        ) : null}

        {projectsModal ? (
          <ProjectsModal
            userEmail={userEmail}
            onClose={closeProjectsModal}
            onStartChat={(id) => void startProjectChat(id)}
            initialCreate={projectsModal.create}
            initialSelectedId={projectsModal.selectId}
            // One "New project" and one "Project settings" everywhere (B27,
            // B26–B31): the modal hands off to them instead of its own form.
            onNewProject={() => openNewProjectDialog()}
            onEditProject={(id) => {
              setProjectsModal(null);
              setTeamChatView(null);
              setProjectHome({ id, settings: true });
            }}
          />
        ) : null}

        {newProjectDialog ? (
          <NewProjectDialog
            team={myTeam}
            isAdmin={myTeamAdmin}
            teamPreselected={newProjectDialog.teamPreselected}
            moveChat={newProjectDialog.moveChat}
            onClose={() => setNewProjectDialog(null)}
            onCreate={createProjectFromDialog}
          />
        ) : null}

        {/* Project settings (owner only) — opened from the project home's
            gear and the rail project menu, both via projectHome.settings. */}
        {projectHome?.settings &&
        projectHomeProject &&
        projectHomeProject.owner_email === userEmail ? (
          <ProjectSettingsDialog
            key={projectHomeProject.id}
            project={projectHomeProject}
            myTeam={myTeam}
            isAdmin={myTeamAdmin}
            onClose={() =>
              setProjectHome((cur) => (cur ? { ...cur, settings: false } : cur))
            }
            onSave={(patch) => updateProject(projectHomeProject.id, patch)}
            onTransfer={(toEmail) =>
              transferProject(projectHomeProject.id, toEmail)
            }
            onDelete={() => {
              const id = projectHomeProject.id;
              const name = projectHomeProject.name;
              setProjectHome(null);
              void deleteProject(id).then((ok) => {
                if (ok)
                  notify({
                    message: tr("{0} was deleted. Its chats are now temporary.", [name]),
                  });
              });
            }}
          />
        ) : null}

        <RailErrorNotice ref={railErrorNotice} />

        {memories.promoteMemoryId ? (
          <MemoryPromoteDialog
            id={memories.promoteMemoryId}
            teamSharedProjects={teamSharedProjects}
            promoteMemoryToProject={memories.promoteMemoryToProject}
            onCancel={() => memories.setPromoteMemoryId(null)}
          />
        ) : null}

        {memories.memoryManagerOpen ? (
          <MemoryManagerDialog
            mem={memories}
            activeMemoryView={activeMemoryView}
            activeProjectForMemory={activeProjectForMemory}
            activeProjectOwner={
              activeProjectForMemory
                ? (projects.find((p) => p.id === activeProjectForMemory.id)
                    ?.owner_email ?? "")
                : ""
            }
            teamSharedProjects={teamSharedProjects}
            userEmail={userEmail}
            onSuggestionsResolved={(ids, outcome) =>
              setConvMessages(currentConvKey, (messages) =>
                ids.reduce((acc, id) => patchMemoryProposal(acc, id, (p) => ({ ...p, ...outcome })), messages),
              )
            }
            onMemoryEdited={(id, content) =>
              setConvMessages(currentConvKey, (messages) => patchAutoSavedMemory(messages, id, (m) => ({ ...m, content })))
            }
            onMemoryDeleted={(id) =>
              setConvMessages(currentConvKey, (messages) => patchAutoSavedMemory(messages, id, (m) => ({ ...m, undone: true })))
            }
          />
        ) : null}

        {confirmSummarize ? (
          <DialogShell
            label={tr("Summarize earlier messages?")}
            scrimLabel={tr("Close summarize confirmation")}
            onDismiss={() => setConfirmSummarize(false)}
            describedBy="summarize-confirm-body"
            className="max-w-[26rem] p-5"
          >
            <h2 className="mb-1 text-[1rem] font-semibold text-[var(--color-text-primary)]">
              {tr("Summarize earlier messages?")}
            </h2>
            <p id="summarize-confirm-body" className="mb-4 text-[0.875rem] leading-[1.6] text-[var(--color-text-secondary)]">
              {tr("Long chats cost more and can run out of room. This replaces earlier messages with a short summary so the chat can keep going. The original messages fold away under a banner, and you can open them again anytime.")}
            </p>
            <div className="flex items-center justify-end gap-2">
              <button
                type="button"
                className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-4 py-2 text-[0.8125rem] font-medium text-[var(--color-text-secondary)] transition hover:bg-[var(--color-overlay-soft)] hover:text-[var(--color-text-primary)]"
                onClick={() => setConfirmSummarize(false)}
              >
                {tr("Cancel")}</button>
              <button
                type="button"
                className="rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-4 py-2 text-[0.8125rem] font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)]"
                onClick={() => {
                  setConfirmSummarize(false);
                  void summarizeConversation();
                }}
              >
                {tr("Summarize")}
              </button>
            </div>
          </DialogShell>
        ) : null}

        {transferDialog ? (
          <TransferChatDialog
            conversationId={transferDialog.id}
            title={transferDialog.title}
            onClose={() => setTransferDialog(null)}
            onTransferred={(id, result) => {
              void dropTransferredConversation(id).then(() => {
                // An admin who transferred a teammate's chat to themselves
                // now owns it: it belongs in their own list.
                if (result.ownerEmail.trim().toLowerCase() === userEmail.trim().toLowerCase()) {
                  void refreshConversations();
                }
              });
            }}
          />
        ) : null}

        {shareDialog ? (
          <ShareDialog
            conversation={
              conversations.find((c) => c.id === shareDialog.id) ??
              archivedConversations.find((c) => c.id === shareDialog.id) ??
              teamSharedConversations.find((c) => c.id === shareDialog.id) ??
              null
            }
            project={
              // Resolved from whichever list holds the chat — the dialog opens
              // for archived conversations too, and reading only the active
              // list left the project blank (and the move affordance wrong)
              // for exactly those.
              projects.find(
                (p) =>
                  p.id ===
                  ((
                    conversations.find((c) => c.id === shareDialog.id) ??
                    archivedConversations.find((c) => c.id === shareDialog.id) ??
                    teamSharedConversations.find((c) => c.id === shareDialog.id)
                  )?.project_id ?? ""),
              ) ?? null
            }
            myTeam={myTeam}
            isAdmin={myTeamAdmin}
            isOwner={
              shareDialog.id === activeConversationId
                ? isActiveConversationOwner
                : conversations.some((c) => c.id === shareDialog.id) ||
                  archivedConversations.some((c) => c.id === shareDialog.id)
            }
            teamSharedProjects={teamSharedProjects}
            error={shareError}
            busy={shareBusy}
            copied={shareLinkCopied}
            buildShareUrl={buildShareUrl}
            onCreateLink={(c) => void shareConversation(c)}
            onCopyLink={(url) => {
              void copyText(url).then(setShareLinkCopied);
            }}
            onStopLink={(c) => void unshareConversation(c)}
            onShareWithTeam={(c, checklist) =>
              setTeamShared(c, true, checklist)
            }
            onStopSharingWithTeam={(c) => setTeamShared(c, false)}
            // Stays open after the move: the dialog re-renders in the shared
            // state (A5) with the team link one click away.
            onMoveAndShare={(c, projectID) => moveAndShareWithTeam(c, projectID)}
            onMultiplayerChange={(convId, mpState) => {
              const patch = (c: ConversationSummary): ConversationSummary =>
                c.id === convId
                  ? {
                      ...c,
                      multiplayer: mpState.multiplayer,
                      team_visible: mpState.team_visible,
                      multiplayer_participants: mpState.participants,
                      multiplayer_excluded: mpState.excluded,
                    }
                  : c;
              setConversations((cur) => cur.map(patch));
              setArchivedConversations((cur) => cur.map(patch));
              setTeamSharedConversations((cur) => cur.map(patch));
            }}
            // A1b: New project with the team preselected; on create the chat
            // moves in and is shared (the New project dialog owns that).
            onCreateSharedProject={(c) => {
              setShareError(null);
              setShareDialog(null);
              openNewProjectDialog({
                teamPreselected: true,
                moveChat: { id: c.id, title: c.title },
              });
            }}
            // A2: the project home opens with "Share <project> with <team>?"
            // already up, naming this chat as the next step (B14).
            onShareProjectFirst={(c, projectID) => {
              setShareError(null);
              setShareDialog(null);
              setTeamChatView(null);
              setProjectHome({
                id: projectID,
                shareFirst: { conversationId: c.id, title: c.title },
              });
            }}
            // "Manage in Sources" and the share toast's "Manage": Sources
            // with this chat's group open and scrolled into view (#05).
            onManageInSources={(c, projectID) => {
              setShareError(null);
              setShareDialog(null);
              setTeamChatView(null);
              setProjectHome({ id: projectID, sourcesFocus: c.id });
            }}
            onClose={() => {
              setShareError(null);
              setShareDialog(null);
            }}
          />
        ) : null}

        {promptSaveTarget ? (
          <SavePromptDialog
            key={promptSaveTarget.id}
            conversationId={promptSaveTarget.id}
            conversationTitle={promptSaveTarget.title}
            onClose={() => {
              setPromptSaveTarget(null);
              void refreshSkills();
            }}
          />
        ) : null}
        {downloadTarget ? (
          <DownloadChatDialog
            key={downloadTarget.id}
            conversationTitle={downloadTarget.title}
            onDownload={(options) => runDownload(downloadTarget, options)}
            onClose={() => setDownloadTarget(null)}
          />
        ) : null}
        {/* B33 / B34: deleting or archiving a SHARED chat ends its
            teammates' access, so each says so first with the shared-file
            count. Archiving a Multiplayer chat that is not shared with a
            team asks too (its participants lose access). A private chat
            keeps today's delete confirm (below) and archives without one. */}
        {pendingDeleteConversation &&
        sharedChatById(pendingDeleteConversation.id) ? (
          <SharedChatLossConfirmDialog
            kind="delete"
            conversationId={pendingDeleteConversation.id}
            chatTitle={pendingDeleteConversation.title}
            team={audienceForChat(sharedChatById(pendingDeleteConversation.id))}
            replyNote={pendingDeleteReplyNote}
            scheduleNote={pendingDeleteScheduleNote}
            busy={isDeletingConversation}
            checking={!pendingDeleteReplies.settled}
            onCancel={() => setPendingDeleteConversation(null)}
            onConfirm={() => void confirmDeleteConversation()}
          />
        ) : null}
        {pendingSharedArchive ? (
          <SharedChatLossConfirmDialog
            kind="archive"
            conversationId={pendingSharedArchive.id}
            chatTitle={pendingSharedArchive.title}
            team={audienceForChat(pendingSharedArchive)}
            multiplayerOnly={!pendingSharedArchive.team_visible}
            replyNote={archiveReplyNote}
            checking={!archiveReplies.settled}
            onCancel={() => setPendingSharedArchive(null)}
            onConfirm={() => {
              const conv = pendingSharedArchive;
              setPendingSharedArchive(null);
              void toggleArchive(conv, true);
            }}
          />
        ) : null}
        {pendingDeleteConversation &&
        !sharedChatById(pendingDeleteConversation.id) ? (
          <DialogShell
            label={tr("Delete chat?")}
            scrimLabel={tr("Close delete confirmation")}
            onDismiss={() => setPendingDeleteConversation(null)}
            describedBy="delete-chat-body"
            className="max-w-[25rem] p-5"
          >
            <div className="mb-4 grid gap-2">
              <h2 className="text-[1rem] font-semibold text-[var(--color-text-primary)]">
                {tr("Delete chat?")}
              </h2>
              <div id="delete-chat-body">
              <p className="text-[0.875rem] leading-[1.6] text-[var(--color-text-secondary)]">
        {rich("Are you sure you want to delete “{0}”?", <strong>{pendingDeleteConversation.title}</strong>)}
      </p>
              {/* Always there, and polite: the server's answer lands after
                  the dialog opened, and is read out then. Empty, it takes
                  no room. */}
              <p aria-live="polite" data-testid="delete-chat-replying" className="mt-2 text-[0.875rem] leading-[1.6] text-[var(--color-text-secondary)] empty:mt-0">
                {pendingDeleteReplyNote || null}
              </p>
              {pendingDeleteScheduleNote ? (
                <p data-testid="delete-chat-schedules" className="mt-2 text-[0.875rem] leading-[1.6] text-[var(--color-text-secondary)]">
                  {pendingDeleteScheduleNote}
                </p>
              ) : null}
              </div>
            </div>

            <div className="flex items-center justify-end gap-2">
              <button
                className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-4 py-2 text-[0.8125rem] font-medium text-[var(--color-text-secondary)] transition hover:bg-[var(--color-overlay-soft)] hover:text-[var(--color-text-primary)]"
                type="button"
                onClick={() => setPendingDeleteConversation(null)}
              >
                {tr("Cancel")}</button>
              <button
                className="rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-4 py-2 text-[0.8125rem] font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)] disabled:opacity-50"
                type="button"
                // Waits (at most RUNNING_REPLIES_DEADLINE_MS) for the server to
                // say whether the chat is still replying.
                disabled={isDeletingConversation || !pendingDeleteReplies.settled}
                onClick={() => void confirmDeleteConversation()}
              >
                {isDeletingConversation
                  ? tr("Deleting…")
                  : pendingDeleteReplies.settled
                    ? tr("Delete")
                    : tr("Checking…")}
              </button>
            </div>
          </DialogShell>
        ) : null}

        <main
          className="flex min-h-0 min-w-0 flex-col overflow-hidden"
          suppressHydrationWarning
        >
          {/* Shared top header (#169): "Chat" on the left, the chat's header
              controls (search, shortcuts, memories, details) right-aligned —
              the same bordered bar the Operations Center renders. */}
          {dashboardActive ? (
            <DashboardHud
              title={activeConversationId ? title : tr("New dashboard")}
              status={dashboardStatus}
              panelCount={board?.panels.length ?? 0}
              mobilePane={dashboardPane}
              setMobilePane={setDashboardPane}
              onExit={toggleDashboardView}
              onApprovals={showDashboardApprovals}
              onSidebar={() => setSidebarOpen(true)}
            />
          ) : (
          <PageTopBar
            title={tr("Chat")}
            onMenu={() => setSidebarOpen(true)}
            actions={
              <>
                {!fullPageOverlay ? (
                  <button
                    aria-label={tr("Open dashboard view")}
                    data-testid="dashboard-enter"
                    data-tip-bottom={tr("Dashboard view ({0})", ["D"])}
                    type="button"
                    onClick={toggleDashboardView}
                    className="group/tbtn dash-enter hidden h-11 items-center justify-center gap-1.5 rounded-md px-2.5 text-[var(--color-text-muted)] transition hover:bg-[var(--color-overlay-soft)] hover:text-[var(--color-accent)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] sm:inline-flex sm:h-8 sm:rounded-full sm:border sm:border-[var(--color-border-strong)] sm:px-3"
                  >
                    <Icon
                      name="grid"
                      className="size-4 transition motion-safe:group-hover/tbtn:rotate-90"
                    />
                    <span className="hidden text-[0.75rem] font-semibold sm:inline">
                      {tr("Dashboard")}
                    </span>
                  </button>
                ) : null}
                <button
                  aria-label={tr("Keyboard shortcuts")}
                  className="group/tbtn hidden size-11 items-center justify-center rounded-md text-[var(--color-text-muted)] transition hover:bg-[var(--color-overlay-soft)] hover:text-[var(--color-accent)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] sm:inline-flex sm:size-8"
                  data-tip-bottom={tr("Keyboard shortcuts")}
                  data-tip-align="end"
                  data-testid="shortcuts-button"
                  type="button"
                  onClick={() => setShortcutsOpen(true)}
                >
                  <Icon
                    name="keyboard"
                    className="size-5 transition motion-safe:group-hover/tbtn:scale-110"
                  />
                </button>
              </>
            }
          />
          )}

          {/* Active conversation name (#169): a heading at the top of the chat
              content area, left-aligned to the "Chat" header label, carrying the
              existing rename-on-click affordance + the lockdown badge. A new/empty
              chat (no active conversation) shows no name — the empty-state hero in
              the transcript stands in. Hidden while a project home is open (the
              home has its own header; the chat underneath stays mounted). */}
          {activeConversationId && !fullPageOverlay && !dashboardActive ? (
            <div className="flex min-w-0 items-center gap-2 px-4 pt-3 sm:px-6">
              {renamingTitleDraft !== null ? (
                <input
                  ref={renameTitleInputRef}
                  aria-label={tr("Rename chat")}
                  disabled={isSavingTitle}
                  value={renamingTitleDraft}
                  onChange={(e) => setRenamingTitleDraft(e.target.value)}
                  onFocus={(e) => e.currentTarget.select()}
                  onBlur={async () => {
                    const draft = renamingTitleDraft;
                    if (!activeConversationId || draft === null) return;
                    const trimmed = draft.trim();
                    if (!trimmed || trimmed === title) {
                      setRenamingTitleDraft(null);
                      return;
                    }
                    setIsSavingTitle(true);
                    try {
                      await renameConversation(activeConversationId, trimmed);
                    } finally {
                      // renameConversation reports its own failure; whatever
                      // happens, the input must not stay disabled.
                      setIsSavingTitle(false);
                      setRenamingTitleDraft(null);
                    }
                  }}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") {
                      e.preventDefault();
                      titleFocusBack();
                      e.currentTarget.blur();
                    } else if (e.key === "Escape") {
                      e.preventDefault();
                      titleFocusBack();
                      setRenamingTitleDraft(null);
                    }
                  }}
                  className="min-w-0 flex-1 rounded-md border border-[var(--color-accent)] bg-transparent py-1 pl-0 pr-1.5 text-[1.0625rem] font-semibold text-[var(--color-text-primary)] outline-none sm:text-[1.25rem]"
                />
              ) : isActiveConversationOwner ? (
                <h2 className="min-w-0">
                  <button
                    ref={titleButtonRef}
                    type="button"
                    title={tr("Click to rename")}
                    onClick={() => setRenamingTitleDraft(title)}
                    className="block min-w-0 max-w-full cursor-text truncate rounded-md py-1 pr-1.5 text-left text-[1.0625rem] font-semibold text-[var(--color-text-primary)] transition hover:bg-[var(--color-overlay-soft)] sm:text-[1.25rem]"
                  >
                    {title}
                  </button>
                </h2>
              ) : (
                <h2 className="min-w-0 truncate py-1 pr-1.5 text-[1.0625rem] font-semibold text-[var(--color-text-primary)] sm:text-[1.25rem]">
                  {title}
                </h2>
              )}
              {isLockdown ? (
                <StatusChip
                  tone="accent"
                  className="shrink-0"
                  title={tr("Lockdown chat — sandboxed container, restricted models")}
                >
                  <span className="inline-flex items-center gap-1">
                    <Icon name="lock" className="size-3" />
                    <span className="hidden sm:inline">{tr("Lockdown")}</span>
                  </span>
                </StatusChip>
              ) : null}
              {/* Sharing entry point (#12): the visibility chip ("Only you",
                  "Shared with <team>", "Public link") and a Share button, on
                  every chat — the header is the one surface still on screen
                  while you type (finding #4), so who can read this chat is
                  stated here and both controls open the dialog that changes
                  it. */}
              {activeConversation ? (
                <ChatShareControls
                  conversation={activeConversation}
                  team={activeChatTeamAudience}
                  onOpen={() => openShareDialog(activeConversation)}
                  hideShareButton
                />
              ) : null}
              {sidePanel.controls?.openList ? (
                <button
                  type="button"
                  data-testid="chat-header-made"
                  title={tr("Everything made in this chat")}
                  aria-pressed={sidePanel.target?.kind === "list"}
                  onClick={sidePanel.target?.kind === "list" ? sidePanel.controls.close : sidePanel.controls.openList}
                  className="inline-flex h-[1.625rem] shrink-0 items-center gap-1.5 rounded-full border border-[var(--color-border)] px-2.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:border-[var(--color-accent)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] aria-pressed:border-[var(--color-border-strong)] aria-pressed:text-[var(--color-text-primary)]"
                >
                  <Icon name="layers" className="size-3" />
                  {tr("Made here")}
                </button>
              ) : null}
            </div>
          ) : null}

          {/* A note an administrator pinned to this chat (ADR-0117). It is not
              in the history, so the assistant never reads it. */}
          {activeAdminNote && activeConversationId && !fullPageOverlay && !dashboardActive ? (
            <div className="px-4 pt-2 sm:px-6">
              <AdminNoteBanner
                key={`${activeConversationId}:${activeAdminNote.version}`}
                note={activeAdminNote}
                onAcknowledge={() => acknowledgeAdminNote(activeConversationId, activeAdminNote.version)}
              />
            </div>
          ) : null}

          {/* A temporary chat inside its warning window says how long it has
              left, and offers the keep action, where the person is reading. */}
          {expiringActiveChat && !isStreaming && !fullPageOverlay && !dashboardActive ? (
            <div className="px-4 pt-2 sm:px-6">
              <ExpiringChatBanner
                daysLeft={expiringActiveChat.daysLeft}
                ttlDays={retention.ttlDays}
                onPin={() => void togglePin(expiringActiveChat.conversation)}
              />
            </div>
          ) : null}

          {/* B20: a teammate's branch says where it came from, and links back
              to the owner's live chat only while that is still shared. */}
          {activeBranchOrigin && !fullPageOverlay && !dashboardActive ? (
            <div className="px-4 pt-2 sm:px-6">
              <BranchOriginBanner
                origin={activeBranchOrigin}
                onOpenSource={(id, route) =>
                  openTeammateChat(id, route === "live")
                }
              />
            </div>
          ) : null}

          {/* Project home replaces the chat content while open — the rail's
              project rows and kebab land here. */}
          {projectHomeProject && !teamChatView ? (
            <ProjectHome
              key={projectHomeProject.id}
              project={projectHomeProject}
              chats={conversations.filter(
                (c) => c.project_id === projectHomeProject.id,
              )}
              userEmail={userEmail}
              isOwner={projectHomeProject.owner_email === userEmail}
              // Settings render as ProjectSettingsDialog (below, owner only);
              // the home's gear and visibility pill just ask for it.
              onOpenSettings={() =>
                setProjectHome((cur) =>
                  cur && cur.id === projectHomeProject.id
                    ? { ...cur, settings: true }
                    : cur,
                )
              }
              onBack={() => setProjectHome(null)}
              liveTeamChats={teamSharedConversations}
              onOpenTeamChat={(conversationId) => {
                const isMp = teamSharedConversations.some(
                  (c) => c.id === conversationId && Boolean(c.multiplayer),
                );
                if (isMp) {
                  void loadConversation(conversationId, {
                    fallbackToTeamChatView: true,
                  });
                } else {
                  setTeamChatView(conversationId);
                }
              }}
              onOpenMultiplayerChat={(conversationId) => {
                const live = teamSharedConversations.find(
                  (c) => c.id === conversationId,
                );
                if (live && !live.multiplayer) {
                  setTeamChatView(conversationId);
                  return;
                }
                void loadConversation(conversationId, {
                  fallbackToTeamChatView: true,
                });
              }}
              onOpenChat={(conversationId) => {
                setProjectHome(null);
                setTeamChatView(null);
                void loadConversation(conversationId);
              }}
              onNewChat={(afterCreate) => {
                setProjectHome(null);
                void startProjectChat(projectHomeProject.id, afterCreate);
              }}
              shareFirst={projectHome?.shareFirst}
              sourcesFocus={projectHome?.sourcesFocus}
              onOpenShareDialog={(conversationId) => {
                const conv = conversations.find((c) => c.id === conversationId);
                if (conv) openShareDialog(conv);
              }}
              onManageSources={(conversationId) => {
                const projectID = projectHomeProject.id;
                setTeamChatView(null);
                setProjectHome({ id: projectID, sourcesFocus: conversationId });
              }}
              onChatsChanged={() => void refreshConversations()}
              onSaveInstructions={(instructions) =>
                updateProject(projectHomeProject.id, { instructions })
              }
              myTeam={myTeam}
              onUpdateSettings={(patch) =>
                updateProject(projectHomeProject.id, patch)
              }
            />
          ) : null}

          {teamChatView ? (
            <TeamChatViewer
              key={teamChatView}
              conversationId={teamChatView}
              onBack={() => setTeamChatView(null)}
              onBranched={(newConversationId) => {
                // The reader lands in THEIR copy, not back on the read-only
                // view they just forked.
                setTeamChatView(null);
                setProjectHome(null);
                void refreshConversations();
                void loadConversation(newConversationId);
              }}
              onOpenProject={(projectID) => {
                setTeamChatView(null);
                setProjectHome({ id: projectID });
              }}
              onOpenBranch={(conversationId) =>
                void loadConversation(conversationId)
              }
            />
          ) : null}

          {/* A team link that did not open (B22 / B23). Below the viewer and
              the project home in priority, so opening either from here
              covers it; opening a conversation clears it. */}
          {teamLinkNotice && !teamChatView && !projectHomeProject ? (
            <TeamLinkNotice
              notice={teamLinkNotice}
              onOpenProject={(projectID) => {
                setTeamLinkNotice(null);
                setProjectHome({ id: projectID });
              }}
            />
          ) : null}

          {/* Chat content — transcript scrolls, composer pins to the bottom.
              grid-cols-[minmax(0,1fr)] clamps the single column to the container
              width so rich content can't bleed past the right edge on mobile;
              min-w-0 descendants still scroll wide children internally. */}
          {/* Dashboard view (docs/DASHBOARD-VIEW.md) puts the board beside
              this column and narrows the column to a rail. The wrapper is
              always rendered (display: contents outside dashboard view) so
              toggling the view never remounts the transcript or composer. */}
          <div className={dashboardActive ? "dash-shell" : sidePanel.target ? "side-shell" : "contents"}>
          {board ? (
            <DashboardBoard
              className={dashboardPane === "chat" ? "max-lg:hidden" : ""}
              panels={board.panels}
              // Panel positions index cardMessages: the loaded messages
              // follow the cards older than them.
              summaryIndex={
                summaryIndex >= 0
                  ? cardMessages.length - messages.length + summaryIndex
                  : preludeRetiredCount(heldWindow) || -1
              }
              liveMessageIndex={isStreaming ? cardMessages.length - 1 : -1}
              storageScope={dashboardConvId ?? currentConvKey}
              submissions={dashboardGenUi?.submissions ?? new Map()}
              replies={dashboardGenUi?.replies ?? new Map()}
              onSubmit={(text, onUnsent, onHeld, stillHeld, model, card) => {
                if (sendsPaused) return Promise.resolve(false);
                return submitPrompt(text, { fromCard: true, onUnsent, onHeld, stillHeld, model, ...card });
              }}
              onResumeHeld={resumeHeldCardSend}
              updatePrefs={updateBoardPrefs}
              onStarter={(text) => {
                if (sendsPaused) return;
                setPrompt(text);
                setDashboardPane("chat");
                window.setTimeout(() => promptRef.current?.focus(), 60);
              }}
              maximized={dashboardFocus}
              setMaximized={setDashboardFocus}
            />
          ) : null}
          <DashboardTranscriptContext.Provider value={dashboardTranscript}>
          <SidePanelContext.Provider value={sidePanel.controls}>
          <div
            className={[
              "grid min-h-0 min-w-0 flex-1 grid-cols-[minmax(0,1fr)] grid-rows-[minmax(0,1fr)_auto] gap-2 overflow-hidden px-3 pb-3 pt-2",
              dashboardActive
                ? "dash-rail sm:gap-3 sm:px-4 sm:pb-4"
                : "sm:gap-3 sm:px-6 sm:pb-5 lg:px-8 xl:px-10",
              dashboardActive && dashboardPane === "board" ? "max-lg:hidden" : "",
              fullPageOverlay ? "hidden" : "",
            ].join(" ")}
          >
            <OutputShareContext.Provider value={outputShareMarkers}>
            <WithheldFilesContext.Provider value={withheldFiles}>
            <ConnectorNamesContext.Provider value={connectorNameMap}>
            <DefaultAccountLabelsContext.Provider value={defaultAccountLabelMap}>
            <ChatSchedulesContext.Provider value={activeSchedules}>
            <ChatTranscript
              conversationRef={conversationRef}
              streamEndRef={streamEndRef}
              promptRef={promptRef}
              isLoadingHistory={isLoadingHistory}
              isLockdown={isLockdown}
              messages={messages}
              finishingTurn={liveTurn?.finishing ?? false}
              cardMessages={cardMessages}
              earlierMessages={
                !heldWindow
                  ? "none"
                  : earlierLoad?.convId === currentConvKey
                    ? earlierLoad.state
                    : "available"
              }
              onLoadEarlier={() => void loadEarlierMessages(currentConvKey)}
              approvalJumpRequest={approvalJumpRequest}
              pills={pills}
              activePillId={activePillId}
              setActivePillId={(id) => {
                if (sendsPaused) return;
                setActivePillId(id);
              }}
              submitPrompt={async (text, opts) => {
                if (sendsPaused) return false;
                const targetConv = realConvId(currentConvKey) ?? currentConvKey;
                const ok = await submitPrompt(text, opts);
                if (ok) {
                  cancelLocalPendingAutoSubmits(targetConv);
                }
                return ok;
              }}
              resumeHeldCardSend={resumeHeldCardSend}
              setPrompt={(next) => {
                if (sendsPaused) return;
                setPrompt(next);
              }}
              isSummarizing={isSummarizing && summarizeConvId === activeConversationId}
              summarizeStartedAt={
                summarizeConvId === activeConversationId ? summarizeStartedAt : null
              }
              summarizeStream={summarizeConvId === activeConversationId ? summarizeStream : ""}
              summarizeError={summarizeError}
              summaryIndex={summaryIndex}
              summaryExpanded={summaryExpanded}
              setSummaryExpanded={setSummaryExpanded}
              setConfirmSummarize={setConfirmSummarize}
              showStats={showStats}
              crossfadingMessageIds={crossfadingMessageIds}
              currentConvKey={currentConvKey}
              realConvId={realConvId}
              isStreaming={isStreaming}
              lastUserMessageId={lastTurn.userId}
              lastAssistantMessageId={lastTurn.replyId}
              editLastUserSignal={editLastUserSignal}
              lockdownAllowedModels={serverConfig.lockdownAllowedModels}
              lockdownOnly={serverConfig.lockdownOnly}
              selectedModel={selectedModel}
              isConversationOwner={isActiveConversationOwner}
              viewerEmail={userEmail}
              patchConvMessages={setConvMessages}
              resendBlocked={resendBlocked}
              resendUserMessage={resendUserMessage}
              retryLastUserMessage={retryLastUserMessage}
              followApprovalResume={(convId, executing) =>
                void followApprovalResume(
                  convId,
                  executing ? approvalResumeFollowExecutingMs : approvalResumeFollowSettledMs,
                )
              }
              onSchedulesChanged={(convId) => {
                // The approval's answer carries no schedules, and the
                // patrol.updated the approved action publishes reaches only
                // a tab following a turn in flight, so re-read them, as the
                // Patrol bar's own actions do with their answers.
                refreshSchedules(convId);
                patrolsChanged();
              }}
              regenerateLastAssistant={regenerateLastAssistant}
              branchFromMessage={branchFromMessage}
              savePromptFromMessage={savePromptFromMessage}
              loadMemories={memories.loadMemories}
              memoryProject={activeProjectForMemory}
              memoryTeamProjects={memoryTeamProjects}
              inTeam={Boolean(myTeam)}
              memoryTeamChatsByDefault={
                !isLockdown && (serverConfig.teamChatsSharedByDefault || teamChatsSharedByDefault)
              }
              setSelectedModel={selectModelExplicitly}
              modelCatalog={modelCatalog}
              onMcpServersUpdated={(enabledOptional) => {
                const enabledSet = new Set(enabledOptional.map((n) => n.toLowerCase()));
                setMcpServers((curr) =>
                  curr.map((s) =>
                    s.always_on ? s : { ...s, enabled: enabledSet.has(s.name.toLowerCase()) },
                  ),
                );
              }}
              uiAutoSubmits={activeUIAutoSubmits}
              onPauseAutoSubmit={handlePauseAutoSubmit}
              onAutoSubmitDue={handleAutoSubmitDue}
            />
            </ChatSchedulesContext.Provider>
            </DefaultAccountLabelsContext.Provider>
            </ConnectorNamesContext.Provider>
            </WithheldFilesContext.Provider>
            </OutputShareContext.Provider>

            <section className="motion-safe:animate-pop-up-base relative z-10 pb-[calc(env(safe-area-inset-bottom,0px)+0.35rem)] sm:pb-4">
              {showJumpToLatest ? (
                // Anchored to the composer section's TOP edge, not the
                // viewport bottom, so it always sits just above the form
                // regardless of how the toolbar wraps. The earlier
                // "viewport bottom + 6.25rem" approach overlapped the
                // textarea on iPhone-class widths once the toolbar
                // wrapped onto a second row.
                <div className="pointer-events-none absolute -top-12 right-3 z-20 flex justify-end sm:-top-14 sm:right-6 lg:right-8">
                  <button
                    aria-label={tr("Jump to latest")}
                    data-tip-top={tr("Jump to latest")}
                    className="pointer-events-auto inline-flex size-11 items-center justify-center rounded-full border border-[var(--color-border-strong)] bg-[var(--gradient-surface-elevated)] text-[var(--color-text-primary)] shadow-[var(--shadow-md)] backdrop-blur transition hover:border-[var(--color-accent)] hover:text-[var(--color-white)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
                    type="button"
                    onClick={jumpToLatest}
                  >
                    <Icon name="arrow-up" className="size-4 rotate-180" />
                  </button>
                </div>
              ) : null}
              <div className="mx-auto mb-1 w-full max-w-[53rem] px-1 sm:mb-1.5 sm:px-0">
                {showStats ? (
                  <ConversationTotalsChip
                    messages={messages}
                    earlier={heldWindow?.earlierTotals ?? null}
                    usage={contextUsage}
                  />
                ) : null}
              </div>
              {modelError ? (
                <div
                  role="alert"
                  className="mx-auto mb-1 w-full max-w-[53rem] rounded-[0.9rem] border border-[var(--color-danger)] bg-[color-mix(in_srgb,var(--color-danger)_10%,transparent)] px-3 py-2 text-[0.75rem] text-[var(--color-danger)] sm:mb-1.5"
                >
                  {modelError.message}{" "}
                  <a
                    href={modelError.modelsUrl}
                    target="_blank"
                    rel="noreferrer noopener"
                    className="underline"
                  >
                    {modelError.modelsUrl.startsWith("/")
                      ? tr("Provider settings")
                      : tr("Browse models")}
                  </a>
                  {" · "}
                  <button
                    type="button"
                    className="underline"
                    onClick={() => setModelPickerOpen(true)}
                  >
                    {tr("Choose a model")}
                  </button>
                </div>
              ) : null}
              {activeConversationId &&
              livePatrols.length > 0 &&
              (!patrolBarHidden || pendingApprovalCount > 0) ? (
                <PatrolBanner
                  schedules={livePatrols}
                  isAutoApprove={isAutoApprove}
                  approvalMode={approvalMode}
                  isStreaming={isStreaming}
                  pendingApprovals={pendingApprovalCount}
                  onChangeApprovalMode={isActiveConversationOwner ? requestApprovalModeChange : undefined}
                  onRunNow={(id) => void handleRunPatrolNow(id)}
                  onTogglePause={(id, status) =>
                    void handleTogglePausePatrol(id, status)
                  }
                  onHide={hidePatrolBar}
                  onReview={reviewPendingApproval}
                />
              ) : null}
              {patrolsOpen ? (
                <PatrolsDialog
                  conversationId={activeConversationId}
                  schedules={livePatrols}
                  approvalMode={approvalMode}
                  canChangeApprovalMode={isActiveConversationOwner}
                  onRequireAutonomousAccept={requireAutonomousAccept}
                  onChangeApprovalMode={requestApprovalModeChange}
                  canCreate={!isLockdown}
                  barShown={!patrolBarHidden}
                  onSetBarShown={(shown) => {
                    const id = activeConversationId;
                    clearPatrolHideHint();
                    if (id && !isPendingKey(id)) setPatrolBarHidden(id, !shown);
                  }}
                  pendingApprovals={pendingApprovalCount}
                  onReview={reviewPendingApproval}
                  isStreaming={isStreaming}
                  initialPrompt={prompt}
                  onRunNow={handleRunPatrolNow}
                  onTogglePause={handleTogglePausePatrol}
                  onRemove={handleCancelPatrol}
                  onSave={handleSavePatrol}
                  onStart={async (input) => {
                    const ok = await handleStartPatrol(input);
                    if (ok !== false && prompt.trim() && input.prompt === prompt.trim()) {
                      setPrompt("");
                    }
                    // A chat not yet created asks the assistant to set the
                    // patrol up in its first turn, so there is no schedule to
                    // list yet: close the dialog and let that turn show.
                    const convId = activeConversationId;
                    if (ok !== false && (!convId || isPendingKey(convId))) setPatrolsOpen(false);
                    return ok;
                  }}
                  error={patrolError}
                  onDismissError={() => setPatrolError(null)}
                  onClose={() => {
                    setPatrolError(null);
                    setPatrolsOpen(false);
                  }}
                />
              ) : null}
              {/* The running turn's numbers are details: the default view shows
                  the outcome. The control to finish early is in the composer
                  either way. */}
              {showStats && isStreaming && liveTurn?.progress ? (
                <RunningTurnBar
                  progress={liveTurn.progress}
                  finishing={liveTurn.finishing}
                  calls={messages.at(-1)?.role === "assistant" ? messages.at(-1)?.toolCalls : undefined}
                />
              ) : null}
              {isStreaming && liveTurn?.finishFailed ? (
                <p role="alert" className="mx-auto mb-1 w-full max-w-[53rem] px-1 text-xs text-[var(--color-danger)]">
                  {tr("Couldn’t ask the assistant to finish. Try again.")}
                </p>
              ) : null}
              {activeConversationId ? (
                <QueuedInputs
                  items={queuedInputs.get(activeConversationId) ?? []}
                  onRemove={(inputId) =>
                    void removeQueuedInput(activeConversationId, inputId)
                  }
                  onSendNow={(inputId) => sendNowQueuedInput(activeConversationId, inputId)}
                  assistantName={personaLabel(selectedPersona || defaultPersona, userPersonas)}
                />
              ) : null}
              <Composer
                dashboardView={dashboardActive}
                onToggleDashboardView={fullPageOverlay ? undefined : toggleDashboardView}
                cancelRecovery={cancelRecovery}
                onOpenPatrols={() => {
                  clearPatrolHideHint();
                  setPatrolError(null);
                  setPatrolsOpen(true);
                }}
                activePatrolCount={livePatrols.length}
                armedPatrolCount={activePatrolCount}
                patrolsOpen={patrolsOpen}
                patrolBarHidden={patrolBarHidden && livePatrols.length > 0}
                patrolAttention={pendingApprovalCount > 0 && livePatrols.length > 0}
                patrolChipLabel={patrolChipLabel}
                patrolHiddenHint={
                  patrolHideHintConv !== null && patrolHideHintConv === activeConversationId
                }
                onUndoHidePatrolBar={undoHidePatrolBar}
                prompt={prompt}
                setPrompt={(next) => {
                  if (sendsPaused) return;
                  setPrompt(next);
                }}
                promptPlaceholder={promptPlaceholder}
                promptRef={promptRef}
                submitPrompt={async (text) => {
                  if (sendsPaused) return false;
                  const targetConv = realConvId(currentConvKey) ?? currentConvKey;
                  const ok = await submitPrompt(text);
                  if (ok) {
                    cancelLocalPendingAutoSubmits(targetConv);
                  }
                  return ok;
                }}
                sealed={isLockdown}
                isAutoApprove={isAutoApprove}
                toggleAutoApprove={isActiveConversationOwner ? toggleAutoApprove : undefined}
                approvalMode={approvalMode}
                onChangeApprovalMode={isActiveConversationOwner ? requestApprovalModeChange : undefined}
                isConversationOwner={isActiveConversationOwner}
                isStreaming={isStreaming}
                budgetNotice={budgetNotices.get(currentConvKey) ?? null}
                onDismissBudgetNotice={() => dismissBudgetNotice(currentConvKey)}
                isUploadingAttachments={isUploadingAttachments}
                isDraggingOver={isDraggingOver}
                setIsDraggingOver={setIsDraggingOver}
                dragCounterRef={dragCounterRef}
                fileInputRef={fileInputRef}
                addAttachmentFiles={addAttachmentFiles}
                pendingAttachments={pendingAttachments}
                attachmentError={attachmentError}
                uploadSizeWarning={uploadSizeWarning}
                removePendingAttachment={removePendingAttachment}
                spreadsheetNudge={spreadsheetNudge}
                setSpreadsheetNudgeDismissed={setSpreadsheetNudgeDismissed}
                personas={personas}
                defaultPersona={defaultPersona}
                userPersonas={userPersonas}
                selectedPersona={selectedPersona}
                setSelectedPersona={selectPersonaExplicitly}
                personaPickerOpen={personaPickerOpen}
                setPersonaPickerOpen={setPersonaPickerOpen}
                personaPickerRef={personaPickerRef}
                selectedModel={selectedModel}
                setSelectedModel={selectModelExplicitly}
                selectedModelLabel={selectedModelLabel}
                selectedModelPrices={selectedModelPrices}
                selectedModelFree={selectedModelFree}
                modelError={modelError}
                modelCatalog={modelCatalog}
                modelPickerRef={modelPickerRef}
                modelInputRef={modelInputRef}
                skills={skills}
                mcpServers={mcpServers}
                mcpPickerOpen={mcpPickerOpen}
                setMcpPickerOpen={setMcpPickerOpen}
                mcpPickerRef={mcpPickerRef}
                isLoadingMcpServers={isLoadingMcpServers}
                loadMcpServerCatalog={loadMcpServerCatalog}
                toggleMcpServer={toggleMcpServer}
                setMcpServersEnabled={setMcpServersEnabled}
                mcpCategories={mcpCategories}
                mcpAccountGroups={mcpAccountGroups}
                applyMcpServerRows={applyMcpServerRows}
                appName={branding.app_name}
                isAdmin={adminState === "admin"}
                setMcpServerAccount={setMcpServerAccount}
                activeConversationId={activeConversationId}
                messages={messages}
                contextUsage={contextUsage}
                isSummarizing={isSummarizing}
                compactToastVisible={compactToastVisible}
                setConfirmSummarize={setConfirmSummarize}
                activeConversationIdRef={activeConversationIdRef}
                abortControllersRef={abortControllersRef}
                isPendingKey={isPendingKey}
                onStopPressed={(convKey) =>
                  cancelLocalPendingAutoSubmits(realConvId(convKey) ?? convKey)
                }
                onOpenShare={() => void openShareFromComposer()}
                shareConversation={
                  // While another chat opens the composer speaks for no chat:
                  // neither the one being left nor a new chat's default
                  // (a branch starts Only you, whatever that default says).
                  openingChat
                    ? null
                    : (activeConversation ??
                      ((serverConfig.teamChatsSharedByDefault ||
                        teamChatsSharedByDefault) &&
                      myTeam &&
                      !isLockdown
                        ? { multiplayer: true, team_visible: true }
                        : null))
                }
                shareTeam={activeChatTeamAudience}
                shareBusy={sendsPaused}
                onOpenMemories={memories.openMemoryManager}
                showDetails={showStats}
                onToggleShowDetails={toggleShowStats}
                onFinishTurn={
                  finishableConvId ? () => void finishTurn(finishableConvId) : undefined
                }
                finishingTurn={liveTurn?.finishing ?? false}
                finishTurnReady={liveTurn?.turnId !== undefined}
              />
            </section>
          </div>
          </SidePanelContext.Provider>
          </DashboardTranscriptContext.Provider>
          {sidePanel.target && sidePanel.controls ? (
            <SidePanel
              target={sidePanel.target}
              email={sidePanel.email}
              chart={sidePanel.chart}
              fileRevision={sidePanel.fileRevision}
              storageScope={dashboardConvId ?? currentConvKey ?? ""}
              made={{ convId: sidePanel.convId, emails: sidePanel.emails, charts: sidePanel.charts }}
              canOpenFile={sidePanel.controls.canOpenFile}
              onOpenFile={sidePanel.controls.openFile}
              onOpenChart={sidePanel.controls.openChart}
              onOpenList={sidePanel.controls.openList}
              onOpenEmail={sidePanel.controls.openEmail}
              onGoToCard={messages.some((m) => m.approvals?.some((a) => a.id === sidePanel.email?.email.id)) ? goToApprovalCard : null}
              onClose={sidePanel.controls.close}
            />
          ) : null}
          </div>
        </main>
      </div>
      <AutonomousRiskModal
        open={autonomousRiskOpen}
        onClose={() => {
          pendingAutonomousConfirmRef.current = null;
          setAutonomousRiskOpen(false);
        }}
        onAccepted={() => {
          applyLocalAutonomousAccepted(true);
          setAutonomousRiskOpen(false);
          const fn = pendingAutonomousConfirmRef.current;
          pendingAutonomousConfirmRef.current = null;
          fn?.();
        }}
      />
    </div>
  );
}
