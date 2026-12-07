import { describe, expect, it } from "vitest";
import { formatCountdown, formatTimeLeft, formatTimeLeftIn } from "./timeLeft";

// One rule for every countdown in the chat (QA #2102): the larger two units,
// floored, a zero second unit left out.
describe("formatTimeLeft", () => {
  it("rolls minutes into hours and hours into days", () => {
    expect(formatTimeLeft(45)).toBe("45s");
    expect(formatTimeLeft(12 * 60 + 30)).toBe("12m");
    expect(formatTimeLeft(7 * 3600 + 53 * 60 + 40)).toBe("7h 53m");
    expect(formatTimeLeft(7 * 3600)).toBe("7h");
    // A card that waits a day: never "1439:59".
    expect(formatTimeLeft(86_399)).toBe("23h 59m");
    expect(formatTimeLeft(86_400)).toBe("1d");
    expect(formatTimeLeft(6 * 86_400 + 23 * 3600 + 59 * 60)).toBe("6d 23h");
  });

  it("never goes below zero", () => {
    expect(formatTimeLeft(-5)).toBe("0s");
  });
});

describe("formatTimeLeftIn", () => {
  it("is the same span as a countdown", () => {
    expect(formatTimeLeftIn(30)).toBe("in 30s");
    expect(formatTimeLeftIn(45 * 60)).toBe("in 45m");
    expect(formatTimeLeftIn(7 * 3600 + 53 * 60 + 40)).toBe("in 7h 53m");
    expect(formatTimeLeftIn(19 * 3600)).toBe("in 19h");
    expect(formatTimeLeftIn(2 * 86_400 + 3 * 3600)).toBe("in 2d 3h");
    expect(formatTimeLeftIn(2 * 86_400)).toBe("in 2d");
  });
});

describe("formatCountdown", () => {
  const NOW = 1_800_000_000;
  it("counts down to a schedule's next run", () => {
    expect(formatCountdown(NOW + 7 * 3600 + 53 * 60 + 40, NOW)).toBe("in 7h 53m");
    expect(formatCountdown(NOW, NOW)).toBe("due now");
    expect(formatCountdown(NOW - 60, NOW)).toBe("due now");
    expect(formatCountdown(0, NOW)).toBe("");
  });
});
