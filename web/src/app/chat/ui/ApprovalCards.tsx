import { localizeError } from "@/app/lib/i18n/errors";
import { rich } from "@/app/lib/i18n/rich";
import { formatList, getLanguage, tCount } from "@/app/lib/i18n";
import { t as tr } from "@/app/lib/i18n";
// Approval / email-preview card cluster extracted from chat-experience.tsx
// (slice 4 of #169). These cards turn a pending Approval (send/preview email,
// run bash, suggest the advanced model) into the inline action card the user
// resolves from the transcript. Memory suggestions are MemoryProposalGroup.tsx.
// The cluster is self-contained: each card POSTs its decision to
// the conversation REST endpoints and reports the resolved state back
// through callbacks — it never reaches into ChatExperience's mutable closure
// state. Moving it here is a pure relocation; behavior, markup, class names,
// and the data-testid / data-approval-id / data-tool attributes are
// byte-identical to the in-module originals.

import type { ReactNode } from "react";
import { useCallback, useContext, useEffect, useId, useRef, useState } from "react";
import {
  currentAdvancedModel,
  labelForModel,
} from "@/app/lib/modelAliases";
import {
  type Approval,
  type ApprovalProgress,
  type ApprovalStatus,
  approvalIsExecuting,
  approvalProgressText,
  type ApprovalOutcomePayload,
  approvalStatusFromOutcome,
  isPreviewCard,
  OUTCOME_UNKNOWN_PREFIX,
  parseApprovalNarrowed,
  parsePrivateChoice,
  resultCardFromOutcome,
} from "./history";
import {
  coversOnlyText,
  leftOutOf,
  narrowedApproveLabel,
  narrowedSummary,
  selectedCountText,
  useNarrowing,
} from "./approvalNarrowing";
import { applyAllText, approvalToolLabel, ConnectorNamesContext, DefaultAccountLabelsContext, knownConnectorLabel, mcpToolServer } from "./approvalToolLabel";
import { Icon } from "./Icon";
import { SidePanelContext } from "./sidepanel/context";
import { useApprovalProgressPoll } from "./useApprovalProgressPoll";
import { EmailSendResult } from "./ToolChips";
import { asEmailAnswered, parseEmailSendPayload, readEmailSendAnswer } from "./emailSendAnswer";
import {
  beginEmailDraft,
  emailDraftTakesFocus,
  emailDraftTookFocus,
  parseEmailCopies,
  EMAIL_EDIT_FIELDS,
  type EmailDraft,
  emailDraftChanges,
  emailDraftWasSent,
  type EmailEdit,
  type EmailEditField,
  parseEmailEdit,
  setEmailDraft,
  useEmailDraft,
} from "./emailEdit";
import { useDisabledKeepsFocus } from "@/hooks/use-disabled-keeps-focus";
import { EmailCopies, EmailEditActions, EmailEditFields, EmailEditUnsent, EmailFieldList } from "./EmailEditForm";
import { type EmailGrantChoice, emailGrantChoices, type EmailGrantScope } from "./emailGrant";
import {
  EmailGrantGiven,
  EmailGrantHeld,
  EmailGrantNotWithPrivate,
  type EmailGrantPick,
  EmailGrantPicker,
  EmailGrantReceipt,
  pickedEmailGrant,
} from "./EmailGrants";
import {
  ApprovalCardDetails,
  ApprovalCardItems,
  ApprovalReadableBody,
  DetailsPanel,
  DetailsToggle,
  EyebrowCountdown,
  ReadablePendingRecords,
} from "./ApprovalReadableCard";
import { ApprovalResultCardView } from "./ApprovalResultCard";
import { approvalRecordView, recordTitles } from "./approvalRecord";
import { conversationApiPath, conversationApprovalApiUrl } from "@/app/lib/conversationApiUrl";
import { StatusChip, type StatusTone } from "@/app/shared/ui/StatusChip";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { formatTimeLeft } from "@/app/shared/lib/timeLeft";
import { cadenceZone, cronInZone } from "@/app/shared/lib/cadenceZone";
import { ZoneName } from "@/app/shared/ui/ZoneName";
import { cardText } from "./cardText";
import { describeCronExpression } from "@/app/shared/lib/cron";
import { ChatSchedulesContext, chatPatrolCard, parseChatPatrolSummary } from "./chatPatrolCard";
import { sendToSignIn } from "@/app/shared/lib/sessionExpired";
import { cn } from "@/lib/utils";

// Preview viewport presets for the inline email preview. These mirror the
// widths real clients render at — 375px ≈ iPhone portrait, 700px is the
// canonical desktop email width (matches the design-system viewer we
// lifted this pattern from). Anything wider than ~800 is unrealistic for
// real email clients, so we don't expose it.
export type PreviewViewport = "mobile" | "desktop";
const PREVIEW_WIDTHS: Record<PreviewViewport, number> = {
  mobile: 375,
  desktop: 700,
};

// "inbox" swaps the stage background (not the email body) to mimic how a
// given email reads against a light vs dark client chrome. We deliberately
// do NOT try to simulate Outlook/Gmail's forced color inversion — that
// needs same-origin iframe scripting, which conflicts with the sandbox
// attribute we rely on for safety.
export type PreviewInbox = "light" | "dark";

// useApprovalCountdown ticks once a second while a pending approval carries a
// future expires_at (#225), returning the seconds remaining and whether the
// deadline has lapsed. The SERVER-side sweep is the real enforcement; this is
// the visual countdown plus an at-expiry disable so the user can't click Send
// on a card the server is about to auto-deny. expires_at from the server is the
// ground truth — local clock skew only shifts the displayed mm:ss slightly.
export function useApprovalCountdown(
  expiresAt: number | undefined,
  status: ApprovalStatus,
  executing?: boolean,
): { remaining: number | null; expired: boolean } {
  const hasDeadline =
    typeof expiresAt === "number" && expiresAt > 0 && status === "pending" && !executing;
  const [remaining, setRemaining] = useState<number | null>(null);
  // Mirrors BulkDeleteConfirmModal's lint-clean countdown: read the clock and
  // call setState only inside the interval callback (never synchronously in the
  // effect body, never during render). The server-sent expires_at is the source
  // of truth, so a brief local clock skew only shifts the displayed m:ss. The
  // sub-second poll makes the first tick appear promptly.
  useEffect(() => {
    if (!hasDeadline || expiresAt === undefined) return undefined;
    const tick = () =>
      setRemaining(Math.max(0, expiresAt - Math.floor(Date.now() / 1000)));
    const id = window.setInterval(tick, 250);
    return () => window.clearInterval(id);
  }, [hasDeadline, expiresAt]);
  // Mask the (possibly stale) stored value to null whenever there's no live
  // deadline, so a resolved card never shows a leftover countdown.
  const active = hasDeadline ? remaining : null;
  return { remaining: active, expired: active !== null && active <= 0 };
}

// approvalTimeLeft is the inline countdown's figure: m:ss inside the last
// hour, hours and minutes above it ("23h 59m" for a card that waits a day,
// not "1439:28"), days and hours past a day (a chat can let a card wait up to
// a week).
function approvalTimeLeft(totalSeconds: number): string {
  if (totalSeconds >= 3600) return formatTimeLeft(totalSeconds);
  const m = Math.floor(totalSeconds / 60);
  const s = totalSeconds % 60;
  return `${m}:${s.toString().padStart(2, "0")}`;
}

// ApprovalSeatBadge names the credential account an approved MCP call will run
// under (#167). An approval card outlives the turn that staged it, and the
// server reopens that turn's {server, account} seat to execute it — so when the
// turn was on a named account, the user is told which one BEFORE they click
// Send. The default seat renders nothing: there is no ambiguity to resolve —
// unless the chat runs this connector as several accounts
// (docs/MULTI-ACCOUNT-CHATS.md), when a card that names no account would be
// the one card the user has to guess about, so the default is named as well.
// It reads "Sending as …" on the email card; the generic action card passes
// action="run" ("Runs as …") since not every critical tool sends anything.
// Each reading is one whole message, so a language can order its words.
export function ApprovalSeatBadge({ server, account, action = "send" }: {
  server?: string;
  account?: string;
  action?: "send" | "run";
}) {
  const names = useContext(ConnectorNamesContext);
  const defaultLabels = useContext(DefaultAccountLabelsContext);
  if (!server) return null;
  const defaultLabel = account ? undefined : defaultLabels.get(server);
  if (!account && !defaultLabel) return null;
  // The connector by its human name when one is known ("on Index
  // Exchange"), as the apply-all checkbox names it; the id, as code,
  // otherwise. An id and an account label are not words: translate="no".
  const named = knownConnectorLabel(server, names);
  const where = named ? named : <span className="font-mono" translate="no">{server}</span>;
  return (
    <div
      data-testid="approval-seat"
      className="flex items-center gap-1.5 text-[0.72rem]"
      style={{ color: "var(--color-card-text-muted)" }}
    >
      <span>
        {account
          ? rich(action === "run" ? "Runs as {0} on {1}" : "Sending as {0} on {1}", <span className="font-mono" translate="no">{account}</span>, where)
          : rich(action === "run" ? "Runs as {0} (default account) on {1}" : "Sending as {0} (default account) on {1}", defaultLabel, where)}
      </span>
    </div>
  );
}

// ApplyAllText is the batch-approval checkbox's label: the tool in words
// ("every Index Exchange “Execute plan” request"), never its raw id.
function ApplyAllText({ approval }: { approval: Approval }) {
  const names = useContext(ConnectorNamesContext);
  return <>{applyAllText(approvalToolLabel(approval.tool, approval.mcpServer, names, approval.mcpAccount))}</>;
}

// isEmailApprovalTool gates the email-shaped card. It used to be the implicit
// FALLBACK for every tool without a tailored card, so a bundle-declared pages
// deploy rendered as "Send this email?" / "Email sent ✓" — exactly the wrong
// copy on the one card class whose job is saying what is about to happen.
// Non-email tools now get GenericActionCard below.
function isEmailApprovalTool(tool: string): boolean {
  return tool === "preview_email" || tool === "send_email" || tool.endsWith("_send_email");
}

/**
 * Every card ApprovalCard renders, named by the card: a tool fleet has a card
 * of its own for, the generic action card (every other tool, chat_patrol's
 * readable card and a describer's included), and the email card (a send or a
 * preview). ApprovalCard chooses by it, so a new card is a new kind, and
 * ApprovalCards.records.test.tsx, which reads every kind, fails until the new
 * card reads a record (a call that ran without asking) as the others do
 * (approvalRecord.ts).
 */
export type ApprovalCardKind =
  | "bash"
  | "suggest_advanced_model"
  | "schedule_task"
  | "manage_tasks"
  | "enable_mcp_connectors"
  | "generic"
  | "email";

/** The card ApprovalCard renders for a call of `tool`. */
export function approvalCardKind(tool: string): ApprovalCardKind {
  switch (tool) {
    case "bash":
    case "suggest_advanced_model":
    case "schedule_task":
    case "manage_tasks":
    case "enable_mcp_connectors":
      return tool;
  }
  return isEmailApprovalTool(tool) ? "email" : "generic";
}

// isTimedOutApproval recognizes an auto-denied card by the server's stable
// "Approval timed out" result prefix (shared with the expiry sweep and the
// expired-click resolution) so the card can offer Ask again.
function isTimedOutApproval(approval: Approval): boolean {
  return approval.status === "rejected" && (approval.resultText ?? "").startsWith("Approval timed out");
}

// isSupersededApproval recognizes a card a newer call to the same tool
// replaced: by the server's stored result (store.SupersedePendingApprovals)
// or, on a tab that watched it happen, the text useTurnStream gave it.
function isSupersededApproval(approval: Approval): boolean {
  const text = approval.resultText ?? "";
  return (
    approval.status === "rejected" &&
    (text.startsWith("Superseded by a newer call") || text === tr("Superseded by a newer call."))
  );
}

// actionLabel splits an mcp_<server>_<tool> name into a humanized action
// ("Deploy page") and its server ("pages") for the generic card's header.
// Native tools have no server half and humanize whole.
export function actionLabel(
  tool: string,
  mcpServer?: string,
  mcpAccount?: string,
  names?: ReadonlyMap<string, string>,
): { action: string; server?: string } {
  // The action in words comes from the same label the apply-all checkbox
  // uses (approvalToolLabel), so a card names its tool one way. `server` is
  // the raw connector id, for the code-styled call line; mcpAccount keeps a
  // named seat's id out of the action. `names` (the chat's connectors)
  // splits an older row with no mcpServer the way the checkbox does.
  const server = mcpToolServer(tool, mcpServer, names);
  const { action } = approvalToolLabel(tool, server, names, mcpAccount);
  return server ? { action, server } : { action };
}

// askAgainPrompt is the canned user turn the Ask-again affordance submits: a
// timed-out approval's only recovery used to be composing "please try that
// again" by hand — the agent must re-stage (the old card's claim is spent and
// its args may be stale), so one click asks it to.
export function askAgainPrompt(approval: Approval, names?: ReadonlyMap<string, string>): string {
  const { action, server } = actionLabel(approval.tool, approval.mcpServer, approval.mcpAccount, names);
  const what = server ? `${action.toLowerCase()} (${approval.tool})` : action.toLowerCase();
  return tr("The approval card for {0} timed out before I could act on it. Please stage it again — I'm ready to review it now.", [what]);
}

// AskAgainButton renders the one-click recovery on a timed-out card. Kept a
// quiet secondary control: the card already explains what happened.
function AskAgainButton({ approval, onAskAgain }: {
  approval: Approval;
  onAskAgain?: (approval: Approval) => void;
}) {
  if (!onAskAgain) return null;
  return (
    <div className="mt-2">
      <button
        type="button"
        data-testid="approval-ask-again"
        className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)]"
        onClick={() => onAskAgain(approval)}
      >
        {tr("Ask again")}
      </button>
    </div>
  );
}

// ApprovalRawCallArgs renders summary.raw_args (the call's own arguments,
// credentials hidden, on a card whose summary.args describe the call in words).
export function ApprovalRawCallArgs({ rows }: { rows: { key: string; value: string }[] }) {
  if (rows.length === 0) return null;
  return (
    <div data-testid="approval-raw-args" className="grid gap-0.5 break-words text-[0.75rem] text-[var(--color-text-secondary)]">
      {rows.map((row) => (
        <div key={row.key} className="min-w-0">
          <span className="font-mono text-[var(--color-card-text-muted)]">{row.key}: </span>
          <span className="break-all font-mono">{row.value}</span>
        </div>
      ))}
    </div>
  );
}

// ApprovalCountdown renders the inline "Auto-denying in 23h 59m" / "in m:ss"
// line (approvalTimeLeft) (or the
// timed-out notice once the deadline passes). Renders nothing when the approval
// has no deadline (remaining === null), preserving the prior no-timeout UI.
export function ApprovalCountdown({
  remaining,
  expired,
}: {
  remaining: number | null;
  expired: boolean;
}) {
  if (remaining === null) return null;
  return (
    <div
      data-testid="approval-countdown"
      className="flex items-center gap-1.5 text-[0.72rem]"
      style={{ color: expired ? "var(--color-danger-text)" : "var(--color-card-text-muted)" }}
    >
      {expired ? (
        <span>{tr("⏱ Timed out — the action was not taken.")}</span>
      ) : (
        <span>
          {rich("⏱ Auto-denying in {0}", <span className="font-mono">{approvalTimeLeft(remaining)}</span>)}
        </span>
      )}
    </div>
  );
}

// ApprovalSubmitError renders the reason the last Approve/Deny click did not
// reach the server — a non-2xx or a dropped connection. The card stays pending
// and its buttons re-enable, because the server still holds the approval open:
// marking the card "failed" locally (which this used to do) removed the only
// way to answer it while the agent kept waiting, and the countdown eventually
// auto-denied an action the user had already tried to approve. Only a
// server-reported terminal status moves the card out of pending.
// describeSubmitFailure turns a non-2xx approval POST into the one line the
// card shows. The status is always there; the body is included when it is a
// short plain sentence (the API's error strings), skipped when it is empty or
// a page of HTML from a proxy.
//
// A 401 is the one failure a retry can never fix: the browser session lapsed
// (ADR-0064 — one day absolute, twelve hours idle) while the card sat open, so
// every click answered "Unauthorized … Try again". It starts the sign-in
// navigation instead; the approval is still pending server-side and waits for
// the user to come back.
export async function describeSubmitFailure(response: Response): Promise<string> {
  if (response.status === 401) {
    return sendToSignIn();
  }
  let body = "";
  try {
    body = (await response.text()).trim();
  } catch {
    // Body unreadable — the status alone still says what happened.
  }
  const short = body.length > 0 && body.length <= 200 && !body.startsWith("<");
  return short
    ? tr("Couldn't submit your decision (HTTP {0}): {1}", [response.status, localizeError(body)])
    : tr("Couldn't submit your decision (HTTP {0}).", [response.status]);
}

export function ApprovalSubmitError({
  message,
  running,
}: {
  message: string | null;
  running?: string | null;
}) {
  return (
    <>
      {running ? (
        <p
          role="status"
          data-testid="approval-still-running"
          className="text-[0.72rem] leading-[1.45]"
          style={{ color: "var(--color-text-secondary)" }}
        >
          {running}
        </p>
      ) : null}
      {message ? (
        <p
          role="alert"
          data-testid="approval-submit-error"
          className="text-[0.72rem] leading-[1.45]"
          style={{ color: "var(--color-danger-text)" }}
        >
        {rich("{0} Try again.", message)}
      </p>
      ) : null}
    </>
  );
}

// A claimed approval that is still running is not a new consent: no deny,
// edit, apply-all, or expiry countdown. "Check result" is the TUI's
// `/approve <id>` — an idempotent fetch of the outcome.
function ApprovalExecutingControls({
  progress,
  submitting,
  submitError,
  onCheck,
  onStop,
  stopping = false,
}: {
  progress?: ApprovalProgress;
  submitting: "send" | "cancel" | null;
  submitError: string | null;
  onCheck: () => void;
  // A tool in critical_tool_stop (docs/APPROVAL-STOP.md): Stop asks the
  // server to stop the call after its current item, unless the call has
  // already finished (the status says so, never that a stop was delivered).
  // Absent = no Stop button.
  onStop?: () => void;
  stopping?: boolean;
}) {
  const stopHintId = useId();
  return (
    <div className="mt-3 flex flex-col gap-2" data-testid="approval-executing">
      {progress ? <ApprovalProgressBar progress={progress} /> : null}
      {stopping ? (
        <p data-testid="approval-stopping" role="status" className="text-[0.75rem] text-[var(--color-text-secondary)]">
          {tr("Stop requested: unless the call had already finished, its server is asked to stop after its current item. The result says what ran.")}
        </p>
      ) : null}
      <div className="flex flex-wrap items-center gap-2">
        <button
          type="button"
          data-testid="approval-check-result"
          className="w-fit rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-3 py-1.5 text-[0.75rem] font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)] disabled:opacity-50"
          disabled={submitting !== null}
          onClick={onCheck}
        >
          {submitting === "send" ? tr("Checking…") : tr("Check result")}
        </button>
        {onStop && !stopping ? (
          <>
            <button
              type="button"
              data-testid="approval-stop"
              aria-describedby={stopHintId}
              className="w-fit rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50"
              disabled={submitting !== null}
              onClick={onStop}
            >
              {submitting === "cancel" ? tr("Stopping…") : tr("Stop")}
            </button>
            <span id={stopHintId} className="text-[0.72rem] text-[var(--color-card-text-muted)]">
              {tr("Asks the server to stop after its current item; the result says what ran.")}
            </span>
          </>
        ) : null}
      </div>
      <ApprovalSubmitError
        message={submitError}
        running={tr("This action is still running. Check result to see the outcome without running it again.")}
      />
    </div>
  );
}

// ApprovalProgressBar shows how far a running approved call has got, from the
// MCP progress its server reported (docs/APPROVAL-PROGRESS.md): a bar when the
// server knows the total, and "12 of 24 · message". Display only.
export function ApprovalProgressBar({ progress }: { progress: ApprovalProgress }) {
  const pct = progress.total ? Math.min(100, Math.round((progress.progress / progress.total) * 100)) : null;
  return (
    <div data-testid="approval-progress" className="flex min-w-0 flex-col gap-1">
      {pct !== null ? (
        <div
          role="progressbar"
          aria-label={tr("Progress")}
          aria-valuemin={0}
          aria-valuemax={100}
          aria-valuenow={pct}
          className="h-1.5 w-full overflow-hidden rounded-full bg-[var(--color-overlay-soft)]"
        >
          <div className="h-full rounded-full bg-[var(--color-progress)] transition-[width]" style={{ width: `${pct}%` }} />
        </div>
      ) : null}
      <span data-testid="approval-progress-text" className="min-w-0 break-words text-[0.72rem] text-[var(--color-text-secondary)]">
        {approvalProgressText(progress)}
      </span>
    </div>
  );
}

// ApprovalResult renders the text a resolved approval came back with.
//
// This existed four times in this file with three different treatments. Only the
// bash card capped and wrapped it; the email and advanced-model cards used a bare
// <p> with no wrapping at all, and the schedule card wrapped without a cap. Nobody
// expected an *email* result to be long — until one carried a 4 KB Pages deploy
// payload, and the card rendered it unwrapped and unbounded: JSON clipped mid-token
// at the card edge, no scrollbar, filling the viewport.
//
// A tool result is arbitrary text of arbitrary length, so there is one treatment:
// monospace, capped height with its own scroll, and break-all — because minified
// JSON offers no break opportunities and break-words alone will not wrap it.
function ApprovalResult({ text }: { text: string }) {
  if (!text) return null;
  if (text.startsWith(OUTCOME_UNKNOWN_PREFIX)) {
    return (
      <>
        <p data-testid="approval-outcome-unknown" className="mt-2 text-[0.78rem] text-[var(--color-text-primary)]">
          {tr("This action may have taken effect. Check whether it did before running it again.")}
        </p>
        <ApprovalResult text={text.slice(OUTCOME_UNKNOWN_PREFIX.length).trim()} />
      </>
    );
  }
  return (
    <pre
      data-testid="approval-result"
      className="mt-2 max-h-60 min-w-0 max-w-full overflow-auto whitespace-pre-wrap break-all rounded-md bg-[var(--color-surface-inset)] p-2 text-[0.72rem] leading-[1.45] text-[var(--color-card-text-muted)]"
      style={{ fontFamily: "var(--font-code)" }}
    >
      {text}
    </pre>
  );
}

// openEmailText is the result of an email that may have been sent, with the
// provider's answer cut down to its reason: the answer itself is JSON.
function openEmailText(text: string): string {
  if (!text.startsWith(OUTCOME_UNKNOWN_PREFIX)) return text;
  const payload = parseEmailSendPayload(text.slice(OUTCOME_UNKNOWN_PREFIX.length).trim());
  if (!payload) return text;
  const { status, reason } = readEmailSendAnswer(payload);
  const why = [status ? `HTTP ${status}` : "", reason].filter(Boolean).join(": ");
  return why ? `${OUTCOME_UNKNOWN_PREFIX}\n\n${why}` : text;
}

// EmailApprovalOutcome renders a resolved email approval's result. The send
// tool answers with a provider JSON payload, and this card used to dump it raw
// under "Email sent ✓" — which read as an error to the non-technical users the
// approval flow exists for. When the result parses as that payload, reuse the
// transcript chip's humanized treatment (status badge, warnings count, raw
// payload behind a "Delivery details" disclosure); anything else — network
// error strings, a cancelled send's note — keeps the raw view, which is the
// honest form for text we can't summarize.
function EmailApprovalOutcome({ text, failed }: { text: string; failed: boolean }) {
  const payload = parseEmailSendPayload(text);
  if (!payload) return <ApprovalResult text={text} />;
  return (
    <div className="mt-2 min-w-0 max-w-full">
      <EmailSendResult result={payload} isErr={failed} raw={text} />
    </div>
  );
}

export function ApprovalCard({
  approval: settled,
  conversationId,
  onResolved,
  onModelSwitched,
  onSwitchAndRetry,
  onAskAgain,
  onResumeExpected,
  onRetryFailed,
  onMcpServersUpdated,
}: {
  approval: Approval;
  conversationId: string;
  onResolved: (next: Approval) => void;
  // A result card's "Retry failed (N)" (docs/APPROVAL-RESULT-CARDS.md). The
  // caller submits retryFailedPrompt(approval, keys) as a user turn, so the
  // agent stages the retry for a new approval; nothing runs from the click.
  onRetryFailed?: (approval: Approval, keys: string[]) => void | Promise<void | boolean>;
  // The server answered resume: this card's tool resumes after approval
  // (docs/RESUME-AFTER-APPROVAL.md), so fleet will start a turn on its own —
  // now (the card settled) or once the still-executing call lands.
  onResumeExpected?: (executing: boolean) => void;
  // suggest_advanced_model only: callback fired after the server confirms
  // the conversation has been pinned to a new model. Lets the caller sync
  // its local selectedModel state without a refetch.
  onModelSwitched?: (model: string) => void;
  // suggest_advanced_model only: fired AFTER onModelSwitched when the user
  // picked "Switch & retry". The caller is expected to re-submit the
  // prior user turn under the newly-pinned model.
  // Receives the model the conversation was just pinned to: the retry must
  // send it explicitly, because the caller's selected-model state has not
  // re-rendered yet and would resend (and re-pin) the old model.
  onSwitchAndRetry?: (model: string) => void | Promise<void>;
  // Fired when the user clicks Ask again on a timed-out card. The caller
  // submits askAgainPrompt(approval) as a user turn so the agent re-stages.
  onAskAgain?: (approval: Approval) => void;
  // enable_mcp_connectors only: sync the conversation's enabled optional MCP
  // connectors into the Tools picker when the user approves the card.
  onMcpServersUpdated?: (enabledOptional: string[]) => void;
}) {
  // A send its provider refused reads as failed: title, frame and result agree.
  const approval = asEmailAnswered(settled);
  const [submitting, setSubmitting] = useState<"send" | "cancel" | null>(null);
  // Why the last resolve attempt did not reach the server, shown inline under
  // the buttons; cleared on the next attempt. See ApprovalSubmitError.
  // A grouped decision that could not decide this card hands its reason over
  // (ApprovalGroupCard), so the card says why it is still pending.
  const [submitError, setSubmitError] = useState<string | null>(approval.decisionError ?? null);
  // Held locally so a test (or a parent that has not yet patched) still
  // shows the executing chrome after onResolved; the transcript persists
  // it on Approval.executing.
  const [heldExecuting, setHeldExecuting] = useState(false);
  const executing = approval.status === "pending" && (approvalIsExecuting(approval) || heldExecuting);
  const card: Approval = executing ? { ...approval, executing: true } : approval;
  // Both card kinds auto-expand: preview because seeing the render IS
  // the feature, send because users were missing the Send button when
  // the card landed below an already-expanded preview iframe and the
  // collapsed send card looked like just another header. Visual
  // differentiation (border style + tint) now does the disambiguation.
  const [expanded, setExpanded] = useState(true);
  const [viewport, setViewport] = useState<PreviewViewport>("desktop");
  const [inbox, setInbox] = useState<PreviewInbox>("light");
  const [showRaw, setShowRaw] = useState(false);
  const sidePanel = useContext(SidePanelContext);
  // Batch approval (#300): when checked, the decision applies to every
  // subsequent call to this tool in the conversation (approve-all / deny-all)
  // so the agent isn't gated per call.
  const [applyAll, setApplyAll] = useState(false);
  // An outbound email card's Private box: keep this email out of the team
  // Outbox. Starts ticked when the model passed `private` (the person asked
  // in chat); the person's choice is sent with Send and wins either way.
  const [privateSend, setPrivateSend] = useState(approval.summary?.private === true);
  // The email as the person is editing it (docs/APPROVAL-EMAIL-EDIT.md).
  // editError is why the server refused the edited email: the person's to fix,
  // so it reads as what to change and not as a failed click.
  const [editError, setEditError] = useState<string | null>(null);
  const editing = useEmailEditing(approval, () => {
    setEditError(null);
    setSubmitError(null);
  });
  // "Don't ask again" (docs/EMAIL-GRANTS.md): off until the person ticks it,
  // and always about the recipients the card shows now, edits included. It and
  // "allow all" exclude each other: one decision, one scope.
  const [grantPick, setGrantPick] = useState<EmailGrantPick>("off");
  const [grantGiven, setGrantGiven] = useState<EmailGrantChoice | undefined>(undefined);
  const grantPossible = approval.status === "pending" && !executing && !applyAll ? emailGrantChoices(approval.emailGrantOffer, editing.draft) : null;
  // The assistant's next email comes as Private as this one was staged.
  const privateChanged = privateSend !== (approval.summary?.private === true);
  const grantChoices = privateChanged ? null : grantPossible;
  const emailGrant = pickedEmailGrant(grantChoices, grantPick);
  const emailGrantControls =
    approval.emailGrantHeld || grantPossible ? (
      <>
        {approval.emailGrantHeld ? <EmailGrantHeld /> : null}
        {grantChoices ? (
          <EmailGrantPicker choices={grantChoices} pick={grantPick} onPick={(pick) => submitting === null && setGrantPick(pick)} />
        ) : grantPossible ? (
          <EmailGrantNotWithPrivate />
        ) : null}
      </>
    ) : null;
  const grantScope: EmailGrantScope = { conversationId, tool: approval.tool, server: approval.mcpServer, account: approval.mcpAccount };
  const emailGrantSettled = approval.emailGrants ? (
    <EmailGrantReceipt grants={approval.emailGrants} scope={grantScope} />
  ) : grantGiven ? (
    <EmailGrantGiven choice={grantGiven} scope={grantScope} />
  ) : null;

  // Approval timeout countdown (#225). Called unconditionally before the
  // bash/suggest early-returns to satisfy the rules of hooks; the bash card
  // runs its own countdown, and the suggest_advanced_model nudge intentionally
  // shows none.
  const countdown = useApprovalCountdown(approval.expiresAt, approval.status, executing);
  // The open chat's schedules: a chat_patrol card that changes one names it.
  const chatSchedules = useContext(ChatSchedulesContext);
  // A running call of a tool in critical_tool_progress: poll the card for
  // its progress and outcome (docs/APPROVAL-PROGRESS.md). Called before the
  // per-kind early returns to satisfy the rules of hooks.
  // A stoppable call polls too, so the card settles on its own after a Stop
  // (docs/APPROVAL-STOP.md).
  // A card that settles here, not through its POST, follows the turn fleet
  // starts on its own the same way (docs/RESUME-AFTER-APPROVAL.md).
  useApprovalProgressPoll(card, conversationId, executing && (approval.progressUpdates === true || approval.stoppable === true), (next, resume) => {
    if (resume) onResumeExpected?.(false);
    if (next.status !== "pending") setHeldExecuting(false);
    onResolved(next);
  });

  const resolve = async (
    approved: boolean,
    edits?: { name?: string; prompt?: string; cron?: string },
    // A narrowed approval (docs/APPROVAL-NARROWING.md): the ticked values of
    // the tool's narrowable list argument. Absent approves the call whole.
    approvedValues?: string[],
    // The digest of the describer card this surface rendered, echoed so
    // fleet can tell the server which card the person approved. Only the
    // generic action card renders that card, so only it passes one.
    renderedCardSha256?: string,
    // An email the person edited: the draft on the card. Its changes go with
    // this one approval; a draft that changes nothing sends the staged email.
    draft?: EmailDraft,
  ) => {
    if (submitting || approval.status !== "pending" || !conversationId) return;
    if (executing && !approved) return;
    setSubmitting(approved ? "send" : "cancel");
    setSubmitError(null);
    setEditError(null);
    const emailEdits = draft ? emailDraftChanges(draft) : {};
    const edited = approved && !executing && Object.keys(emailEdits).length > 0;
    // The argument the card showed goes with the values: the server refuses a
    // narrowing of any other argument (a policy that changed after a restart).
    const narrowedArg = approval.narrowable?.arg;
    const narrowing =
      approved && !executing && approvedValues !== undefined && approvedValues.length > 0 && narrowedArg !== undefined;
    try {
      const approvalUrl = conversationApprovalApiUrl(conversationId, approval.id);
      if (!approvalUrl) {
        // Both ids are server-minted UUIDs; anything else is not sent, so
        // no id can steer this POST to another path or origin.
        setSubmitError(tr("This approval has an invalid id and can't be sent."));
        return;
      }
      const response = await fetch(approvalUrl, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          approved,
          // A no-session tool never sends a wider scope, whatever state the
          // (hidden) checkbox is in: the server would refuse it with a 400.
          // A narrowed approval covers this call only (the server refuses a
          // wider scope with approved_values), and so does an edited email.
          scope: executing || approval.noSessionApproval || narrowing || draft || emailGrant ? "once" : applyAll ? "session" : "once",
          ...(!executing && edits && Object.keys(edits).length > 0 ? { edits } : {}),
          ...(narrowing ? { approved_values: approvedValues, narrowed_arg: narrowedArg } : {}),
          ...(approved && !executing && renderedCardSha256 ? { card_sha256: renderedCardSha256 } : {}),
          ...(approved && !executing && approval.privateOption ? { private: privateSend } : {}),
          ...(edited ? { email_edits: emailEdits } : {}),
          ...(approved && !executing && emailGrant ? { email_grant: emailGrant } : {}),
        }),
      });
      if (!response.ok) {
        // The server did not record a decision, so the approval is still
        // pending there — keep the card pending here too and let the user
        // retry, rather than stamping a terminal "failed" the server never
        // reported.
        const refusal = edited && response.status === 400 ? await editRefusal(response) : null;
        if (refusal) setEditError(refusal);
        else setSubmitError(await describeSubmitFailure(response));
        return;
      }
      const data = (await response.json()) as {
        status: ApprovalStatus;
        result_text?: string;
        is_err?: boolean;
        executing?: boolean;
        execution_unknown?: boolean;
        resume?: boolean;
        result_card?: unknown;
        narrowed?: unknown;
        private_choice?: unknown;
        email_edit?: unknown;
        email_edit_applied?: boolean;
        email_grant_given?: boolean;
        stoppable?: boolean;
        stopped?: boolean;
        enabled_optional?: string[];
      };
      // False when the card was decided elsewhere, or timed out, before this
      // Send: the draft stays, and the closed card says it was not sent.
      if (draft && data.email_edit_applied !== false) setEmailDraft(approval.id, undefined);
      // False when the card was decided elsewhere first: nothing was allowed.
      if (approved && !executing && emailGrant && data.email_grant_given === true) setGrantGiven(emailGrant);
      const nextStatus = approvalStatusFromOutcome(data);
      const narrowed = parseApprovalNarrowed(data.narrowed) ?? approval.narrowed;
      const privateChoice = parsePrivateChoice(data.private_choice) ?? approval.privateChoice;
      const emailEdit = parseEmailEdit(data.email_edit) ?? approval.emailEdit;
      if (Array.isArray(data.enabled_optional)) {
        onMcpServersUpdated?.(data.enabled_optional);
      }
      if (data.resume === true) onResumeExpected?.(nextStatus === null);
      if (nextStatus === null) {
        setHeldExecuting(true);
        onResolved({
          ...approval,
          status: "pending",
          executing: true,
          resultText: data.result_text,
          decisionError: undefined,
          narrowed,
          privateChoice,
          emailEdit,
          stoppable: data.stoppable === true || approval.stoppable,
        });
        return;
      }
      setHeldExecuting(false);
      onResolved({
        ...approval,
        status: nextStatus,
        resultText: data.result_text,
        resultCard: resultCardFromOutcome(data),
        executing: false,
        decisionError: undefined,
        narrowed,
        privateChoice,
        emailEdit,
        stopped: data.stopped === true || undefined,
      });
    } catch (err) {
      // Network failure: nothing reached the server, same posture as a non-2xx.
      setSubmitError(
        tr("Couldn't reach the server ({0}).", [errorMessage(err, tr("request failed"))]),
      );
    } finally {
      setSubmitting(null);
    }
  };

  // Stop a running call (docs/APPROVAL-STOP.md): the server asks the tool to
  // stop after its current item; the card shows "Stop requested" until it settles.
  const stop = async () => {
    if (submitting || !executing || !conversationId) return;
    setSubmitting("cancel");
    setSubmitError(null);
    try {
      const url = conversationApiPath(conversationId, "approvals", approval.id, "stop");
      if (!url) {
        setSubmitError(tr("This approval has an invalid id and can't be sent."));
        return;
      }
      const response = await fetch(url, { method: "POST" });
      if (!response.ok) {
        setSubmitError(await describeSubmitFailure(response));
        return;
      }
      const data = (await response.json()) as ApprovalOutcomePayload;
      const nextStatus = approvalStatusFromOutcome(data);
      if (nextStatus === null) {
        if (data.stopping === true) {
          onResolved({ ...approval, status: "pending", executing: true, stopping: true });
        } else {
          // The server refused the stop: the call finished first and its
          // outcome is being recorded without one. The card keeps running
          // until the poll (or Check result) shows that outcome.
          setSubmitError(tr("The action finished before it could be stopped; its outcome is being recorded."));
        }
        return;
      }
      setHeldExecuting(false);
      onResolved({
        ...approval,
        status: nextStatus,
        resultText: data.result_text,
        resultCard: resultCardFromOutcome(data),
        executing: false,
        stopping: undefined,
        stopped: data.stopped === true || undefined,
      });
    } catch (err) {
      setSubmitError(tr("Couldn't reach the server ({0}).", [errorMessage(err, tr("request failed"))]));
    } finally {
      setSubmitting(null);
    }
  };

  const kind = approvalCardKind(approval.tool);
  if (kind === "bash") {
    return (
      <BashApprovalCard
        approval={card}
        submitting={submitting}
        submitError={submitError}
        onResolve={resolve}
        onAskAgain={onAskAgain}
      />
    );
  }

  if (kind === "suggest_advanced_model") {
    return (
      <SuggestAdvancedModelCard
        approval={approval}
        conversationId={conversationId}
        onResolved={onResolved}
        onModelSwitched={onModelSwitched}
        onSwitchAndRetry={onSwitchAndRetry}
      />
    );
  }

  if (kind === "schedule_task") {
    return (
      <ScheduleTaskCard
        approval={card}
        submitting={submitting}
        submitError={submitError}
        onResolve={resolve}
        onAskAgain={onAskAgain}
      />
    );
  }

  if (kind === "manage_tasks") {
    return (
      <ManageTasksCard
        approval={card}
        submitting={submitting}
        submitError={submitError}
        onResolve={resolve}
        onAskAgain={onAskAgain}
      />
    );
  }

  if (kind === "enable_mcp_connectors") {
    return (
      <EnableMCPConnectorsCard
        approval={card}
        submitting={submitting}
        submitError={submitError}
        onResolve={resolve}
        onAskAgain={onAskAgain}
      />
    );
  }

  // Anything that is not an email tool gets the generic critical-action card:
  // honest verbs, the tool's own arguments, and — for a notify-mode record —
  // "ran without asking" instead of a fabricated approval story. Before this,
  // a pages deploy fell through to the email chrome below and resolved as
  // "Email sent ✓".
  if (kind === "generic") {
    // A chat_patrol create or update reads in plain words (chatPatrolCard.ts):
    // what it sets up or changes, as a readable card of its own making. The
    // schedules it compares against are the chat's while the card waits;
    // once it is settled they already show the change.
    const patrol = approval.tool === "chat_patrol" && !card.card ? parseChatPatrolSummary(card.summary.patrol) : null;
    const patrolView = patrol
      ? chatPatrolCard(patrol, card.status === "pending" && !executing ? chatSchedules : null)
      : null;
    return (
      <GenericActionCard
        approval={patrolView ? { ...card, card: patrolView.card } : card}
        body={
          patrolView?.instructions ? (
            <ApprovalInstructions label={patrolView.instructions.label} text={cardText(patrolView.instructions.text)} />
          ) : undefined
        }
        submitting={submitting}
        submitError={submitError}
        onResolve={(approved, approvedValues) =>
          void resolve(approved, undefined, approvedValues, card.card ? card.cardSha256 : undefined)
        }
        editing={editing}
        editError={editError}
        onSendEdited={(draft) => void resolve(true, undefined, undefined, undefined, draft)}
        onStop={() => void stop()}
        applyAll={applyAll}
        onApplyAllChange={setApplyAll}
        onAskAgain={onAskAgain}
        onRetryFailed={onRetryFailed}
      />
    );
  }

  // The email card, a send or a preview: every other kind returned above, and
  // a new kind fails to compile here until it does too.
  const _emailCard: "email" = kind;

  // A sent email reads as it was sent; the staged one is under Original email.
  const summary = asEdited(approval.summary, approval.emailEdit);
  const draft = executing ? undefined : editing.draft;
  const inForm = (field: EmailEditField) => draft?.base.fields[field] !== undefined;
  // To, Cc and Bcc each get their own line: folding them into one "To:" list
  // hid who was only copied (or blind-copied) — exactly what a reviewer checks
  // before letting a client-facing email go.
  const toLine = toRecipientList(summary.to);
  const ccLine = toRecipientList(summary.cc);
  const bccLine = toRecipientList(summary.bcc);
  // Both arrays go out with the email (execution replays the frozen args), so
  // both are listed: an inline file whose cid the body never references is
  // still sent, and would otherwise appear nowhere on the card.
  const attachments = [
    ...emailAttachmentNames(summary.attachments),
    ...emailAttachmentNames(summary.inline_attachments).map((a) => ({ ...a, inline: true })),
  ];
  const subject = summary.subject ?? tr("(no subject)");
  const from = summary.from ?? "";
  const preview = summary.preview ?? "";
  // Full body comes through on the new summary.content field; older
  // sessions that pre-date it will fall back to the truncated preview.
  const fullContent = summary.content ?? preview;
  const isHtml = (summary.content_type ?? "").toLowerCase().startsWith("text/html");
  const contentOverflow = summary.content_overflow ?? false;
  const hasBody = fullContent.length > 0;

  // preview_email uses the same card chrome but means "look, don't
  // send." Auto-expand ON FIRST RENDER (the whole point of the card)
  // but still let the user collapse. expanded defaults to true
  // via the initializer below.
  const isPreviewOnly = isPreviewCard(approval);
  const replacedPreview = isPreviewOnly && isSupersededApproval(approval);
  const effectiveExpanded = expanded;

  // A send that ran without asking (an Autonomous receipt for an email to its
  // owner) is a record: the record's frame and 📓 (approvalRecord.ts), and
  // the email's own words for what became of it.
  const record = approvalRecordView(
    approval,
    isPreviewOnly
      ? recordTitles(tr("Preview the email"))
      : {
          running: tr("Sending without asking…"),
          ran: tr("Email sent without asking"),
          failed: tr("Send failed"),
          unknown: tr("Email may have been sent"),
          not_run: tr("Not sent"),
        },
  );

  // Pending preview and pending send used to share the same accent border,
  // which made stacked cards visually indistinguishable. They now diverge:
  // preview reads as a quiet draft frame (muted border, dashed via the
  // className below, no background tint); send reads as an action card
  // (accent border + faint accent-tinted background).
  // A send that was not run (approval.notRun) did nothing: muted like a
  // cancelled send, not a failure.
  const statusStyle: React.CSSProperties =
    record
      ? record.style
      : executing
      ? { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" }
      : approval.status === "approved"
      ? isPreviewOnly
        ? { borderColor: "var(--color-border-strong)", color: "var(--color-card-text-muted)" }
        : { borderColor: "var(--color-success-border)", color: "var(--color-success-text)" }
      : approval.status === "rejected" || approval.notRun
        ? { borderColor: "var(--color-border-strong)", color: "var(--color-card-text-muted)" }
        : approval.status === "failed"
          ? { borderColor: "var(--color-danger-border)", color: "var(--color-danger-text)" }
          : approval.status === "execution_unknown"
            ? { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" }
          : isPreviewOnly
            ? { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" }
            : {
                borderColor: "var(--color-accent)",
                color: "var(--color-text-primary)",
                background:
                  "var(--color-card-pending-bg)",
              };

  // Lead the title with an uppercase intent tag so a skimmer's eye
  // distinguishes draft cards from action cards before reading the rest.
  // The pending verb-phrase is what every existing e2e test asserts on
  // (e.g. /Send this email\?/i) — substring matches still pass.
  const title = record
    ? record.title
    : isPreviewOnly
    ? executing
      ? tr("Dismissing…")
      : approval.status === "pending"
      ? tr("DRAFT · Preview available (not sent)")
      : replacedPreview
      ? tr("Replaced by a newer draft")
      : approval.status === "approved" || approval.status === "rejected"
        ? tr("Draft dismissed")
        : approval.status === "execution_unknown"
          ? tr("Preview outcome not recorded")
          : tr("Preview failed")
    : executing
      ? tr("Sending…")
      : approval.status === "pending"
      ? tr("ACTION REQUIRED · Send this email?")
      : approval.status === "approved"
        ? tr("Email sent ✓")
        : approval.notRun
          ? tr("Not sent")
          : approval.status === "rejected"
            ? tr("Send cancelled")
            : approval.status === "execution_unknown"
              ? approval.resultText?.startsWith(OUTCOME_UNKNOWN_PREFIX)
                ? tr("Email may have been sent")
                : tr("Approved — outcome not recorded")
              : tr("Send failed");

  // Pending preview gets a dashed border to signal "draft / not real /
  // sketch." Pending send keeps the solid border (the default `border`
  // class) so the two cards are distinguishable at a glance even before
  // a user reads the title. Resolved states fall back to solid for both
  // — once a card is finalized the draft/action distinction no longer
  // matters and the success/danger color tells the story.
  const isPendingPreview = isPreviewOnly && approval.status === "pending" && !executing;
  // No tint override needed for pending send — the inline `background`
  // in statusStyle replaces the default. For all other states keep the
  // existing soft overlay.
  const useCardBg = !(approval.status === "pending" && !isPreviewOnly && !executing);

  return (
    <div
      data-approval-id={approval.id}
      data-record-outcome={record?.outcome}
      className={cn(
        "rounded-[var(--radius-lg)] border px-3 py-2.5 text-[0.8125rem] leading-[1.5]",
        isPendingPreview && "border-dashed",
        useCardBg && "bg-[var(--color-card-bg)]",
      )}
      style={statusStyle}
    >
      <div className="mb-2 flex items-center justify-between gap-3">
        <div className="flex items-center gap-2">
          <span aria-hidden>{record ? record.icon : isPreviewOnly ? "👁" : "📤"}</span>
          <span className="font-medium">{title}</span>
          {approval.emailEdit ? <EditedChip /> : null}
        </div>
        {hasBody && !inForm("body") ? (
          <button
            type="button"
            className="text-[0.72rem] underline text-[var(--color-card-text-muted)] hover:text-[var(--color-text-primary)]"
            onClick={() => setExpanded((v) => !v)}
          >
            {/*
             * Send cards never use the word "preview" in the toggle —
             * a user hunting for the Send button used to mistake the
             * collapsed send card's "Preview email" toggle for the
             * preview card itself. Preview cards keep the original
             * "preview" wording since that's literally what they are.
             */}
            {isPreviewOnly
              ? expanded ? tr("Hide preview") : tr("Show preview")
              : expanded ? tr("Hide email") : tr("Show email")}
          </button>
        ) : null}
      </div>

      <div className="grid gap-0.5 break-words text-[0.78rem] text-[var(--color-text-secondary)]">
        {draft ? <EmailEditFields approvalId={approval.id} draft={draft} readOnly={submitting !== null} focusFirst={editing.focusFirst} /> : null}
        {toLine && !inForm("to") ? <div data-testid="email-to"><span className="text-[var(--color-card-text-muted)]">{tr("To:")}{" "}</span>{toLine}</div> : null}
        {ccLine && !inForm("cc") ? <div data-testid="email-cc"><span className="text-[var(--color-card-text-muted)]">{tr("Cc:")}{" "}</span>{ccLine}</div> : null}
        {bccLine && !inForm("bcc") ? <div data-testid="email-bcc"><span className="text-[var(--color-card-text-muted)]">{tr("Bcc:")}{" "}</span>{bccLine}</div> : null}
        {inForm("subject") ? null : <div><span className="text-[var(--color-card-text-muted)]">{tr("Subject:")}{" "}</span>{subject}</div>}
        {from ? <div><span className="text-[var(--color-card-text-muted)]">{tr("From:")}{" "}</span>{from}</div> : null}
      </div>
      <EmailCopies copies={parseEmailCopies(summary.copies)} />
      {approval.stopped && approval.status !== "pending" ? <StoppedLine /> : null}

      {/* Attachments sit OUTSIDE the collapsible body so a collapsed send card
          still says which files go out with it — a report sent without its
          CSV (or with the wrong one) is the mistake this card exists to catch.
          Inline (cid:) files are listed too, tagged "inline". */}
      {attachments.length > 0 ? (
        <div
          data-testid="email-attachments"
          className="mt-2 rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-2.5 py-1.5 text-[0.78rem]"
        >
          <div className="mb-1 text-[var(--color-card-text-muted)]">
            📎 {tCount(attachments.length, "{0} attachment", "{0} attachments")}
          </div>
          <ul className="grid gap-0.5">
            {attachments.map((a, i) => (
              <li
                key={`${a.path}-${i}`}
                className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 break-all text-[var(--color-text-secondary)]"
                title={a.path}
              >
                {/* The {" "}s keep the parts apart in copied and spoken text;
                    the flex gap does it on screen. */}
                <span className="min-w-0 font-medium text-[var(--color-text-primary)]">{a.name}</span>{" "}
                {"inline" in a ? (
                  <StatusChip tone="neutral">
                    {tr("inline\u0004attachment")}
                  </StatusChip>
                ) : null}{" "}
                {a.path !== a.name ? (
                  <span className="min-w-0 text-[0.72rem] text-[var(--color-card-text-muted)]">{a.path}</span>
                ) : null}
              </li>
            ))}
          </ul>
        </div>
      ) : null}

      {/* While its text is edited, an HTML email is previewed as it is typed;
          plain text is the text box itself. */}
      {sidePanel?.shownEmailId === approval.id && hasBody ? (
        <div
          data-testid="email-in-side-panel"
          className="mt-2 flex items-center gap-2 rounded-[0.6rem] border border-[var(--color-border-strong)] bg-[var(--color-overlay-soft)] px-2.5 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)]"
        >
          <Icon name="panel-left" className="size-3.5 shrink-0 -scale-x-100 rtl:scale-x-100" />
          <span className="min-w-0 flex-1">{tr("Showing in the side panel")}</span>
          <button type="button" className="underline hover:text-[var(--color-text-primary)]" onClick={sidePanel.close}>
            {tr("Show here")}
          </button>
        </div>
      ) : inForm("body") ? (
        draft?.base.bodyFormat === "html" ? (
          <EmailPreview
            html={draft.values.body ?? ""}
            isHtml
            viewport={viewport}
            inbox={inbox}
            showRaw={false}
            contentOverflow={false}
            onViewportChange={setViewport}
            onInboxChange={setInbox}
            onOpenBeside={sidePanel ? () => sidePanel.openEmail(approval.id) : undefined}
          />
        ) : null
      ) : effectiveExpanded && hasBody ? (
        <EmailPreview
          html={fullContent}
          isHtml={isHtml}
          viewport={viewport}
          inbox={inbox}
          showRaw={showRaw}
          contentOverflow={contentOverflow}
          onViewportChange={setViewport}
          onInboxChange={setInbox}
          onShowRawChange={setShowRaw}
          onOpenBeside={sidePanel ? () => sidePanel.openEmail(approval.id) : undefined}
        />
      ) : null}

      {approval.status === "pending" ? (
        executing ? (
          <ApprovalExecutingControls
            progress={approval.progress}
            submitting={submitting}
            submitError={submitError}
            onCheck={() => void resolve(true)}
          />
        ) : isPreviewOnly ? (
          <div className="mt-3 flex items-center gap-2">
            <button
              type="button"
              className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50"
              disabled={submitting !== null}
              onClick={() => void resolve(true)}
            >
              {submitting === "send" ? tr("Dismissing…") : tr("Dismiss")}
            </button>
            <ApprovalSubmitError message={submitError} />
          </div>
        ) : (
          <div className="mt-3 flex flex-col gap-2">
            {/* The Private box: every email sent is copied to the team
                Outbox, which the whole organization can read; ticking it
                keeps this one out. Only outbound email cards offer it. */}
            {approval.privateOption ? (
              <label className="flex items-center gap-1.5 text-[0.72rem] text-[var(--color-text-secondary)]">
                <input
                  type="checkbox"
                  data-testid="approval-private"
                  checked={privateSend}
                  disabled={submitting !== null}
                  onChange={(e) => setPrivateSend(e.target.checked)}
                  className="size-3.5 accent-[var(--color-primary)]"
                />
                {tr("Private: don't save to the Outbox")}
              </label>
            ) : null}
            {emailGrantControls}
            {draft ? (
              <EmailEditActions
                submitting={submitting}
                expired={countdown.expired}
                error={editError}
                onSend={() => void resolve(true, undefined, undefined, undefined, draft)}
                onCancelEdit={editing.cancel}
              />
            ) : (
              <div className="flex flex-wrap items-center gap-2">
                <button
                  type="button"
                  className="rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-3 py-1.5 text-[0.75rem] font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)] disabled:opacity-50"
                  disabled={submitting !== null || countdown.expired}
                  onClick={() => void resolve(true)}
                >
                  {submitting === "send" ? tr("Sending…") : applyAll ? tr("Send + allow all") : tr("Send")}
                </button>
                <button
                  type="button"
                  className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50"
                  disabled={submitting !== null || countdown.expired}
                  onClick={() => void resolve(false)}
                >
                  {submitting === "cancel" ? tr("Cancelling…") : applyAll ? tr("Deny + block all") : tr("Cancel")}
                </button>
                {editing.canEdit ? <EditEmailButton editing={editing} disabled={submitting !== null || countdown.expired} /> : null}
              </div>
            )}
            <ApprovalSeatBadge server={approval.mcpServer} account={approval.mcpAccount} />
            <ApprovalCountdown remaining={countdown.remaining} expired={countdown.expired} />
            <ApprovalSubmitError message={submitError} />
            {countdown.expired ? <AskAgainButton approval={approval} onAskAgain={onAskAgain} /> : null}
            {/* Batch approval (#300): pre-approve/deny the rest of this tool's
                calls for the conversation so the agent isn't gated per call.
                Withheld when the bundle requires a decision per call. */}
            {approval.noSessionApproval || draft || emailGrant ? null : (
              <label className="flex items-center gap-1.5 text-[0.72rem] text-[var(--color-card-text-muted)]">
                <input
                  type="checkbox"
                  data-testid="approval-apply-all"
                  checked={applyAll}
                  disabled={submitting !== null}
                  onChange={(e) => setApplyAll(e.target.checked)}
                  className="size-3.5 accent-[var(--color-primary)]"
                />
                <ApplyAllText approval={approval} />
              </label>
            )}
          </div>
        )
      ) : (
        <>
          {approval.privateChoice === true ? (
            <div data-testid="email-private-settled" className="mt-2 text-[0.72rem] text-[var(--color-card-text-muted)]">
              {tr("Private: not saved to the Outbox")}
            </div>
          ) : null}
          {emailGrantSettled}
          {/* The title says a preview was replaced, and the receipt why an
              email went without asking; the server's own text would only say
              it again. */}
          {approval.resultText && !replacedPreview && !(approval.emailGrants && (record?.outcome === "ran" || record?.outcome === "running")) ? (
            isPreviewOnly || approval.status === "execution_unknown" ? (
              <ApprovalResult text={openEmailText(approval.resultText)} />
            ) : (
              <EmailApprovalOutcome
                text={approval.resultText}
                failed={approval.status === "failed"}
              />
            )
          ) : null}
          {approval.emailEdit ? <OriginalEmail approval={approval} edit={approval.emailEdit} /> : null}
          {editing.unsent ? <EmailEditUnsent approvalId={approval.id} draft={editing.unsent} status={approval.status} /> : null}
          {isTimedOutApproval(approval) ? (
            <AskAgainButton approval={approval} onAskAgain={onAskAgain} />
          ) : null}
        </>
      )}
    </div>
  );
}

// useEmailEditing is an email card's edit mode: the open draft while the card
// waits, or, once it closed another way, the draft that was never sent.
type EmailEditing = {
  canEdit: boolean;
  draft: EmailDraft | undefined;
  unsent: EmailDraft | undefined;
  // True right after Edit or Cancel edit is pressed here, so the focus
  // follows the control that went away and is never taken otherwise.
  focusFirst: boolean;
  focusEdit: boolean;
  begin: () => void;
  cancel: () => void;
};

function useEmailEditing(approval: Approval, onCancel: () => void): EmailEditing {
  const { id, status, emailEdit, emailEditable } = approval;
  const draft = useEmailDraft(id);
  const [pressed, setPressed] = useState<"edit" | "cancel" | null>(() => (emailDraftTakesFocus(id) ? "edit" : null));
  useEffect(() => emailDraftTookFocus(id), [id]);
  const unsent =
    draft && status !== "pending" && Object.keys(emailDraftChanges(draft)).length > 0 && !emailDraftWasSent(draft, emailEdit)
      ? draft
      : undefined;
  const finished = draft !== undefined && status !== "pending" && unsent === undefined;
  useEffect(() => {
    if (finished) setEmailDraft(id, undefined);
  }, [finished, id]);
  return {
    canEdit: status === "pending" && emailEditable !== undefined,
    draft: status === "pending" ? draft : undefined,
    unsent,
    focusFirst: pressed === "edit",
    focusEdit: pressed === "cancel",
    begin: () => {
      setPressed("edit");
      if (emailEditable) beginEmailDraft(id, emailEditable);
    },
    cancel: () => {
      setPressed("cancel");
      setEmailDraft(id, undefined);
      onCancel();
    },
  };
}

function EditEmailButton({ editing, disabled }: { editing: EmailEditing; disabled: boolean }) {
  const ref = useRef<HTMLButtonElement | null>(null);
  const { focusEdit } = editing;
  useEffect(() => {
    if (focusEdit) ref.current?.focus();
  }, [focusEdit]);
  const button = useDisabledKeepsFocus({ disabled, onClick: editing.begin });
  return (
    <button
      ref={ref}
      type="button"
      data-testid="email-edit-open"
      className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50 aria-disabled:opacity-50"
      {...button}
    >
      {tr("Edit…")}
    </button>
  );
}

// The person pressed Stop on a running call, which its result may not say.
function StoppedLine() {
  return (
    <p data-testid="approval-stopped" className="mt-0.5 min-w-0 text-[0.75rem] text-[var(--color-warning-text)]">
      {tr("You pressed Stop while this ran, so it may have run only in part. The result says what ran.")}
    </p>
  );
}

function EditedChip() {
  return (
    <StatusChip tone="neutral" testId="email-edited">
      {tr("Edited\u0004email")}
    </StatusChip>
  );
}

// asEdited lays an edited email's fields over the staged summary.
export function asEdited(summary: Approval["summary"], edit: EmailEdit | undefined): Approval["summary"] {
  if (!edit) return summary;
  const { body, ...rest } = edit;
  return { ...summary, ...rest, ...(body !== undefined ? { content: body, preview: body, content_overflow: false } : {}) };
}

// An edited email's fields as text: what was sent, and what they replaced.
function sentFields(edit: EmailEdit): Partial<Record<EmailEditField, string>> {
  return Object.fromEntries(
    EMAIL_EDIT_FIELDS.filter((f) => edit[f] !== undefined).map((f) => {
      const v = edit[f];
      return [f, Array.isArray(v) ? v.join(", ") : v];
    }),
  );
}

// OriginalEmail is the staged version of the fields the person changed, closed
// to start with: the card itself shows the email as it was sent.
function OriginalEmail({ approval, edit }: { approval: Approval; edit: EmailEdit }) {
  const { summary } = approval;
  const staged: Partial<Record<EmailEditField, string>> = {
    to: toRecipientList(summary.to),
    cc: toRecipientList(summary.cc),
    bcc: toRecipientList(summary.bcc),
    subject: summary.subject ?? "",
    body: summary.content ?? summary.preview ?? "",
  };
  const values = Object.fromEntries(EMAIL_EDIT_FIELDS.filter((f) => edit[f] !== undefined).map((f) => [f, staged[f]]));
  return (
    <details data-testid="email-original" className="mt-2 min-w-0">
      <summary className="cursor-pointer text-[0.72rem] text-[var(--color-card-text-muted)] hover:text-[var(--color-text-secondary)]">
        {tr("Original email")}
      </summary>
      <div className="mt-1 min-w-0">
        <EmailFieldList values={values} />
      </div>
    </details>
  );
}

// editRefusal is why the server did not accept an edited email, in full: the
// reason can name an address or quote the connector's own check, which the
// one-line failure message would cut.
async function editRefusal(response: Response): Promise<string | null> {
  let body = "";
  try {
    body = (await response.clone().text()).trim();
  } catch {
    return null;
  }
  if (!body || body.startsWith("<")) return null;
  const text = Array.from(localizeError(body));
  return text.length > 1000 ? `${text.slice(0, 1000).join("")}…` : text.join("");
}

// readableTitle is a readable card's header line: the describer's plain-words
// title while the card waits, and a one-line outcome once a person's decision
// has resolved it — "Applied", "Stop requested", "Not applied", "Declined",
// "Timed out — not applied", "Outcome not recorded". A record (a call that
// ran without asking) takes its title from approvalRecord.ts instead. The
// tool's own result still renders below, as on every card.
function readableTitle(
  approval: Approval,
  cardTitle: string,
  executing: boolean,
  timedOut: boolean,
  stopped: boolean,
): string {
  if (executing) return tr("Running · {0}", [cardTitle]);
  if (approval.notRun) return tr("Not run · {0}", [cardTitle]);
  switch (approval.status) {
    case "pending":
      return cardTitle;
    case "approved":
      return stopped ? tr("Stop requested · {0}", [cardTitle]) : tr("Applied · {0}", [cardTitle]);
    case "rejected":
      return timedOut ? tr("Timed out — not applied · {0}", [cardTitle]) : tr("Declined · {0}", [cardTitle]);
    case "execution_unknown":
      return tr("Outcome not recorded · {0}", [cardTitle]);
    default:
      return tr("Not applied · {0}", [cardTitle]);
  }
}

// ApprovalInstructions is the text an approved call will hand the assistant
// (a patrol's instructions for each run), as written and in full: it is what
// the person approves, so it is not cut to a preview or hidden in a scroll
// box (the server bounds it, and says so when it had to).
function ApprovalInstructions({ label, text }: { label: string; text: string }) {
  return (
    <div data-testid="approval-card-instructions" className="mt-2 min-w-0">
      <div className="text-[0.8rem] text-[var(--color-text-secondary)]">{label}</div>
      <div className="mt-1 min-w-0 whitespace-pre-wrap break-words rounded-md bg-[var(--color-surface-inset)] p-2 text-[0.78rem] text-[var(--color-text-primary)]">
        {text}
      </div>
    </div>
  );
}

// GenericActionCard renders any critical tool fleet has no tailored card for —
// bundle-declared suffixes like a pages deploy or a deal write. Two jobs:
// say honestly what is about to happen (the humanized action, its server, its
// arguments verbatim), and resolve honestly (Approve & run / Cancel — never
// "Send", never "Email sent ✓"). A notify-mode record (#1153) renders on the
// same chrome in its informational form: the tool already ran, the title says
// so, and the result carries the bundle-authored undo hint.
function GenericActionCard({
  approval,
  body,
  submitting,
  submitError,
  editing,
  editError,
  onSendEdited,
  onResolve,
  onStop,
  applyAll,
  onApplyAllChange,
  onAskAgain,
  onRetryFailed,
}: {
  approval: Approval;
  // More of a readable card than its records hold, after them: a chat_patrol
  // card's instructions (chatPatrolCard.ts). Shown with the records, and
  // under Details once the card is settled.
  body?: ReactNode;
  submitting: "send" | "cancel" | null;
  submitError: string | null;
  // A template email lands here; its fields are edited as the email card's are
  // (docs/APPROVAL-EMAIL-EDIT.md).
  editing: EmailEditing;
  editError: string | null;
  onSendEdited: (draft: EmailDraft) => void;
  // approvedValues narrows the approval (docs/APPROVAL-NARROWING.md).
  onResolve: (approved: boolean, approvedValues?: string[]) => void;
  // Stop a running call of a tool in critical_tool_stop (docs/APPROVAL-STOP.md).
  onStop?: () => void;
  applyAll: boolean;
  onApplyAllChange: (v: boolean) => void;
  onAskAgain?: (approval: Approval) => void;
  onRetryFailed?: (approval: Approval, keys: string[]) => void | Promise<void | boolean>;
}) {
  const [detailsOpen, setDetailsOpen] = useState(false);
  const detailsId = useId();
  const executing = approvalIsExecuting(approval);
  const draft = executing ? undefined : editing.draft;
  const countdown = useApprovalCountdown(approval.expiresAt, approval.status, executing);
  // A narrowable card (critical_tool_narrowable_args): rows the person may
  // untick before approving. Inactive for every other card.
  const narrowing = useNarrowing(approval, submitting !== null || countdown.expired);
  const leftOut = leftOutOf(approval.narrowed);
  const narrowedLine = approval.narrowed ? (
    <p data-testid="approval-narrowed-summary" className="mt-0.5 min-w-0 text-[0.75rem] text-[var(--color-text-secondary)]">
      {narrowedSummary(approval.narrowed)}
    </p>
  ) : null;
  const names = useContext(ConnectorNamesContext);
  const { action, server } = actionLabel(approval.tool, approval.mcpServer, approval.mcpAccount, names);
  const args = Array.isArray(approval.summary.args) ? approval.summary.args : [];
  const rawArgs = approval.summary.raw ?? "";
  const recorded = approval.recorded === true;
  const timedOut = isTimedOutApproval(approval);
  // A call the person stopped while it ran (critical_tool_stop,
  // docs/APPROVAL-STOP.md) that settled without an error: only part of it may
  // have run, so it never reads as applied or completed. Whether the server
  // honoured the stop is the result's to say, so the card says a stop was
  // requested, not that the call stopped.
  const stopped = approval.stopped === true && approval.status === "approved" && !executing;
  // A bundle-declared describer's readable card (docs/APPROVAL-CARD-DESCRIBERS.md):
  // plain-words title, the records, before → after, flags. Absent = the
  // generic layout below, unchanged.
  const readable = approval.card;
  // A record is information, not a past decision: it reads as every card
  // reads one (approvalRecord.ts), named by the readable card's title or the
  // action, so it never masquerades as an approval, whatever its outcome.
  const record = approvalRecordView(approval, recordTitles(readable ? readable.title : action));

  const title = record
    ? record.title
    : readable
    ? readableTitle(approval, readable.title, executing, timedOut, stopped)
    : executing
      ? tr("{0} · running", [action])
      : approval.status === "pending"
      ? tr("ACTION REQUIRED · Run \"{0}\"?", [action])
      : approval.status === "approved"
        ? stopped
          ? tr("{0} · stop requested", [action])
          : tr("{0} · completed ✓", [action])
        : approval.notRun
          ? tr("{0} · not run", [action])
          : approval.status === "rejected"
            ? timedOut
              ? tr("{0} · timed out", [action])
              : tr("{0} · cancelled", [action])
            : approval.status === "execution_unknown"
              ? tr("{0} · outcome not recorded", [action])
              : tr("{0} · failed", [action]);

  // A call that was not run (approval.notRun) stays muted: it did nothing.
  const statusStyle: React.CSSProperties =
    record
      ? record.style
      : executing
      ? { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" }
      : stopped
      ? { borderColor: "var(--color-warning-border)", color: "var(--color-text-primary)" }
      : approval.status === "approved"
      ? { borderColor: "var(--color-success-border)", color: "var(--color-success-text)" }
      : approval.notRun
        ? { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" }
      : approval.status === "rejected"
        ? { borderColor: "var(--color-border-strong)", color: "var(--color-card-text-muted)" }
        : approval.status === "failed"
          ? { borderColor: "var(--color-danger-border)", color: "var(--color-danger-text)" }
          : approval.status === "execution_unknown"
            ? { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" }
          : { borderColor: "var(--color-accent)", color: "var(--color-text-primary)" };

  // The raw identity and arguments: the whole body of the generic card, and
  // the collapsed "Details" of a readable one.
  const toolHeader = server ? (
    <div className="mb-1 text-[0.72rem] text-[var(--color-card-text-muted)]">
      {rich("via {0}", <span className="font-mono">{server}</span>)}
      <span className="mx-1">·</span>
      <span className="font-mono">{approval.tool}</span>
    </div>
  ) : null;
  const argsBlock =
    args.length > 0 ? (
      <div className="grid gap-0.5 break-words text-[0.78rem] text-[var(--color-text-secondary)]">
        {args.map((row) => (
          <div key={row.key} className="min-w-0">
            <span className="text-[var(--color-card-text-muted)]">{row.key}: </span>
            <span className="break-all">{row.value}</span>
          </div>
        ))}
      </div>
    ) : rawArgs ? (
      <pre
        className="max-h-40 min-w-0 max-w-full overflow-auto whitespace-pre-wrap break-all rounded-md bg-[var(--color-surface-inset)] p-2 text-[0.75rem] text-[var(--color-text-primary)]"
        style={{ fontFamily: "var(--font-code)" }}
      >
        {rawArgs}
      </pre>
    ) : null;

  // A card whose rows describe the call in words (the browser tools) keeps
  // the call's own arguments, credentials hidden, under Details.
  const rawCallArgs = Array.isArray(approval.summary.raw_args) ? approval.summary.raw_args : [];
  const rawCallBlock =
    rawCallArgs.length > 0 ? (
      <ApprovalCardDetails>
        <ApprovalRawCallArgs rows={rawCallArgs} />
      </ApprovalCardDetails>
    ) : null;

  // A settled success whose result carried an outcome card (a tool in
  // critical_tool_result_cards, docs/APPROVAL-RESULT-CARDS.md): the completed
  // card reads it. It keeps the approved card's title in view and its
  // records, the raw call and the raw result under Details. Any other
  // settled card renders below, as before.
  if (approval.resultCard && approval.status === "approved" && !executing) {
    return (
      <ApprovalResultCardView
        approval={approval}
        result={approval.resultCard}
        recorded={recorded}
        approvedTitle={readable?.title}
        approvedNote={approval.narrowed ? narrowedSummary(approval.narrowed) : undefined}
        approvedRecords={readable && readable.items.length > 0 ? <ApprovalCardItems items={readable.items} leftOut={leftOut} /> : null}
        toolDetails={
          <div className="mt-1 min-w-0">
            {toolHeader}
            {argsBlock}
            {rawCallArgs.length > 0 ? (
              <div className="mt-1.5">
                <ApprovalRawCallArgs rows={rawCallArgs} />
              </div>
            ) : null}
          </div>
        }
        onRetryFailed={onRetryFailed}
      />
    );
  }

  // A pending card with a describer's readable card, waiting for a decision:
  // the designer's layout (APPROVAL NEEDED eyebrow and countdown, the record
  // in its inner box, changes right-aligned, Approve / Cancel with Details on
  // one row). The controls and their rules are the generic card's.
  if (readable && approval.status === "pending" && !executing) {
    return (
      <div
        data-approval-id={approval.id}
        data-tool={approval.tool}
        data-testid="generic-action-card"
        data-layout="readable"
        className="rounded-[var(--radius-lg)] border px-4 py-3 text-[0.8125rem] leading-[1.5] text-[var(--color-text-primary)]"
        style={{
          borderColor: "color-mix(in srgb, var(--color-accent) 55%, transparent)",
          background: "var(--color-card-pending-bg)",
        }}
      >
        <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-1">
          <span
            data-testid="approval-eyebrow"
            className="text-[0.68rem] font-medium uppercase tracking-[0.18em] text-[var(--color-card-link)]"
            style={{ fontFamily: "var(--font-mono)" }}
          >
            {tr("Approval needed")}
          </span>
          <EyebrowCountdown remaining={countdown.remaining} expired={countdown.expired} />
        </div>
        <div data-testid="approval-card-readable" className="min-w-0">
          <div data-testid="generic-action-title" className="mt-1.5 min-w-0 break-words [overflow-wrap:anywhere] text-[0.95rem] font-semibold">
            {readable.title}
          </div>
          {readable.subtitle ? (
            <p className="mt-0.5 min-w-0 break-words text-[0.8rem] text-[var(--color-text-secondary)]">{readable.subtitle}</p>
          ) : null}
          {narrowing.active && narrowing.approved ? (
            <p
              data-testid="approval-narrow-count"
              aria-live="polite"
              className="mt-2 text-[0.72rem] font-medium text-[var(--color-text-secondary)]"
            >
              {selectedCountText(narrowing.approved.length, narrowing.total)}
            </p>
          ) : null}
          <ReadablePendingRecords items={readable.items} selection={narrowing.selection} />
          {body}
          {readable.footer ? (
            <p className="mt-2 min-w-0 break-words text-[0.72rem] text-[var(--color-card-text-muted)]">{readable.footer}</p>
          ) : null}
        </div>
        <div className="mt-3 flex min-w-0 flex-wrap items-center gap-x-2 gap-y-2 border-t border-[var(--color-border-subtle)] pt-3">
          <button
            type="button"
            data-testid="approval-approve"
            className="rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-4 py-1.5 text-[0.8rem] font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)] disabled:opacity-50"
            disabled={submitting !== null || countdown.expired}
            onClick={() => {
              // Narrowed: name the ticked values. Nothing ticked is a decline.
              if (narrowing.approved && narrowing.approved.length === 0) onResolve(false);
              else if (narrowing.approved && narrowing.approved.length < narrowing.total) onResolve(true, narrowing.approved);
              else onResolve(true);
            }}
          >
            {submitting === "send"
              ? tr("Running…")
              : narrowing.approved && narrowing.approved.length === 0
                ? tr("Decline")
                : narrowing.approved
                  ? narrowedApproveLabel(narrowing.approved.length, narrowing.total)
                  : applyAll
                    ? tr("Approve + allow all")
                    : tr("Approve")}
          </button>
          <button
            type="button"
            className="rounded-[var(--radius-md)] px-3 py-1.5 text-[0.8rem] font-medium text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50"
            disabled={submitting !== null || countdown.expired}
            onClick={() => onResolve(false)}
          >
            {submitting === "cancel" ? tr("Cancelling…") : applyAll ? tr("Deny + block all") : tr("Cancel")}
          </button>
          <DetailsToggle open={detailsOpen} onToggle={() => setDetailsOpen((v) => !v)} controls={detailsId} />
        </div>
        <DetailsPanel id={detailsId} open={detailsOpen}>
          {toolHeader}
          {argsBlock}
        </DetailsPanel>
        <div className="mt-2 flex flex-col gap-2 empty:hidden">
          {narrowing.approved && narrowing.approved.length < narrowing.total ? (
            <p data-testid="approval-narrow-scope" className="text-[0.72rem] text-[var(--color-card-text-muted)]">
              {narrowing.approved.length === 0
                ? tr("Nothing is selected, so this declines the action.")
                : coversOnlyText(narrowing.approved.length, narrowing.total - narrowing.approved.length)}
            </p>
          ) : null}
          <ApprovalSeatBadge server={approval.mcpServer} account={approval.mcpAccount} action="run" />
          <ApprovalSubmitError message={submitError} />
          {countdown.expired ? <AskAgainButton approval={approval} onAskAgain={onAskAgain} /> : null}
          {approval.noSessionApproval || narrowing.active ? null : (
            <label className="flex items-center gap-1.5 text-[0.72rem] text-[var(--color-card-text-muted)]">
              <input
                type="checkbox"
                data-testid="approval-apply-all"
                checked={applyAll}
                disabled={submitting !== null}
                onChange={(e) => onApplyAllChange(e.target.checked)}
                className="size-3.5 accent-[var(--color-primary)]"
              />
              <ApplyAllText approval={approval} />
            </label>
          )}
        </div>
      </div>
    );
  }

  return (
    <div
      data-approval-id={approval.id}
      data-tool={approval.tool}
      data-testid="generic-action-card"
      data-record-outcome={record?.outcome}
      className="rounded-[var(--radius-lg)] border bg-[var(--color-card-bg)] px-3 py-2.5 text-[0.8125rem] leading-[1.5]"
      style={statusStyle}
    >
      <div className="mb-2 flex min-w-0 items-center gap-2">
        <span aria-hidden>{record ? record.icon : "🛠️"}</span>
        <span data-testid="generic-action-title" className="min-w-0 break-words font-medium">{title}</span>
        {approval.emailEdit ? <EditedChip /> : null}
      </div>
      {/* A narrowed approval says so on every settled or running card, with
          or without a readable card (docs/APPROVAL-NARROWING.md). */}
      {narrowedLine}
      {stopped ? <StoppedLine /> : null}

      {readable ? (
        <>
          {/* Pending: the records in plain words. Resolved: the one-line
              outcome above is the card; the records move into Details. */}
          {approval.status === "pending" ? (
            <>
              <ApprovalReadableBody card={readable} leftOut={leftOut} />
              {body}
            </>
          ) : null}
          <ApprovalCardDetails>
            {approval.status !== "pending" ? <ApprovalCardItems items={readable.items} leftOut={leftOut} /> : null}
            {approval.status !== "pending" ? body : null}
            {toolHeader}
            {argsBlock}
          </ApprovalCardDetails>
        </>
      ) : (
        <>
          {toolHeader}
          {approval.emailEdit ? (
            <>
              <EmailFieldList values={sentFields(approval.emailEdit)} />
              <details data-testid="email-original" className="mt-2 min-w-0">
                <summary className="cursor-pointer text-[0.72rem] text-[var(--color-card-text-muted)] hover:text-[var(--color-text-secondary)]">
                  {tr("Original email")}
                </summary>
                <div className="mt-1 min-w-0">{argsBlock}</div>
              </details>
            </>
          ) : (
            argsBlock
          )}
          {rawCallBlock}
          {draft ? (
            <div className="mt-3">
              <EmailEditFields approvalId={approval.id} draft={draft} readOnly={submitting !== null} focusFirst={editing.focusFirst} />
            </div>
          ) : null}
        </>
      )}

      {approval.status === "pending" ? (
        executing ? (
          <ApprovalExecutingControls
            progress={approval.progress}
            submitting={submitting}
            submitError={submitError}
            onCheck={() => onResolve(true)}
            onStop={approval.stoppable ? onStop : undefined}
            stopping={approval.stopping === true}
          />
        ) : (
        <div className="mt-3 flex flex-col gap-2">
          {draft ? (
            <EmailEditActions
              submitting={submitting}
              expired={countdown.expired}
              error={editError}
              onSend={() => onSendEdited(draft)}
              onCancelEdit={editing.cancel}
            />
          ) : (
            <div className="flex flex-wrap items-center gap-2">
              <button
                type="button"
                className="rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-3 py-1.5 text-[0.75rem] font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)] disabled:opacity-50"
                disabled={submitting !== null || countdown.expired}
                onClick={() => onResolve(true)}
              >
                {submitting === "send" ? tr("Running…") : applyAll ? tr("Approve + allow all") : tr("Approve & run")}
              </button>
              <button
                type="button"
                className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50"
                disabled={submitting !== null || countdown.expired}
                onClick={() => onResolve(false)}
              >
                {submitting === "cancel" ? tr("Cancelling…") : applyAll ? tr("Deny + block all") : tr("Cancel")}
              </button>
              {editing.canEdit ? <EditEmailButton editing={editing} disabled={submitting !== null || countdown.expired} /> : null}
            </div>
          )}
          <ApprovalSeatBadge server={approval.mcpServer} account={approval.mcpAccount} action="run" />
          <ApprovalCountdown remaining={countdown.remaining} expired={countdown.expired} />
          <ApprovalSubmitError message={submitError} />
          {countdown.expired ? <AskAgainButton approval={approval} onAskAgain={onAskAgain} /> : null}
          {/* Batch approval (#300), same contract as the email card —
              withheld when the bundle requires a decision per call. */}
          {approval.noSessionApproval || draft ? null : (
            <label className="flex items-center gap-1.5 text-[0.72rem] text-[var(--color-card-text-muted)]">
              <input
                type="checkbox"
                data-testid="approval-apply-all"
                checked={applyAll}
                disabled={submitting !== null}
                onChange={(e) => onApplyAllChange(e.target.checked)}
                className="size-3.5 accent-[var(--color-primary)]"
              />
              <ApplyAllText approval={approval} />
            </label>
          )}
        </div>
        )
      ) : (
        <>
          {approval.resultText ? <ApprovalResult text={approval.resultText} /> : null}
          {editing.unsent ? <EmailEditUnsent approvalId={approval.id} draft={editing.unsent} status={approval.status} /> : null}
          {timedOut ? <AskAgainButton approval={approval} onAskAgain={onAskAgain} /> : null}
        </>
      )}
    </div>
  );
}

function BashApprovalCard({
  approval,
  submitting,
  submitError,
  onResolve,
  onAskAgain,
}: {
  approval: Approval;
  submitting: "send" | "cancel" | null;
  submitError: string | null;
  onResolve: (approved: boolean) => void;
  onAskAgain?: (approval: Approval) => void;
}) {
  const command = approval.summary.command ?? approval.summary.preview ?? "";
  const workingDir = approval.summary.working_dir ?? "";
  const timeoutSec = approval.summary.timeout_seconds ?? 0;
  const executing = approvalIsExecuting(approval);
  const countdown = useApprovalCountdown(approval.expiresAt, approval.status, executing);
  const record = approvalRecordView(approval, recordTitles(tr("Command")));

  const statusStyle: React.CSSProperties =
    record
      ? record.style
      : executing
      ? { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" }
      : approval.status === "approved"
      ? { borderColor: "var(--color-success-border)", color: "var(--color-success-text)" }
      : approval.status === "rejected"
        ? { borderColor: "var(--color-border-strong)", color: "var(--color-card-text-muted)" }
        : approval.status === "failed"
          ? { borderColor: "var(--color-danger-border)", color: "var(--color-danger-text)" }
          : approval.status === "execution_unknown"
            ? { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" }
          : { borderColor: "var(--color-accent)", color: "var(--color-text-primary)" };

  return (
    <div
      data-record-outcome={record?.outcome}
      className="rounded-[var(--radius-lg)] border bg-[var(--color-card-bg)] px-3 py-2.5 text-[0.8125rem] leading-[1.5]"
      style={statusStyle}
    >
      <div className="mb-2 flex items-center gap-2">
        <span aria-hidden>{record ? record.icon : "⚡"}</span>
        <span className="font-medium">
          {record
            ? record.title
            : executing
            ? tr("Command running")
            : approval.status === "pending"
            ? tr("Run this shell command?")
            : approval.status === "approved"
              ? tr("Command executed")
              : approval.notRun
                ? tr("Command not run")
                : approval.status === "rejected"
                  ? tr("Command declined")
                  : approval.status === "execution_unknown"
                    ? tr("Command outcome not recorded")
                    : tr("Command failed")}
        </span>
      </div>

      <pre className="overflow-x-auto whitespace-pre-wrap break-all rounded-md bg-[var(--color-surface-inset)] p-2 font-mono text-[0.78rem] text-[var(--color-text-primary)]">
        {command}
      </pre>

      {(workingDir || timeoutSec) ? (
        <div className="mt-1 grid gap-0.5 text-[0.72rem] text-[var(--color-card-text-muted)]">
          {workingDir ? <div>{tr("cwd:")}{" "}{workingDir}</div> : null}
          {timeoutSec ? <div>
        {rich("timeout: {0}s", timeoutSec)}
      </div> : null}
        </div>
      ) : null}

      {approval.status === "pending" ? (
        executing ? (
          <ApprovalExecutingControls
            progress={approval.progress}
            submitting={submitting}
            submitError={submitError}
            onCheck={() => onResolve(true)}
          />
        ) : (
        <div className="mt-3 flex flex-col gap-2">
          <div className="flex items-center gap-2">
            <button
              type="button"
              className="rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-3 py-1.5 text-[0.75rem] font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)] disabled:opacity-50"
              disabled={submitting !== null || countdown.expired}
              onClick={() => onResolve(true)}
            >
              {submitting === "send" ? tr("Running…") : tr("Approve & run")}
            </button>
            <button
              type="button"
              className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50"
              disabled={submitting !== null || countdown.expired}
              onClick={() => onResolve(false)}
            >
              {submitting === "cancel" ? tr("Cancelling…") : tr("Cancel")}
            </button>
          </div>
          <ApprovalCountdown remaining={countdown.remaining} expired={countdown.expired} />
          <ApprovalSubmitError message={submitError} />
          {countdown.expired ? <AskAgainButton approval={approval} onAskAgain={onAskAgain} /> : null}
        </div>
        )
      ) : (
        <>
          {approval.resultText ? <ApprovalResult text={approval.resultText} /> : null}
          {isTimedOutApproval(approval) ? (
            <AskAgainButton approval={approval} onAskAgain={onAskAgain} />
          ) : null}
        </>
      )}
    </div>
  );
}

// ScheduleTaskCard renders the approval card for a schedule_task call (#239):
// the user reviews the task name, prompt preview, schedule, and (for recurring
// tasks) the estimated run frequency, then Approves or Cancels. On approval the
// server creates the orchestrator task in-process; nothing is created until the
// user clicks Approve. Mirrors BashApprovalCard's chrome — no apply-all checkbox,
// since each scheduled task is a distinct, deliberate action.
function ScheduleTaskCard({
  approval,
  submitting,
  submitError,
  onResolve,
  onAskAgain,
}: {
  approval: Approval;
  submitting: "send" | "cancel" | null;
  submitError: string | null;
  onResolve: (approved: boolean, edits?: { name?: string; prompt?: string; cron?: string }) => void;
  onAskAgain?: (approval: Approval) => void;
}) {
  const executing = approvalIsExecuting(approval);
  const countdown = useApprovalCountdown(approval.expiresAt, approval.status, executing);
  const s = approval.summary;
  const name = (s.name ?? "").trim();
  const promptPreview = s.prompt_preview ?? "";
  // Inline edit-before-approve: the proposal is a starting point, not a
  // take-it-or-leave-it. Fields start from the STAGED values (summary.prompt is
  // the full prompt — the preview is truncated); on approve, only fields that
  // actually differ are sent as edits, and the server re-validates them with
  // the same checks the staged args passed.
  const [editing, setEditing] = useState(false);
  const [editName, setEditName] = useState(name);
  const [editCron, setEditCron] = useState((s.cron ?? "").trim());
  const [editPrompt, setEditPrompt] = useState((s.prompt ?? promptPreview).trim());

  const collectEdits = (): { name?: string; prompt?: string; cron?: string } | undefined => {
    if (!editing) return undefined;
    const edits: { name?: string; prompt?: string; cron?: string } = {};
    if (editName.trim() !== name) edits.name = editName.trim();
    const stagedPrompt = (s.prompt ?? promptPreview).trim();
    if (editPrompt.trim() !== stagedPrompt) edits.prompt = editPrompt.trim();
    if (s.recurring && editCron.trim() !== (s.cron ?? "").trim()) edits.cron = editCron.trim();
    return Object.keys(edits).length > 0 ? edits : undefined;
  };

  // Render the schedule as a single human-readable line: the cadence in
  // words, with the cron it was read from (the value Edit… changes). A
  // cadence read at a clock time names the zone it is read in, so it does
  // not look like the person's own time (cadenceZone: an interval reads the
  // same everywhere). That is the zone the task will be saved with, which
  // the server put on the card (`timezone`: the zone a task created without
  // one gets, FLEET_DEFAULT_TIMEZONE, else UTC), unless the cron starts
  // with a CRON_TZ= prefix, whose zone it fires in (cronInZone). A card
  // staged before the server sent the zone says only that it is the
  // workspace's default, which is the zone that card's task is saved with.
  const cron = (s.cron ?? "").trim();
  const read = cronInZone(cron, s.timezone);
  const cronWords = s.recurring ? describeCronExpression(read.cron) : "";
  const zone = cadenceZone(read.cron, read.timezone);
  const scheduleLine = s.recurring
    ? cronWords
      ? zone
        ? rich("Recurring · {0} in {1} (cron {2})", cronWords, <ZoneName zone={zone} />, cron)
        : !read.timezone && cadenceZone(read.cron, "UTC")
          ? tr("Recurring · {0} in the workspace's default time zone (cron {1})", [cronWords, cron])
          : tr("Recurring · {0} (cron {1})", [cronWords, cron])
      : tr("Recurring · cron {0}", [s.cron ?? ""])
    : s.run_at
      ? tr("One-time · {0}", [formatRunAt(s.run_at)])
      : tr("Runs as soon as a worker is free");
  const frequencyLine =
    s.recurring && typeof s.runs_per_month === "number"
      ? tCount(s.runs_per_month, "≈ {0} run / month", "≈ {0} runs / month", [s.runs_per_month >= 1000 ? "1000+" : s.runs_per_month])
      : null;
  // Connectors the task inherits from this chat (ADR-0068). A scheduled run
  // binds only its saved connectors plus the bundle's always-on ones, so a
  // task with neither runs without email, mailbox or data feeds — say so
  // before Approve, not in a failed run's log.
  const connectors = Array.isArray(s.connectors) ? s.connectors : [];
  const alwaysOn = Array.isArray(s.always_on_connectors) ? s.always_on_connectors : [];
  const connectorsLine =
    connectors.length > 0
      ? connectors.join(", ")
      : alwaysOn.length > 0
        ? tr("always-on only ({0})", [alwaysOn.join(", ")])
        : null;
  const noConnectors = s.no_connectors === true || (connectors.length === 0 && alwaysOn.length === 0);
  const record = approvalRecordView(approval, recordTitles(tr("Schedule task")));

  const statusStyle: React.CSSProperties =
    record
      ? record.style
      : executing
      ? { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" }
      : approval.status === "approved"
      ? { borderColor: "var(--color-success-border)", color: "var(--color-success-text)" }
      : approval.status === "rejected"
        ? { borderColor: "var(--color-border-strong)", color: "var(--color-card-text-muted)" }
        : approval.status === "failed"
          ? { borderColor: "var(--color-danger-border)", color: "var(--color-danger-text)" }
          : approval.status === "execution_unknown"
            ? { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" }
          : { borderColor: "var(--color-accent)", color: "var(--color-text-primary)" };

  const title = record
    ? record.title
    : executing
      ? tr("Scheduling…")
      : approval.status === "pending"
      ? tr("ACTION REQUIRED · Schedule this task?")
      : approval.status === "approved"
        ? tr("Task scheduled ✓")
        : approval.status === "rejected"
          ? tr("Scheduling cancelled")
          : approval.status === "execution_unknown"
            ? tr("Approved — outcome not recorded")
            : tr("Scheduling failed");

  return (
    <div
      data-approval-id={approval.id}
      data-tool="schedule_task"
      data-record-outcome={record?.outcome}
      className="rounded-[var(--radius-lg)] border bg-[var(--color-card-bg)] px-3 py-2.5 text-[0.8125rem] leading-[1.5]"
      style={statusStyle}
    >
      <div className="mb-2 flex items-center gap-2">
        <span aria-hidden>{record ? record.icon : "🗓️"}</span>
        <span className="font-medium">{title}</span>
      </div>

      <div className="grid gap-0.5 break-words text-[0.78rem] text-[var(--color-text-secondary)]">
        {name ? (
          <div>
            <span className="text-[var(--color-card-text-muted)]">{tr("Name:")}{" "}</span>
            {name}
          </div>
        ) : null}
        <div>
          <span className="text-[var(--color-card-text-muted)]">{tr("Schedule:")}{" "}</span>
          <span data-testid="schedule-line">{scheduleLine}</span>
        </div>
        {frequencyLine ? (
          <div>
            <span className="text-[var(--color-card-text-muted)]">{tr("Frequency:")}{" "}</span>
            {frequencyLine}
          </div>
        ) : null}
        {s.model ? (
          <div>
            <span className="text-[var(--color-card-text-muted)]">{tr("Model:")}{" "}</span>
            {s.model}
          </div>
        ) : null}
        {s.allow_network ? (
          <div>
            <span className="text-[var(--color-card-text-muted)]">{tr("Network:")}{" "}</span>
            {tr("egress allowed")}
          </div>
        ) : null}
        {s.private_emails ? (
          <div data-testid="schedule-private-emails">
            <span className="text-[var(--color-card-text-muted)]">{tr("Emails:")}{" "}</span>
            {tr("private, not saved to the Outbox")}
          </div>
        ) : null}
        {connectorsLine ? (
          <div data-testid="schedule-connectors">
            <span className="text-[var(--color-card-text-muted)]">{tr("Connectors:")}{" "}</span>
            {connectorsLine}
          </div>
        ) : null}
      </div>

      {noConnectors ? (
        <div
          data-testid="schedule-no-connectors"
          role="note"
          className="mt-2 rounded-md border border-[var(--color-warning-border)] px-2 py-1.5 text-[0.75rem] text-[var(--color-warning-text)]"
        >
          <span aria-hidden>⚠️ </span>
          <span className="font-medium">{tr("No connectors.")}</span> {tr("This task will run without any email, mailbox or data connectors, so it cannot send or fetch anything. Turn the connectors it needs on in this chat's Tools menu and schedule again, or add them to the task on the Background tasks page after approving.")}
        </div>
      ) : null}

      {editing && approval.status === "pending" && !executing ? (
        <div className="mt-2 grid gap-2">
          <label className="grid gap-1 text-[0.72rem] text-[var(--color-card-text-muted)]">
            {tr("Name")}
            <input
              value={editName}
              onChange={(e) => setEditName(e.target.value)}
              className="rounded-md border border-[var(--color-border)] bg-transparent px-2 py-1 text-[0.78rem] text-[var(--color-text-primary)] outline-none focus:border-[var(--color-accent)]"
            />
          </label>
          {s.recurring ? (
            <label className="grid gap-1 text-[0.72rem] text-[var(--color-card-text-muted)]">
              {tr("Cron schedule")}
              <input
                value={editCron}
                onChange={(e) => setEditCron(e.target.value)}
                className="rounded-md border border-[var(--color-border)] bg-transparent px-2 py-1 text-[0.78rem] text-[var(--color-text-primary)] outline-none focus:border-[var(--color-accent)]"
              />
            </label>
          ) : null}
          <label className="grid gap-1 text-[0.72rem] text-[var(--color-card-text-muted)]">
            {tr("Prompt")}
            <textarea
              value={editPrompt}
              onChange={(e) => setEditPrompt(e.target.value)}
              rows={6}
              className="rounded-md border border-[var(--color-border)] bg-transparent px-2 py-1 text-[0.78rem] text-[var(--color-text-primary)] outline-none focus:border-[var(--color-accent)]"
            />
          </label>
        </div>
      ) : promptPreview ? (
        <pre className="mt-2 max-h-40 overflow-auto whitespace-pre-wrap break-words rounded-md bg-[var(--color-surface-inset)] p-2 text-[0.75rem] text-[var(--color-text-primary)]">
          {promptPreview}
        </pre>
      ) : null}

      {approval.status === "pending" ? (
        executing ? (
          <ApprovalExecutingControls
            progress={approval.progress}
            submitting={submitting}
            submitError={submitError}
            onCheck={() => onResolve(true)}
          />
        ) : (
        <div className="mt-3 flex flex-col gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              className="rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-3 py-1.5 text-[0.75rem] font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)] disabled:opacity-50"
              disabled={submitting !== null || countdown.expired}
              onClick={() => onResolve(true, collectEdits())}
            >
              {submitting === "send"
                ? tr("Scheduling…")
                : editing && collectEdits()
                  ? tr("Approve with changes")
                  : tr("Approve & schedule")}
            </button>
            <button
              type="button"
              className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50"
              disabled={submitting !== null || countdown.expired}
              onClick={() => {
                setEditing((was) => {
                  if (was) {
                    // Discard: reset fields to the staged values.
                    setEditName(name);
                    setEditCron((s.cron ?? "").trim());
                    setEditPrompt((s.prompt ?? promptPreview).trim());
                  }
                  return !was;
                });
              }}
            >
              {editing ? tr("Discard edits") : tr("Edit…")}
            </button>
            <button
              type="button"
              className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50"
              disabled={submitting !== null || countdown.expired}
              onClick={() => onResolve(false)}
            >
              {submitting === "cancel" ? tr("Cancelling…") : tr("Cancel")}
            </button>
          </div>
          <ApprovalCountdown remaining={countdown.remaining} expired={countdown.expired} />
          <ApprovalSubmitError message={submitError} />
          {countdown.expired ? <AskAgainButton approval={approval} onAskAgain={onAskAgain} /> : null}
        </div>
        )
      ) : (
        <>
          {approval.resultText ? <ApprovalResult text={approval.resultText} /> : null}
          {isTimedOutApproval(approval) ? (
            <AskAgainButton approval={approval} onAskAgain={onAskAgain} />
          ) : null}
        </>
      )}
    </div>
  );
}

// ManageTasksCard renders the approval card for a manage_tasks call (#1152):
// changing or stopping tasks that already exist. Two things make this card
// different from the schedule_task one, and both come from the same place —
// this call acts on work the user already has running.
//
// It renders the SELECTOR rather than a resolved list. Resolving at staging time
// would produce a snapshot that could disagree with the executor's own
// resolution by the time the human clicks; the boundaries live where they are
// true instead (the tool refuses a filtered stop outright, the server caps an
// update's blast radius and refuses past it, and the post-approval result names
// every task it touched).
//
// And "stop" reads as destructive, because it is: a recurring job stops
// recurring, and there is no undo from chat.
//
// Prompt changes render as text, not as a one-line preview: each exact-text
// edit as the text it replaces and the text it becomes, text added at the end,
// or — marked as such — the whole new prompt of a full replacement. A user
// approving a "slight adjustment" has to be able to see that it is one.
function ManageTasksCard({
  approval,
  submitting,
  submitError,
  onResolve,
  onAskAgain,
}: {
  approval: Approval;
  submitting: "send" | "cancel" | null;
  submitError: string | null;
  onResolve: (approved: boolean) => void;
  onAskAgain?: (approval: Approval) => void;
}) {
  const executing = approvalIsExecuting(approval);
  const countdown = useApprovalCountdown(approval.expiresAt, approval.status, executing);
  const s = approval.summary as {
    action?: string;
    task_ids?: string[];
    match?: string[];
    changes?: string[];
    destructive?: boolean;
    consequence?: string;
    max_tasks?: number;
    prompt_edits?: { old?: string; new?: string }[];
    prompt_append?: string;
    prompt_replacement?: string;
  };
  const stopping = s.action === "stop";
  const ids = Array.isArray(s.task_ids) ? s.task_ids : [];
  const match = Array.isArray(s.match) ? s.match : [];
  const changes = Array.isArray(s.changes) ? s.changes : [];
  const promptEdits = Array.isArray(s.prompt_edits) ? s.prompt_edits : [];
  const promptBlock =
    "mt-1 max-h-48 overflow-auto whitespace-pre-wrap break-words rounded-md bg-[var(--color-surface-inset)] p-2 font-mono text-[0.72rem] text-[var(--color-text-primary)]";

  const record = approvalRecordView(
    approval,
    recordTitles(stopping ? tr("Stop scheduled tasks") : tr("Change scheduled tasks")),
  );

  const title = record
    ? record.title
    : executing
      ? stopping
        ? tr("Stopping tasks…")
        : tr("Updating tasks…")
      : approval.status === "pending"
      ? stopping
        ? tr("Stop scheduled tasks?")
        : tr("Change scheduled tasks?")
      : approval.status === "approved"
        ? stopping
          ? tr("Tasks stopped")
          : tr("Tasks updated")
        : approval.status === "rejected"
          ? tr("Change cancelled")
          : approval.status === "execution_unknown"
            ? tr("Approved — outcome not recorded")
            : tr("Change failed");

  const statusStyle =
    record
      ? record.style
      : executing
      ? { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" }
      : approval.status === "pending"
      ? {
          borderColor: stopping ? "var(--color-danger, #b3261e)" : "var(--color-accent)",
        }
      : undefined;

  return (
    <div
      data-approval-id={approval.id}
      data-tool="manage_tasks"
      data-destructive={stopping ? "true" : undefined}
      data-record-outcome={record?.outcome}
      className="rounded-[var(--radius-lg)] border bg-[var(--color-card-bg)] px-3 py-2.5 text-[0.8125rem] leading-[1.5]"
      style={statusStyle}
    >
      <div className="mb-2 flex items-center gap-2">
        <span aria-hidden>{record ? record.icon : stopping ? "🛑" : "✏️"}</span>
        <span className="font-medium">{title}</span>
      </div>

      <div className="grid gap-0.5 break-words text-[0.78rem] text-[var(--color-text-secondary)]">
        {ids.length > 0 ? (
          <div>
            <span className="text-[var(--color-card-text-muted)]">
              {tCount(ids.length, "Task: ", "Tasks ({0}): ")}
            </span>
            <code className="text-[0.72rem]">{ids.join(", ")}</code>
          </div>
        ) : null}
        {match.length > 0 ? (
          <div>
            <span className="text-[var(--color-card-text-muted)]">{tr("Applies to every task where:")}{" "}</span>
            {match.join("; ")}
            {s.max_tasks ? (
              <span className="text-[var(--color-card-text-muted)]">
        {tCount(s.max_tasks, "(refused above 1 match)", "(refused above {0} matches)")}
      </span>
            ) : null}
          </div>
        ) : null}
      </div>

      {changes.length > 0 ? (
        <ul className="mt-2 grid gap-0.5 rounded-md bg-[var(--color-surface-inset)] p-2 text-[0.75rem] text-[var(--color-text-primary)]">
          {changes.map((line) => (
            <li key={line}>{line}</li>
          ))}
        </ul>
      ) : null}

      {promptEdits.length > 0 ? (
        <div data-testid="manage-tasks-prompt-edits" className="mt-2 grid gap-2 text-[0.75rem]">
          <div className="text-[var(--color-text-secondary)]">
            {tr("Edits to each task's current prompt (everything else is kept):")}
          </div>
          {promptEdits.map((edit, i) => (
            <div key={i} className="grid gap-1">
              <div>
                <span className="text-[var(--color-card-text-muted)]">{tr("Replace:")}</span>
                <div className={promptBlock}>
                  <del>{cardText(edit.old ?? "")}</del>
                </div>
              </div>
              <div>
                <span className="text-[var(--color-card-text-muted)]">{tr("With:")}</span>
                <div className={promptBlock}>
                  {edit.new ? <ins className="no-underline">{cardText(edit.new)}</ins> : <em>{tr("(removed)")}</em>}
                </div>
              </div>
            </div>
          ))}
        </div>
      ) : null}

      {s.prompt_append ? (
        <div data-testid="manage-tasks-prompt-append" className="mt-2 text-[0.75rem]">
          <span className="text-[var(--color-text-secondary)]">
            {tr("Added to the end of each task's prompt (everything else is kept):")}
          </span>
          <div className={promptBlock}>{cardText(s.prompt_append)}</div>
        </div>
      ) : null}

      {s.prompt_replacement ? (
        <div data-testid="manage-tasks-prompt-replacement" className="mt-2 text-[0.75rem]">
          <span className="font-medium text-[var(--color-danger,#b3261e)]">
            {tr("New prompt — replaces each task's whole current prompt; anything not in this text is removed:")}
          </span>
          <div className={promptBlock}>{cardText(s.prompt_replacement)}</div>
        </div>
      ) : null}

      {s.consequence ? (
        <p className="mt-2 text-[0.75rem] text-[var(--color-text-secondary)]">{s.consequence}</p>
      ) : null}

      {approval.status === "pending" ? (
        executing ? (
          <ApprovalExecutingControls
            progress={approval.progress}
            submitting={submitting}
            submitError={submitError}
            onCheck={() => onResolve(true)}
          />
        ) : (
        <div className="mt-3 flex flex-col gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              className="rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-3 py-1.5 text-[0.75rem] font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)] disabled:opacity-50"
              disabled={submitting !== null || countdown.expired}
              onClick={() => onResolve(true)}
            >
              {submitting === "send"
                ? stopping
                  ? tr("Stopping…")
                  : tr("Updating…")
                : stopping
                  ? tr("Approve & stop")
                  : tr("Approve & update")}
            </button>
            <button
              type="button"
              className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50"
              disabled={submitting !== null || countdown.expired}
              onClick={() => onResolve(false)}
            >
              {submitting === "cancel" ? tr("Cancelling…") : tr("Cancel")}
            </button>
          </div>
          <ApprovalCountdown remaining={countdown.remaining} expired={countdown.expired} />
          <ApprovalSubmitError message={submitError} />
          {countdown.expired ? <AskAgainButton approval={approval} onAskAgain={onAskAgain} /> : null}
        </div>
        )
      ) : (
        <>
          {approval.resultText ? <ApprovalResult text={approval.resultText} /> : null}
          {isTimedOutApproval(approval) ? (
            <AskAgainButton approval={approval} onAskAgain={onAskAgain} />
          ) : null}
        </>
      )}
    </div>
  );
}

// connectorAccessChip says what a connector's tools can do (httpapi
// connectorAccess), or null for a level this version does not know and a card
// staged before the server sent one.
function connectorAccessChip(level: string | undefined): { tone: StatusTone; label: string; title: string } | null {
  switch (level) {
    case "read_only":
      return { tone: "neutral", label: tr("Read-only"), title: tr("Its tools only read data.") };
    case "write":
      return { tone: "warning", label: tr("Write-capable"), title: tr("Its tools can make changes.") };
    case "mixed":
      return { tone: "warning", label: tr("Read and write"), title: tr("Some of its tools only read data, and some can make changes.") };
    case "undeclared":
      return { tone: "neutral", label: tr("Access not declared"), title: tr("Not every tool is marked read-only, so assume it can make changes.") };
    default:
      return null;
  }
}

function EnableMCPConnectorsCard({
  approval,
  submitting,
  submitError,
  onResolve,
  onAskAgain,
}: {
  approval: Approval;
  submitting: "send" | "cancel" | null;
  submitError: string | null;
  onResolve: (approved: boolean) => void;
  onAskAgain?: (approval: Approval) => void;
}) {
  const executing = approval.status === "pending" && approvalIsExecuting(approval);
  const countdown = useApprovalCountdown(approval.expiresAt, approval.status, executing);
  const s = approval.summary as Record<string, unknown>;
  const labels = Array.isArray(s.labels)
    ? (s.labels as unknown[]).filter((x): x is string => typeof x === "string")
    : Array.isArray(s.connectors)
      ? (s.connectors as unknown[]).filter((x): x is string => typeof x === "string")
      : [];
  const reason = typeof s.reason === "string" ? s.reason.trim() : "";
  const strings = (v: unknown) => (Array.isArray(v) ? v.map((x) => (typeof x === "string" ? x : "")) : []);
  const access = strings(s.access);
  const alreadyOn = strings(s.already_enabled_labels).filter(Boolean);
  const rows = labels.map((label, i) => ({ label, chip: connectorAccessChip(access[i]) }));
  const showAccess = rows.some((row) => row.chip !== null);
  // The card's words agree with how many connectors it names (QA #2102:
  // "MCP connector(s) enabled ✓").
  const connectorCount = labels.length;

  // Turned on without asking (Auto-approve or Autonomous mode): a record.
  const record = approvalRecordView(
    approval,
    recordTitles(tCount(connectorCount, "Enable MCP connector", "Enable MCP connectors")),
  );

  const title = record
    ? record.title
    : executing
    ? tCount(connectorCount, "Enabling the connector…", "Enabling the connectors…")
    : approval.status === "pending"
      ? tr("ACTION REQUIRED · Enable {0}?", [tCount(connectorCount, "MCP connector", "MCP connectors")])
      : approval.status === "approved"
        ? tCount(connectorCount, "MCP connector enabled ✓", "MCP connectors enabled ✓")
        : approval.status === "rejected"
          ? tr("Connector enablement declined")
          : approval.status === "execution_unknown"
            ? tr("Approved — outcome not recorded")
            : tr("Connector enablement failed");

  const statusStyle = record
    ? record.style
    : executing
    ? { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" }
    : approval.status === "pending"
      ? { borderColor: "var(--color-accent)" }
      : approval.status === "execution_unknown"
        ? { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" }
        : undefined;

  return (
    <div
      data-approval-id={approval.id}
      data-tool="enable_mcp_connectors"
      data-record-outcome={record?.outcome}
      className="rounded-[var(--radius-lg)] border bg-[var(--color-card-bg)] px-3 py-2.5 text-[0.8125rem] leading-[1.5]"
      style={statusStyle}
    >
      <div className="mb-2 flex items-center gap-2">
        {record ? (
          <span aria-hidden>{record.icon}</span>
        ) : (
          <Icon name="tools" className="h-3.5 w-3.5 shrink-0 text-[var(--color-text-secondary)]" />
        )}
        <span className="font-medium">{title}</span>
      </div>

      <div className="grid gap-1 break-words text-[0.78rem] text-[var(--color-text-secondary)]">
        {labels.length > 0 && !showAccess ? (
          <div>
            <span className="text-[var(--color-card-text-muted)]">
              {tCount(labels.length, "Connector: ", "Connectors ({0}): ")}
            </span>
            <span className="font-medium text-[var(--color-text-primary)]">
              {formatList(labels)}
            </span>
          </div>
        ) : null}
        {showAccess ? (
          <ul data-testid="connector-access" aria-label={tr("What each connector can do")} className="grid gap-1">
            {rows.map(({ label, chip }) => (
              <li key={label} className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
                <span className="min-w-0 font-medium text-[var(--color-text-primary)]">{label}</span>
                {chip ? (
                  <StatusChip tone={chip.tone} title={chip.title}>
                    {chip.label}
                  </StatusChip>
                ) : null}
              </li>
            ))}
          </ul>
        ) : null}
        {s.scope === "conversation" ? (
          <div data-testid="connector-scope">
            <span className="text-[var(--color-card-text-muted)]">{tr("Applies to:")}{" "}</span>
            {tr("This conversation only")}
          </div>
        ) : null}
        {alreadyOn.length > 0 ? (
          <div data-testid="connector-already-on">
            <span className="text-[var(--color-card-text-muted)]">{tr("Already on here, nothing to approve:")}{" "}</span>
            {formatList(alreadyOn)}
          </div>
        ) : null}
        {reason ? (
          <div>
            <span className="text-[var(--color-card-text-muted)]">{tr("Why:")}{" "}</span>
            {reason}
          </div>
        ) : null}
      </div>

      {approval.status === "pending" ? (
        executing ? (
          <div className="mt-2.5 flex items-center gap-2 text-[0.75rem] text-[var(--color-text-secondary)]">
            <span>
              {tCount(connectorCount, "Enabling the connector and continuing the turn…", "Enabling the connectors and continuing the turn…")}
            </span>
          </div>
        ) : (
          <div className="mt-2.5 flex flex-col gap-2">
            <div className="flex flex-wrap items-center gap-2">
              <button
                type="button"
                disabled={submitting !== null || countdown.expired}
                onClick={() => onResolve(true)}
                className="rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-3 py-1.5 text-[0.75rem] font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)] disabled:opacity-50"
              >
                {submitting === "send" ? tr("Enabling…") : tr("Approve & continue")}
              </button>
              <button
                type="button"
                disabled={submitting !== null || countdown.expired}
                onClick={() => onResolve(false)}
                className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] bg-transparent px-3 py-1.5 text-[0.75rem] font-medium text-[var(--color-text-secondary)] transition hover:bg-[var(--color-bg-hover)] disabled:opacity-50"
              >
                {submitting === "cancel" ? tr("Declining…") : tr("Decline")}
              </button>
            </div>
            <ApprovalCountdown remaining={countdown.remaining} expired={countdown.expired} />
            {submitError ? <ApprovalSubmitError message={submitError} /> : null}
            {countdown.expired ? <AskAgainButton approval={approval} onAskAgain={onAskAgain} /> : null}
          </div>
        )
      ) : (
        <>
          {approval.resultText ? <ApprovalResult text={approval.resultText} /> : null}
          {isTimedOutApproval(approval) ? (
            <AskAgainButton approval={approval} onAskAgain={onAskAgain} />
          ) : null}
        </>
      )}
    </div>
  );
}

// formatRunAt renders an ISO-8601 instant as a readable local datetime for the
// schedule_task card, falling back to the raw string if it doesn't parse.
function formatRunAt(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString(getLanguage(), {
    dateStyle: "medium",
    timeStyle: "short",
  });
}

// SuggestAdvancedModelCard renders an inline nudge when the agent
// detects it's stuck on a workload that the advanced tier would handle
// better. Three actions:
//   - Switch & retry (default): pin the conversation to advanced and
//     immediately re-submit the prior user turn under the new model.
//   - Just switch: pin to advanced; the user will compose the next
//     prompt themselves.
//   - Dismiss: close the card. The server records a rejection so the
//     gate's user-turn cooldown applies before another suggestion.
//
// The server is authoritative on the recommended slug
// (agent.AdvancedModelSlug) — we don't accept it from the agent.
type SuggestAction = "switch_and_retry" | "switch_only" | "dismiss";

function SuggestAdvancedModelCard({
  approval,
  conversationId,
  onResolved,
  onModelSwitched,
  onSwitchAndRetry,
}: {
  approval: Approval;
  conversationId: string;
  onResolved: (next: Approval) => void;
  onModelSwitched?: (model: string) => void;
  // Receives the model the conversation was just pinned to: the retry must
  // send it explicitly, because the caller's selected-model state has not
  // re-rendered yet and would resend (and re-pin) the old model. Absent when
  // there is no prompt to retry (the last turn is fleet's own or an
  // administrator's message), and then the card offers no Switch & retry.
  onSwitchAndRetry?: (model: string) => void | Promise<void>;
}) {
  const [pending, setPending] = useState<SuggestAction | null>(null);
  // Same contract as ApprovalCard.resolve: a failed POST leaves the nudge
  // pending (the server never recorded a choice) and says why, inline.
  const [submitError, setSubmitError] = useState<string | null>(null);

  const reason = approval.summary.reason ?? tr("Switching to the fallback model may handle this better.");
  const recommendedSlug = approval.summary.recommend_model ?? currentAdvancedModel();
  const recommendedLabel = labelForModel(recommendedSlug);

  const submit = async (action: SuggestAction) => {
    if (pending || approval.status !== "pending" || !conversationId) return;
    setPending(action);
    setSubmitError(null);
    try {
      const approvalUrl = conversationApprovalApiUrl(conversationId, approval.id);
      if (!approvalUrl) {
        // Both ids are server-minted UUIDs; anything else is not sent, so
        // no id can steer this POST to another path or origin.
        setSubmitError(tr("This approval has an invalid id and can't be sent."));
        return;
      }
      const response = await fetch(approvalUrl, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          approved: action !== "dismiss",
          action,
        }),
      });
      if (!response.ok) {
        setSubmitError(await describeSubmitFailure(response));
        return;
      }
      const data = (await response.json()) as {
        status: ApprovalStatus;
        action?: SuggestAction;
        model?: string;
        result_text?: string;
      };
      // Do not run this through approvalStatusFromOutcome: the winning pin
      // response omits is_err (the model flip IS the outcome). Treating a
      // missing boolean as execution_unknown would hide a successful switch.
      onResolved({
        ...approval,
        status: data.status,
        resultText: data.result_text,
        executing: false,
      });
      if (data.status === "approved" && data.model) {
        onModelSwitched?.(data.model);
        if (action === "switch_and_retry") {
          await onSwitchAndRetry?.(data.model);
        }
      }
    } catch (err) {
      setSubmitError(
        tr("Couldn't reach the server ({0}).", [errorMessage(err, tr("request failed"))]),
      );
    } finally {
      setPending(null);
    }
  };

  const record = approvalRecordView(approval, recordTitles(tr("Switch to {0}", [recommendedLabel])));

  const statusStyle: React.CSSProperties =
    record
      ? record.style
      : approval.status === "approved"
      ? { borderColor: "var(--color-success-border)", color: "var(--color-success-text)" }
      : approval.status === "rejected"
        ? { borderColor: "var(--color-border-strong)", color: "var(--color-card-text-muted)" }
        : approval.status === "failed"
          ? { borderColor: "var(--color-danger-border)", color: "var(--color-danger-text)" }
          : approval.status === "execution_unknown"
            ? { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" }
          : { borderColor: "var(--color-accent)", color: "var(--color-text-primary)" };

  const title = record
    ? record.title
    : approval.status === "pending"
      ? tr("Try {0} for the rest of this chat?", [recommendedLabel])
      : approval.status === "approved"
        ? tr("Switched to {0}", [recommendedLabel])
        : approval.status === "rejected"
          ? tr("Suggestion dismissed")
          : approval.status === "execution_unknown"
            ? tr("Approved — outcome not recorded")
            : tr("Suggestion failed");

  return (
    <div
      data-approval-id={approval.id}
      data-tool="suggest_advanced_model"
      data-record-outcome={record?.outcome}
      className="rounded-[var(--radius-lg)] border bg-[var(--color-card-bg)] px-3 py-2.5 text-[0.8125rem] leading-[1.5]"
      style={statusStyle}
    >
      <div className="mb-2 flex items-center gap-2">
        <span aria-hidden>{record ? record.icon : "✨"}</span>
        <span className="font-medium">{title}</span>
      </div>
      <p className="text-[0.78rem] text-[var(--color-text-secondary)]">{reason}</p>

      {approval.status === "pending" ? (
        <div className="mt-3 flex flex-wrap items-center gap-2">
          {onSwitchAndRetry ? (
            <button
              type="button"
              className="rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-3 py-1.5 text-[0.75rem] font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)] disabled:opacity-50"
              disabled={pending !== null}
              onClick={() => void submit("switch_and_retry")}
            >
              {pending === "switch_and_retry" ? tr("Switching…") : tr("Switch & retry")}
            </button>
          ) : null}
          <button
            type="button"
            className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50"
            disabled={pending !== null}
            onClick={() => void submit("switch_only")}
          >
            {pending === "switch_only" ? tr("Switching…") : tr("Just switch")}
          </button>
          <button
            type="button"
            className="rounded-[var(--radius-md)] border border-transparent px-3 py-1.5 text-[0.75rem] text-[var(--color-card-text-muted)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50"
            disabled={pending !== null}
            onClick={() => void submit("dismiss")}
          >
            {pending === "dismiss" ? tr("Dismissing…") : tr("Dismiss")}
          </button>
          <ApprovalSubmitError message={submitError} />
        </div>
      ) : approval.resultText ? (
        <ApprovalResult text={approval.resultText} />
      ) : null}
    </div>
  );
}

// EmailPreview renders a staged email exactly as SendGrid will ship it,
// inside a sandboxed iframe so no third-party markup can touch the host
// page. The mobile/desktop toggle is a fixed-width container (not CSS
// zoom) so CSS media queries in the email body fire the same way real
// mail clients evaluate them. The inbox light/dark swap just changes
// the stage background around the iframe — we intentionally don't try
// to fake client-side color inversion (which requires same-origin
// scripting and conflicts with sandboxing).
export function EmailPreview({
  html,
  isHtml,
  viewport,
  inbox,
  showRaw,
  contentOverflow,
  onViewportChange,
  onInboxChange,
  onShowRawChange,
  onOpenBeside,
  fill = false,
}: {
  html: string;
  isHtml: boolean;
  viewport: PreviewViewport;
  inbox: PreviewInbox;
  showRaw: boolean;
  contentOverflow: boolean;
  onViewportChange: (v: PreviewViewport) => void;
  onInboxChange: (i: PreviewInbox) => void;
  // Absent hides the source toggle: the source is already on screen.
  onShowRawChange?: (v: boolean) => void;
  // Present when the email can open in the side panel (docs/SIDE-PANEL.md).
  onOpenBeside?: () => void;
  // The side panel's own preview: it fills the height it is given, and the
  // email scrolls inside it, so there is nothing to expand.
  fill?: boolean;
}) {
  const viewportPx = PREVIEW_WIDTHS[viewport];
  // The stage is chrome AROUND the iframe, not part of the email, so it tracks
  // the deployment palette. This was the literal #f4f6fb — fleet's own light page
  // color — which read as a foreign tint inside a bundle-themed shell.
  const stageBg = inbox === "dark" ? "#121212" : "var(--color-surface-2, #f4f6fb)";
  const iframeRef = useRef<HTMLIFrameElement | null>(null);
  // Track the viewport width so the Desktop button can be hidden on
  // phones — there's no point showing a 600px inbox width on a 360px
  // screen, it'll just look like a shrunken blob.
  const [windowWidth, setWindowWidth] = useState(
    typeof window === "undefined" ? 1024 : window.innerWidth,
  );
  const [expanded, setExpanded] = useState(false);
  const [contentHeight, setContentHeight] = useState<number | null>(null);
  useEffect(() => {
    const handler = () => setWindowWidth(window.innerWidth);
    window.addEventListener("resize", handler);
    return () => window.removeEventListener("resize", handler);
  }, []);
  // Reserve a bit of room for padding around the preview stage.
  const canShowDesktop = fill || windowWidth >= PREVIEW_WIDTHS.desktop + 40;
  // If the user picked Desktop on a wide window and then resized the
  // window narrow, fall back to Mobile so nothing looks broken.
  useEffect(() => {
    if (!canShowDesktop && viewport === "desktop") {
      onViewportChange("mobile");
    }
  }, [canShowDesktop, viewport, onViewportChange]);

  // If the payload was clipped server-side, warn the user. Rendering a
  // partial HTML document can cut off mid-tag and look broken; still
  // better than hiding the preview entirely.
  const overflowNotice = contentOverflow
    ? tr("Body exceeded the 1 MiB preview cap — the tail is truncated. The full email will still be sent.")
    : null;

  // Dark-mode color inversion. Real email clients (Outlook dark,
  // Gmail dark, Apple Mail dark) forcibly swap light backgrounds for
  // dark ones and bump text contrast. The preview can replicate that
  // by poking at the iframe's DOM post-load — which requires
  // sandbox="allow-same-origin" (no scripts still, so LLM HTML stays
  // inert). Color maps mirror the flag repo's email-preview.html so
  // emails rendered in both places look identical.
  // Stabilized with useCallback so the effect below can list it as a real
  // dependency (honest deps, no suppression) and the iframe onLoad handler
  // gets a stable identity. It only reads `inbox` plus the stable iframe ref
  // and module-level color maps, so `[inbox]` is the complete dep set.
  const applyInboxMode = useCallback(() => {
    const frame = iframeRef.current;
    if (!frame) return;
    try {
      const doc = frame.contentDocument;
      if (!doc) return;
      const bodyHeight = doc.body?.scrollHeight ?? 0;
      const docHeight = doc.documentElement?.scrollHeight ?? 0;
      const measured =
        docHeight > frame.clientHeight + 4
          ? docHeight
          : bodyHeight > 0
            ? bodyHeight
            : docHeight;
      if (measured > 0) {
        setContentHeight(measured);
      }
      // Always start from original before applying a swap so
      // toggling back and forth is clean.
      const els = doc.querySelectorAll<HTMLElement>("[data-ep-orig]");
      els.forEach((el) => {
        const orig = el.getAttribute("data-ep-orig") || "";
        el.setAttribute("style", orig);
      });
      if (inbox !== "dark") {
        return;
      }
      doc.querySelectorAll<HTMLElement>("body, body *").forEach((el) => {
        if (!el.getAttribute("data-ep-orig")) {
          el.setAttribute("data-ep-orig", el.getAttribute("style") || "");
        }
        const cs = doc.defaultView?.getComputedStyle(el);
        if (!cs) return;
        // Tuned map first (fleet's own palette), algorithmic fallback second so a
        // bundle-themed email inverts sensibly instead of not at all.
        const swapBG =
          DARK_BG_MAP[normRgb(cs.backgroundColor)] ?? darkenBackground(cs.backgroundColor);
        if (swapBG) el.style.setProperty("background-color", swapBG, "important");
        const swapText = DARK_TEXT_MAP[normRgb(cs.color)] ?? lightenText(cs.color);
        if (swapText) el.style.setProperty("color", swapText, "important");
        const swapBorder =
          DARK_BORDER_MAP[normRgb(cs.borderTopColor)] ?? darkenBorder(cs.borderTopColor);
        if (swapBorder) {
          el.style.setProperty("border-top-color", swapBorder, "important");
          el.style.setProperty("border-right-color", swapBorder, "important");
          el.style.setProperty("border-bottom-color", swapBorder, "important");
          el.style.setProperty("border-left-color", swapBorder, "important");
        }
      });
    } catch {
      // Cross-origin or transient load state — ignore, next onLoad retries.
    }
  }, [inbox]);
  // Re-apply when the inbox mode flips or the HTML payload changes (the
  // iframe reloads, so the previous swap is gone). `html` stays a dep
  // because applyInboxMode itself doesn't read it — it's the reload trigger.
  useEffect(() => {
    applyInboxMode();
  }, [applyInboxMode, html]);

  const openBeside = onOpenBeside ? (
    <button
      type="button"
      data-testid="email-open-beside"
      className="inline-flex items-center gap-1 underline text-[var(--color-card-text-muted)] hover:text-[var(--color-text-primary)]"
      onClick={onOpenBeside}
    >
      <Icon name="panel-left" className="size-3.5 -scale-x-100 rtl:scale-x-100" />
      {tr("Open in side panel")}
    </button>
  ) : null;

  if (!isHtml) {
    // Plain-text emails: stick with the simple monospaced view and
    // skip the viewport toolbar. Still wrap in a bordered box so it
    // visually matches the approval card styling.
    return (
      <div className={fill ? "flex min-h-0 min-w-0 flex-1 flex-col p-3" : "mt-2 min-w-0 max-w-full"}>
        {openBeside ? <div className="mb-1 flex justify-end text-[0.7rem]">{openBeside}</div> : null}
        {overflowNotice ? (
          <p className="mb-1 text-[0.7rem] text-[var(--color-card-text-muted)]">{overflowNotice}</p>
        ) : null}
        <pre
          className={`${fill ? "min-h-0 flex-1" : "max-h-[16rem]"} min-w-0 max-w-full overflow-auto rounded-[0.6rem] border border-[var(--color-border)] bg-[var(--color-surface-inset)] px-2 py-1.5 text-[0.75rem] leading-[1.45] text-[var(--color-text-secondary)] whitespace-pre-wrap ${fill ? "break-words" : "break-all"}`}
          style={{ fontFamily: "var(--font-code)" }}
        >
          {html}
        </pre>
      </div>
    );
  }

  return (
    <div className={fill ? "flex min-h-0 min-w-0 flex-1 flex-col" : "mt-2 min-w-0 max-w-full overflow-hidden rounded-[0.6rem] border border-[var(--color-border)]"}>
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--color-border)] bg-[var(--color-surface-inset)] px-2 py-1.5 text-[0.7rem]">
        <div className="flex flex-wrap items-center gap-2">
          <SegGroup label={tr("Inbox")}>
            <SegButton active={inbox === "light"} onClick={() => onInboxChange("light")}>{tr("Light\u0004theme")}</SegButton>
            <SegButton active={inbox === "dark"} onClick={() => onInboxChange("dark")}>{tr("Dark\u0004theme")}</SegButton>
          </SegGroup>
          {canShowDesktop ? (
            <SegGroup label={tr("Size")}>
              <SegButton active={viewport === "mobile"} onClick={() => onViewportChange("mobile")}>{tr("Mobile")}</SegButton>
              <SegButton active={viewport === "desktop"} onClick={() => onViewportChange("desktop")}>{tr("Desktop")}</SegButton>
            </SegGroup>
          ) : null}
        </div>
        <div className="flex flex-wrap items-center gap-3">
          {openBeside}
          {onShowRawChange ? (
            <button
              type="button"
              className="underline text-[var(--color-card-text-muted)] hover:text-[var(--color-text-primary)]"
              onClick={() => onShowRawChange(!showRaw)}
            >
              {showRaw ? tr("Hide source") : tr("Show source")}
            </button>
          ) : null}
        </div>
      </div>

      {overflowNotice ? (
        <p className="border-b border-[var(--color-border)] bg-[var(--color-overlay-soft)] px-2 py-1 text-[0.7rem] text-[var(--color-card-text-muted)]">
          {overflowNotice}
        </p>
      ) : null}

      <div
        className={`flex justify-center px-1.5 py-2 transition-colors sm:px-2 sm:py-3 ${fill ? "min-h-0 flex-1" : ""}`}
        style={{ background: stageBg }}
      >
        <iframe
          ref={iframeRef}
          onLoad={applyInboxMode}
          key={`${viewport}`}
          title={tr("Email preview")}
          /* allow-same-origin lets the parent touch the iframe DOM to
             apply dark-mode color swaps. No allow-scripts → arbitrary
             LLM HTML still can't execute JS.
             On phones (<640px), pointer-events-none while collapsed prevents
             the iframe from trapping vertical thumb scrolling in long email
             chats; expanding renders the full height inline. */
          sandbox="allow-same-origin"
          srcDoc={html}
          className={`rounded-[0.4rem] border border-black/10 bg-white transition-[width,height] duration-base ${
            expanded || fill ? "pointer-events-auto" : "pointer-events-none sm:pointer-events-auto"
          }`}
          style={{
            width: `${viewportPx}px`,
            maxWidth: "100%",
            height: fill
              ? "100%"
              : expanded
              ? `${Math.min(Math.max(contentHeight ?? 680, 448), 2400)}px`
              : contentHeight
                ? `${Math.min(Math.max(contentHeight, 160), windowWidth < 640 ? 320 : 448)}px`
                : windowWidth < 640
                  ? "20rem"
                  : "28rem",
          }}
        />
      </div>

      {!fill && (windowWidth < 640 || (contentHeight ?? 0) > 448) ? (
        <div className="flex items-center justify-center border-t border-[var(--color-border)] bg-[var(--color-surface-inset)] px-2 py-1">
          <button
            type="button"
            onClick={() => setExpanded((v) => !v)}
            className="text-[0.72rem] font-medium text-[var(--color-card-link)] hover:underline"
          >
            {expanded ? tr("Collapse email preview") : tr("Expand full email")}
          </button>
        </div>
      ) : null}

      {showRaw ? (
        <pre
          className="max-h-[14rem] min-w-0 max-w-full overflow-auto border-t border-[var(--color-border)] bg-[var(--color-surface-inset)] px-2 py-1.5 text-[0.72rem] leading-[1.45] text-[var(--color-text-secondary)] whitespace-pre-wrap break-all"
          style={{ fontFamily: "var(--font-code)" }}
        >
          {html}
        </pre>
      ) : null}
    </div>
  );
}

// Dark-mode color maps ported from flag's email-preview.html. Keys are
// normalized rgb() strings — lowercased, whitespace-stripped — because
// the browser's getComputedStyle always returns colors in that form.
// Values are the tuned dark-mode hex substitutes; contrast ratios were
// picked in flag to hit WCAG AA against the new backgrounds.
//
// These are an OVERRIDE LAYER, not the whole story. Every key is a hex from
// fleet's own canonical email palette, so an email themed by a client-config
// bundle (whose theme find-replaces those hexes for its own) matched almost
// nothing and the dark preview half-inverted — a few whites swapped, everything
// else stayed light, which reads as a broken preview rather than a dark inbox.
// darkenBackground / lightenText below are the palette-agnostic fallback for any
// color the maps don't name; the maps stay so fleet's own emails keep their
// hand-tuned appearance exactly.
const DARK_BG_MAP: Record<string, string> = {
  "rgb(244,246,251)": "#1e1e2e",
  "rgb(250,250,250)": "#2a2a3c",
  "rgb(238,243,255)": "#252538",
  "rgb(255,247,232)": "#2e2518",
  "rgb(239,250,243)": "#1a2e20",
  "rgb(255,255,255)": "#2a2a3c",
  "rgb(98,98,160)": "#5A5494",
};
const DARK_TEXT_MAP: Record<string, string> = {
  "rgb(20,24,36)": "#e0e0e0",
  "rgb(51,65,95)": "#c0c8d8",
  "rgb(88,111,124)": "#9aa8b4",
  "rgb(92,106,135)": "#9aa8b4",
  "rgb(143,90,18)": "#f0a040",
  "rgb(28,90,51)": "#4ADE80",
  "rgb(124,31,31)": "#FF6B6B",
};
const DARK_BORDER_MAP: Record<string, string> = {
  "rgb(215,222,238)": "#3a3a50",
  "rgb(230,235,245)": "#3a3a50",
  "rgb(240,215,175)": "#5a4520",
  "rgb(205,237,216)": "#2a5035",
};

function normRgb(c: string): string {
  return c.toLowerCase().replace(/\s+/g, "");
}

// parseRgb pulls the channels out of whatever getComputedStyle returned. Returns
// null for `transparent` / rgba(...,0) so a see-through element is left alone
// rather than being painted an opaque dark box.
function parseRgb(c: string): [number, number, number] | null {
  const m = /^rgba?\((\d+),(\d+),(\d+)(?:,([\d.]+))?\)$/.exec(normRgb(c));
  if (!m) return null;
  if (m[4] !== undefined && Number(m[4]) === 0) return null;
  return [Number(m[1]), Number(m[2]), Number(m[3])];
}

// Relative luminance, same formula as the WCAG contrast maths.
function relLum([r, g, b]: [number, number, number]): number {
  const f = (v: number) => {
    const s = v / 255;
    return s <= 0.04045 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
  };
  return 0.2126 * f(r) + 0.7152 * f(g) + 0.0722 * f(b);
}

// Hue-preserving lightness remap, done in HSL so a branded accent keeps its
// identity: a yellow rule stays yellow and a blue CTA stays blue, they just move
// to a lightness that works against an inverted surface. This is the same shape
// of transform a real dark-mode-forcing client applies, and deliberately an
// approximation — the preview says "roughly how this reads in a dark inbox", not
// "pixel-exact Gmail".
function remapLightness(
  [r, g, b]: [number, number, number],
  lo: number,
  hi: number,
  desaturate: number,
): string {
  const rn = r / 255;
  const gn = g / 255;
  const bn = b / 255;
  const max = Math.max(rn, gn, bn);
  const min = Math.min(rn, gn, bn);
  const l = (max + min) / 2;
  let h = 0;
  let s = 0;
  if (max !== min) {
    const d = max - min;
    s = l > 0.5 ? d / (2 - max - min) : d / (max + min);
    if (max === rn) h = ((gn - bn) / d + (gn < bn ? 6 : 0)) / 6;
    else if (max === gn) h = ((bn - rn) / d + 2) / 6;
    else h = ((rn - gn) / d + 4) / 6;
  }
  // Invert lightness, then compress into the target band so the result is
  // always usable regardless of how extreme the input was.
  const target = lo + (1 - l) * (hi - lo);
  return `hsl(${Math.round(h * 360)} ${Math.round(s * desaturate * 100)}% ${Math.round(target * 100)}%)`;
}

// A light surface becomes a dark one; an already-dark surface is left alone (an
// email whose header is deliberately near-black should stay near-black).
function darkenBackground(c: string): string | null {
  const rgb = parseRgb(c);
  if (!rgb) return null;
  if (relLum(rgb) < 0.22) return null;
  return remapLightness(rgb, 0.1, 0.26, 0.55);
}

// Dark body text becomes light. Text that is already light (e.g. white on a
// branded header band) is left alone so it doesn't get flipped to unreadable.
function lightenText(c: string): string | null {
  const rgb = parseRgb(c);
  if (!rgb) return null;
  if (relLum(rgb) > 0.5) return null;
  return remapLightness(rgb, 0.72, 0.95, 0.5);
}

// Borders land mid-band: visible against a dark surface without becoming a line
// of hard contrast.
function darkenBorder(c: string): string | null {
  const rgb = parseRgb(c);
  if (!rgb) return null;
  if (relLum(rgb) < 0.15) return null;
  return remapLightness(rgb, 0.24, 0.38, 0.4);
}

function SegGroup({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="inline-flex items-center gap-1.5">
      <span className="text-[0.68rem] uppercase tracking-wide text-[var(--color-card-text-muted)]">{label}</span>
      <div role="group" aria-label={label} className="seg">
        {children}
      </div>
    </div>
  );
}

function SegButton({
  active,
  onClick,
  children,
}: {
  active: boolean;
  onClick: () => void;
  children: ReactNode;
}) {
  return (
    <button type="button" aria-pressed={active} className="seg-option" onClick={onClick}>
      {children}
    </button>
  );
}

// A conversation's directory in a workspace root, wherever the server keeps it
// (/var/lib/fleet/workspace/<id>/, /opt/chat/workspace/<uuid>/), or the bare
// /workspace/ mount. An id starts with a letter or digit, so ".." is no id.
const WORKSPACE_DIR =
  /^(?:\/var\/lib\/fleet\/workspace\/[a-z0-9][\w-]*\/|\/(?:[^/]+\/)*workspace\/[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\/|\/workspace\/)/i;

// displayAttachmentPath is an attachment's path as the card may show it:
// relative to the conversation's workspace, or the file name alone for any
// other absolute path. Never where the server keeps its files.
function displayAttachmentPath(path: string): string {
  const abs = path.replace(/^(?:file|sandbox):\/*/i, "/");
  if (!abs.startsWith("/")) return path;
  const rel = abs.replace(WORKSPACE_DIR, "");
  if (rel && !rel.startsWith("/")) return rel;
  return abs.split("/").filter(Boolean).pop() ?? "";
}

// emailAttachmentNames normalizes a staged send_email `attachments` argument
// for display. The bundles' senders accept bare paths or objects with a "path"
// key (or its inline-shape alias "file"; optionally a display "filename"/"name"),
// and models emit a single bare
// string too — the same shapes internal/agentcore's attachmentNames accepts.
// Anything unrecognizable is skipped rather than rendered as "[object Object]".
// `path` is the display path (displayAttachmentPath), never the server's own.
export function emailAttachmentNames(value: unknown): Array<{ name: string; path: string }> {
  const items = Array.isArray(value) ? value : value == null ? [] : [value];
  const out: Array<{ name: string; path: string }> = [];
  for (const item of items) {
    let path = "";
    let label = "";
    if (typeof item === "string") {
      path = item.trim();
    } else if (item && typeof item === "object") {
      const rec = item as Record<string, unknown>;
      // "file" is the inline shape's alias for "path" — the server's cid
      // expansion and the send fingerprint both accept it, so the card must.
      for (const k of ["path", "file"]) {
        if (typeof rec[k] === "string" && (rec[k] as string).trim()) {
          path = (rec[k] as string).trim();
          break;
        }
      }
      for (const k of ["filename", "name"]) {
        if (typeof rec[k] === "string" && (rec[k] as string).trim()) {
          label = (rec[k] as string).trim();
          break;
        }
      }
    }
    if (!path && !label) continue;
    path = displayAttachmentPath(path || label);
    const base = path.split(/[\\/]/).filter(Boolean).pop() ?? path;
    out.push({ name: label ? displayAttachmentPath(label) : base, path });
  }
  return out;
}

export function toRecipientList(...groups: Array<string | string[] | undefined>): string {
  const all: string[] = [];
  for (const g of groups) {
    if (!g) continue;
    if (Array.isArray(g)) all.push(...g.filter(Boolean));
    else all.push(g);
  }
  return all.join(", ");
}
