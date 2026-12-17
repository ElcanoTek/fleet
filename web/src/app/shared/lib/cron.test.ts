import { afterEach, describe, expect, it, vi } from "vitest";
import { describeCronExpression, describeCronExpressionShort } from "./cron";

// Exercises the cron → English describer ported from moc's utils.js. Covers the
// common preset shapes the task form's recurrence presets emit plus edge cases.

describe("describeCronExpression", () => {
  it("returns empty for invalid / unparseable input", () => {
    expect(describeCronExpression("")).toBe("");
    expect(describeCronExpression(null)).toBe("");
    expect(describeCronExpression("0 9 * *")).toBe(""); // too few fields
    expect(describeCronExpression("0 9 * * * * *")).toBe(""); // too many fields
  });

  // A schedule the scheduler refuses must not read as one that runs.
  it("does not describe a field outside the scheduler's range", () => {
    expect(describeCronExpression("61 * * * *")).toBe("");
    expect(describeCronExpression("0 24 * * *")).toBe("");
    expect(describeCronExpression("0 9 32 * *")).toBe("");
    expect(describeCronExpression("0 9 * 13 *")).toBe("");
    expect(describeCronExpression("0 9 * * 7")).toBe("");
    expect(describeCronExpression("*/0 * * * *")).toBe("");
    expect(describeCronExpression("5-1 * * * *")).toBe("");
    expect(describeCronExpressionShort("0 9 * * 7")).toBe("");
    expect(describeCronExpressionShort("0 9 * * 9")).toBe("");
    // In range, names included, it still describes.
    expect(describeCronExpression("59 23 31 12 6")).not.toBe("");
    expect(describeCronExpression("0 9 * * MON-FRI")).not.toBe("");
    expect(describeCronExpression("0 9 1 JAN *")).not.toBe("");
  });

  it("describes a fixed daily time", () => {
    expect(describeCronExpression("0 9 * * *")).toBe("At 09:00");
  });

  it("describes weekday ranges (the 'Weekdays 9am' preset)", () => {
    expect(describeCronExpression("0 9 * * 1-5")).toBe("At 09:00, Monday through Friday");
  });

  it("describes a single weekday (the 'Weekly Mon' preset)", () => {
    expect(describeCronExpression("0 9 * * 1")).toBe("At 09:00, only on Monday");
  });

  it("describes a comma list of weekdays (the 'Mon & Thu 1pm' preset)", () => {
    expect(describeCronExpression("0 13 * * 1,4")).toBe("At 13:00, only on Monday and Thursday");
  });

  it("describes every-N-minutes", () => {
    expect(describeCronExpression("*/15 * * * *")).toBe("Every 15 minutes");
  });

  it("describes day-of-month", () => {
    expect(describeCronExpression("0 9 1 * *")).toBe("At 09:00, on the 1st of the month");
  });

  it("describes a month restriction", () => {
    expect(describeCronExpression("0 9 1 1 *")).toBe("At 09:00, on the 1st of the month, in January");
  });

  it("treats dom AND dow as an OR when both restricted", () => {
    expect(describeCronExpression("0 9 1 * 1")).toBe(
      "At 09:00, on the 1st of the month or only on Monday",
    );
  });
});

describe("describeCronExpressionShort", () => {
  it("compacts a weekday list", () => {
    expect(describeCronExpressionShort("0 9 * * 6,0")).toBe("9:00 AM · Sat, Sun");
  });
  it("compacts a weekday range with an en dash", () => {
    expect(describeCronExpressionShort("30 8 * * 1-5")).toBe("8:30 AM · Mon–Fri");
  });
  it("compacts every-day and single-day schedules", () => {
    expect(describeCronExpressionShort("0 9 * * *")).toBe("9:00 AM · Daily");
    expect(describeCronExpressionShort("15 14 * * 3")).toBe("2:15 PM · Wed");
  });
  it("returns empty for shapes it does not cover (caller falls back)", () => {
    expect(describeCronExpressionShort("*/5 * * * *")).toBe("");
    expect(describeCronExpressionShort("0 9 1 * *")).toBe("");
    expect(describeCronExpressionShort("0 9 * 6 *")).toBe("");
    expect(describeCronExpressionShort("not cron")).toBe("");
  });
});

// QA #2102: a list was glued with commas and a translated ", and ", which put
// English's comma before the last item into Spanish and Portuguese ("lunes,
// miércoles, y viernes"). Each language writes its own list now.
describe("a list in a description, in each interface language", () => {
  afterEach(() => {
    window.history.replaceState(null, "", "/");
    vi.resetModules();
  });

  const cases = {
    en: [
      "At 09:00, only on Monday, Wednesday, and Friday",
      "At 13:00, only on Monday and Thursday",
      "At 09:00, at 13:00, and at 17:00",
      "At 09:00, on the 1st of the month, in January, April, and July",
    ],
    es: [
      "A las 09:00, solo: lunes, miércoles y viernes",
      "A las 13:00, solo: lunes y jueves",
      "A las 09:00, a las 13:00 y a las 17:00",
      "A las 09:00, el 1 de cada mes, en enero, abril y julio",
    ],
    pt: [
      "Às 09:00, apenas: segunda-feira, quarta-feira e sexta-feira",
      "Às 13:00, apenas: segunda-feira e quinta-feira",
      "Às 09:00, às 13:00 e às 17:00",
      "Às 09:00, no dia 1 de cada mês, em janeiro, abril e julho",
    ],
  };
  it.each(Object.entries(cases))("%s", async (language, expected) => {
    window.history.replaceState(null, "", `/?lang=${language}`);
    vi.resetModules();
    const { describeCronExpression: describeCron } = await import("./cron");
    expect(["0 9 * * 1,3,5", "0 13 * * 1,4", "0 9,13,17 * * *", "0 9 1 1,4,7 *"].map(describeCron)).toEqual(expected);
  });
});
