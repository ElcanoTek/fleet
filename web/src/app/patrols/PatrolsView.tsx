import { getLanguage, sentenceStart, t as tr, tCount } from "@/app/lib/i18n";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { ChatSchedule, ConversationApprovalMode } from "@/app/chat/ui/history";
import { AutonomousRiskModal } from "@/app/chat/ui/AutonomousRiskModal";
import { ChatEmailGrants } from "@/app/chat/ui/EmailGrants";
import {
  APPROVAL_MODE_OPTIONS,
  approvalModeLabel,
  ScheduleMetaLine,
} from "@/app/chat/ui/PatrolBanner";
import { ApprovalSegmented, AutonomousConfirm, PatrolForm, editBody, type PatrolFormValues } from "@/app/chat/ui/PatrolsDialog";
import { matchesSearch, searchTokens } from "@/app/chat/ui/conversationOrganization";
import { conversationApiUrl } from "@/app/lib/conversationApiUrl";
import { currentDefaultModel } from "@/app/lib/modelAliases";
import { Link } from "@/app/lib/Link";
import { responseErrorText } from "@/app/lib/responseError";
import { openPatrolWizard, usePatrolWizardOpen } from "@/app/launchpad/patrolWizard";
import { cadenceZone } from "@/app/shared/lib/cadenceZone";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { patrolDotClass, patrolTone, runResult } from "@/app/shared/lib/patrolHealth";
import { formatCompactCronCadence } from "@/app/shared/lib/patrolSchedule";
import { formatCountdown } from "@/app/shared/lib/timeLeft";
import {
  PatrolApiError,
  createSchedule,
  deleteSchedule,
  listSchedules,
  runScheduleNow,
  setScheduleAction,
  updateSchedule,
} from "@/app/shared/lib/patrolApi";
import { OwnerAvatar } from "@/app/shared/sidebar/RowStatus";
import { teamChatHref } from "@/app/shared/sidebar/chatHandoff";
import { forgetPatrol, freshPatrols, isOwnPatrol, markPatrolsSeen, refreshPatrols, usePatrols, type PatrolBrief } from "@/app/shared/sidebar/targets";
import { Icon } from "@/app/shared/ui/Icon";
import { PatrolHealthLine } from "@/app/shared/ui/PatrolHealthLine";
import { Segmented } from "@/app/shared/ui/Segmented";
import { Input } from "@/components/ui/input";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";

// PatrolsView — the Patrols page (docs/SIDEBAR.md): every patrol the person
// set up, across their chats, and the patrols teammates run in chats shared
// with them. A patrol lives in its chat; this page is where they are seen
// together, steered (run now, pause, approval mode, schedule and task) and
// started. Rows are the ones a chat's Patrols dialog shows, plus the chat
// each belongs to.
//
// A teammate's patrol is listed to read: when it runs, how it went, and a way
// into its chat. Only the person who set a patrol up can run, pause, edit or
// remove it (the server's rule), so those controls are theirs alone.

const LABEL_CLASS =
  "font-[family-name:var(--font-code)] text-[0.6875rem] font-medium uppercase tracking-[0.1em] text-[var(--color-text-subtle)]";

type PatrolRun = {
  at: number;
  due_at?: number;
  trigger: "schedule" | "manual" | string;
  outcome: "queued" | "busy" | "gone" | string;
  reason?: string;
  run_number?: number;
  /** How a queued run ended (docs/PATROL-ALERTS.md). Absent for a run from
   *  before results were recorded, and for one that has not started. */
  result?: string;
  cause?: string;
  detail?: string;
};

type Detail = { patrol: PatrolBrief; runs: PatrolRun[] };

async function fetchPatrolDetail(id: string): Promise<Detail | null> {
  try {
    const res = await fetch(`/api/patrols/${encodeURIComponent(id)}`, { cache: "no-store" });
    if (!res.ok) return null;
    const data = (await res.json()) as Partial<Detail>;
    if (!data.patrol) return null;
    return { patrol: data.patrol, runs: Array.isArray(data.runs) ? data.runs : [] };
  } catch {
    return null;
  }
}

/** What a run-history entry says happened. */
function runText(run: PatrolRun): string {
  if (run.outcome === "queued") {
    const what = run.trigger === "manual" ? tr("Ran when asked (Run now)") : tr("Ran on schedule");
    return [what, run.run_number ? tr("Run #{0}", [run.run_number]) : "", runResult(run).text].filter(Boolean).join(" · ");
  }
  if (run.outcome === "busy") {
    // No run is skipped for a waiting approval card any more; a row recorded
    // when one was still reads as it happened.
    if (run.reason === "approval_pending") return tr("Skipped: an approval was waiting");
    if (run.reason === "patrol_in_flight") return tr("Skipped: the previous run was still going");
    if (run.reason === "queue_full") return tr("Skipped: the chat's queue was full");
    if (run.reason === "budget") return tr("Skipped: the budget had reached its limit");
    return tr("Skipped: the chat was busy");
  }
  return tr("Stopped: the chat was no longer available");
}

/** "Today 08:00", "Wed 08:00", "Mar 3 08:00": when a run fired, in the reader's
 *  own time and the interface language ("Mié 08:00": it starts its line, so a
 *  weekday takes a capital). */
export function runWhen(at: number, now: Date): string {
  const d = new Date(at * 1000);
  const time = d.toLocaleTimeString(getLanguage(), { hour: "2-digit", minute: "2-digit", hour12: false });
  const days = Math.round(
    (new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime() -
      new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime()) /
      86_400_000,
  );
  if (days === 0) return `${tr("Today")} ${time}`;
  if (days > 0 && days < 7) return `${sentenceStart(d.toLocaleDateString(getLanguage(), { weekday: "short" }))} ${time}`;
  return `${d.toLocaleDateString(getLanguage(), { month: "short", day: "numeric" })} ${time}`;
}

/** The pieces of the line under a patrol's name: its rhythm (with its zone
 *  when it runs at a clock time, cadenceZone.ts), how often it has run, how
 *  much it may do alone. */
function metaParts(p: PatrolBrief): string[] {
  const cron = p.cron ?? "";
  return [
    formatCompactCronCadence(cron),
    cadenceZone(cron, p.timezone),
    (p.run_count ?? 0) > 0 ? tr("Run #{0}", [p.run_count ?? 0]) : "",
    p.approval_mode ? approvalModeLabel(p.approval_mode) : "",
  ].filter(Boolean);
}

const openChatHref = (p: PatrolBrief) =>
  isOwnPatrol(p)
    ? `/chat?c=${encodeURIComponent(p.conversation_id)}`
    : teamChatHref({ id: p.conversation_id, multiplayer: p.multiplayer, team_visible: p.team_visible });

// The schedule a form edits, from what the page holds of the patrol.
function asSchedule(p: PatrolBrief): ChatSchedule {
  return {
    id: p.id,
    conversation_id: p.conversation_id,
    title: p.title,
    prompt: p.prompt ?? "",
    kind: "patrol",
    cron: p.cron,
    timezone: p.timezone,
    status: p.status === "paused" ? "paused" : "active",
    next_run_at: p.next_run_at ?? 0,
    run_count: p.run_count ?? 0,
  };
}

async function setApprovalMode(conversationId: string, mode: ConversationApprovalMode): Promise<"ok" | "accept" | string> {
  const url = conversationApiUrl(conversationId, "/auto-approve");
  if (!url) return tr("Invalid conversation or schedule id.");
  try {
    const res = await fetch(url, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ approval_mode: mode, auto_approve: mode !== "manual" }),
    });
    // 409: Autonomous needs the person's acceptance of what it does first.
    if (res.status === 409) return "accept";
    if (!res.ok) return await responseErrorText(res, tr("Couldn't change the approval mode"));
    return "ok";
  } catch {
    return tr("Couldn't change the approval mode");
  }
}

const PILL_BUTTON =
  "pill-btn inline-flex h-9 shrink-0 items-center gap-1.5 px-3.5 font-medium disabled:opacity-40";

// ── One patrol ───────────────────────────────────────────────────────────────
function PatrolCard({
  patrol,
  now,
  expanded,
  justAdded,
  onToggle,
  editing,
  onEditing,
  searchedOut,
  onChanged,
  onError,
  requireAutonomousAccept,
  canWrite,
  chatArmed,
}: {
  // False for a read-only Viewer: the server refuses every change they
  // could make, so the row is for reading.
  canWrite: boolean;
  // A patrol in this patrol's chat is running: switching the chat to
  // Autonomous asks once more first, as the chat's own Patrols dialog does.
  chatArmed: boolean;
  patrol: PatrolBrief;
  now: number;
  expanded: boolean;
  justAdded: boolean;
  onToggle: () => void;
  // An edit of this patrol is in progress. The page holds it, so a search
  // that hides the row keeps it (searchedOut: the row stays, hidden).
  editing: boolean;
  onEditing: (on: boolean) => void;
  searchedOut: boolean;
  // The patrol changed on the server: read the list again.
  onChanged: () => Promise<unknown>;
  onError: (message: string) => void;
  requireAutonomousAccept: (then: () => void) => void;
}) {
  const own = isOwnPatrol(patrol);
  // `mine` gates the controls: the person's own patrol, on an account that
  // may change things.
  const mine = own && canWrite;
  // The approval mode is the chat's, and only the chat's owner may change it:
  // a patrol set up in a teammate's Multiplayer chat is theirs to run and
  // edit, but its mode is read here.
  const canSetMode = mine && patrol.owns_chat !== false;
  const paused = patrol.status === "paused";
  const [confirmingAutonomous, setConfirmingAutonomous] = useState(false);
  const [lastDetail, setDetail] = useState<Detail | null>(null);
  const [lastReadFailed, setLastReadFailed] = useState(false);
  const [detailState, setDetailState] = useState<"idle" | "loading" | "failed">("idle");
  // After a failed read the row shows no detail until a read succeeds, as it
  // always has (no task, no Edit; Loading… while it reads again), except to
  // an edit in progress, which keeps the last good one so the form is not
  // taken away.
  const detail = lastReadFailed && !editing ? null : lastDetail;
  const [busy, setBusy] = useState(false);
  const setEditing = onEditing;
  const [confirmRemove, setConfirmRemove] = useState(false);
  const [showAll, setShowAll] = useState(false);
  const busyRef = useRef(false);

  const loadDetail = useCallback(async () => {
    setDetailState("loading");
    const d = await fetchPatrolDetail(patrol.id);
    if (d) setDetail(d);
    setLastReadFailed(!d);
    setDetailState(d ? "idle" : "failed");
  }, [patrol.id]);
  // Read when the row opens, and again while it is open whenever the list
  // says the patrol has moved on (a run, how one ended, a pause, or a skipped
  // slot, which moves next_run_at without a run but is in the history too), so
  // Recent runs never says less than the row above it.
  useEffect(() => {
    if (!expanded) return;
    let live = true;
    void (async () => {
      const d = await fetchPatrolDetail(patrol.id);
      if (!live) return;
      if (d) setDetail(d);
      setLastReadFailed(!d);
      setDetailState(d ? "idle" : "failed");
    })();
    return () => {
      live = false;
    };
  }, [
    expanded,
    patrol.id,
    patrol.run_count,
    patrol.last_run_at,
    patrol.status,
    patrol.next_run_at,
    // The end of a run moves none of those. A run a person stopped changes
    // run_pending alone.
    patrol.run_pending,
    patrol.last_result_at,
  ]);

  // One action at a time per patrol: a Run now during a save would race it.
  const act = async (fn: () => Promise<unknown>, failed: string) => {
    if (busyRef.current) return false;
    busyRef.current = true;
    setBusy(true);
    try {
      await fn();
      // The change was made. If the list cannot be read back, say so rather
      // than leave the old row looking current.
      if ((await onChanged()) === null) {
        onError(tr("Done, but the list could not be refreshed, so it may be out of date. Try again in a moment."));
      }
      if (expanded) await loadDetail();
      return true;
    } catch (e) {
      onError(e instanceof PatrolApiError ? e.message : errorMessage(e, failed));
      return false;
    } finally {
      busyRef.current = false;
      setBusy(false);
    }
  };

  const applyMode = (mode: ConversationApprovalMode) => {
    void act(async () => {
      const outcome = await setApprovalMode(patrol.conversation_id, mode);
      if (outcome === "accept") {
        requireAutonomousAccept(() => applyMode(mode));
        return;
      }
      if (outcome !== "ok") throw new Error(outcome);
    }, tr("Couldn't change the approval mode"));
  };
  const changeMode = (mode: ConversationApprovalMode) => {
    setConfirmingAutonomous(false);
    if (mode === (patrol.approval_mode ?? "manual")) return;
    // A running patrol's next run would act without cards: ask once more.
    if (mode === "autonomous" && chatArmed) {
      setConfirmingAutonomous(true);
      return;
    }
    applyMode(mode);
  };

  const prompt = detail?.patrol.prompt ?? "";
  const longPrompt = prompt.length > 420 || prompt.split("\n").length > 6;
  const nowDate = new Date(now * 1000);
  // "in 7h 53m": the countdown the chat's Patrol bar shows for the same
  // patrol (formatCountdown), so the two never disagree. The exact time is
  // the tooltip's.
  const nextAt = patrol.next_run_at ?? 0;
  const tone = patrolTone(patrol);
  const next = paused ? tr("paused") : formatCountdown(nextAt, now);

  return (
    <li
      hidden={searchedOut}
      data-testid="patrol-card"
      data-patrol-id={patrol.id}
      className={[
        "overflow-hidden rounded-[var(--radius-lg)] border bg-[var(--color-surface-2)]",
        justAdded ? "border-[var(--color-accent)]" : expanded ? "border-[var(--color-selected-border)]" : "border-[var(--color-border)]",
      ].join(" ")}
    >
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 py-1.5 pl-1 pr-2.5">
        <button
          type="button"
          aria-expanded={expanded}
          onClick={() => {
            // Closing the row ends its edit. Opening it again after another
            // patrol was opened (which closed this one) finds the edit as it
            // was left.
            if (expanded) setEditing(false);
            setConfirmRemove(false);
            onToggle();
          }}
          className="flex min-h-[4rem] min-w-0 flex-[1_1_18rem] items-center gap-2.5 rounded-[var(--radius-md)] px-2 py-1.5 text-left transition hover:bg-[var(--color-overlay-soft)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
        >
          <Icon
            name="chevron-down"
            className={`size-4 shrink-0 text-[var(--color-text-subtle)] transition-transform ${expanded ? "" : "-rotate-90"}`}
          />
          <span
            aria-hidden="true"
            data-testid="patrol-dot"
            data-tone={paused && !patrol.pause_reason ? "paused" : tone}
            className={[
              "inline-block size-2 shrink-0 rounded-full",
              // A person's own pause is a ring, however the last run went;
              // fleet's pause is red like the failures that led to it.
              paused && !patrol.pause_reason ? "border-2 border-[var(--color-text-muted)]" : patrolDotClass(tone),
            ].join(" ")}
          />
          <span className="grid min-w-0 flex-1 gap-[3px]">
            <span className="flex min-w-0 items-center gap-2">
              <span className="min-w-0 text-[0.9rem] font-semibold text-[var(--color-text-primary)] sm:truncate">
                {patrol.title || patrol.conversation_title || tr("Patrol")}
              </span>
              {!own && patrol.owner_email ? (
                <>
                  <OwnerAvatar email={patrol.owner_email} />
                  <span className="sr-only">{tr("Shared by {0}", [patrol.owner_email])}</span>
                </>
              ) : null}
            </span>
            {/* Wraps between its pieces, as the Patrol bar's line does: cut
                off, the zone would push the run count and the approval mode
                out of sight. */}
            <ScheduleMetaLine
              testId="patrol-meta"
              className="min-w-0 text-[0.8rem] text-[var(--color-text-muted)]"
              parts={metaParts(patrol)}
            />
            <span className="flex min-w-0 items-center gap-1.5 text-[0.78rem] text-[var(--color-text-subtle)]">
              <Icon name="message" className="size-3 shrink-0" />
              <span className="min-w-0 truncate">{patrol.conversation_title || tr("Untitled")}</span>
            </span>
          </span>
        </button>
        {/* The row's state, then its controls. Beside the name where there
            is room; on a phone, two lines of their own under it (state, then
            controls at the card's right edge), the same on every card, so
            nothing wraps differently from one patrol to the next. */}
        <div className="ml-auto flex min-w-0 max-w-full flex-wrap items-center justify-end gap-2 pb-1 pl-[3.5rem] max-sm:w-full sm:pb-0 sm:pl-0">
          {next ? (
          <div className="flex min-w-0 flex-wrap items-center gap-2 max-sm:basis-full">
          <span
            data-testid="patrol-next"
            title={!paused && nextAt > 0 ? new Date(nextAt * 1000).toLocaleString(getLanguage()) : undefined}
            className="font-[family-name:var(--font-code)] text-[0.75rem] text-[var(--color-text-secondary)] sm:min-w-[3.5rem] sm:text-right"
          >
            {next}
          </span>
          </div>
          ) : null}
          {/* On a narrow phone in Spanish or Portuguese the three controls
              do not fit beside the indent: Open chat drops to a line of its
              own, still at the right edge, instead of pushing Run now off
              the card. */}
          <div className="flex max-w-full flex-wrap items-center justify-end gap-2">
          {mine ? (
            <>
              <button
                type="button"
                disabled={busy}
                data-testid="patrol-run-now"
                onClick={() =>
                  void act(() => runScheduleNow(patrol.conversation_id, patrol.id), tr("Couldn't trigger patrol"))
                }
                className={PILL_BUTTON}
              >
                <Icon name="play" className="size-3" />
                {tr("Run now")}
              </button>
              <button
                type="button"
                disabled={busy}
                data-testid="patrol-pause"
                aria-label={paused ? tr("Resume {0}", [patrol.title]) : tr("Pause {0}", [patrol.title])}
                title={paused ? tr("Resume {0}", [patrol.title]) : tr("Pause {0}", [patrol.title])}
                onClick={() =>
                  void act(
                    () => setScheduleAction(patrol.conversation_id, patrol.id, paused ? "resume" : "pause"),
                    tr("Couldn't save patrol"),
                  )
                }
                className="hit-area inline-flex size-9 shrink-0 items-center justify-center rounded-[var(--radius-md)] border border-[var(--color-border-strong)] text-[var(--color-text-secondary)] transition hover:bg-[var(--color-overlay-soft)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] disabled:opacity-40"
              >
                <Icon name={paused ? "play" : "pause"} className="size-3.5" />
              </button>
            </>
          ) : null}
          {/* The way into the patrol's chat: the last control on every row,
              the person's own and a teammate's alike, so it sits in one
              column down the page. A link, so it also opens in a new tab. */}
          <Link
            href={openChatHref(patrol)}
            data-testid="patrol-open-chat"
            aria-label={tr("Open chat: {0}", [patrol.conversation_title || patrol.title || tr("Untitled")])}
            className={`${PILL_BUTTON} no-underline focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]`}
          >
            <Icon name="message" className="size-3.5" />
            {tr("Open chat")}
          </Link>
          </div>
        </div>
      </div>

      <PatrolHealthLine patrol={patrol} own={own} className="px-4 pb-3 sm:pl-[3.4rem]" />

      {expanded && !editing ? (
        <div className="grid gap-4 border-t border-[var(--color-divider)] px-4 pb-4 pt-3.5 sm:pl-[3.4rem]">
          <div className="grid gap-4 md:grid-cols-[minmax(0,1fr)_minmax(0,1fr)]">
            {canSetMode ? (
              <div className="grid content-start gap-2">
                <span className={LABEL_CLASS}>{tr("Approval mode")}</span>
                <ApprovalSegmented
                  label={tr("Approval mode")}
                  activation="manual"
                  testIdPrefix="patrol-mode"
                  value={patrol.approval_mode ?? "manual"}
                  onChange={changeMode}
                />
                {confirmingAutonomous ? (
                  <AutonomousConfirm
                    onKeep={() => setConfirmingAutonomous(false)}
                    onConfirm={() => {
                      setConfirmingAutonomous(false);
                      applyMode("autonomous");
                    }}
                  />
                ) : null}
                <p className="m-0 text-[0.78rem] leading-[1.45] text-[var(--color-text-muted)]">
                  {APPROVAL_MODE_OPTIONS.find((o) => o.id === (patrol.approval_mode ?? "manual"))?.desc}{" "}
                  {tr("It is the chat's setting, so it applies to every patrol in that chat.")}
                </p>
                <ChatEmailGrants conversationId={patrol.conversation_id} labelClass={LABEL_CLASS} />
              </div>
            ) : own ? (
              <div className="grid content-start gap-1.5" data-testid="patrol-mode-readonly">
                <span className={LABEL_CLASS}>{tr("Approval mode")}</span>
                <p className="m-0 text-[0.84rem] leading-[1.5] text-[var(--color-text-secondary)]">
                  {approvalModeLabel(patrol.approval_mode ?? "manual")}
                </p>
                <p className="m-0 text-[0.78rem] leading-[1.45] text-[var(--color-text-muted)]">
                  {patrol.owns_chat === false
                    ? tr("It is the chat's setting. Only the chat's owner can change it.")
                    : tr("It is the chat's setting, so it applies to every patrol in that chat.")}
                </p>
              </div>
            ) : (
              <div className="grid content-start gap-1.5">
                <span className={LABEL_CLASS}>{tr("Whose it is")}</span>
                <p className="m-0 text-[0.84rem] leading-[1.5] text-[var(--color-text-secondary)]">
                  {tr("{0} set this patrol up. You can read its chat; only they can run, pause or change it.", [patrol.owner_email ?? tr("A teammate")])}
                </p>
              </div>
            )}
            <div className="grid content-start gap-2">
              <span className={LABEL_CLASS}>{tr("Recent runs")}</span>
              {/* Until the first read answers there is no history to show, so
                  it is loading (never "No runs yet"), the first read included. */}
              {!detail && detailState !== "failed" ? (
                <p className="m-0 text-[0.8rem] text-[var(--color-text-muted)]">{tr("Loading…")}</p>
              ) : detailState === "failed" ? (
                <p className="m-0 text-[0.8rem] text-[var(--color-text-muted)]">
                  {tr("Couldn't load this patrol's history.")}{" "}
                  <button type="button" className="text-[var(--color-link)] underline underline-offset-2" onClick={() => void loadDetail()}>
                    {tr("Try again")}
                  </button>
                </p>
              ) : (detail?.runs.length ?? 0) === 0 ? (
                <p className="m-0 text-[0.8rem] text-[var(--color-text-muted)]">{tr("No runs yet.")}</p>
              ) : (
                // One time column for every run (subgrid): 6.5rem, or as wide
                // as the longest time if that is wider ("17 de dez. 08:00"),
                // so a time stays on one line and the runs still line up.
                <ul
                  className="m-0 grid list-none grid-cols-[auto_minmax(6.5rem,max-content)_minmax(0,1fr)] gap-x-2.5 gap-y-1.5 p-0"
                  data-testid="patrol-runs"
                >
                  {detail?.runs.slice(0, 5).map((run, i) => (
                    <li key={`${run.at}-${i}`} className="col-span-full grid grid-cols-subgrid items-baseline text-[0.8rem]">
                      <span
                        aria-hidden="true"
                        className={[
                          "inline-block size-1.5 shrink-0 translate-y-[-1px] rounded-full",
                          run.outcome === "queued" ? patrolDotClass(runResult(run).tone) : "bg-[var(--color-warning)]",
                        ].join(" ")}
                      />
                      <span
                        className="whitespace-nowrap font-[family-name:var(--font-code)] text-[0.72rem] text-[var(--color-text-muted)]"
                        data-testid="patrol-run-when"
                      >
                        {runWhen(run.at, nowDate)}
                      </span>
                      <span className="min-w-0 text-[var(--color-text-secondary)]">{runText(run)}</span>
                    </li>
                  ))}
                </ul>
              )}
            </div>
          </div>

          {own && prompt ? (
            <div className="grid gap-1.5">
              <span className={LABEL_CLASS}>{tr("Each run")}</span>
              <p
                data-testid="patrol-prompt"
                className={[
                  "m-0 whitespace-pre-wrap text-[0.84rem] leading-[1.5] text-[var(--color-text-secondary)]",
                  // Four lines' height, cut clean: a line clamp draws its
                  // ellipsis on a blank line between paragraphs.
                  longPrompt && !showAll ? "max-h-[6em] overflow-hidden" : "",
                ].join(" ")}
              >
                {prompt}
              </p>
              {longPrompt ? (
                <button
                  type="button"
                  aria-expanded={showAll}
                  className="justify-self-start rounded text-[0.8rem] text-[var(--color-link)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
                  onClick={() => setShowAll((v) => !v)}
                >
                  {showAll ? tr("Show less") : tr("Show full task")}
                </button>
              ) : null}
            </div>
          ) : null}

          {/* Editing and removing are the creator's; the way into the chat is
              on the row itself, for everyone. */}
          {mine ? (
          <div className="flex flex-wrap items-center gap-2">
              <button
                type="button"
                disabled={busy || !detail}
                data-testid="patrol-edit"
                onClick={() => {
                  setEditing(true);
                  setConfirmRemove(false);
                }}
                className={PILL_BUTTON}
              >
                <Icon name="edit" className="size-3.5" />
                {tr("Edit schedule & task")}
              </button>
            <span className="flex-1" />
                <button
                  type="button"
                  data-testid="patrol-remove"
                  disabled={busy && confirmRemove}
                  onClick={async () => {
                    if (!confirmRemove) {
                      setConfirmRemove(true);
                      return;
                    }
                    // A refused or unreachable DELETE leaves the confirm
                    // armed so one click retries it.
                    const ok = await act(async () => {
                      await deleteSchedule(patrol.conversation_id, patrol.id);
                      forgetPatrol(patrol.id);
                    }, tr("Couldn't cancel patrol"));
                    if (ok) setConfirmRemove(false);
                  }}
                  className={[
                    "h-9 rounded-[var(--radius-md)] border px-3 text-[0.8125rem] font-medium transition focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]",
                    confirmRemove
                      ? "border-[var(--color-status-error-border)] bg-[var(--color-status-error-bg)] text-[var(--color-status-error-fg)]"
                      : "border-transparent text-[var(--color-danger-text)] hover:bg-[var(--color-status-error-bg)]",
                  ].join(" ")}
                >
                  {confirmRemove ? tr("Confirm remove") : tr("Remove patrol")}
                </button>
                {confirmRemove ? (
                  <span role="status" className="w-full text-right text-[0.75rem] text-[var(--color-text-muted)]">
                    {tr("The patrol stops for good. Click again to confirm.")}
                  </span>
                ) : null}
          </div>
          ) : null}
        </div>
      ) : null}

      {/* The rows take turns being open, so opening another patrol closes
          this one. An edit in progress stays mounted, only hidden, while
          another row is open: opening this row again finds what was typed. */}
      {editing && detail ? (
        <div hidden={!expanded} className="border-t border-[var(--color-divider)] p-3" data-testid="patrol-editor">
          <PatrolForm
            mode="edit"
            patrolOnly
            headingLevel={2}
            schedule={asSchedule({ ...patrol, prompt: detail.patrol.prompt })}
            approvalMode={patrol.approval_mode ?? "manual"}
            showApprovalMode={canSetMode}
            onRequireAutonomousAccept={requireAutonomousAccept}
            confirmAutonomous={chatArmed}
            canCancel
            onCancel={() => setEditing(false)}
            onSubmit={async (v) => {
              const sc = asSchedule({ ...patrol, prompt: detail.patrol.prompt });
              let acceptMode: ConversationApprovalMode | null = null;
              const ok = await act(async () => {
                const body = editBody(sc, v);
                if (Object.keys(body).length > 0) await updateSchedule(patrol.conversation_id, patrol.id, body);
                if (canSetMode && v.approvalModeChanged && v.approvalMode !== (patrol.approval_mode ?? "manual")) {
                  const outcome = await setApprovalMode(patrol.conversation_id, v.approvalMode);
                  // The schedule is saved; the mode waits for the person's
                  // acceptance of what Autonomous does, then is applied.
                  if (outcome === "accept") acceptMode = v.approvalMode;
                  else if (outcome !== "ok") throw new Error(outcome);
                }
              }, tr("Couldn't save patrol"));
              if (ok && acceptMode) {
                const mode = acceptMode;
                requireAutonomousAccept(() => applyMode(mode));
              }
              if (ok) setEditing(false);
              return ok;
            }}
          />
        </div>
      ) : null}
    </li>
  );
}

// ── The new-patrol form ──────────────────────────────────────────────────────
type OwnChat = { id: string; title: string; lockdown?: boolean };

function NewPatrolForm({
  canCancel,
  onCancel,
  onStarted,
  onError,
  requireAutonomousAccept,
}: {
  canCancel: boolean;
  onCancel: () => void;
  onStarted: (scheduleId: string) => Promise<unknown>;
  onError: (message: string) => void;
  requireAutonomousAccept: (then: () => void) => void;
}) {
  const [where, setWhere] = useState<"new" | "existing">("new");
  const [chats, setChats] = useState<OwnChat[] | null>(null);
  const [chatsFailed, setChatsFailed] = useState(false);
  const [chatId, setChatId] = useState("");

  // The person's own chats, read when they ask to pick one. A sealed chat
  // cannot take a patrol.
  useEffect(() => {
    if (where !== "existing" || chats) return;
    let live = true;
    void (async () => {
      try {
        const res = await fetch("/api/conversations", { cache: "no-store" });
        if (!res.ok) throw new Error(String(res.status));
        const data = (await res.json()) as { conversations?: OwnChat[] };
        if (live) {
          setChats((data.conversations ?? []).filter((c) => !c.lockdown));
          setChatsFailed(false);
        }
      } catch {
        if (live) setChatsFailed(true);
      }
    })();
    return () => {
      live = false;
    };
  }, [where, chats]);

  const start = async (v: PatrolFormValues): Promise<boolean> => {
    const body = {
      title: v.title,
      prompt: v.prompt,
      cron: v.cron,
      timezone: v.timezone,
      auto_approve: v.approvalMode !== "manual",
      approval_mode: v.approvalMode,
    };
    let created = "";
    try {
      let conversationId = chatId;
      if (where === "new") {
        const res = await fetch("/api/conversations", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          // A typed label stays the chat's name; with none, the placeholder
          // name is a stand-in the first run replaces
          // (docs/CONVERSATION-TITLES.md).
          body: JSON.stringify({
            title: v.title,
            keep_title: v.labelled || undefined,
            model: currentDefaultModel(),
          }),
        });
        if (!res.ok) throw new Error(await responseErrorText(res, tr("Could not create the patrol chat")));
        conversationId = ((await res.json()) as { id?: string }).id ?? "";
        if (!conversationId) throw new Error(tr("Could not create the patrol chat"));
        created = conversationId;
      }
      const sched = await createSchedule(conversationId, {
        ...body,
        // Next to a chat's existing patrols this adds one; it never
        // overwrites the patrol already running there (without this, the
        // server updates a chat's patrol in place). A new chat has none, but
        // one could be set there from another tab before this arrives.
        allow_multiple: true,
      });
      await onStarted(sched.schedule?.id ?? "");
      return true;
    } catch (e) {
      // A chat made for a patrol that then could not be armed is taken back
      // out, so a retry does not leave an empty chat behind. A refusal (a
      // 4xx) armed nothing. Any other failure may have come after the patrol
      // was armed (its answer lost, a server error, a step after it), so what
      // is on in the chat is cancelled first: where chats are soft-deleted,
      // the delete alone leaves a patrol armed until it next fires. The chat
      // was made by this start a moment ago, so what is in it is this start's.
      // When what is on cannot be read, or cannot be cancelled, the chat is
      // kept, and the person is told which one and why.
      if (created && !(e instanceof PatrolApiError && e.status < 500)) {
        const live = await listSchedules(created).then(
          (r) => (Array.isArray(r.schedules) ? r.schedules : null),
          (err: unknown) => (err instanceof PatrolApiError && err.status === 404 ? [] : null),
        );
        let stopped = live !== null;
        for (const s of live ?? []) {
          if (s?.status !== "active" && s?.status !== "paused") continue;
          const cancelled = await setScheduleAction(created, s.id, "cancel").then(
            () => true,
            (err: unknown) => err instanceof PatrolApiError && err.status === 404,
          );
          if (!cancelled) stopped = false;
        }
        if (!stopped) {
          onError(
            tr(
              "The patrol may have been armed in “{0}”, but that couldn’t be checked or undone, so the chat was kept. Open it from your Chat list and look in Patrols & timers (More options → Patrol & schedule) to keep or remove it.",
              [v.title],
            ),
          );
          return false;
        }
      }
      const url = created ? conversationApiUrl(created) : null;
      if (url) await fetch(url, { method: "DELETE" }).catch(() => null);
      if (e instanceof PatrolApiError && e.status === 409 && v.approvalMode === "autonomous") {
        requireAutonomousAccept(() => void start(v));
        return false;
      }
      onError(e instanceof PatrolApiError ? e.message : errorMessage(e, tr("Couldn't schedule patrol")));
      return false;
    }
  };

  return (
    <PatrolForm
      mode="new"
      patrolOnly
      headingLevel={2}
      approvalMode="auto"
      onRequireAutonomousAccept={requireAutonomousAccept}
      canCancel={canCancel}
      onCancel={onCancel}
      ready={where === "new" || Boolean(chatId)}
      onSubmit={start}
      headingAction={
        <button
          type="button"
          data-testid="patrols-guided"
          className="inline-flex shrink-0 items-center gap-1.5 rounded-md px-1.5 py-1 text-[0.8125rem] text-[var(--color-link)] transition hover:bg-[var(--color-overlay-soft)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
          onClick={(e) => openPatrolWizard(e.currentTarget)}
        >
          <Icon name="sparkles" className="size-3.5" />
          {tr("Use guided setup")}
        </button>
      }
      intro={
        <div className="grid gap-2">
          <span className={LABEL_CLASS}>{tr("Runs in")}</span>
          <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
            <Segmented<"new" | "existing">
              label={tr("Runs in")}
              value={where}
              onChange={setWhere}
              options={[
                { value: "new", label: tr("A new chat") },
                { value: "existing", label: tr("An existing chat") },
              ]}
            />
            {where === "new" ? (
              <span className="text-[0.8rem] text-[var(--color-text-muted)]">
                {tr("Named after the label, with the Patrol bar above the composer.")}
              </span>
            ) : chatsFailed ? (
              <span role="alert" className="text-[0.8rem] text-[var(--color-danger-text)]">
                {tr("Couldn't load your chats.")}
              </span>
            ) : (
              <NativeSelect
                aria-label={tr("Chat to patrol")}
                data-testid="patrols-new-chat"
                value={chatId}
                onChange={(e) => setChatId(e.target.value)}
                className="h-9 min-w-0 max-w-[22rem] flex-1 bg-[var(--color-surface-1)] pl-2.5 pr-8 text-[0.8125rem]"
              >
                <NativeSelectOption value="">{chats ? tr("Choose a chat…") : tr("Loading…")}</NativeSelectOption>
                {(chats ?? []).map((c) => (
                  <NativeSelectOption key={c.id} value={c.id}>
                    {c.title || tr("Untitled")}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
            )}
          </div>
        </div>
      }
    />
  );
}

// ── The page's body ──────────────────────────────────────────────────────────
export function PatrolsView({
  adding,
  setAdding,
  canWrite = true,
}: {
  // False for a read-only Viewer: nothing that changes a patrol is offered.
  canWrite?: boolean;
  // The new-patrol form is open (the header's New patrol button owns it).
  adding: boolean;
  setAdding: (open: boolean) => void;
}) {
  const patrols = usePatrols(true);
  const [state, setState] = useState<"loading" | "ready" | "failed">("loading");
  const [query, setQuery] = useState("");
  const [expandedId, setExpandedId] = useState<string | null>(null);
  // The patrols with an edit in progress (#2105 QA). Held here, not in each
  // row, so neither another row opening nor a search that hides the row
  // throws the edit away: the row stays mounted, hidden.
  const [editingIds, setEditingIds] = useState<ReadonlySet<string>>(() => new Set());
  const setEditingFor = useCallback(
    (id: string, on: boolean) =>
      setEditingIds((prev) => {
        if (prev.has(id) === on) return prev;
        const next = new Set(prev);
        if (on) next.add(id);
        else next.delete(id);
        return next;
      }),
    [],
  );
  const [justAddedId, setJustAddedId] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [pendingRisk, setPendingRisk] = useState<(() => void) | null>(null);
  const [now, setNow] = useState(() => Math.floor(Date.now() / 1000));

  const reload = useCallback(async () => {
    const list = await refreshPatrols();
    setState(list ? "ready" : "failed");
    return list;
  }, []);
  // The first read tells "none yet" from "could not load". It is the shared
  // store's own read (published before it resolves), shared with the
  // sidebar's when that one is still on its way, so the list this page draws
  // and the answer it judges by are one response, and one request.
  useEffect(() => {
    let live = true;
    void freshPatrols().then((list) => {
      if (!live) return;
      setState(list ? "ready" : "failed");
    });
    return () => {
      live = false;
    };
  }, []);
  // Listed here with its reason, what went wrong is no longer news.
  useEffect(() => {
    if (state !== "ready" || document.visibilityState !== "visible") return;
    markPatrolsSeen(patrols.filter((p) => isOwnPatrol(p) && p.alert_unseen).map((p) => p.id));
  }, [state, patrols]);
  // The countdowns tick, and a patrol changed elsewhere (its chat, another
  // tab) shows when the page is looked at again.
  useEffect(() => {
    const id = window.setInterval(() => setNow(Math.floor(Date.now() / 1000)), 30_000);
    // Through reload, so a read that now succeeds also clears a failed state.
    const onFocus = () => void reload();
    window.addEventListener("focus", onFocus);
    return () => {
      window.clearInterval(id);
      window.removeEventListener("focus", onFocus);
    };
  }, [reload]);
  // The wizard may have launched one. Closing it already reads the patrols
  // again (PatrolWizardHost): this page shares that read rather than start
  // a second one that would drop its answer.
  const wizardOpen = usePatrolWizardOpen();
  const wasWizardOpen = useRef(wizardOpen);
  useEffect(() => {
    if (wasWizardOpen.current && !wizardOpen) {
      void freshPatrols().then((list) => setState(list ? "ready" : "failed"));
    }
    wasWizardOpen.current = wizardOpen;
  }, [wizardOpen]);

  const tokens = useMemo(() => searchTokens(query), [query]);
  const shown = useMemo(
    () => patrols.filter((p) => matchesSearch(tokens, p.title, p.conversation_title, p.owner_email)),
    [patrols, tokens],
  );
  const mine = shown.filter(isOwnPatrol);
  const shared = shown.filter((p) => !isOwnPatrol(p));
  // Your patrols as listed, plus any the search hides while you edit them.
  const shownIds = new Set(shown.map((p) => p.id));
  const mineKept = patrols.filter((p) => isOwnPatrol(p) && (shownIds.has(p.id) || editingIds.has(p.id)));
  const requireAutonomousAccept = useCallback((then: () => void) => setPendingRisk(() => then), []);
  // The chats with a running patrol, the caller's or a teammate's.
  const armedChats = useMemo(
    () => new Set(patrols.filter((p) => p.status === "active").map((p) => p.conversation_id)),
    [patrols],
  );

  const card = (p: PatrolBrief) => (
    <PatrolCard
      key={p.id}
      patrol={p}
      now={now}
      expanded={expandedId === p.id}
      justAdded={justAddedId === p.id}
      onToggle={() => {
        setExpandedId((cur) => (cur === p.id ? null : p.id));
        setJustAddedId(null);
      }}
      editing={editingIds.has(p.id)}
      onEditing={(on) => setEditingFor(p.id, on)}
      searchedOut={!shownIds.has(p.id)}
      onChanged={reload}
      onError={setError}
      requireAutonomousAccept={requireAutonomousAccept}
      canWrite={canWrite}
      chatArmed={armedChats.has(p.conversation_id)}
    />
  );

  const form = (
    <NewPatrolForm
      canCancel
      onCancel={() => setAdding(false)}
      onError={setError}
      requireAutonomousAccept={requireAutonomousAccept}
      onStarted={async (id) => {
        setAdding(false);
        setQuery("");
        setJustAddedId(id || null);
        await reload();
      }}
    />
  );

  return (
    <div className="mx-auto grid w-full max-w-[72rem] gap-4 px-4 pb-14 pt-5 sm:px-6" data-testid="patrols-page">
      {error ? (
        <div
          role="alert"
          data-testid="patrols-page-error"
          className="flex items-start gap-2 rounded-[var(--radius-md)] border border-[var(--color-danger-border)] px-3 py-2 text-[0.8125rem] leading-[1.5] text-[var(--color-danger-text)]"
        >
          <p className="m-0 min-w-0 flex-1">{error}</p>
          <button type="button" className="shrink-0 underline underline-offset-2" onClick={() => setError(null)}>
            {tr("Dismiss")}
          </button>
        </div>
      ) : null}

      {state === "loading" && patrols.length === 0 ? (
        <p className="m-0 py-6 text-[0.875rem] text-[var(--color-text-muted)]">{tr("Loading…")}</p>
      ) : state === "failed" && patrols.length === 0 ? (
        <div role="alert" data-testid="patrols-load-failed" className="grid justify-items-start gap-2 py-6">
          <p className="m-0 text-[0.875rem] text-[var(--color-text-secondary)]">
            {tr("Couldn’t load your patrols. They are safe in Chat.")}
          </p>
          <button type="button" className={PILL_BUTTON} onClick={() => void reload()}>
            <Icon name="refresh" className="size-3.5" />
            {tr("Try again")}
          </button>
        </div>
      ) : patrols.length === 0 && !canWrite ? (
        <p className="m-0 py-6 text-[0.875rem] text-[var(--color-text-muted)]" data-testid="patrols-empty-readonly">
          {tr("No patrols are shared with you yet.")}
        </p>
      ) : null}

      {/* The new-patrol form has one place, after the search when there
          are patrols and instead of the empty page when there are none, so
          it stays mounted, with what was typed, when the first patrol
          appears beside it (a shared one read on focus) or a read fails
          (said above it). As before, with no patrols known it waits for the
          first read. */}
      {patrols.length > 0 ? (
        <div className="flex flex-wrap items-center gap-3">
          <div className="relative flex min-w-0 max-w-[30rem] flex-1 items-center">
            <Icon
              name="search"
              className="pointer-events-none absolute left-3 size-[0.95rem] text-[var(--color-text-muted)]"
            />
            <Input
              type="search"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder={tr("Search patrols")}
              aria-label={tr("Search patrols")}
              data-testid="patrols-search"
              className="search-input-no-native-clear h-10 pl-9 text-[0.875rem]"
            />
          </div>
          <span className="text-[0.8125rem] text-[var(--color-text-muted)]" data-testid="patrols-count" role="status">
            {tokens.length > 0
              ? tr("{0} of {1}", [shown.length, patrols.length])
              : tCount(patrols.length, "1 patrol", "{0} patrols")}
          </span>
        </div>
      ) : null}
      {adding && canWrite && (state !== "loading" || patrols.length > 0) ? form : null}
      {patrols.length === 0 && canWrite && state === "ready" && !adding ? (
        // Nothing yet: the guided setup is the way in, with the plain form
        // a click away for someone who knows what they want.
        <section
          data-testid="patrols-empty"
          className="grid justify-items-center gap-4 rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[var(--color-surface-2)] px-6 py-14 text-center"
        >
          <span aria-hidden="true" className="picker-icon-tile size-14">
            <Icon name="sparkles" className="size-6" />
          </span>
          <h2 className="m-0 font-heading text-[1.4rem] font-bold text-[var(--color-text-primary)]">
            {tr("Set up your first patrol")}
          </h2>
          <p className="m-0 max-w-[34rem] text-[0.9375rem] leading-[1.6] text-[var(--color-text-secondary)]">
            {tr("A patrol is a chat that checks your tools on a schedule and brings you findings, not spreadsheets. The guided setup walks you through each step.")}
          </p>
          <button
            type="button"
            data-testid="patrols-first"
            className="inline-flex h-11 items-center gap-2 rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-5 text-[0.9375rem] font-semibold text-[var(--color-on-primary-fill)] transition hover:bg-[var(--color-primary-fill-hover)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
            onClick={(e) => openPatrolWizard(e.currentTarget)}
          >
            <Icon name="sparkles" className="size-4" />
            {tr("Set up your first patrol")}
          </button>
          <button
            type="button"
            data-testid="patrols-write"
            className="rounded text-[0.875rem] text-[var(--color-link)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
            onClick={() => setAdding(true)}
          >
            {tr("Or write one yourself")}
          </button>
        </section>
      ) : null}
      {patrols.length > 0 ? (
        <>
          {shown.length === 0 ? (
            <p className="m-0 py-4 text-[0.875rem] text-[var(--color-text-muted)]">
              {tr("Nothing matches “{0}”.", [query.trim()])}
            </p>
          ) : null}
          {mineKept.length > 0 ? (
            <ul hidden={mine.length === 0} className="m-0 grid list-none gap-2.5 p-0" aria-label={tr("Your patrols")}>
              {mineKept.map(card)}
            </ul>
          ) : null}
          {shown.length > 0 ? (
            <>
              {shared.length > 0 ? (
                <section className="grid gap-2.5" aria-labelledby="patrols-shared">
                  <h2 id="patrols-shared" className={`${LABEL_CLASS} m-0 mt-2`}>
                    {tr("Shared with you")}
                  </h2>
                  <ul className="m-0 grid list-none gap-2.5 p-0">{shared.map(card)}</ul>
                </section>
              ) : null}
            </>
          ) : null}
        </>
      ) : null}

      <AutonomousRiskModal
        open={pendingRisk !== null}
        onAccepted={() => {
          const next = pendingRisk;
          setPendingRisk(null);
          next?.();
        }}
        onClose={() => setPendingRisk(null)}
      />
    </div>
  );
}
