import type { UsageBucket, UsageReport } from "@/app/shared/lib/orchestratorApi";

// The continuous day/week axis of the usage report's time charts: Spend &
// Budgets grouped by day or week (UsagePanel.tsx) and the Models & Cost model
// mix (analytics/ModelMixChart.tsx). A module of its own so both import it
// without importing each other's components.

const DAY_MS = 86_400_000;

// utcDayStart / utcWeekStart floor an instant to its UTC day, or to Monday
// 00:00 UTC (the server's date_trunc('week'), an ISO week), so the axis keys
// match the bucket keys the server returns.
function utcDayStart(ms: number): number {
  return Math.floor(ms / DAY_MS) * DAY_MS;
}
function utcWeekStart(ms: number): number {
  const day = utcDayStart(ms);
  return day - ((new Date(day).getUTCDay() + 6) % 7) * DAY_MS;
}

export type UsageAxisSlot = { key: string; bucket?: UsageBucket };

// usageTimeAxis lays a day/week report out on a continuous axis: one slot per
// UTC day (or Monday-started week) from the one holding the window's `from`
// to the one holding the last instant before its exclusive `to`, with each
// bucket the server returned in its slot and the other slots empty. The
// server returns only buckets with usage, so drawing them side by side made
// six days spread over a month look like six days in a row (#2105 QA); here
// equal spacing means equal time. A bucket outside the window (none is
// expected) widens the axis; one whose key is not a slot start, or a window
// past the server's one-year clamp, keeps the buckets side by side, so no
// bucket ever drops out of the chart.
export function usageTimeAxis(report: UsageReport): UsageAxisSlot[] {
  const sideBySide = () => report.buckets.map((b) => ({ key: b.key, bucket: b }));
  const week = report.group_by === "week";
  const floor = week ? utcWeekStart : utcDayStart;
  const step = week ? 7 * DAY_MS : DAY_MS;
  const fromMs = Date.parse(report.from);
  const toMs = Date.parse(report.to);
  let start = Number.isFinite(fromMs) ? floor(fromMs) : Infinity;
  let end = Number.isFinite(toMs) && toMs > fromMs ? floor(toMs - 1) : -Infinity;
  const keyTimes: number[] = [];
  for (const b of report.buckets) {
    const t = Date.parse(`${b.key}T00:00:00Z`);
    if (!Number.isFinite(t) || floor(t) !== t) return sideBySide();
    keyTimes.push(t);
    start = Math.min(start, t);
    end = Math.max(end, t);
  }
  // 400 slots covers the server's 366-day clamp (367 calendar days).
  if (!Number.isFinite(start) || !Number.isFinite(end) || (end - start) / step >= 400) {
    return sideBySide();
  }
  const axis: UsageAxisSlot[] = [];
  for (let t = start; t <= end; t += step) axis.push({ key: new Date(t).toISOString().slice(0, 10) });
  for (const [i, b] of report.buckets.entries()) {
    const slot = axis[(keyTimes[i] - start) / step];
    if (slot.bucket) return sideBySide(); // a repeated key; the server merges them
    slot.bucket = b;
  }
  return axis;
}
