import { t as tr } from "@/app/lib/i18n";
// #785: the pending-input chip strip under the composer. Renders the
// conversation's queued follow-ups / steer requests with remove and
// send-now affordances; state arrives via queue.updated on the live stream
// (full snapshots) plus GET /queue refreshes on submit and reconnect.
//
// Every row says what will happen to it, so no button looks dead
// (docs/INPUT-QUEUE.md, "What the person sees"): a steer row is read at the
// running turn's next step, any other row runs after the current answer, and
// Send now stops the turn and sends that row now ("Sending now…"), or first
// lets a change the turn is making finish ("Finishing a change, then sending").
// A row its sender's budget holds says until when.

import { useState } from "react";
import { Icon } from "./Icon";
import { budgetOpensAt } from "@/app/shared/lib/budgetRefusal";
import type { QueuedInput, SendNowInterrupt } from "./useTurnStream";
import { StatusChip } from "@/app/shared/ui/StatusChip";

// Whether the sender's budget keeps the row from running (docs/BUDGETS.md).
// It goes on by itself once the budget opens.
export function budgetHolds(it: QueuedInput): boolean {
  return it.state === "queued" && (it.budget_held_until ?? 0) > 0;
}

// The row's kind as a stable key (the row's data-status). A "resume" row is
// the turn fleet starts on its own after an approval card is settled, waiting
// behind the running turn; Remove drops it like any queued input.
function queuedInputKind(it: QueuedInput): string {
  if (budgetHolds(it)) return "budget";
  if (it.state === "injected") return "steering";
  if (it.mode === "steer") return "steer";
  if (it.mode === "resume") return "auto-continue";
  if (it.mode === "patrol") return "patrol";
  return "queued";
}

// What the row's chip says will happen to it. assistant is the chat's
// assistant name ("" when unknown); sending is what Send now answered for the
// row, while the row is still listed.
export function queuedInputStatus(
  it: QueuedInput,
  assistant: string,
  sending?: SendNowInterrupt | "pending",
): string {
  if (sending === "after_write") return tr("Finishing a change, then sending");
  if (sending) return tr("Sending now…");
  if (it.state === "injected") {
    return assistant ? tr("{0} is reading this now", [assistant]) : tr("Being read now");
  }
  if (budgetHolds(it)) {
    return tr("Budget limit reached: waits until {0}", [budgetOpensAt(it.budget_held_until ?? 0)]);
  }
  if (it.mode === "resume") return tr("auto-continue");
  if (it.mode === "patrol") return tr("patrol");
  // Steering is text-only: a row with attachments waits for the answer.
  if (it.has_attachments) return tr("Has attachments: runs after this answer");
  if (it.mode === "steer") {
    return assistant
      ? tr("{0} will read this at the next step", [assistant])
      : tr("Read at the next step");
  }
  return tr("Runs after this answer");
}

export function QueuedInputs({
  items,
  onRemove,
  onSendNow,
  assistantName = "",
}: {
  items: QueuedInput[];
  onRemove: (inputId: string) => void;
  onSendNow: (inputId: string) => Promise<SendNowInterrupt | undefined> | void;
  assistantName?: string;
}) {
  // Send now's answer per row, kept while the row is still listed: the click
  // shows "Sending now…" at once, and the server's answer can turn it into
  // "Finishing a change, then sending".
  const [sending, setSending] = useState<Record<string, SendNowInterrupt | "pending">>({});
  if (items.length === 0) return null;
  const sendNow = (id: string) => {
    setSending((s) => ({ ...s, [id]: "pending" }));
    void Promise.resolve(onSendNow(id)).then((result) => {
      setSending((s) => {
        if (!(id in s)) return s;
        // No answer (a failed request), or "none": nothing was stopped (in a
        // Multiplayer chat, another person's turn keeps running and the row
        // only moved up). Drop the pending state so the row says it is
        // waiting and offers its controls again.
        if (result === undefined || result === "none") {
          const { [id]: _dropped, ...rest } = s;
          return rest;
        }
        return { ...s, [id]: result };
      });
    });
  };
  const tip = assistantName
    ? tr("Stops {0} and sends this now", [assistantName])
    : tr("Stops the reply and sends this now");
  return (
    <div className="mx-auto mt-2 flex w-full max-w-3xl flex-col gap-1.5 px-1" data-testid="queued-inputs">
      {items.map((it) => {
        const rowSending = sending[it.id];
        const status = queuedInputStatus(it, assistantName, rowSending);
        // On a phone a held message's status takes a line of its own: it says
        // until when it waits, and beside it there is no room for the message.
        const ownLine = budgetHolds(it) && !rowSending;
        return (
          <div
            key={it.id}
            data-testid="queued-input"
            data-status={rowSending ? (rowSending === "after_write" ? "finishing" : "sending") : queuedInputKind(it)}
            className={`flex items-center gap-2 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-surface-2)] px-3 py-1.5 text-xs text-[var(--color-text-muted)] ${ownLine ? "max-sm:flex-wrap" : ""}`}
          >
            <StatusChip tone="neutral" className={ownLine ? "shrink-0 max-sm:max-w-full max-sm:basis-full sm:max-w-[55%]" : "max-w-[55%] shrink-0"}>
              <span className={ownLine ? "max-sm:whitespace-normal sm:truncate" : "truncate"} role="status" aria-live="polite" title={status}>
                {status}
              </span>
            </StatusChip>
            <span className="min-w-0 flex-1 truncate" title={it.message_preview}>
              {it.mode === "resume"
                ? // fleet's own input (docs/RESUME-AFTER-APPROVAL.md): say what
                  // it is rather than show its machine-oriented text.
                  budgetHolds(it)
                  ? tr("Continue after the approval, once the budget opens")
                  : tr("Continue after the approval, once the current turn ends")
                : it.message_preview}
            </span>
            {it.state === "queued" && !rowSending ? (
              <>
                <button
                  type="button"
                  aria-label={tr("Send now")}
                  data-tip-top={tip}
                  className="shrink-0 rounded px-1.5 py-0.5 font-medium text-[var(--color-text-secondary)] transition hover:bg-[var(--color-status-success-bg)] hover:text-[var(--color-status-success-fg)]"
                  onClick={() => sendNow(it.id)}
                >
                  <span className="flex items-center gap-1">
                    <Icon name="arrow-up" className="size-3" />
                    {tr("Send now")}
                  </span>
                </button>
                <button
                  type="button"
                  aria-label={tr("Remove from queue")}
                  data-tip-top={tr("Remove")}
                  className="shrink-0 rounded p-1 transition hover:bg-[var(--color-status-error-bg)] hover:text-[var(--color-status-error-fg)]"
                  onClick={() => onRemove(it.id)}
                >
                  <Icon name="close" className="size-3" />
                </button>
              </>
            ) : null}
          </div>
        );
      })}
    </div>
  );
}
