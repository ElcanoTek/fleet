import { formatCredits } from "@/app/shared/lib/credits";
import { formatFixed, formatNumber, getLanguage, t as tr } from "@/app/lib/i18n";
import type { UsageBucket, UsageGroupBy, UsageReport } from "@/app/shared/lib/orchestratorApi";
import { principalName } from "./principalName";
import { slotSummary, type SlotDetails, type SlotFigure } from "./TimeColumns";
import { bucketChatPromptTokens, bucketHasCacheData, cacheNotRecordedHint } from "./usageCache";

// usageBars — what Spend & Budgets' bars say when the report is grouped by
// user, API key, project or model (UsageBars.tsx draws them; #2105 QA).
//
// Each bar is the row's value for the measure, written at its tip with the
// row's share of the range's total ("12.40 credits · 38%"); on the cost and
// tokens measures it is split into its tasks and chat parts. A share of a
// rate means nothing, so the cache hit % measure has no share and no split.
// The longest MAX_BARS bars show, and the rest fold into "Other (n)".
//
// A bar's details (its tooltip and accessible name) say what the table under
// the chart does not: the change against the previous period of the same
// length (a second report the panel asks for, matched on the bucket key),
// the bar's rank and how much of the total the bars up to it make, and an
// efficiency figure that fits the grouping (cost per work unit for a user,
// key or project; cost per million tokens for a model). A figure with no
// basis (no price, no work units, no previous report) is left out or said
// to be missing, never shown as 0.

export type UsageMeasure = "cost" | "tokens" | "cache";

// Past this many entity buckets the tail folds into "Other" — more bars stop
// being readable and the table below still lists every bucket.
export const MAX_BARS = 11;

const compact = new Intl.NumberFormat(getLanguage(), { notation: "compact", maximumFractionDigits: 1 });

// bucketDisplayName renders the empty bucket key honestly per dimension: rows
// without a project/key/creator are real spend, not an error.
export function bucketDisplayName(b: UsageBucket, groupBy: UsageGroupBy): string {
  if (b.key === "") {
    switch (groupBy) {
      case "user":
        return tr("(unattributed)");
      case "key":
        return tr("(no API key)");
      case "project":
        return tr("(no project)");
      case "model":
        return tr("(deleted chats & default-model turns)");
      default:
        return tr("(none)");
    }
  }
  if (groupBy === "project" && b.label) return b.label;
  if (groupBy === "key") return principalName(b.key, "key", b.label, b);
  if (groupBy === "user") return principalName(b.key, "account", b.label, b);
  return b.key;
}

export function bucketCacheHitPct(b: UsageBucket): number {
  if (typeof b.cache_hit_rate_pct === "number") {
    return b.cache_hit_rate_pct;
  }
  const denom = bucketChatPromptTokens(b);
  return denom > 0 ? (b.cached_tokens / denom) * 100 : 0;
}

export function bucketTokens(b: UsageBucket): number {
  return b.prompt_tokens + b.completion_tokens;
}

export function measureOf(b: UsageBucket, measure: UsageMeasure): number {
  if (measure === "cost") return b.cost_usd;
  if (measure === "cache") return bucketCacheHitPct(b);
  return bucketTokens(b);
}

export function fmtMeasure(v: number, measure: UsageMeasure): string {
  if (measure === "cost") return formatCredits(v);
  if (measure === "cache") return `${formatFixed(v, 1)}%`;
  return compact.format(v);
}

// fmtAmount is a measure's value with its unit, for a sentence: "8.70
// credits", "1.2M tokens", "31.0%".
function fmtAmount(v: number, measure: UsageMeasure): string {
  if (measure !== "tokens") return fmtMeasure(v, measure);
  return v === 1 ? tr("1 token") : tr("{0} tokens", [compact.format(v)]);
}

export type BarSplit = { task: number; chat: number };

// bucketSplit is a bar's two parts, tasks then chat, in the measure's unit:
// the recorded task and chat cost, or the chat turns' prompt and completion
// tokens against the rest. A rate has no parts.
export function bucketSplit(b: UsageBucket, measure: UsageMeasure): BarSplit | null {
  if (measure === "cost") return { task: Math.max(0, b.task_cost_usd), chat: Math.max(0, b.chat_cost_usd) };
  if (measure === "tokens") {
    const total = bucketTokens(b);
    const chat = Math.min(total, bucketChatPromptTokens(b) + (b.chat_completion_tokens ?? 0));
    return { task: total - chat, chat };
  }
  return null;
}

// formatShare writes part as a whole percentage of whole: "<1%" for a sliver
// that is not nothing, ">99%" for one short of everything; null when the
// whole is nothing (no share has a basis).
export function formatShare(part: number, whole: number): string | null {
  if (!(whole > 0)) return null;
  const pct = (Math.max(0, part) / whole) * 100;
  if (pct <= 0) return `${formatNumber(0)}%`;
  if (pct < 1) return `<${formatNumber(1)}%`;
  if (pct > 99 && pct < 100) return `>${formatNumber(99)}%`;
  return `${formatNumber(Math.round(Math.min(pct, 100)))}%`;
}

// The figures of a set of buckets (a bar, or the ones Other folds): its
// value for the measure, whether it has one on the cache measure, its cost,
// tokens and work units, and its parts.
type Sums = {
  value: number;
  recorded: boolean;
  cost: number;
  tokens: number;
  units: number;
  split: BarSplit | null;
};

function sumsOf(buckets: readonly UsageBucket[], measure: UsageMeasure): Sums {
  const cost = buckets.reduce((s, b) => s + b.cost_usd, 0);
  const tokens = buckets.reduce((s, b) => s + bucketTokens(b), 0);
  const units = buckets.reduce((s, b) => s + b.task_iterations + b.chat_turns, 0);
  const recorded = buckets.some(bucketHasCacheData);
  let value: number;
  if (measure === "cache") {
    if (buckets.length === 1) value = bucketCacheHitPct(buckets[0]);
    else {
      const cached = buckets.reduce((s, b) => s + b.cached_tokens, 0);
      const prompt = buckets.reduce((s, b) => s + bucketChatPromptTokens(b), 0);
      value = prompt > 0 ? Math.min(100, (cached / prompt) * 100) : 0;
    }
  } else {
    value = measure === "cost" ? cost : tokens;
  }
  let split: BarSplit | null = null;
  if (measure !== "cache") {
    split = { task: 0, chat: 0 };
    for (const b of buckets) {
      const part = bucketSplit(b, measure);
      if (part) {
        split.task += part.task;
        split.chat += part.chat;
      }
    }
  }
  return { value, recorded, cost, tokens, units, split };
}

// The previous period's report, as the panel has it.
export type PreviousUsage = { state: "loading" } | { state: "failed" } | { state: "ready"; report: UsageReport };

// reportDays is how many days the report's window covers, as its range
// names them: "Last 30 days" asks from midnight UTC thirty days ago until
// now, so the window is 30 days and part of today.
export function reportDays(report: UsageReport): number {
  const ms = Date.parse(report.to) - Date.parse(report.from);
  return Number.isFinite(ms) ? Math.max(1, Math.floor(ms / 86_400_000)) : 1;
}

// changeFigure compares a bar with the same rows in the previous period of
// the same length: up or down by a percentage (by percentage points on the
// cache measure), "▲ from zero" on cost and tokens when they had nothing
// then (a rate with no usage behind it was not 0%, so the cache measure says
// there is no figure), and honest words when the previous report is not
// here, failed, or recorded nothing at all.
export function changeFigure(
  now: Sums,
  keys: readonly string[],
  previous: PreviousUsage,
  measure: UsageMeasure,
  days: number,
): SlotFigure | null {
  const label = tr("Change");
  // A rate with nothing to measure now has no change to show. A row with no
  // cost or tokens now has one only against something then (down 100%):
  // nothing now and nothing then is no basis for a figure.
  if (measure === "cache" && !now.recorded) return null;
  const nothingNow = measure !== "cache" && !(now.value > 0);
  if (previous.state === "loading") {
    return { label, value: "…", spoken: tr("Loading…"), sub: tr(days === 1 ? "Comparing with the previous day…" : "Comparing with the previous {0} days…", [days]) };
  }
  if (previous.state === "failed") {
    return { label, value: "—", spoken: tr("Not available"), sub: tr(days === 1 ? "The previous day could not be loaded" : "The previous {0} days could not be loaded", [days]) };
  }
  if (previous.report.buckets.length === 0) {
    if (nothingNow) return null;
    return { label, value: "—", spoken: tr("No data"), sub: tr(days === 1 ? "No usage was recorded in the previous day" : "No usage was recorded in the previous {0} days", [days]) };
  }
  const wanted = new Set(keys);
  const then = previous.report.buckets.filter((b) => wanted.has(b.key));
  if (then.length === 0) {
    if (nothingNow) return null;
    if (measure === "cache") {
      return { label, value: "—", spoken: tr("No data"), sub: tr(days === 1 ? "no usage in the previous day" : "no usage in the previous {0} days", [days]) };
    }
    return { label, value: `▲ ${tr("from zero")}`, spoken: tr("up from zero"), sub: tr(days === 1 ? "no usage in the previous day" : "no usage in the previous {0} days", [days]) };
  }
  const before = sumsOf(then, measure);
  if (measure === "cache") {
    if (!before.recorded) {
      return { label, value: "—", spoken: tr("Not recorded"), sub: tr(days === 1 ? "cache not recorded in the previous day" : "cache not recorded in the previous {0} days", [days]) };
    }
    const points = Math.round((now.value - before.value) * 10) / 10;
    const sub = tr(days === 1 ? "vs the previous day ({1})" : "vs the previous {0} days ({1})", [days, fmtAmount(before.value, measure)]);
    if (points === 0) return { label, value: tr("No change"), sub };
    const amount = formatFixed(Math.abs(points), 1);
    return points > 0
      ? { label, value: `▲ ${tr("{0} pts", [amount])}`, spoken: tr("up by {0} percentage points", [amount]), sub } // never-one: written with a decimal ("1.0"), which takes the plural.
      : { label, value: `▼ ${tr("{0} pts", [amount])}`, spoken: tr("down by {0} percentage points", [amount]), sub }; // never-one: written with a decimal ("1.0"), which takes the plural.
  }
  if (!(before.value > 0)) {
    if (nothingNow) return null;
    const sub = measure === "cost" ? tr(days === 1 ? "no cost in the previous day" : "no cost in the previous {0} days", [days]) : tr(days === 1 ? "no tokens in the previous day" : "no tokens in the previous {0} days", [days]);
    return { label, value: `▲ ${tr("from zero")}`, spoken: tr("up from zero"), sub };
  }
  const sub = tr(days === 1 ? "vs the previous day ({1})" : "vs the previous {0} days ({1})", [days, fmtAmount(before.value, measure)]);
  const pct = ((now.value - before.value) / before.value) * 100;
  if (pct === 0) return { label, value: tr("No change"), sub };
  const abs = Math.abs(pct);
  const amount = abs < 1 ? `<${formatNumber(1)}%` : `${formatNumber(Math.round(abs))}%`;
  return pct > 0
    ? { label, value: `▲ ${amount}`, spoken: tr("up by {0}", [amount]), sub }
    : { label, value: `▼ ${amount}`, spoken: tr("down by {0}", [amount]), sub };
}

// efficiencyFigure is what a bar's spend bought: cost per work unit (a task
// iteration or a chat turn) for a user, key or project, and the effective
// cost per million tokens for a model. Without priced spend, or without
// units or tokens to divide by, there is no figure.
function efficiencyOf(s: Sums, groupBy: UsageGroupBy): number | null {
  if (!(s.cost > 0)) return null;
  if (groupBy === "model") return s.tokens > 0 ? (s.cost / s.tokens) * 1e6 : null;
  return s.units > 0 ? s.cost / s.units : null;
}

// hasEfficiency says whether a row has an efficiency figure of its own.
export function hasEfficiency(b: UsageBucket, groupBy: UsageGroupBy): boolean {
  return efficiencyOf(sumsOf([b], "cost"), groupBy) !== null;
}

// efficiencyFigure gives a bar's figure beside the same figure across the
// rows that have one (`priced`), so usage with no price (no cost, or no
// units or tokens to divide by) neither has a figure nor pulls the
// comparison down.
export function efficiencyFigure(now: Sums, priced: Sums, groupBy: UsageGroupBy): SlotFigure | null {
  const value = efficiencyOf(now, groupBy);
  if (value === null) return null;
  const across = efficiencyOf(priced, groupBy);
  const each = across === null ? null : formatCredits(across);
  if (groupBy === "model") {
    return {
      label: tr("Cost per 1M tokens"),
      value: formatCredits(value),
      sub: each === null ? undefined : tr("across models with a cost: {0}", [each]),
    };
  }
  let sub: string | undefined;
  if (each !== null) {
    sub =
      groupBy === "user"
        ? tr("across users with a cost: {0}", [each])
        : groupBy === "key"
          ? tr("across API keys with a cost: {0}", [each])
          : tr("across projects with a cost: {0}", [each]);
  }
  return { label: tr("Cost per work unit"), value: formatCredits(value), sub };
}

// splitFigure gives a bar's parts as shares of it, for the tooltip and the
// accessible name (the colours are the legend's).
function splitFigure(split: BarSplit | null): SlotFigure | null {
  if (!split) return null;
  const whole = split.task + split.chat;
  const task = formatShare(split.task, whole);
  const chat = formatShare(split.chat, whole);
  if (task === null || chat === null) return null;
  return { label: tr("Tasks and chat"), value: tr("Tasks {0} · chat {1}", [task, chat]) };
}

export type UsageBarRow = {
  // Stable across renders: the bucket's key, or "other".
  id: string;
  name: string;
  value: number;
  // Tasks then chat (cost and tokens); null on the cache measure.
  split: BarSplit | null;
  // The row's share of the measure's total ("38%"); null on the cache
  // measure and when the total is nothing.
  share: string | null;
  // No cache figures to show on the cache measure.
  notRecorded: boolean;
  // The buckets Other folds (0 for a bucket's own bar).
  folded: number;
  details: SlotDetails;
  // The accessible name: the row, its value and share, then its details.
  label: string;
};

// usageBarRows lays an entity report out as bars, longest first, the tail
// past MAX_BARS folded into Other, each with its details.
export function usageBarRows(report: UsageReport, measure: UsageMeasure, previous: PreviousUsage): UsageBarRow[] {
  const days = reportDays(report);
  // On the cache measure a row with no cache data is not a 0.0% bar: it sorts
  // after every measured row and shows CacheNotRecorded.
  const notRecorded = (b: UsageBucket) => measure === "cache" && !bucketHasCacheData(b);
  const sortValue = (b: UsageBucket) => (notRecorded(b) ? -1 : measureOf(b, measure));
  const sorted = [...report.buckets].sort((a, b) => sortValue(b) - sortValue(a));
  // The rows a rank counts: every row, or on the cache measure those with
  // cache figures (they come first).
  // A row with nothing on cost or tokens ties every other such row: it has
  // no rank, and neither has any row when the whole total is nothing.
  const ranked = sorted.filter((b) => (measure === "cache" ? !notRecorded(b) : measureOf(b, measure) > 0));
  const all = sumsOf(report.buckets, measure);
  const total = measure === "cache" ? 0 : all.value;
  const priced = sumsOf(
    report.buckets.filter((b) => hasEfficiency(b, report.group_by)),
    measure,
  );
  const shown = sorted.slice(0, MAX_BARS);
  const tail = sorted.slice(MAX_BARS);

  // A bar's details, in order: what Other holds, the bar's parts (or why a
  // rate is missing), its change, its rank, its efficiency.
  const row = (
    id: string,
    name: string,
    buckets: UsageBucket[],
    { folds = null, rank = null }: { folds?: SlotFigure | null; rank?: SlotFigure | null },
  ): UsageBarRow => {
    const now = sumsOf(buckets, measure);
    const isNotRecorded = measure === "cache" && !now.recorded;
    const share = measure === "cache" ? null : formatShare(now.value, total);
    const figures = [
      folds,
      splitFigure(now.split),
      isNotRecorded
        ? { label: tr("Cache hit %"), value: "—", spoken: tr("Not recorded"), sub: buckets.map(cacheNotRecordedHint).find((h) => h !== undefined) }
        : null,
      changeFigure(now, buckets.map((b) => b.key), previous, measure, days),
      rank,
      // Over the rows that have a figure of their own, as `priced` is, so
      // Other's figure is not pulled down by usage with no price in it.
      efficiencyFigure(
        sumsOf(
          buckets.filter((b) => hasEfficiency(b, report.group_by)),
          measure,
        ),
        priced,
        report.group_by,
      ),
    ].filter((f): f is SlotFigure => f !== null);
    const valueText = isNotRecorded
      ? tr("cache not recorded")
      : share === null
        ? fmtMeasure(now.value, measure)
        : tr("{0}, {1} of the total", [fmtMeasure(now.value, measure), share]);
    const head = `${name}, ${valueText}`;
    return {
      id,
      name,
      value: now.value,
      split: now.split,
      share,
      notRecorded: isNotRecorded,
      folded: id === "other" ? buckets.length : 0,
      details: { title: name, figures },
      label: figures.length > 0 ? slotSummary({ title: head, figures }) : head,
    };
  };

  const rows = shown.map((b, i) => {
    let rank: SlotFigure | null = null;
    // The ranked rows come first (the sort puts them there).
    if (i < ranked.length) {
      const place = i + 1;
      const of = ranked.length;
      let sub: string | undefined;
      if (measure === "cache") sub = tr("among the groups with cache figures");
      else if (place > 1) {
        const top = formatShare(ranked.slice(0, place).reduce((s, x) => s + measureOf(x, measure), 0), total);
        if (top !== null) {
          sub =
            measure === "tokens"
              ? tr("the top {0} are {1} of all tokens", [formatNumber(place), top]) // never-one: {1} is a share ("40%"), not a count.
              : tr("the top {0} are {1} of the total cost", [formatNumber(place), top]);
        }
      }
      rank = { label: tr("Rank"), value: tr("#{0} of {1}", [formatNumber(place), formatNumber(of)]), sub };
    }
    return row(`b:${b.key}`, bucketDisplayName(b, report.group_by), [b], { rank });
  });
  if (tail.length > 0) {
    // Other's rows are ranked MAX_BARS + 1 on, those that have a rank.
    const tailRanked = Math.max(0, ranked.length - MAX_BARS);
    const first = formatNumber(MAX_BARS + 1);
    const of = formatNumber(ranked.length);
    const folds: SlotFigure = {
      label: tr("Groups"),
      value: formatNumber(tail.length),
      sub:
        tailRanked > 1
          ? tr("#{0} to #{1} of {2}", [first, formatNumber(MAX_BARS + tailRanked), of])
          : tailRanked === 1
            ? tr("#{0} of {1}", [first, of])
            : undefined,
    };
    rows.push(row("other", tr("Other ({0})", [tail.length]), tail, { folds }));
  }
  return rows;
}
