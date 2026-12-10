import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { checkTaskRecurrence, type PatrolScheduleProblem } from "./patrolScheduleRules";
import { isValidTimeZone } from "./timezones";
import { validateCronExpression } from "./validation";

// The task recurrence contract, browser side (docs/TESTING-STRATEGY.md,
// "Contracts"). testdata/contracts/task-recurrence-rules.json is what the task
// server REALLY answers for each recurrence and zone, recorded by
// internal/sched/handlers TestTaskRecurrenceRulesContract. The Operations
// Center's task form must accept exactly what the server accepts: it used to
// take a sixth (seconds) field, minute 61 and February 30, which the server
// then refused, and to refuse MON-FRI, @daily, @every 30m and a CRON_TZ=
// prefix, which the server takes (so a task the assistant scheduled for
// "0 9 * * MON-FRI" could not be edited in the form at all). A refusal must
// also name the rule the server recorded; `error` is the server's message,
// which errors.test.ts requires to translate whole. When the server's rules
// change, the recording changes, and this fails until checkTaskRecurrence
// keeps up.

// __dirname, not import.meta.url: under the jsdom environment the latter is
// rewritten to an http URL.
const CONTRACT = path.resolve(__dirname, "../../../../../testdata/contracts/task-recurrence-rules.json");

type Case = {
  name: string;
  recurrence: string;
  timezone: string;
  now: string;
  accepted: boolean;
  rule?: PatrolScheduleProblem["kind"];
  error?: string;
};
const contract = JSON.parse(readFileSync(CONTRACT, "utf8")) as { cases: Case[] };

describe("task recurrence rules agree with the server", () => {
  it("covers both verdicts, and the forms that disagreed", () => {
    expect(contract.cases.some((c) => c.accepted)).toBe(true);
    expect(contract.cases.some((c) => !c.accepted)).toBe(true);
    const verdict = (recurrence: string) => contract.cases.find((c) => c.recurrence === recurrence)?.accepted;
    expect(verdict("0 0 9 * * *")).toBe(false);
    expect(verdict("0 9 * * MON-FRI")).toBe(true);
    expect(verdict("@every 30m")).toBe(true);
    expect(verdict("CRON_TZ=Europe/Madrid 0 9 * * *")).toBe(true);
    expect(verdict("@every 50000h")).toBe(false);
  });

  it.each(contract.cases)("$name: $recurrence in “$timezone”", (c) => {
    const now = new Date(c.now);
    const problem = checkTaskRecurrence(c.recurrence, c.timezone, now);
    if (c.accepted) {
      expect(problem).toBeNull();
    } else {
      expect(c.rule).toBeTruthy();
      expect(problem?.kind).toBe(c.rule);
    }
    // The form's own field check gives the same verdict. It judges the
    // expression only: the task's zone comes from a picker of zones the
    // browser knows, so a case refused for that zone is not the field's.
    if (isValidTimeZone(c.timezone) || c.timezone.trim() === "") {
      const field = validateCronExpression(c.recurrence, c.timezone, now);
      expect(field.valid).toBe(c.accepted);
      expect(field.message === "").toBe(c.accepted);
    }
  });
});
