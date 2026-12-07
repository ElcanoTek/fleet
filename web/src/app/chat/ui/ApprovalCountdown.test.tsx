import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { ApprovalCountdown } from "./ApprovalCards";
import { EyebrowCountdown } from "./ApprovalReadableCard";

// An approval card waits a day by default, and its countdown read in minutes
// past the hour: "Auto-denying in 1439:28" (QA #2102). Both countdowns now
// roll into hours and days.

afterEach(cleanup);

const text = () => screen.getByTestId("approval-countdown").textContent;

describe("the inline approval countdown", () => {
  it("shows hours and minutes for an hour or more", () => {
    render(<ApprovalCountdown remaining={86_399} expired={false} />);
    expect(text()).toBe("⏱ Auto-denying in 23h 59m");
  });

  it("shows days past a day (a chat can let a card wait a week)", () => {
    render(<ApprovalCountdown remaining={6 * 86_400 + 5 * 3600 + 120} expired={false} />);
    expect(text()).toBe("⏱ Auto-denying in 6d 5h");
  });

  it("keeps m:ss inside the last hour", () => {
    render(<ApprovalCountdown remaining={3599} expired={false} />);
    expect(text()).toBe("⏱ Auto-denying in 59:59");
  });
});

describe("the readable card's countdown", () => {
  it("shows hours and minutes for an hour or more, never 1440 min", () => {
    render(<EyebrowCountdown remaining={86_399} expired={false} />);
    expect(text()).toBe("Auto-declines in 23h 59m");
  });

  it("then minutes, never 60 min, then m:ss", () => {
    const { rerender } = render(<EyebrowCountdown remaining={3599} expired={false} />);
    expect(text()).toBe("Auto-declines in 59 min");
    rerender(<EyebrowCountdown remaining={600} expired={false} />);
    expect(text()).toBe("Auto-declines in 10 min");
    rerender(<EyebrowCountdown remaining={90} expired={false} />);
    expect(text()).toBe("Auto-declines in 1:30");
  });
});
