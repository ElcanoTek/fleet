import { describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { formatMessageTime, MessageTime } from "./MessageTime";
import { UserTurn } from "./ChatTranscript";
import type { Message } from "./history";

// Local-time constructors on purpose: the stamp is shown in the viewer's own
// time zone, so the expectations hold wherever the suite runs.
const at = new Date(2026, 10, 24, 15, 5, 9).getTime();

describe("formatMessageTime", () => {
  it("shows the day as well as the time for a message from today", () => {
    const now = new Date(2026, 10, 24, 18, 0).getTime();
    const text = formatMessageTime(at, now);
    expect(text).toMatch(/3:05|15:05/);
    expect(text).toMatch(/24/);
    expect(text).not.toMatch(/2026/);
    expect(text).toBe(formatMessageTime(at, new Date(2026, 10, 25, 9, 0).getTime()));
  });

  it("shows the day for another day of this year, and the year for another year", () => {
    const nextDay = formatMessageTime(at, new Date(2026, 10, 25, 9, 0).getTime());
    expect(nextDay).toMatch(/24/);
    expect(nextDay).toMatch(/3:05|15:05/);
    expect(nextDay).not.toMatch(/2026/);
    expect(formatMessageTime(at, new Date(2027, 0, 2, 9, 0).getTime())).toMatch(/2026/);
  });
});

describe("MessageTime", () => {
  it("renders a time element with the exact instant and the full date in its tooltip", () => {
    render(<MessageTime at={at} />);
    const el = screen.getByTestId("message-time");
    expect(el.tagName).toBe("TIME");
    expect(el.getAttribute("datetime")).toBe(new Date(at).toISOString());
    expect(el.getAttribute("title")).toMatch(/2026/);
    expect(el.getAttribute("title")).toMatch(/:05:09/);
  });

  it("renders nothing when the time is unknown", () => {
    const { container } = render(<MessageTime at={undefined} />);
    expect(container.firstChild).toBeNull();
  });
});

describe("UserTurn", () => {
  const turn = (over: Partial<Message>): Message => ({ id: 1, role: "user", content: "hello", state: "done", ...over });
  const renderTurn = (message: Message) =>
    render(<UserTurn message={message} isLastUser={false} isStreaming={false} editRequestSignal={0} onResend={() => {}} />);

  it("shows when the message was sent, outside the bubble", () => {
    renderTurn(turn({ createdAt: at }));
    const stamp = screen.getByTestId("message-time");
    expect(screen.getByTestId("user-message-bubble").contains(stamp)).toBe(false);
  });

  it("shows when a scheduled patrol turn ran", () => {
    renderTurn(turn({ kind: "chat_patrol", content: "[Scheduled Patrol — Run #3: Pacing]\ncheck pacing", createdAt: at }));
    expect(screen.getByTestId("patrol-turn-notice")).toBeTruthy();
    expect(screen.getByTestId("message-time").getAttribute("datetime")).toBe(new Date(at).toISOString());
  });

  it("shows no time for a message that was not sent", () => {
    renderTurn(turn({ createdAt: at, notSent: true }));
    expect(screen.queryByTestId("message-time")).toBeNull();
  });

  it("shows no time for a message that has none", () => {
    renderTurn(turn({}));
    expect(screen.queryByTestId("message-time")).toBeNull();
  });
});
