import { describe, expect, it } from "vitest";
import { cadenceWithZone, cadenceZone, withCadenceZone } from "./cadenceZone";

// A cadence that names a clock time names the patrol's zone: 10:00 in Prague
// is 04:00 in New York. An interval reads the same everywhere and names none.
describe("cadenceZone", () => {
  it.each([
    // A clock time: the zone is part of what the time means.
    ["0 10 * * *", "Europe/Prague", "Europe/Prague"],
    ["0 9 * * 1-5", "America/New_York", "America/New_York"],
    ["30 7 * * 1,3,5", "America/Argentina/Buenos_Aires", "America/Argentina/Buenos_Aires"],
    ["0 9,13,17 * * 1-5", "Asia/Tokyo", "Asia/Tokyo"],
    ["0 8 1 * *", "UTC", "UTC"],
    // An interval with a restricted field is read in the patrol's zone too.
    ["*/15 9-17 * * *", "Europe/Prague", "Europe/Prague"],
    ["0 */2 * * 1-5", "Europe/Prague", "Europe/Prague"],
    ["15 * * * *", "Asia/Kolkata", "Asia/Kolkata"],
    // An interval: the same in every zone.
    ["*/15 * * * *", "Europe/Prague", ""],
    ["0 */2 * * *", "Europe/Prague", ""],
    ["0 * * * *", "Europe/Prague", ""],
    ["* * * * *", "Europe/Prague", ""],
    // The server's descriptors.
    ["@hourly", "Europe/Prague", ""],
    ["@every 2h", "Europe/Prague", ""],
    ["@daily", "Europe/Prague", "Europe/Prague"],
    ["@weekly", "Europe/Prague", "Europe/Prague"],
    // Nothing to name.
    ["0 10 * * *", "", ""],
    ["0 10 * * *", "  ", ""],
    ["0 10 * * *", undefined, ""],
    ["", "Europe/Prague", ""],
    [undefined, "Europe/Prague", ""],
  ])("cron %j in %j names %j", (cron, timezone, want) => {
    expect(cadenceZone(cron, timezone)).toBe(want);
  });
});

describe("withCadenceZone", () => {
  it("appends the zone to a clock time and leaves an interval alone", () => {
    expect(withCadenceZone("Daily at 10:00", "0 10 * * *", "Europe/Prague")).toBe("Daily at 10:00 · Europe/Prague");
    expect(withCadenceZone("Every 2h", "0 */2 * * *", "Europe/Prague")).toBe("Every 2h");
    expect(withCadenceZone("Daily at 10:00", "0 10 * * *", undefined)).toBe("Daily at 10:00");
  });
});

describe("cadenceWithZone (the Patrols page)", () => {
  it("names the zone of a clock time, not of an interval", () => {
    expect(cadenceWithZone("0 8 * * 1-5", "America/New_York")).toBe("Weekdays 08:00 · America/New_York");
    expect(cadenceWithZone("0 10 * * *", "Europe/Prague")).toBe("Daily 10:00 · Europe/Prague");
    expect(cadenceWithZone("0 */2 * * *", "Europe/Prague")).toBe("Every 2h");
  });
});
