import { localizeError } from "@/app/lib/i18n/errors";
import { rich } from "@/app/lib/i18n/rich";
import { t as tr, tCount } from "@/app/lib/i18n";
// The grouped approval card (docs/GROUPED-APPROVALS.md). When one turn stages
// two or more cards for tools the bundle lists in
// agent_policy.critical_tool_group_approval, they render as this one card:
// "N actions to approve", one row per call (its readable card when the bundle
// declares a describer, else its arguments), a checkbox per row, and three
// buttons:
//
//   - Approve all (k): one POST to the group endpoint that approves the
//     checked calls and declines the unchecked ones. The server checks the
//     whole decision before claiming anything, then decides each call exactly
//     as its own card would (its own claim, budget and outcome).
//   - One at a time: falls back to today's individual cards.
//   - Cancel all: declines every call.
//
// A call whose tool declares a narrowable list argument
// (docs/APPROVAL-NARROWING.md) shows its readable rows with their own
// checkboxes: unticked rows are left out of that call (the request names the
// ticked values under `narrow`), and a call with every row unticked is
// declined.
//
// An email call offers Edit… (docs/APPROVAL-EMAIL-EDIT.md), which opens its
// own card with the form: an edit is one email's, so the group never sends
// one. While a checked call has unsent changes, Approve all is off, because it
// would send the staged email in their place.
//
// The countdown is the earliest deadline among the calls. Each call keeps its
// own seat badge. Once decided, a call leaves the group and shows its own
// outcome card (running, applied, declined …), so the executing and resolved
// states are the individual cards' states.

import { useContext, useState } from "react";
import {
  type Approval,
  type ApprovalOutcomePayload,
  approvalStatusFromOutcome,
  parseApprovalNarrowed,
  parsePrivateChoice,
  resultCardFromOutcome,
} from "./history";
import { approvedValuesFor, selectableKeys, selectedCountText, type RowSelection } from "./approvalNarrowing";
import {
  ApprovalCountdown,
  ApprovalRawCallArgs,
  ApprovalSeatBadge,
  ApprovalSubmitError,
  actionLabel,
  describeSubmitFailure,
  useApprovalCountdown,
} from "./ApprovalCards";
import { ApprovalCardDetails, ApprovalReadableBody } from "./ApprovalReadableCard";
import { conversationApiPath } from "@/app/lib/conversationApiUrl";
import { earliestExpiry } from "./approvalGroups";
import { ConnectorNamesContext } from "./approvalToolLabel";
import { beginEmailDraftElsewhere, parseEmailEdit, setEmailDraft, useUnsentEmailDrafts } from "./emailEdit";
import { errorMessage } from "@/app/shared/lib/errorMessage";

type GroupResult = {
  approval_id: string;
  decision: "approve" | "decline";
  status_code: number;
  result?: ApprovalOutcomePayload & { resume?: boolean };
  error?: string;
};

function RawArgs({ approval }: { approval: Approval }) {
  const names = useContext(ConnectorNamesContext);
  const { server } = actionLabel(approval.tool, approval.mcpServer, approval.mcpAccount, names);
  const args = Array.isArray(approval.summary.args) ? approval.summary.args : [];
  const raw = approval.summary.raw ?? "";
  return (
    <>
      <div className="mb-1 text-[0.72rem] text-[var(--color-card-text-muted)]">
        {server ? (
          <>
            {rich("via {0}", <span className="font-mono">{server}</span>)}
            <span className="mx-1">·</span>
          </>
        ) : null}
        <span className="font-mono">{approval.tool}</span>
      </div>
      {args.length > 0 ? (
        <div className="grid gap-0.5 break-words text-[0.78rem] text-[var(--color-text-secondary)]">
          {args.map((row) => (
            <div key={row.key} className="min-w-0">
              <span className="text-[var(--color-card-text-muted)]">{row.key}: </span>
              <span className="break-all">{row.value}</span>
            </div>
          ))}
        </div>
      ) : raw ? (
        <pre
          className="max-h-40 min-w-0 max-w-full overflow-auto whitespace-pre-wrap break-all rounded-md bg-[var(--color-surface-inset)] p-2 text-[0.75rem] text-[var(--color-text-primary)]"
          style={{ fontFamily: "var(--font-code)" }}
        >
          {raw}
        </pre>
      ) : null}
    </>
  );
}

function rowTitle(approval: Approval, names: ReadonlyMap<string, string>): string {
  if (approval.card) return approval.card.title;
  return tr("Run \"{0}\"", [actionLabel(approval.tool, approval.mcpServer, approval.mcpAccount, names).action]);
}

export function ApprovalGroupCard({
  groupId,
  approvals,
  conversationId,
  onResolved,
  onResumeExpected,
  onOneAtATime,
}: {
  groupId: string;
  // The group's pending, not-yet-running cards, in staging order.
  approvals: Approval[];
  conversationId: string;
  onResolved: (next: Approval) => void;
  onResumeExpected?: (executing: boolean) => void;
  onOneAtATime: () => void;
}) {
  // Unchecked ids. Every call starts checked, and a call that joins the group
  // while the card is open arrives checked too.
  const names = useContext(ConnectorNamesContext);
  const [unchecked, setUnchecked] = useState<ReadonlySet<string>>(() => new Set());
  // Per call, the rows of a narrowable card the person unticked.
  const [leftOut, setLeftOut] = useState<ReadonlyMap<string, ReadonlySet<string>>>(() => new Map());
  // Per outbound email call, the Private box the person changed (keeps the
  // email out of the team Outbox). A call absent here shows the model's own
  // choice (summary.private).
  const [privateSet, setPrivateSet] = useState<ReadonlyMap<string, boolean>>(() => new Map());
  const privateOf = (a: Approval) => privateSet.get(a.id) ?? a.summary?.private === true;
  const [submitting, setSubmitting] = useState<"approve" | "cancel" | null>(null);
  const [submitError, setSubmitError] = useState<string | null>(null);
  const expiresAt = earliestExpiry(approvals);
  const countdown = useApprovalCountdown(expiresAt, "pending", false);

  // A narrowable call's approved values (null for a call approved whole).
  const approvedOf = (a: Approval): string[] | null => {
    if (!a.narrowable || selectableKeys(a).size === 0) return null;
    return approvedValuesFor(a.narrowable, leftOut.get(a.id) ?? new Set());
  };
  // A checked call with every row unticked is declined, like an unchecked one.
  const goes = (a: Approval) => !unchecked.has(a.id) && approvedOf(a)?.length !== 0;
  const checkedIds = approvals.filter(goes).map((a) => a.id);
  const unsentEdits = useUnsentEmailDrafts(checkedIds);
  const uncheckedIds = approvals.filter((a) => !goes(a)).map((a) => a.id);
  const narrow: Record<string, string[]> = {};
  // The argument each narrowed card showed: the server refuses a narrowing of
  // any other argument (a policy that changed after a restart).
  const narrowArgs: Record<string, string> = {};
  for (const a of approvals) {
    const approved = approvedOf(a);
    if (goes(a) && approved && a.narrowable && approved.length < a.narrowable.values.length) {
      narrow[a.id] = approved;
      narrowArgs[a.id] = a.narrowable.arg;
    }
  }
  const selectionFor = (a: Approval): RowSelection | undefined => {
    if (!a.narrowable) return undefined;
    const keys = selectableKeys(a);
    if (keys.size === 0) return undefined;
    const out = leftOut.get(a.id) ?? new Set<string>();
    return {
      selectable: (key) => key !== undefined && keys.has(key),
      isLeftOut: (key) => key !== undefined && out.has(key),
      toggle: (key) =>
        setLeftOut((prev) => {
          const next = new Map(prev);
          const set = new Set(next.get(a.id) ?? []);
          if (set.has(key)) set.delete(key);
          else set.add(key);
          next.set(a.id, set);
          return next;
        }),
      disabled: submitting !== null || unchecked.has(a.id),
    };
  };

  const decide = async (
    approve: string[],
    decline: string[],
    narrowed: Record<string, string[]> = {},
    narrowedArgs: Record<string, string> = {},
  ) => {
    if (submitting || !conversationId) return;
    setSubmitting(approve.length > 0 ? "approve" : "cancel");
    setSubmitError(null);
    try {
      const url = conversationApiPath(conversationId, "approval-groups", groupId);
      if (!url) {
        // Both ids are server-minted UUIDs; anything else is never sent.
        setSubmitError(tr("This approval group has an invalid id and can't be sent."));
        return;
      }
      // Each approved card this group rendered from its describer card echoes
      // that card's digest, so fleet can tell the server which card the person
      // approved (docs/APPROVAL-CARD-DESCRIBERS.md, "Back to the server").
      const approving = new Set(approve);
      const cardDigests: Record<string, string> = {};
      for (const a of approvals) {
        if (approving.has(a.id) && a.card && a.cardSha256) cardDigests[a.id] = a.cardSha256;
      }
      // Each approved email call's Private box (approval_private.go).
      const privateChoices: Record<string, boolean> = {};
      for (const a of approvals) {
        if (approving.has(a.id) && a.privateOption) privateChoices[a.id] = privateOf(a);
      }
      const response = await fetch(url, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          approve,
          decline,
          ...(Object.keys(narrowed).length > 0 ? { narrow: narrowed, narrow_args: narrowedArgs } : {}),
          ...(Object.keys(cardDigests).length > 0 ? { card_sha256: cardDigests } : {}),
          ...(Object.keys(privateChoices).length > 0 ? { private: privateChoices } : {}),
        }),
      });
      if (!response.ok) {
        // Nothing was decided: the server refuses the whole decision before
        // it claims any call. Every card stays pending.
        setSubmitError(await describeSubmitFailure(response));
        return;
      }
      const data = (await response.json()) as { results?: GroupResult[]; resume?: boolean };
      const byId = new Map(approvals.map((a) => [a.id, a]));
      const failures: string[] = [];
      let anyExecuting = false;
      for (const r of data.results ?? []) {
        const approval = byId.get(r.approval_id);
        if (!approval) continue;
        if (r.status_code !== 200 || !r.result) {
          // This call was not decided by the request (a shutdown in
          // progress, say): it stays pending and can be decided again. The
          // reason rides the card too, because once the others settle the
          // group may no longer hold it and this card unmounts.
          if (r.error) {
            const reason = localizeError(r.error);
            failures.push(`${rowTitle(approval, names)}: ${reason}`);
            onResolved({ ...approval, decisionError: tr("Couldn't submit your decision: {0}", [reason]) });
          }
          continue;
        }
        const next = approvalStatusFromOutcome(r.result);
        if (next === null) {
          anyExecuting = true;
          onResolved({
            ...approval,
            status: "pending",
            executing: true,
            resultText: r.result.result_text,
            narrowed: parseApprovalNarrowed(r.result.narrowed),
            privateChoice: parsePrivateChoice(r.result.private_choice),
            emailEdit: parseEmailEdit(r.result.email_edit),
            stoppable: r.result.stoppable === true || approval.stoppable,
            stopping: r.result.stopping === true || undefined,
          });
        } else {
          // Declined from here, by this person: their draft goes with it.
          if (r.decision === "decline") setEmailDraft(approval.id, undefined);
          onResolved({
            ...approval,
            status: next,
            resultText: r.result.result_text,
            resultCard: resultCardFromOutcome(r.result),
            executing: false,
            narrowed: parseApprovalNarrowed(r.result.narrowed),
            privateChoice: parsePrivateChoice(r.result.private_choice),
            emailEdit: parseEmailEdit(r.result.email_edit),
            // A stop recorded while the group request waited (docs/APPROVAL-STOP.md).
            stopped: r.result.stopped === true || undefined,
          });
        }
      }
      if (data.resume === true) onResumeExpected?.(anyExecuting);
      if (failures.length > 0) {
        setSubmitError(
          tCount(
            failures.length,
            "One action was not decided ({1}).",
            "{0} actions were not decided ({1}).",
            [failures.length, failures.join("; ")],
          ),
        );
      }
    } catch (err) {
      setSubmitError(
        tr("Couldn't reach the server ({0}).", [errorMessage(err, tr("request failed"))]),
      );
    } finally {
      setSubmitting(null);
    }
  };

  const disabled = submitting !== null || countdown.expired;

  return (
    <div
      data-testid="approval-group-card"
      data-approval-group={groupId}
      className="rounded-[var(--radius-lg)] border bg-[var(--color-card-bg)] px-3 py-2.5 text-[0.8125rem] leading-[1.5]"
      style={{ borderColor: "var(--color-accent)", color: "var(--color-text-primary)" }}
    >
      <div className="mb-2 flex min-w-0 items-center gap-2">
        <span aria-hidden>🛠️</span>
        <span data-testid="approval-group-title" className="min-w-0 break-words font-medium">
        {tCount(approvals.length, "1 action to approve", "{0} actions to approve")}
      </span>
      </div>

      <ul className="grid min-w-0 gap-2">
        {approvals.map((a) => {
          const checked = !unchecked.has(a.id);
          const selection = selectionFor(a);
          const approved = approvedOf(a);
          return (
            <li
              key={a.id}
              data-testid="approval-group-row"
              data-approval-id={a.id}
              data-tool={a.tool}
              className="min-w-0 rounded-md border border-[var(--color-border-subtle)] px-2 py-1.5"
            >
              <label className="flex min-w-0 items-start gap-2">
                <input
                  type="checkbox"
                  data-testid="approval-group-check"
                  checked={checked}
                  disabled={submitting !== null}
                  onChange={(e) => {
                    const on = e.target.checked;
                    setUnchecked((prev) => {
                      const next = new Set(prev);
                      if (on) next.delete(a.id);
                      else next.add(a.id);
                      return next;
                    });
                  }}
                  className="mt-1 size-3.5 shrink-0 accent-[var(--color-primary)]"
                />
                <span className="min-w-0 break-words font-medium">{rowTitle(a, names)}</span>
              </label>
              <div className="mt-1 min-w-0 pl-5">
                {selection && approved && a.narrowable ? (
                  <p
                    data-testid="approval-group-narrow-count"
                    aria-live="polite"
                    className="text-[0.72rem] font-medium text-[var(--color-text-secondary)]"
                  >
                    {selectedCountText(approved.length, a.narrowable.values.length)}
                  </p>
                ) : null}
                {(() => {
                  const rawCallArgs = Array.isArray(a.summary.raw_args) ? a.summary.raw_args : [];
                  if (a.card) {
                    return (
                      <>
                        <ApprovalReadableBody card={a.card} selection={selection} />
                        <ApprovalCardDetails>
                          <RawArgs approval={a} />
                          {rawCallArgs.length > 0 ? (
                            <div className="mt-1.5">
                              <ApprovalRawCallArgs rows={rawCallArgs} />
                            </div>
                          ) : null}
                        </ApprovalCardDetails>
                      </>
                    );
                  }
                  return (
                    <>
                      <RawArgs approval={a} />
                      {rawCallArgs.length > 0 ? (
                        <ApprovalCardDetails>
                          <ApprovalRawCallArgs rows={rawCallArgs} />
                        </ApprovalCardDetails>
                      ) : null}
                    </>
                  );
                })()}
                {a.privateOption ? (
                  <label className="mt-1 flex items-center gap-1.5 text-[0.72rem] text-[var(--color-text-secondary)]">
                    <input
                      type="checkbox"
                      data-testid={`approval-group-private-${a.id}`}
                      checked={privateOf(a)}
                      disabled={submitting !== null || unchecked.has(a.id)}
                      onChange={(e) => {
                        const value = e.target.checked;
                        setPrivateSet((prev) => new Map(prev).set(a.id, value));
                      }}
                      className="size-3.5 accent-[var(--color-primary)]"
                    />
                    {tr("Private: don't save to the Outbox")}
                  </label>
                ) : null}
                {a.emailEditable ? (
                  <button
                    type="button"
                    data-testid="approval-group-edit"
                    className="mt-1 text-[0.72rem] underline text-[var(--color-card-text-muted)] hover:text-[var(--color-text-primary)] disabled:opacity-50"
                    disabled={disabled}
                    aria-label={tr("Edit {0}", [rowTitle(a, names)])}
                    onClick={() => {
                      if (a.emailEditable) beginEmailDraftElsewhere(a.id, a.emailEditable);
                      onOneAtATime();
                    }}
                  >
                    {tr("Edit…")}
                  </button>
                ) : null}
                <div className="mt-1">
                  <ApprovalSeatBadge server={a.mcpServer} account={a.mcpAccount} action="run" />
                </div>
              </div>
            </li>
          );
        })}
      </ul>

      <div className="mt-3 flex flex-col gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            data-testid="approval-group-approve"
            className="rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-3 py-1.5 text-[0.75rem] font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)] disabled:opacity-50"
            disabled={disabled || checkedIds.length === 0 || unsentEdits > 0}
            onClick={() => void decide(checkedIds, uncheckedIds, narrow, narrowArgs)}
          >
            {submitting === "approve" ? tr("Running…") : tr("Approve all ({0})", [checkedIds.length])}
          </button>
          <button
            type="button"
            data-testid="approval-group-one-at-a-time"
            className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50"
            disabled={submitting !== null}
            onClick={onOneAtATime}
          >
            {tr("One at a time")}
          </button>
          <button
            type="button"
            data-testid="approval-group-cancel"
            className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50"
            disabled={disabled}
            onClick={() => void decide([], approvals.map((a) => a.id))}
          >
            {submitting === "cancel" ? tr("Cancelling…") : tr("Cancel all")}
          </button>
        </div>
        {unsentEdits > 0 ? (
          <p role="status" className="text-[0.72rem] text-[var(--color-text-secondary)]" data-testid="approval-group-unsent-edits">
            {tr("An email here has changes you have not sent. Use One at a time to send it or cancel the edit.")}
          </p>
        ) : null}
        {uncheckedIds.length > 0 && checkedIds.length > 0 ? (
          <p className="text-[0.72rem] text-[var(--color-card-text-muted)]" data-testid="approval-group-unchecked-note">
            {tCount(uncheckedIds.length, "The unchecked action is declined.", "The {0} unchecked actions are declined.")}
          </p>
        ) : null}
        <ApprovalCountdown remaining={countdown.remaining} expired={countdown.expired} />
        {countdown.expired ? (
          <div className="flex flex-wrap items-center gap-2">
            <p className="text-[0.72rem] text-[var(--color-card-text-muted)]">
              {tr("The earliest of these actions timed out. Use One at a time to see each one.")}
            </p>
            <button
              type="button"
              data-testid="approval-group-expired-one-at-a-time"
              className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-2.5 py-1 text-[0.72rem] font-medium text-[var(--color-text-primary)] transition hover:bg-[var(--color-bg-muted)] disabled:cursor-not-allowed disabled:opacity-50"
              disabled={submitting !== null}
              onClick={onOneAtATime}
            >
              {tr("Review one at a time")}
            </button>
          </div>
        ) : null}
        <ApprovalSubmitError message={submitError} />
      </div>
    </div>
  );
}
