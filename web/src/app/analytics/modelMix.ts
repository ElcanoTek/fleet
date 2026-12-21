import { formatFixed, getLanguage, t as tr, tCount } from "@/app/lib/i18n";
import { formatCredits } from "@/app/shared/lib/credits";
import type { UsageModelSplit, UsageReport } from "@/app/shared/lib/orchestratorApi";
import { formatSlotDate } from "@/app/orchestrator/chartAxis";
import type { ColumnSegment, SlotDetails, SlotFigure } from "@/app/orchestrator/TimeColumns";
import { usageTimeAxis } from "@/app/orchestrator/usageTimeAxis";
import { classifyModelBucket, modelDisplayName, type ModelTier, type PinnedModelMeta } from "./modelTiers";

// The model mix of Analytics → Models & Cost (#2105 QA): one stacked column
// per day (per week over 90 days) from GET /admin/usage split=model, so a
// spike or a shift between models can be read off the dates.
//
// What a column stacks, bottom first:
//   - Tokens: the window's five largest models by tokens among those with a
//     price (included or billed), then "Other" for the rest of them, then
//     "No price data" for the models the table marks so.
//   - Cost: the five models that cost the most, then "Other" for the rest.
//     Credits are as recorded, as in the table: an included model records 0
//     when it runs, so it has a segment only for credits it was charged
//     (before it was rated free, F-81). Models with no price data are left
//     out.
// A model's tier and name are the table's (modelTiers.ts), read off the
// window's totals: a model billed over the range stays billed on a day its
// runs recorded no cost.
//
// Colours follow the model, not its rank (dataviz: "color follows the
// entity"): one plan per window gives every model with a segment in either
// measure a position, and its colour slot is that position, so switching
// the measure repaints no model. Positions run: the tokens top five that
// are not in the cost top five, then those in both, then the cost top five
// that are not in the tokens top five; each measure's models are therefore
// consecutive positions, stacked in that order, and a stack's neighbouring
// fills are neighbouring palette slots, the pairs the palette is validated
// on, when every one of them ran in that slot. A slot without one of them
// puts two slots further apart side by side, and some of those pairs (the
// orange and the yellow, for one) are hard to tell apart by colour alone:
// the 2px gap still parts them, and the details name every segment. No
// eight-hue palette passes the checks on every pair (dataviz: past a few
// series identity cannot rest on hue), so this one is checked on the pairs
// a full stack shows. Past eight positions (when the two top fives share at
// most one model) the slots wrap, and five consecutive positions still
// never share a slot.

export type MixMeasure = "tokens" | "cost";

// How many models get a segment of their own in one measure.
export const MIX_TOP = 5;
// How many colour slots the categorical palette has (--chart-series-1..8).
export const MIX_SLOTS = 8;

export const OTHER_SERIES = "__other__";
export const UNPRICED_SERIES = "__unpriced__";
export const OTHER_CLASS = "model-mix-other";
export const UNPRICED_CLASS = "model-mix-unpriced";

export type MixModel = {
  key: string;
  name: string;
  tier: ModelTier;
  tokens: number;
  // What the Cost measure charts: a billed model's cost, 0 otherwise.
  cost: number;
};

export type MixPlan = {
  // Every model with spend in the window, by key.
  models: ReadonlyMap<string, MixModel>;
  // The models with a segment of their own in each measure, in stack order.
  top: Readonly<Record<MixMeasure, readonly string[]>>;
  // The colour slot (0-based) of every model in either top list.
  slot: ReadonlyMap<string, number>;
};

export function seriesClass(slot: number): string {
  return `model-mix-${slot % MIX_SLOTS}`;
}

function chartedCost(tier: ModelTier, cost: number): number {
  return tier === "unpriced" ? 0 : cost;
}

function tokensOf(m: { prompt_tokens: number; completion_tokens: number }): number {
  return m.prompt_tokens + m.completion_tokens;
}

function rank(measure: MixMeasure) {
  return (a: MixModel, b: MixModel): number => {
    const [pa, pb, sa, sb] =
      measure === "tokens" ? [a.tokens, b.tokens, a.cost, b.cost] : [a.cost, b.cost, a.tokens, b.tokens];
    if (pa !== pb) return pb - pa;
    if (sa !== sb) return sb - sa;
    return a.key < b.key ? -1 : a.key > b.key ? 1 : 0;
  };
}

// mixPlan reads the window's per-model totals (report.totals.models) once:
// each model's name and tier, the two top fives and the colour slots.
export function mixPlan(
  totals: readonly UsageModelSplit[] | undefined,
  pinned: ReadonlyArray<PinnedModelMeta> | undefined,
): MixPlan {
  const models = new Map<string, MixModel>();
  for (const m of totals ?? []) {
    const tier = classifyModelBucket(m, pinned);
    models.set(m.key, {
      key: m.key,
      name: modelDisplayName(m, pinned),
      tier,
      tokens: tokensOf(m),
      cost: chartedCost(tier, m.cost_usd),
    });
  }
  const all = [...models.values()];
  const byTokens = all
    .filter((m) => m.tier !== "unpriced" && m.tokens > 0)
    .sort(rank("tokens"))
    .slice(0, MIX_TOP);
  const byCost = all
    .filter((m) => m.cost > 0)
    .sort(rank("cost"))
    .slice(0, MIX_TOP);
  const inTokens = new Set(byTokens.map((m) => m.key));
  const inCost = new Set(byCost.map((m) => m.key));
  const order = [
    ...byTokens.filter((m) => !inCost.has(m.key)),
    ...byTokens.filter((m) => inCost.has(m.key)),
    ...byCost.filter((m) => !inTokens.has(m.key)),
  ].map((m) => m.key);
  const slot = new Map(order.map((key, i) => [key, i % MIX_SLOTS]));
  return {
    models,
    top: {
      tokens: order.filter((key) => inTokens.has(key)),
      cost: order.filter((key) => inCost.has(key)),
    },
    slot,
  };
}

// MixLegendEntry is one swatch of the legend: what the measure stacks over
// the window, in stack order, with what is not there left out.
export type MixLegendEntry = { series: string; className: string; label: string };

export function mixLegend(plan: MixPlan, measure: MixMeasure): MixLegendEntry[] {
  const entries: MixLegendEntry[] = plan.top[measure].map((key) => ({
    series: key,
    className: seriesClass(plan.slot.get(key) ?? 0),
    label: plan.models.get(key)?.name ?? key,
  }));
  const top = new Set(plan.top[measure]);
  const rest = [...plan.models.values()].filter(
    (m) => !top.has(m.key) && (measure === "tokens" ? m.tier !== "unpriced" && m.tokens > 0 : m.cost > 0),
  );
  if (rest.length > 0) {
    entries.push({ series: OTHER_SERIES, className: OTHER_CLASS, label: tr("Other ({0})", [rest.length]) });
  }
  if (measure === "tokens" && [...plan.models.values()].some((m) => m.tier === "unpriced" && m.tokens > 0)) {
    entries.push({ series: UNPRICED_SERIES, className: UNPRICED_CLASS, label: tr("No price data") });
  }
  return entries;
}

export type MixColumn = {
  key: string;
  // null: no usage in the slot.
  segments: ColumnSegment[] | null;
  total: number | null;
  details: SlotDetails;
};

const plain = new Intl.NumberFormat(getLanguage());

export function formatMixValue(v: number, measure: MixMeasure): string {
  if (measure === "cost") return formatCredits(v);
  return tCount(v, "1 token", "{0} tokens", [plain.format(v)]);
}

type Part = {
  series: string;
  className: string;
  label: string;
  value: number;
  tokens: number;
  // The other measure's text for the tooltip: a model's cost or tokens.
  other: string;
};

// mixColumns lays the report out on its continuous day/week axis (the one
// Spend & Budgets draws, usageTimeAxis) and stacks each slot for the
// measure. Each slot's details list its segments in stack order: the value,
// then the share of the column and the other measure; then the column's
// total. A slot the server returned no bucket for had no usage.
export function mixColumns(report: UsageReport, plan: MixPlan, measure: MixMeasure): MixColumn[] {
  const unit = report.group_by === "week" ? "week" : "day";
  const top = plan.top[measure];
  const topSet = new Set(top);
  return usageTimeAxis(report).map(({ key, bucket }) => {
    const title = formatSlotDate(key, unit, report);
    if (!bucket) return { key, segments: null, total: null, details: { title, figures: null } };
    const cells = new Map((bucket.models ?? []).map((m) => [m.key, m]));
    const tierOf = (m: UsageModelSplit): ModelTier =>
      plan.models.get(m.key)?.tier ?? classifyModelBucket(m, undefined);
    const valueOf = (m: UsageModelSplit): number =>
      measure === "tokens" ? tokensOf(m) : chartedCost(tierOf(m), m.cost_usd);
    const costText = (m: UsageModelSplit): string => {
      const tier = tierOf(m);
      if (tier === "unpriced" || (tier !== "included" && m.unpriced)) return tr("No price data");
      return formatCredits(m.cost_usd);
    };
    const parts: Part[] = [];
    for (const k of top) {
      const m = cells.get(k);
      if (!m) continue;
      parts.push({
        series: k,
        className: seriesClass(plan.slot.get(k) ?? 0),
        label: plan.models.get(k)?.name ?? k,
        value: valueOf(m),
        tokens: tokensOf(m),
        other: measure === "tokens" ? costText(m) : formatMixValue(tokensOf(m), "tokens"),
      });
    }
    const rest = [...cells.values()].filter((m) => !topSet.has(m.key));
    const others = rest.filter((m) => (measure === "tokens" ? tierOf(m) !== "unpriced" : true) && valueOf(m) > 0);
    if (others.length > 0) {
      const tokens = others.reduce((sum, m) => sum + tokensOf(m), 0);
      const cost = others.reduce((sum, m) => sum + chartedCost(tierOf(m), m.cost_usd), 0);
      parts.push({
        series: OTHER_SERIES,
        className: OTHER_CLASS,
        label: tr("Other ({0})", [others.length]),
        value: others.reduce((sum, m) => sum + valueOf(m), 0),
        tokens,
        other: measure === "tokens" ? formatCredits(cost) : formatMixValue(tokens, "tokens"),
      });
    }
    if (measure === "tokens") {
      const tokens = rest.filter((m) => tierOf(m) === "unpriced").reduce((sum, m) => sum + tokensOf(m), 0);
      if (tokens > 0) {
        parts.push({
          series: UNPRICED_SERIES,
          className: UNPRICED_CLASS,
          label: tr("No price data"),
          value: tokens,
          tokens,
          other: "",
        });
      }
    }
    const shown = parts.filter((p) => p.value > 0);
    const total = shown.reduce((sum, p) => sum + p.value, 0);
    const figures: SlotFigure[] = shown.map((p) => {
      const share = `${formatFixed((p.value / total) * 100, 1)}%`;
      return {
        label: p.label,
        value: formatMixValue(p.value, measure),
        sub: p.other ? `${share} · ${p.other}` : share,
        swatch: p.className,
      };
    });
    // A slot with usage but nothing to stack in this measure (on Cost: only
    // included models, or none with a price) says why its total is 0.
    const nothing =
      total > 0 ? undefined : measure === "cost" ? tr("No billed model spent credits") : tr("No tokens were recorded");
    figures.push({ label: tr("Total"), value: formatMixValue(total, measure), ...(nothing ? { sub: nothing } : {}) });
    return {
      key,
      segments: shown.map(({ series, value, className }) => ({ series, value, className })),
      total,
      details: { title, figures },
    };
  });
}
