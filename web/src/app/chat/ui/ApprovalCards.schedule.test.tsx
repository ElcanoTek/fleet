import { describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { ApprovalCard } from "./ApprovalCards";
import type { Approval } from "./history";

// A task scheduled from chat inherits this conversation's connectors
// (ADR-0068). The card is the one moment a human sees what the task will be
// able to reach before it exists — so it names the connectors, and it warns
// when there are none rather than letting the first run fail silently.

function renderSchedule(summary: Approval["summary"]) {
  const approval: Approval = {
    id: "ap_sched",
    tool: "schedule_task",
    status: "pending",
    summary: { tool: "schedule_task", name: "Daily health scan", prompt_preview: "scan", recurring: true, cron: "0 9 * * *", ...summary },
  } as Approval;
  render(<ApprovalCard approval={approval} conversationId="conv_1" onResolved={() => {}} />);
}

describe("the schedule card's connectors", () => {
  it("names the connectors the task inherits from the chat", () => {
    renderSchedule({ connectors: ["email", "magnite_mcp (reklaim)"], always_on_connectors: [], no_connectors: false });
    const line = screen.getByTestId("schedule-connectors");
    expect(line.textContent).toContain("email");
    expect(line.textContent).toContain("magnite_mcp (reklaim)");
    expect(screen.queryByTestId("schedule-no-connectors")).toBeNull();
  });

  it("warns before Approve when the task would run with no connectors at all", () => {
    renderSchedule({ connectors: [], always_on_connectors: [], no_connectors: true });
    const warning = screen.getByTestId("schedule-no-connectors");
    expect(warning.textContent).toContain("No connectors");
    expect(warning.textContent).toContain("Background tasks page");
    expect(screen.queryByTestId("schedule-connectors")).toBeNull();
  });

  it("says 'always-on only' when nothing was selected but the bundle binds servers anyway", () => {
    renderSchedule({ connectors: [], always_on_connectors: ["mailbox"], no_connectors: false });
    expect(screen.getByTestId("schedule-connectors").textContent).toContain("always-on only (mailbox)");
    expect(screen.queryByTestId("schedule-no-connectors")).toBeNull();
  });

  it("treats a legacy card with no snapshot as the no-connector case it really is", () => {
    renderSchedule({});
    expect(screen.getByTestId("schedule-no-connectors")).toBeTruthy();
  });
});

// A task the person asked to keep private says so before Approve: its runs'
// email stays out of the team Outbox.
describe("the schedule card's private emails", () => {
  it("says the task's emails are private only when they are", () => {
    renderSchedule({ connectors: ["email"], always_on_connectors: [], no_connectors: false, private_emails: true });
    expect(screen.getByTestId("schedule-private-emails").textContent).toBe("Emails: private, not saved to the Outbox");
  });

  it("shows nothing for an ordinary task", () => {
    renderSchedule({ connectors: ["email"], always_on_connectors: [], no_connectors: false });
    expect(screen.queryByTestId("schedule-private-emails")).toBeNull();
  });
});

// QA #2102: the line read the cron alone ("Recurring · cron 0 9 * * *"). It
// says the cadence in words, with the cron Edit… changes; a time of day
// names the zone it is read in, since a task made from chat runs in the zone
// the server saves it with, not necessarily the person's own. FU-12: the
// card named no zone ("in the workspace's default time zone"); the server now
// sends the zone the task will be saved with, and the card names it.
describe("the schedule card's schedule line", () => {
  it("names the zone the task will be saved with beside a time of day", () => {
    renderSchedule({ cron: "0 9 * * 1-5", timezone: "America/Sao_Paulo" });
    expect(screen.getByTestId("schedule-line").textContent).toBe(
      "Recurring · At 09:00, Monday through Friday in America/Sao_Paulo (cron 0 9 * * 1-5)",
    );
  });

  it("names the zone a CRON_TZ= prefix fires in, and reads the cron after it", () => {
    renderSchedule({ cron: "CRON_TZ=Asia/Tokyo 0 9 * * *", timezone: "America/Sao_Paulo" });
    expect(screen.getByTestId("schedule-line").textContent).toBe(
      "Recurring · At 09:00 in Asia/Tokyo (cron CRON_TZ=Asia/Tokyo 0 9 * * *)",
    );
  });

  it("names no zone for an interval, which reads the same everywhere", () => {
    renderSchedule({ cron: "*/30 * * * *", timezone: "America/Sao_Paulo" });
    expect(screen.getByTestId("schedule-line").textContent).toBe("Recurring · Every 30 minutes (cron */30 * * * *)");
  });

  it("lets a long zone break after its slashes", () => {
    renderSchedule({ cron: "0 9 * * *", timezone: "America/Argentina/Buenos_Aires" });
    const line = screen.getByTestId("schedule-line");
    expect(line.textContent).toBe("Recurring · At 09:00 in America/Argentina/Buenos_Aires (cron 0 9 * * *)");
    // A break mark (ZoneName) after each of its slashes.
    expect(Array.from(line.querySelectorAll(".break-mark"), (el) => el.previousSibling?.textContent)).toEqual([
      "America/",
      "Argentina/",
    ]);
  });

  it("says the workspace's default zone on a card staged before the server sent the zone", () => {
    renderSchedule({ cron: "0 9 * * *" });
    expect(screen.getByTestId("schedule-line").textContent).toBe(
      "Recurring · At 09:00 in the workspace's default time zone (cron 0 9 * * *)",
    );
  });
});
