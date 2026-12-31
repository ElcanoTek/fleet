import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { RowStatus, compactUntil, describeRowStatus, type RowStatusInput } from "./RowStatus";

afterEach(() => cleanup());

const NOW = 1_800_000_000;

function shown(status: RowStatusInput): string | undefined {
  cleanup();
  render(<RowStatus status={status} now={NOW} />);
  return screen.queryByTestId("row-status")?.getAttribute("data-status") ?? undefined;
}

describe("compactUntil", () => {
  it("says how long to one unit", () => {
    expect(compactUntil(NOW + 30, NOW)).toBe("now");
    expect(compactUntil(NOW - 500, NOW)).toBe("now");
    expect(compactUntil(NOW + 45 * 60, NOW)).toBe("45m");
    expect(compactUntil(NOW + 19 * 3600, NOW)).toBe("19h");
    expect(compactUntil(NOW + 2 * 86400, NOW)).toBe("2d");
    // Never "0m" or "0h": a minute and a half is a minute or two, not none.
    expect(compactUntil(NOW + 61, NOW)).toBe("1m");
  });

  // QA #2102: rounded to the nearest unit, the row said "8h" beside the
  // Patrol bar's "in 7h 53m". Rounded down, it is how the bar's countdown
  // starts, and never a unit more than the time left.
  it("rounds down, as the Patrol bar's countdown starts", () => {
    expect(compactUntil(NOW + 7 * 3600 + 53 * 60, NOW)).toBe("7h");
    expect(compactUntil(NOW + 59 * 60 + 30, NOW)).toBe("59m");
    expect(compactUntil(NOW + 23 * 3600 + 30 * 60, NOW)).toBe("23h");
    expect(compactUntil(NOW + 86400 + 23 * 3600, NOW)).toBe("1d");
  });
});

describe("RowStatus", () => {
  it("draws nothing for a plain chat", () => {
    render(<RowStatus status={{}} now={NOW} />);
    expect(screen.queryByTestId("row-status")).toBeNull();
  });

  it("shows one status: the first that applies, in the order of what matters most", () => {
    const everything: RowStatusInput = {
      streaming: true,
      pendingApprovals: 1,
      readyAt: NOW * 1000,
      expiresIn: 3,
      patrol: { status: "active", nextRunAt: NOW + 3600 },
      live: true,
      teamShared: true,
      linkShared: true,
      sealed: true,
    };
    const order = ["working", "needs-approval", "ready", "expiring", "patrol", "live", "team", "link", "sealed"];
    const drop: (keyof RowStatusInput)[] = ["streaming", "pendingApprovals", "readyAt", "expiresIn", "patrol", "live", "teamShared", "linkShared", "sealed"];
    const status = { ...everything };
    for (let i = 0; i < order.length; i++) {
      expect(shown(status)).toBe(order[i]);
      delete status[drop[i]];
    }
    expect(shown(status)).toBeUndefined();
  });

  it("a finished reply says when: the time today, the day before that", () => {
    const at = new Date(2026, 11, 30, 16, 12);
    const now = at.getTime() / 1000 + 3600;
    expect(describeRowStatus({ readyAt: at.getTime() }, now).replace(/\s/g, " ")).toBe(
      "Reply finished: 4:12 PM. Clears when you open the chat.",
    );
    expect(describeRowStatus({ readyAt: at.getTime() }, now + 86400).replace(/\s/g, " ")).toBe(
      "Reply finished: Dec 30, 4:12 PM. Clears when you open the chat.",
    );
    expect(describeRowStatus({ readyChats: 1 }, now)).toBe("1 chat has a reply you have not opened");
    expect(shown({ readyChats: 0 })).toBeUndefined();
  });

  it("a patrol says when it checks next, or that it is paused", () => {
    render(<RowStatus status={{ patrol: { status: "active", nextRunAt: NOW + 19 * 3600 } }} now={NOW} />);
    expect(screen.getByTestId("row-status")).toHaveTextContent("19h");
    cleanup();
    render(<RowStatus status={{ patrol: { status: "paused", nextRunAt: NOW + 3600 } }} now={NOW} />);
    expect(screen.getByTestId("row-status")).toHaveTextContent("Paused");
    expect(screen.getByTestId("row-status").getAttribute("data-status")).toBe("patrol-paused");
  });

  it("a temporary chat in the warning window says its days left", () => {
    render(<RowStatus status={{ expiresIn: 6 }} now={NOW} />);
    expect(screen.getByTestId("row-status")).toHaveTextContent("6d");
    cleanup();
    // Inside the last day it is still "1d", never "0d".
    render(<RowStatus status={{ expiresIn: 0 }} now={NOW} />);
    expect(screen.getByTestId("row-status")).toHaveTextContent("1d");
  });

  it("a teammate's chat carries its owner's initial beside the status, and alone when there is none", () => {
    render(<RowStatus status={{ live: true, owner: "jeanne@example.com" }} now={NOW} />);
    expect(screen.getByTestId("row-status").getAttribute("data-status")).toBe("live");
    expect(screen.getByTestId("row-owner")).toHaveTextContent("J");
    cleanup();
    render(<RowStatus status={{ owner: "connor@example.com" }} now={NOW} />);
    expect(screen.getByTestId("row-status").getAttribute("data-status")).toBeNull();
    expect(screen.getByTestId("row-owner")).toHaveTextContent("C");
  });

  it("is decoration: hidden from a screen reader, which gets the sentence instead", () => {
    render(<RowStatus status={{ teamShared: true, owner: "jeanne@example.com" }} now={NOW} />);
    expect(screen.getByTestId("row-status").getAttribute("aria-hidden")).toBe("true");
    expect(describeRowStatus({ teamShared: true, owner: "jeanne@example.com" }, NOW)).toBe(
      "Shared with your team — teammates can read it · Shared by jeanne@example.com",
    );
    expect(describeRowStatus({ patrol: { status: "active", nextRunAt: NOW + 7200 } }, NOW)).toBe("Patrol — next check in 2h");
    expect(describeRowStatus({ patrol: { status: "active" } }, NOW)).toBe("Patrol — this chat checks in on a schedule");
    expect(describeRowStatus({}, NOW)).toBe("");
  });
});
