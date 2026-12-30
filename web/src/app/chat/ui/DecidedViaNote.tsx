import { t as tr } from "@/app/lib/i18n";
import type { Approval } from "./history";

// The chat apps a card can be answered in, by the name the server stores
// (docs/SLACK-APPROVALS.md, docs/TEAMS-APPROVALS.md).
const APP_LABELS: Readonly<Record<string, string>> = {
  slack: "Slack",
  teams: "Microsoft Teams",
};

/** Says that a settled card was answered in a chat app, not on this page. */
export function DecidedViaNote({ approval }: { approval: Approval }) {
  if (!approval.decidedVia || (approval.status === "pending" && !approval.executing)) return null;
  const app = APP_LABELS[approval.decidedVia] ?? approval.decidedVia;
  return (
    <p data-testid="approval-decided-via" className="mt-1 text-[0.74rem] text-[var(--color-text-muted)]">
      {approval.status === "rejected" ? tr("Rejected in {0}.", [app]) : tr("Approved in {0}.", [app])}
    </p>
  );
}
