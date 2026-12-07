import { describe, expect, it } from "vitest";
import { CADENCE_PRESETS as LAUNCHPAD_PRESETS } from "@/app/launchpad/launchpadModel";
import { CADENCE_PRESETS as PERSONA_PRESETS } from "@/app/settings/personas/personaTemplates";
import {
  buildPatrolCron,
  HOUR_INTERVAL_OPTIONS,
  MINUTE_INTERVAL_OPTIONS,
  parsePatrolCron,
} from "./patrolSchedule";
import {
  checkPatrolSchedule,
  patrolScheduleError,
  patrolScheduleProblemTarget,
} from "./patrolScheduleRules";

// The server's verdicts live in patrolScheduleRules.contract.test.ts. These
// are the sentences a person reads, and what the recording cannot hold.

const NOW = new Date("2026-12-07T09:30:00Z");

describe("patrolScheduleError", () => {
  it("names the field, its range and the value for an out-of-range number", () => {
    expect(patrolScheduleError("61 * * * *", "UTC", NOW)).toBe("The minute field allows 0–59; 61 is out of range.");
    expect(patrolScheduleError("0 9 * * 7", "UTC", NOW)).toBe("The day-of-week field allows 0–6; 7 is out of range.");
  });

  it("names the floor for a schedule that runs too often", () => {
    expect(patrolScheduleError("*/2 * * * *", "UTC", NOW)).toBe(
      "A patrol can run at most once every 5 minutes, and this schedule runs more often.",
    );
  });

  it("names a zone the server does not know, and points at the zone control", () => {
    const problem = checkPatrolSchedule("0 9 * * *", "Mars/Olympus", NOW);
    expect(problem && patrolScheduleProblemTarget(problem)).toBe("timezone");
    expect(patrolScheduleError("0 9 * * *", "Mars/Olympus", NOW)).toContain("“Mars/Olympus”");
  });

  it("says what else is wrong in words", () => {
    expect(patrolScheduleError("0 9 * *", "UTC", NOW)).toContain("this one has 4");
    expect(patrolScheduleError("5-1 * * * *", "UTC", NOW)).toBe(
      "The minute field has a value the scheduler can't read: “5-1”.",
    );
    expect(patrolScheduleError("0 9 30 2 *", "UTC", NOW)).toContain("never runs");
    expect(patrolScheduleError("@reboot", "UTC", NOW)).toContain("“@reboot”");
    expect(patrolScheduleError("  ", "UTC", NOW)).toBe("Enter a cron expression.");
    expect(patrolScheduleError("0 9 * * *", "UTC", NOW)).toBe("");
  });

  it("reads a name Object.prototype has as the unknown word it is", () => {
    expect(patrolScheduleError("0 9 * constructor *", "UTC", NOW)).toBe(
      "The month field has a value the scheduler can't read: “constructor”.",
    );
    expect(patrolScheduleError("0 9 * * __proto__", "UTC", NOW)).toBe(
      "The day-of-week field has a value the scheduler can't read: “__proto__”.",
    );
    expect(checkPatrolSchedule("@every 5constructor", "UTC", NOW)?.kind).toBe("descriptor");
    expect(checkPatrolSchedule("@every 5toString", "UTC", NOW)?.kind).toBe("descriptor");
  });

  // Go reads a zone file by its exact name; the recording cannot include a
  // misspelled case, which a case-insensitive file system would find.
  it("refuses a zone spelled in the wrong case or given as an offset", () => {
    expect(checkPatrolSchedule("0 9 * * *", "america/new_york", NOW)?.kind).toBe("timezone");
    expect(checkPatrolSchedule("0 9 * * *", "utc", NOW)?.kind).toBe("timezone");
    expect(checkPatrolSchedule("0 9 * * *", "-03:00", NOW)?.kind).toBe("timezone");
    expect(checkPatrolSchedule("0 9 * * *", "America/New_York", NOW)).toBeNull();
  });
});

describe("every schedule the app offers", () => {
  const zones = ["UTC", "America/New_York", "Australia/Lord_Howe", "Pacific/Chatham"];
  const crons = [
    ...LAUNCHPAD_PRESETS.map((p) => p.cron),
    ...PERSONA_PRESETS.map((p) => p.cron),
    ...MINUTE_INTERVAL_OPTIONS.map((m) => buildPatrolCron({ ...parsePatrolCron(""), frequency: "minutes", intervalMinutes: m })),
    ...HOUR_INTERVAL_OPTIONS.map((h) => buildPatrolCron({ ...parsePatrolCron(""), frequency: "hours", intervalHours: h })),
    // The composer's Repeat presets (PatrolsDialog REPEAT_PRESETS).
    "0 * * * *",
    "0 */2 * * *",
    "0 */4 * * *",
    "0 */6 * * *",
    "0 9 * * 1-5",
    "0 9 * * *",
  ];
  it.each(zones)("passes the server's rules in %s", (zone) => {
    for (const cron of crons) expect([cron, checkPatrolSchedule(cron, zone, NOW)]).toEqual([cron, null]);
  });
});
