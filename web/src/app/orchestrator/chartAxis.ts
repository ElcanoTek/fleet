import { getLanguage, sentenceStart } from "@/app/lib/i18n";

// Shared geometry for the column charts on /analytics (Spend & Budgets and
// Team Adoption).
//
// The day/week charts (TimeColumns) draw at one viewBox unit per CSS pixel:
// they measure their own width, so axis text is AXIS_FONT_PX on screen at
// every width, and a wider chart gets more date labels instead of bigger
// ones.

// The size of .usage-axis-text in globals.css. Keep the two in step: the
// width budgets below are fractions of it.
export const AXIS_FONT_PX = 11;

// glyphEm is the width budget of one character of .usage-axis-text (Nebula
// Sans 400), in em. Nebula's advances: digits 0.60-0.63em ("1" 0.41),
// lower-case letters at most 0.64em, "W" 1.04, "M" 0.95, "m" 0.94, "%" 0.92,
// "w" 0.82, other capitals at most 0.81 ("O", "Q"), "f", "r", "t" and "-"
// at most 0.43, and "i", "l", "I", ".", "," and a space at most 0.31. A
// browser that rounds each advance to a whole pixel at 11px draws some
// glyphs up to half a pixel wider, so each class is rounded up past both;
// chartAxis.test.ts pins the widest labels each language draws, and
// e2e/mocked/usage-chart-axis.spec.ts and e2e/mocked/date-chart-ticks.spec.ts
// check the rendered text in en, es and pt.
function glyphEm(c: string): number {
  if ("mwMW%".includes(c)) return 1.05;
  if (" .,:;'’ijlI".includes(c)) return 0.34;
  if ("frt-1/()".includes(c)) return 0.46;
  if (c >= "A" && c <= "Z") return 0.82;
  return 0.65;
}
const LABEL_SLACK = 2;

// The space between a gridline value and the first column.
export const GRID_LABEL_GAP = 6;

// estimateLabelWidth is the width budget, in px, of one axis label.
export function estimateLabelWidth(label: string): number {
  let em = 0;
  for (const c of label) em += glyphEm(c);
  return em * AXIS_FONT_PX + LABEL_SLACK;
}

// gridLabelGutter returns the width of the left gutter that holds a column
// chart's gridline values, sized for the longest label. Columns start after
// it, so no value is drawn on top of a column (at the right edge the labels
// sat on the newest columns, #2105).
export function gridLabelGutter(labels: string[]): number {
  const widest = Math.max(0, ...labels.map(estimateLabelWidth));
  return Math.ceil(widest) + GRID_LABEL_GAP;
}

export type TimeUnit = "day" | "week";

const DAY_MS = 86_400_000;

// slotTime parses a slot key ("2026-11-30": a UTC day, or the Monday that
// starts a week) to its instant, or NaN.
export function slotTime(key: string): number {
  return Date.parse(`${key}T00:00:00Z`);
}

const lang = getLanguage();
const tickFormat = new Intl.DateTimeFormat(lang, { month: "short", day: "numeric", timeZone: "UTC" });
const dayFormat = new Intl.DateTimeFormat(lang, {
  weekday: "short",
  day: "numeric",
  month: "short",
  year: "numeric",
  timeZone: "UTC",
});
const rangeFormat = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", year: "numeric", timeZone: "UTC" });

// formatTickDate is a date label under the x axis: the slot's day, or a
// week's Monday, short and in the interface language ("Nov 30", "30 nov",
// "30 de nov.").
export function formatTickDate(key: string): string {
  const t = slotTime(key);
  return Number.isFinite(t) ? tickFormat.format(t) : key;
}

// formatSlotDate names a slot in full for its details: the day with its
// weekday and year ("Mon, Nov 30, 2026"; "Lun, 30 nov 2026": it heads the
// tooltip, so its weekday takes a capital), or a week as the range of its
// days. A week is clipped to the report window [from, to) when it straddles
// an edge, because its figures count only the days inside the window.
export function formatSlotDate(key: string, unit: TimeUnit, window?: { from: string; to: string }): string {
  const t = slotTime(key);
  if (!Number.isFinite(t)) return key;
  if (unit === "day") return sentenceStart(dayFormat.format(t));
  let start = t;
  let end = t + 6 * DAY_MS;
  const from = window ? Date.parse(window.from) : Number.NaN;
  const to = window ? Date.parse(window.to) : Number.NaN;
  if (Number.isFinite(from) && Number.isFinite(to) && to > from) {
    const firstDay = Math.floor(from / DAY_MS) * DAY_MS;
    const lastDay = Math.floor((to - 1) / DAY_MS) * DAY_MS;
    // A week outside the window (the axis widens for one) keeps its days.
    if (Math.max(start, firstDay) <= Math.min(end, lastDay)) {
      start = Math.max(start, firstDay);
      end = Math.min(end, lastDay);
    }
  }
  return start === end ? rangeFormat.format(start) : rangeFormat.formatRange(start, end);
}

export type DateTick = {
  // The slot the label names; its tick mark is drawn at the slot's center.
  index: number;
  label: string;
  // The label's center: the slot's center, moved inward only as far as it
  // takes to keep the label inside the chart.
  x: number;
};

// The spacings tried, in slots, densest first. Days go 1, 2, then whole
// weeks on Mondays (7, 14, 21, … 364); weeks go 1, 2, 3, 4, 6 and 8, then a
// quarter, half a year and a year.
const DAY_STEPS = [1, 2, 7, 14, 21, 28, 42, 56, 91, 182, 364];
const WEEK_STEPS = [1, 2, 3, 4, 6, 8, 13, 26, 52];

// The least space, in px, between the width budgets of two neighbouring
// date labels (the drawn labels, narrower than their budgets, sit further
// apart).
export const TICK_LABEL_GAP = 8;

// dateTicks picks the x-axis date labels of a day/week column chart: the
// densest spacing whose labels, each centered under its slot, fit side by
// side with TICK_LABEL_GAP between them and inside [0, width]. The count
// therefore follows the chart's real width and the labels' length in the
// interface language. A label always names a whole slot (a day, or a week
// by its Monday); daily labels a week or more apart fall on Mondays.
export function dateTicks({
  keys,
  unit,
  plotLeft,
  band,
  width,
  format = formatTickDate,
  measure = estimateLabelWidth,
}: {
  keys: readonly string[];
  unit: TimeUnit;
  plotLeft: number;
  band: number;
  width: number;
  format?: (key: string) => string;
  measure?: (label: string) => number;
}): DateTick[] {
  if (keys.length === 0 || !(band > 0) || !(width > 0)) return [];
  const labels = new Map<number, { label: string; width: number }>();
  const labelAt = (i: number) => {
    let l = labels.get(i);
    if (!l) {
      const label = format(keys[i]);
      l = { label, width: measure(label) };
      labels.set(i, l);
    }
    return l;
  };
  const place = (indices: number[]): DateTick[] =>
    indices.map((index) => {
      const { label, width: w } = labelAt(index);
      const center = plotLeft + (index + 0.5) * band;
      return { index, label, x: Math.min(Math.max(center, w / 2), width - w / 2) };
    });
  const fits = (ticks: DateTick[]) =>
    ticks.every((tick, k) => {
      if (k === 0) return true;
      const prev = ticks[k - 1];
      return tick.x - labelAt(tick.index).width / 2 - (prev.x + labelAt(prev.index).width / 2) >= TICK_LABEL_GAP;
    });
  for (const step of unit === "week" ? WEEK_STEPS : DAY_STEPS) {
    const ticks = place(tickIndices(keys, unit, step));
    if (ticks.length > 0 && fits(ticks)) return ticks;
  }
  return place([0]);
}

// tickIndices lists the slots one spacing labels: every step-th slot from
// the first, except that daily spacings of a week or more start on the first
// Monday, so they read as weeks.
function tickIndices(keys: readonly string[], unit: TimeUnit, step: number): number[] {
  let start = 0;
  if (unit === "day" && step % 7 === 0) {
    const monday = keys.findIndex((k) => new Date(slotTime(k)).getUTCDay() === 1);
    if (monday >= 0) start = monday;
  }
  const out: number[] = [];
  for (let i = start; i < keys.length; i += step) out.push(i);
  return out;
}
