import { describe, expect, it } from "vitest";
import { cadenceZone, cronInZone, withCadenceZone } from "./cadenceZone";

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
    // An interval written another way than the presets and the builder
    // write it names the zone it did not need: the safe direction.
    ["0,30 * * * *", "Europe/Prague", "Europe/Prague"],
    ["0 0-23/2 * * *", "Europe/Prague", "Europe/Prague"],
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

// A task's cron fires in the task's zone unless it starts with an inline
// CRON_TZ=/TZ= prefix, which internal/cron evaluates instead.
describe("cronInZone", () => {
  it.each([
    ["0 10 * * *", "Europe/Prague", { cron: "0 10 * * *", timezone: "Europe/Prague" }],
    ["CRON_TZ=Asia/Tokyo 0 9 * * 1-5", "UTC", { cron: "0 9 * * 1-5", timezone: "Asia/Tokyo" }],
    ["TZ=America/Argentina/Buenos_Aires  @daily", "UTC", { cron: "@daily", timezone: "America/Argentina/Buenos_Aires" }],
    [" CRON_TZ=Asia/Tokyo 0 9 * * * ", undefined, { cron: "0 9 * * *", timezone: "Asia/Tokyo" }],
    // The parser reads "Local" as no prefix, and an empty zone as UTC.
    ["CRON_TZ=Local 0 9 * * *", "Europe/Prague", { cron: "0 9 * * *", timezone: "Europe/Prague" }],
    ["CRON_TZ= 0 9 * * *", "Europe/Prague", { cron: "0 9 * * *", timezone: "UTC" }],
    // No schedule after the prefix: the server refuses it; left as written.
    ["CRON_TZ=Asia/Tokyo", "UTC", { cron: "CRON_TZ=Asia/Tokyo", timezone: "UTC" }],
    [undefined, undefined, { cron: "", timezone: "" }],
  ])("%j in %j", (cron, timezone, want) => {
    expect(cronInZone(cron, timezone)).toEqual(want);
  });
});
