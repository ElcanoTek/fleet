import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import {
  checkPatrolSchedule,
  PATROL_CADENCE_WINDOW,
  PATROL_MIN_INTERVAL_MINUTES,
  patrolAsStored,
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
// is the server's message, which errors.test.ts requires to translate whole).
// An accepted schedule must also be stored as patrolAsStored says
// (`stored_cron`, `stored_timezone`): the Launchpad finds the patrol it armed
// by that. When the server's rules change, the recording changes, and this
// fails until patrolScheduleRules.ts keeps up.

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
  stored_cron?: string;
  stored_timezone?: string;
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
      // What the server stores, which is what it lists from then on (a
      // Launchpad rollback finds its own patrol by it).
      const stored = patrolAsStored({ title: "t", prompt: "p", cron: c.cron, timezone: c.timezone });
      expect({ cron: stored.cron, timezone: stored.timezone }).toEqual({ cron: c.stored_cron, timezone: c.stored_timezone });
    } else {
      expect(c.rule).toBeTruthy();
      expect(problem?.kind).toBe(c.rule);
    }
  });
});
