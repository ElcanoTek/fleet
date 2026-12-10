import { describe, expect, it } from "vitest";
import {
  validateCronExpression,
  describeEmailError,
  validatePrompt,
  validateModel,
  validateMaxCostUSD,
  validateMaxIterations,
  validateFile,
  validateScheduledTime,
  validateTaskForm,
} from "./validation";

// Ported from moc tests/validation.test.js, plus the target_node_name removal
// (the task form no longer carries or validates it).

// QA #2102 follow-up: the task form accepts what the task server accepts.
// testdata/contracts/task-recurrence-rules.json pins every verdict against
// the server (taskRecurrenceRules.contract.test.ts); these name the ones the
// old check got wrong.
describe("validateCronExpression", () => {
  it("accepts 5 fields, and the names, descriptors, @every and CRON_TZ= the server takes", () => {
    for (const cron of [
      "0 9 * * 1",
      "0 9 * * MON-FRI",
      "0 9 ? JAN *",
      "@daily",
      "@hourly",
      "@every 30m",
      "CRON_TZ=America/New_York 0 9 * * 1-5",
      // A task has no floor between runs (a patrol does).
      "* * * * *",
    ]) {
      expect(validateCronExpression(cron, "Europe/Madrid"), cron).toEqual({ valid: true, message: "" });
    }
  });
  it("accepts empty", () => {
    expect(validateCronExpression("").valid).toBe(true);
    expect(validateCronExpression(null).valid).toBe(true);
  });
  it("refuses what the server refuses: a seconds field, a value out of range, a date that never comes", () => {
    for (const cron of [
      "0 9 * *",
      "0 9 * * 1 *",
      "0 0 9 * * *",
      "0 9 * * * * *",
      "0 9 * * A",
      "61 * * * *",
      "0 9 30 2 *",
      "@reboot",
      "CRON_TZ=Mars/Olympus 0 9 * * *",
    ]) {
      expect(validateCronExpression(cron, "UTC").valid, cron).toBe(false);
    }
  });
  it("refuses an @every whose first run is more than five years away, as the server does", () => {
    const now = new Date("2026-12-07T09:30:00Z");
    expect(validateCronExpression("@every 40000h", "UTC", now).valid).toBe(true);
    expect(validateCronExpression("@every 50000h", "UTC", now)).toEqual({
      valid: false,
      message: "Scheduled time is too far in the future",
    });
  });
  it("names the CRON_TZ= prefix, not the zone picker, for a prefix's unknown zone", () => {
    const { message } = validateCronExpression("CRON_TZ=Mars/Olympus 0 9 * * *", "UTC");
    expect(message).toBe(
      "“Mars/Olympus”, the time zone the CRON_TZ= prefix names, isn't one the server recognizes. Use an IANA name such as America/New_York.",
    );
    expect(message).not.toMatch(/list/);
  });
  it("judges the expression, not the zone (the zone has a picker of its own)", () => {
    expect(validateCronExpression("0 9 * * *", "Mars/Olympus").valid).toBe(true);
    expect(validateCronExpression("0 9 30 2 *", "Mars/Olympus").valid).toBe(false);
  });
});

describe("validatePrompt", () => {
  it("validates and rejects", () => {
    expect(validatePrompt("Run update").valid).toBe(true);
    expect(validatePrompt("").valid).toBe(false);
    expect(validatePrompt("  ").valid).toBe(false);
    expect(validatePrompt("hi").valid).toBe(false);
    expect(validatePrompt("a".repeat(250000)).valid).toBe(true);
    expect(validatePrompt("a".repeat(250001)).valid).toBe(false);
    // The server limit is bytes: 125001 two-byte characters is over it.
    expect(validatePrompt("é".repeat(125001)).valid).toBe(false);
  });
});

describe("validateModel", () => {
  it("accepts empty and valid; rejects multiline/oversized", () => {
    expect(validateModel("").valid).toBe(true);
    expect(validateModel("deepseek/deepseek-v3.2").valid).toBe(true);
    expect(validateModel("foo\nbar").valid).toBe(false);
    expect(validateModel("a".repeat(201)).valid).toBe(false);
  });
});

describe("validateMaxIterations", () => {
  it("validates whole numbers in range", () => {
    expect(validateMaxIterations("250").valid).toBe(true);
    expect(validateMaxIterations("0").valid).toBe(false);
    expect(validateMaxIterations("abc").valid).toBe(false);
    expect(validateMaxIterations("").valid).toBe(true);
  });
});

describe("validateMaxCostUSD", () => {
  it("accepts a blank (inherit) or a positive dollar amount up to cents", () => {
    expect(validateMaxCostUSD("").valid).toBe(true);
    expect(validateMaxCostUSD(undefined).valid).toBe(true);
    expect(validateMaxCostUSD("12").valid).toBe(true);
    expect(validateMaxCostUSD("12.50").valid).toBe(true);
    expect(validateMaxCostUSD("0.01").valid).toBe(true);
  });
  it("rejects zero (it would read as unlimited), negatives, non-numbers and absurd values", () => {
    expect(validateMaxCostUSD("0").valid).toBe(false);
    expect(validateMaxCostUSD("-3").valid).toBe(false);
    expect(validateMaxCostUSD("ten").valid).toBe(false);
    expect(validateMaxCostUSD("1.234").valid).toBe(false);
    expect(validateMaxCostUSD("100001").valid).toBe(false);
  });
});

describe("validateFile", () => {
  it("validates / rejects per size + extension", () => {
    expect(validateFile({ name: "test.txt", size: 1024, type: "text/plain" }).valid).toBe(true);
    expect(validateFile(null).valid).toBe(true);
    expect(validateFile({ name: "test.txt", size: 2 * 1024 * 1024 * 1024 }).valid).toBe(false);
    expect(validateFile({ name: "test.txt", size: 2 * 1024 * 1024 }, { maxSize: 1024 * 1024 }).valid).toBe(false);
    expect(validateFile({ name: "test.exe" }, { allowedExtensions: ["txt", "md"] }).valid).toBe(false);
    expect(validateFile({ name: "test.txt" }, { allowedExtensions: ["txt", "md"] }).valid).toBe(true);
  });
});

describe("validateScheduledTime", () => {
  it("validates future / rejects past + far future / accepts empty", () => {
    const future = new Date();
    future.setDate(future.getDate() + 1);
    expect(validateScheduledTime(future.toISOString()).valid).toBe(true);
    expect(validateScheduledTime("").valid).toBe(true);
    const past = new Date();
    past.setDate(past.getDate() - 1);
    expect(validateScheduledTime(past.toISOString()).valid).toBe(false);
    expect(validateScheduledTime("not a date").valid).toBe(false);
    const far = new Date();
    far.setFullYear(far.getFullYear() + 6);
    expect(validateScheduledTime(far.toISOString()).valid).toBe(false);
  });
});

describe("validateTaskForm", () => {
  it("validates a minimal valid form", () => {
    const res = validateTaskForm({ prompt: "Do something" });
    expect(res.valid).toBe(true);
    expect(Object.keys(res.errors).length).toBe(0);
  });
  it("detects prompt error", () => {
    const res = validateTaskForm({ prompt: "" });
    expect(res.valid).toBe(false);
    expect(res.errors.prompt).toBeDefined();
  });
  it("validates fallback model", () => {
    const res = validateTaskForm({ prompt: "Run task", fallback_model: "foo\nbar" });
    expect(res.valid).toBe(false);
    expect(res.errors.fallback_model).toBeDefined();
  });
  it("does NOT carry target_node_name (replaced by MCP selection)", () => {
    // The form values type has no target_node_name; a stray key is ignored and
    // never produces an error key.
    const res = validateTaskForm({ prompt: "Run task" } as never);
    expect("target_node_name" in res.errors).toBe(false);
  });
});

describe("cron + email error copy (task-modal redesign)", () => {
  it("cron errors say what is wrong, in the patrol forms' words", () => {
    expect(validateCronExpression("0 9 * *").message).toBe(
      "A cron expression has 5 fields (minute, hour, day of month, month, day of week); this one has 4.",
    );
    expect(validateCronExpression("0 0 9 * * *").message).toContain("this one has 6");
    expect(validateCronExpression("61 * * * *").message).toBe("The minute field allows 0–59; 61 is out of range.");
    expect(validateCronExpression("0 9 30 2 *").message).toBe(
      "This schedule never runs: no date matches it (for example, February 30).",
    );
  });
  it("describeEmailError names the specific problem", () => {
    expect(describeEmailError("traders@elcanotek")).toBe(
      'Not a valid email: "traders@elcanotek" — missing domain.',
    );
    expect(describeEmailError("traders")).toBe('Not a valid email: "traders" — missing @.');
    expect(describeEmailError("@elcanotek.com")).toBe(
      'Not a valid email: "@elcanotek.com" — missing the part before @.',
    );
  });
});
