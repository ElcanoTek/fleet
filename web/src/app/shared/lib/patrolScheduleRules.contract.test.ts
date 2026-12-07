import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import {
  checkPatrolSchedule,
  PATROL_CADENCE_WINDOW,
  PATROL_MIN_INTERVAL_MINUTES,
  type PatrolScheduleProblem,
} from "./patrolScheduleRules";

// The patrol schedule contract, browser side (docs/TESTING-STRATEGY.md,
// "Contracts"). testdata/contracts/patrol-schedule-rules.json is what the
// server's validateAndComputeNextCron REALLY answers for each schedule,
// recorded by internal/store TestPatrolScheduleRulesContract. The browser
// must accept exactly what the server accepts: a refusal the server would
// not make blocks a schedule that works, and an acceptance it would not make
// is the bug this guards (the Launchpad created the chat, then the server
// refused to arm the patrol). A refusal must also name the rule the server
// recorded (`rule`, which the Go side derives from its own wording; `error`
// is the server's message, for the reader). When the server's rules change,
// the recording changes, and this fails until patrolScheduleRules.ts keeps up.

// __dirname, not import.meta.url: under the jsdom environment the latter is
// rewritten to an http URL.
const CONTRACT = path.resolve(__dirname, "../../../../../testdata/contracts/patrol-schedule-rules.json");

type Case = {
  name: string;
  cron: string;
  timezone: string;
  now: string;
  accepted: boolean;
  rule?: PatrolScheduleProblem["kind"];
  error?: string;
};
const contract = JSON.parse(readFileSync(CONTRACT, "utf8")) as {
  min_interval_minutes: number;
  cadence_window: number;
  cases: Case[];
};

describe("patrol schedule rules agree with the server", () => {
  it("uses the server's floor and window", () => {
    expect(PATROL_MIN_INTERVAL_MINUTES).toBe(contract.min_interval_minutes);
    expect(PATROL_CADENCE_WINDOW).toBe(contract.cadence_window);
  });

  it("covers both verdicts", () => {
    expect(contract.cases.some((c) => c.accepted)).toBe(true);
    expect(contract.cases.some((c) => !c.accepted)).toBe(true);
  });

  it.each(contract.cases)("$name: $cron in “$timezone”", (c) => {
    const problem = checkPatrolSchedule(c.cron, c.timezone, new Date(c.now));
    if (c.accepted) {
      expect(problem).toBeNull();
    } else {
      expect(c.rule).toBeTruthy();
      expect(problem?.kind).toBe(c.rule);
    }
  });
});
