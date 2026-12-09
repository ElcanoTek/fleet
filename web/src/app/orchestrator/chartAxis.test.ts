import { describe, expect, it } from "vitest";
import {
  TICK_LABEL_GAP,
  dateTicks,
  estimateLabelWidth,
  formatSlotDate,
  formatTickDate,
  gridLabelGutter,
  slotTime,
  type DateTick,
} from "./chartAxis";

// The x axis of the day/week column charts on /analytics (#2105 QA: it was
// labelled with only the window's first and last dates, so a column's day
// could not be read). dateTicks fits as many date labels as the chart's real
// width holds; e2e/mocked/date-chart-ticks.spec.ts checks the rendered text.

const DAY_MS = 86_400_000;

function days(first: string, n: number): string[] {
  const start = slotTime(first);
  return Array.from({ length: n }, (_, i) => new Date(start + i * DAY_MS).toISOString().slice(0, 10));
}

function weeks(firstMonday: string, n: number): string[] {
  const start = slotTime(firstMonday);
  return Array.from({ length: n }, (_, i) => new Date(start + i * 7 * DAY_MS).toISOString().slice(0, 10));
}

const GUTTER = 60;

function ticksAt(keys: string[], width: number, unit: "day" | "week" = "day", format?: (k: string) => string) {
  return dateTicks({ keys, unit, plotLeft: GUTTER, band: (width - GUTTER) / keys.length, width, format });
}

// expectReadable holds for any axis: each label names a slot by its own
// date, no two are the same slot or text, neighbours keep TICK_LABEL_GAP
// between their width budgets, and the outer two stay inside the chart.
function expectReadable(ticks: DateTick[], keys: string[], width: number, format = formatTickDate) {
  expect(ticks.length).toBeGreaterThan(0);
  for (const tick of ticks) expect(tick.label).toBe(format(keys[tick.index]));
  expect(new Set(ticks.map((t) => t.index)).size).toBe(ticks.length);
  expect(new Set(ticks.map((t) => t.label)).size).toBe(ticks.length);
  for (let k = 1; k < ticks.length; k++) {
    const prev = ticks[k - 1];
    const cur = ticks[k];
    expect(cur.index).toBeGreaterThan(prev.index);
    const gap = cur.x - estimateLabelWidth(cur.label) / 2 - (prev.x + estimateLabelWidth(prev.label) / 2);
    expect(gap, `${prev.label} → ${cur.label}`).toBeGreaterThanOrEqual(TICK_LABEL_GAP);
  }
  const first = ticks[0];
  const last = ticks[ticks.length - 1];
  expect(first.x - estimateLabelWidth(first.label) / 2).toBeGreaterThanOrEqual(0);
  expect(last.x + estimateLabelWidth(last.label) / 2).toBeLessThanOrEqual(width);
}

describe("dateTicks", () => {
  // The rig case: Last 30 days from a Sunday, phone to wide desktop.
  const month = days("2026-11-08", 31);

  it.each([280, 340, 600, 900, 1130, 1600, 2400])("labels a 31-day axis %ipx wide without overlap", (width) => {
    expectReadable(ticksAt(month, width), month, width);
  });

  it("gives a wider chart more labels, every day once there is room", () => {
    const counts = [280, 340, 600, 900, 1130, 1600, 2400].map((w) => ticksAt(month, w).length);
    for (let i = 1; i < counts.length; i++) expect(counts[i]).toBeGreaterThanOrEqual(counts[i - 1]);
    expect(counts[0]).toBeGreaterThanOrEqual(2);
    expect(counts[counts.length - 1]).toBe(31);
    expect(ticksAt(month, 2400).map((t) => t.index)).toEqual(month.map((_, i) => i));
  });

  it("labels every other day when two days fit, from the first", () => {
    const ticks = ticksAt(month, 1130);
    expect(ticks.map((t) => t.index)).toEqual(month.map((_, i) => i).filter((i) => i % 2 === 0));
    expect(ticks[0].label).toBe("Nov 8");
  });

  it("puts labels a week or more apart on Mondays", () => {
    const quarter = days("2026-09-10", 91);
    for (const width of [280, 340, 600, 900]) {
      const ticks = ticksAt(quarter, width);
      expectReadable(ticks, quarter, width);
      const step = ticks[1].index - ticks[0].index;
      expect(step % 7, `${width}px`).toBe(0);
      for (const t of ticks) expect(new Date(slotTime(quarter[t.index])).getUTCDay(), t.label).toBe(1);
    }
  });

  it("names a week by its Monday", () => {
    const keys = weeks("2026-09-07", 14);
    for (const width of [280, 600, 1130]) {
      const ticks = ticksAt(keys, width, "week");
      expectReadable(ticks, keys, width);
      for (const t of ticks) expect(t.label).toBe(formatTickDate(keys[t.index]));
    }
    expect(ticksAt(keys, 1130, "week").map((t) => t.label)).toContain("Sep 7");
  });

  it("fits fewer labels when the language's dates are longer", () => {
    // Portuguese dates ("30 de nov.") are wider than English ones.
    const long = (k: string) => `${formatTickDate(k)} de xxx.`;
    for (const width of [340, 900, 1600]) {
      const ticks = ticksAt(month, width, "day", long);
      expectReadable(ticks, month, width, long);
      expect(ticks.length).toBeLessThanOrEqual(ticksAt(month, width).length);
    }
    expect(ticksAt(month, 900, "day", long).length).toBeLessThan(ticksAt(month, 900).length);
  });

  it("moves the outer labels inside the chart instead of clipping them", () => {
    // One slot per 4px: a centered label would start left of 0 and end past
    // the right edge.
    const keys = days("2026-11-08", 70);
    const ticks = dateTicks({ keys, unit: "day", plotLeft: 0, band: 4, width: 280 });
    expectReadable(ticks, keys, 280);
  });

  it("keeps a single slot and an empty axis sensible", () => {
    expect(ticksAt(["2026-11-30"], 300).map((t) => t.label)).toEqual(["Nov 30"]);
    expect(dateTicks({ keys: [], unit: "day", plotLeft: 0, band: 10, width: 300 })).toEqual([]);
  });
});

describe("axis label width budgets", () => {
  // Rendered widths at 11px in Nebula Sans (the axis text) of the widest
  // labels each language draws, and of labels heavy in the widest glyphs:
  // the larger of Chromium's whole-pixel advances and the font's own. A
  // budget below one of these would let labels overlap or clip.
  const MEASURED: Record<string, number> = {
    "May 28": 40,
    "Mar 28": 39,
    "Jun 8": 30,
    "Jun 28": 37,
    "28 sept": 41,
    "28 may": 39.1,
    "28 de ago.": 56,
    "28 de mar.": 56.1,
    "28 de mai.": 55.3,
    "2M": 18,
    "WWW": 34.5,
    "100.0%": 38,
    "1,234.56 credits": 86,
    "1.234,56 créditos": 93,
    "200 mil": 40,
  };
  it.each(Object.entries(MEASURED))("budgets %s at least its rendered width", (label, px) => {
    expect(estimateLabelWidth(label)).toBeGreaterThanOrEqual(px);
    expect(gridLabelGutter([label])).toBeGreaterThan(px);
  });
});

describe("formatSlotDate", () => {
  // Intl puts thin spaces around a range's dash.
  const plainSpaces = (s: string) => s.replace(/[\u2009\u202f]/g, " ");
  it("names a day with its weekday and year", () => {
    expect(formatSlotDate("2026-11-30", "day")).toBe("Mon, Nov 30, 2026");
  });

  it("names a week as the range of its days", () => {
    expect(plainSpaces(formatSlotDate("2026-11-30", "week"))).toBe("Nov 30 – Dec 6, 2026");
  });

  it("clips a week to the days inside the report window", () => {
    const window = { from: "2026-11-11T13:00:00Z", to: "2026-12-09T13:00:00Z" };
    expect(plainSpaces(formatSlotDate("2026-11-09", "week", window))).toBe("Nov 11 – 15, 2026");
    expect(plainSpaces(formatSlotDate("2026-12-07", "week", window))).toBe("Dec 7 – 9, 2026");
    expect(plainSpaces(formatSlotDate("2026-11-16", "week", window))).toBe("Nov 16 – 22, 2026");
    // A one-day remainder is a single date.
    expect(formatSlotDate("2026-11-09", "week", { from: "2026-11-15T00:00:00Z", to: "2026-11-30T00:00:00Z" })).toBe(
      "Nov 15, 2026",
    );
  });
});
