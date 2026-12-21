import type { CSSProperties } from "react";
import { t as tr } from "@/app/lib/i18n";
import type { Approval } from "./history";

// A record is an approval row for a call that ran without asking: a
// notify-mode record (#1153) or an Autonomous receipt. No person decided it,
// so no card may read it as an approval, a decline or a cancel, and every
// card reads it here: what became of the call, the title that says so, and
// the record's chrome (docs/APPROVAL-RESULT-CARDS.md, "Every card reads a
// record the same way"). Only the generic card used to. The email card had a
// record's words but a send's look (an Autonomous email to its owner read
// "Email sent ✓" in a person's green frame), the connectors card called a
// connector turned on without asking "Auto-enabled MCP connector ✓", and the
// other cards read a record's status as a person's decision ("Connector
// enablement declined" for a record fleet declined because it could not be
// written, "Approved — outcome not recorded" for one whose outcome is
// unknown).

/**
 * What became of a recorded call. "running" is a record whose call has not
 * returned yet: fleet writes the record before the call runs, so until its
 * result settles it, it may still fail, or never take effect.
 */
export type RecordOutcome = "running" | "ran" | "failed" | "unknown" | "not_run";

/** Every outcome a record can show. */
export const RECORD_OUTCOMES: readonly RecordOutcome[] = ["running", "ran", "failed", "unknown", "not_run"];

/**
 * The outcome of a record, or null for every other card (a person's
 * decision, or a card still waiting). A record that was not run says so
 * whatever its status: its turn ended before it started, fleet's checks of it
 * failed, or its record could not be written. The last is the one record
 * fleet declines (status "rejected"), so a declined record is not run too. A
 * record whose call is still running has no outcome yet (the server's
 * `record_running`, read as `recordRunning` with an outcome not recorded):
 * it never reads as ran.
 */
export function recordOutcome(approval: Approval): RecordOutcome | null {
  if (approval.recorded !== true || approval.status === "pending") return null;
  if (approval.notRun || approval.status === "rejected") return "not_run";
  if (approval.status === "failed") return "failed";
  if (approval.status === "execution_unknown") return approval.recordRunning ? "running" : "unknown";
  return "ran";
}

/** A card's title for each outcome of a record. */
export type RecordTitles = Record<RecordOutcome, string>;

/**
 * The record titles of an action named `subject` ("Deploy page", a readable
 * card's title): the action, then what became of it. A card with words of its
 * own for an outcome (the email card's "Not sent") passes its own titles.
 */
export function recordTitles(subject: string): RecordTitles {
  return {
    running: tr("{0} · running without asking", [subject]),
    ran: tr("{0} · ran without asking", [subject]),
    failed: tr("{0} · failed", [subject]),
    unknown: tr("{0} · ran without asking, outcome unknown", [subject]),
    not_run: tr("{0} · not run", [subject]),
  };
}

/** The record's marker, beside its title on every card. */
export const RECORD_ICON = "📓";

/** How a card shows a record: its outcome, its title, its marker and its frame. */
export type ApprovalRecordView = {
  outcome: RecordOutcome;
  title: string;
  icon: string;
  /**
   * The card's frame: muted, like every record, so it never reads as an
   * approval. A call that ran and failed takes the danger border too, so the
   * failure is seen; one that was not run did nothing, and one still running
   * has no outcome yet, and both stay muted.
   */
  style: CSSProperties;
};

/** How a card shows `approval` if it is a settled record, or null. */
export function approvalRecordView(approval: Approval, titles: RecordTitles): ApprovalRecordView | null {
  const outcome = recordOutcome(approval);
  if (!outcome) return null;
  return {
    outcome,
    title: titles[outcome],
    icon: RECORD_ICON,
    style:
      outcome === "failed"
        ? { borderColor: "var(--color-danger-border)", color: "var(--color-text-secondary)" }
        : { borderColor: "var(--color-border-strong)", color: "var(--color-text-secondary)" },
  };
}
