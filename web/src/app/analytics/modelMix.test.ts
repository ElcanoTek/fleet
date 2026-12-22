import { describe, expect, it } from "vitest";
import type { UsageBucket, UsageModelSplit, UsageReport } from "@/app/shared/lib/orchestratorApi";
import { slotSummary } from "@/app/orchestrator/TimeColumns";
import { formatCredits } from "@/app/shared/lib/credits";
import { MIX_SLOTS, mixColumns, mixLegend, mixPlan, type MixMeasure } from "./modelMix";
import type { PinnedModelMeta } from "./modelTiers";

// The Models & Cost model mix (#2105 QA): which models a column stacks, in
// what order and colour, and what its details say.

const split = (key: string, tokens: number, cost = 0, unpriced = false): UsageModelSplit => ({
  key,
  cost_usd: cost,
  prompt_tokens: tokens,
  completion_tokens: 0,
  ...(unpriced ? { unpriced } : {}),
});

function bucket(key: string, models: UsageModelSplit[]): UsageBucket {
  const tokens = models.reduce((sum, m) => sum + m.prompt_tokens, 0);
  const cost = models.reduce((sum, m) => sum + m.cost_usd, 0);
  return {
    key,
    cost_usd: cost,
    task_cost_usd: 0,
    chat_cost_usd: cost,
    prompt_tokens: tokens,
    completion_tokens: 0,
    cached_tokens: 0,
    uncached_tokens: 0,
    cache_hit_rate_pct: 0,
    task_iterations: 0,
    chat_turns: 1,
    models,
  };
}

function report(buckets: UsageBucket[], groupBy: "day" | "week" = "day", from = "2026-12-01T00:00:00Z", to = "2026-12-04T00:00:00Z"): UsageReport {
  const byKey = new Map<string, UsageModelSplit>();
  for (const b of buckets) {
    for (const m of b.models ?? []) {
      const t = byKey.get(m.key) ?? split(m.key, 0);
      byKey.set(m.key, { ...t, prompt_tokens: t.prompt_tokens + m.prompt_tokens, cost_usd: t.cost_usd + m.cost_usd });
    }
  }
  return {
    group_by: groupBy,
    split: "model",
    from,
    to,
    sources: ["tasks", "chat"],
    note: "Cost figures cover only runs with model pricing available.",
    buckets,
    totals: { ...bucket("", [...byKey.values()]), models: [...byKey.values()] },
  };
}

// Nine models over three days (December 2 had no usage):
//   inc/a      included (pinned free)  10,000 tokens
//   inc/b:free included                 9,000
//   bil/c      billed                   8,000  1 credit
//   bil/d      billed                   7,000  2
//   bil/e      billed                   6,000  3
//   bil/f      billed                     500  4
//   bil/g      billed                     400  5
//   nop/h      no price data            3,000
//   ""         deleted chats, no price    100
const PINNED: PinnedModelMeta[] = [{ slug: "inc/a", label: "Model A", free: true }];
const REPORT = report([
  bucket("2026-12-01", [split("inc/a", 6000), split("bil/c", 5000, 0.6), split("nop/h", 3000), split("bil/f", 300, 2.4)]),
  bucket("2026-12-03", [
    split("inc/b:free", 9000),
    split("bil/d", 7000, 2),
    split("bil/e", 6000, 3),
    split("inc/a", 4000),
    split("bil/c", 3000, 0.4),
    split("bil/g", 400, 5),
    split("bil/f", 200, 1.6),
    split("", 100),
  ]),
]);

const series = (measure: MixMeasure) =>
  mixColumns(REPORT, mixPlan(REPORT.totals.models, PINNED), measure).map((c) =>
    c.segments === null ? null : c.segments.map((s) => `${s.series}=${s.value}:${s.className}`),
  );

describe("the model mix", () => {
  it("lays the window out day by day and stacks the top five models by tokens, then Other, then No price data", () => {
    const columns = mixColumns(REPORT, mixPlan(REPORT.totals.models, PINNED), "tokens");
    expect(columns.map((c) => c.key)).toEqual(["2026-12-01", "2026-12-02", "2026-12-03"]);
    expect(columns.map((c) => c.total)).toEqual([14300, null, 29700]);
    expect(series("tokens")).toEqual([
      ["inc/a=6000:model-mix-0", "bil/c=5000:model-mix-2", "__other__=300:model-mix-other", "__unpriced__=3000:model-mix-unpriced"],
      null,
      [
        "inc/a=4000:model-mix-0",
        "inc/b:free=9000:model-mix-1",
        "bil/c=3000:model-mix-2",
        "bil/d=7000:model-mix-3",
        "bil/e=6000:model-mix-4",
        "__other__=600:model-mix-other",
        "__unpriced__=100:model-mix-unpriced",
      ],
    ]);
  });

  it("stacks the top five billed models by cost, leaving included models and those with no price data out", () => {
    expect(series("cost")).toEqual([
      ["bil/c=0.6:model-mix-2", "bil/f=2.4:model-mix-6"],
      null,
      ["bil/c=0.4:model-mix-2", "bil/d=2:model-mix-3", "bil/e=3:model-mix-4", "bil/g=5:model-mix-5", "bil/f=1.6:model-mix-6"],
    ]);
  });

  // F-81: an included model records 0 credits when it runs, so credits on it
  // were charged (before it was rated free) and are stacked like any other.
  it("stacks the credits an included model recorded, as the table counts them", () => {
    const charged = report([bucket("2026-12-01", [split("inc/a", 1000, 1.5), split("bil/c", 500, 0.5)])]);
    const [day] = mixColumns(charged, mixPlan(charged.totals.models, PINNED), "cost");
    expect(day.segments?.map((s) => `${s.series}=${s.value}`)).toEqual(["inc/a=1.5", "bil/c=0.5"]);
    expect(day.total).toBe(2);
  });

  it("keeps each model's colour across days and across a switch of measure", () => {
    const colours = new Map<string, Set<string>>();
    for (const measure of ["tokens", "cost"] as const) {
      for (const column of mixColumns(REPORT, mixPlan(REPORT.totals.models, PINNED), measure)) {
        for (const s of column.segments ?? []) {
          if (s.series.startsWith("__")) continue;
          colours.set(s.series, (colours.get(s.series) ?? new Set()).add(s.className));
        }
      }
    }
    for (const [model, classes] of colours) expect([model, [...classes]]).toEqual([model, [...classes].slice(0, 1)]);
    // And no two models share one.
    const all = [...colours.values()].map((c) => [...c][0]);
    expect(new Set(all).size).toBe(all.length);
    // The order the server lists a day's models in does not change them.
    const shuffled = report(REPORT.buckets.map((b) => ({ ...b, models: [...(b.models ?? [])].reverse() })));
    expect(mixColumns(shuffled, mixPlan(shuffled.totals.models, PINNED), "cost").map((c) => c.segments?.map((s) => s.className))).toEqual(
      mixColumns(REPORT, mixPlan(REPORT.totals.models, PINNED), "cost").map((c) => c.segments?.map((s) => s.className)),
    );
  });

  it("gives each measure's models consecutive colour slots, wrapping past eight without a clash", () => {
    // The two top fives share no model: ten positions, slots 0-4 and 5,6,7,0,1.
    const r = report([
      bucket("2026-12-01", [
        ...["i1", "i2", "i3", "i4", "i5"].map((k, i) => split(`${k}:free`, 1000 - i)),
        ...["b1", "b2", "b3", "b4", "b5"].map((k, i) => split(k, 10 + i, 5 - i)),
      ]),
    ]);
    const plan = mixPlan(r.totals.models, undefined);
    expect(plan.top.tokens.map((k) => plan.slot.get(k))).toEqual([0, 1, 2, 3, 4]);
    expect(plan.top.cost).toEqual(["b1", "b2", "b3", "b4", "b5"]);
    expect(plan.top.cost.map((k) => plan.slot.get(k))).toEqual([5, 6, 7, 0, 1]);
    expect(MIX_SLOTS).toBe(8);
  });

  it("lists the legend in stack order, a pinned model by its label, and Other and No price data only when there are any", () => {
    const plan = mixPlan(REPORT.totals.models, PINNED);
    expect(mixLegend(plan, "tokens").map((e) => `${e.label}:${e.className}`)).toEqual([
      "Model A (inc/a):model-mix-0",
      "inc/b:free:model-mix-1",
      "bil/c:model-mix-2",
      "bil/d:model-mix-3",
      "bil/e:model-mix-4",
      "Other (2):model-mix-other",
      "No price data:model-mix-unpriced",
    ]);
    expect(mixLegend(plan, "cost").map((e) => e.label)).toEqual(["bil/c", "bil/d", "bil/e", "bil/g", "bil/f"]);
    // Deleted chats and default-model turns that cost something are a model
    // of their own, named as on the table.
    const r = report([bucket("2026-12-01", [split("", 50, 1), split("bil/c", 10, 0.5)])]);
    expect(mixLegend(mixPlan(r.totals.models, undefined), "cost").map((e) => e.label)).toEqual([
      "(deleted chats & default-model turns)",
      "bil/c",
    ]);
  });

  it("details a column: each segment's value, share of the column and other measure, then the total; an empty one has no usage", () => {
    const plan = mixPlan(REPORT.totals.models, PINNED);
    const [day1, day2] = mixColumns(REPORT, plan, "tokens");
    expect(day1.details.title).toBe("Tue, Dec 1, 2026");
    expect(day1.details.figures).toEqual([
      { label: "Model A (inc/a)", value: "6,000 tokens", sub: `42.0% · ${formatCredits(0)}`, swatch: "model-mix-0" },
      { label: "bil/c", value: "5,000 tokens", sub: `35.0% · ${formatCredits(0.6)}`, swatch: "model-mix-2" },
      { label: "Other (1)", value: "300 tokens", sub: `2.1% · ${formatCredits(2.4)}`, swatch: "model-mix-other" },
      { label: "No price data", value: "3,000 tokens", sub: "21.0%", swatch: "model-mix-unpriced" },
      { label: "Total", value: "14,300 tokens" },
    ]);
    expect(day2.details).toEqual({ title: "Wed, Dec 2, 2026", figures: null });
    expect(slotSummary(day2.details)).toBe("Wed, Dec 2, 2026: No usage");

    const [cost1] = mixColumns(REPORT, plan, "cost");
    expect(cost1.details.figures).toEqual([
      { label: "bil/c", value: formatCredits(0.6), sub: "20.0% · 5,000 tokens", swatch: "model-mix-2" },
      { label: "bil/f", value: formatCredits(2.4), sub: "80.0% · 300 tokens", swatch: "model-mix-6" },
      { label: "Total", value: formatCredits(3) },
    ]);
    expect(slotSummary(cost1.details)).toBe(
      `Tue, Dec 1, 2026: bil/c ${formatCredits(0.6)} (20.0% · 5,000 tokens); bil/f ${formatCredits(2.4)} (80.0% · 300 tokens); Total ${formatCredits(3)}`,
    );
  });

  it("says when a billed model's tokens that day recorded no price, and keeps them in its own segment", () => {
    const r = report([
      bucket("2026-12-01", [split("bil/c", 100, 1)]),
      bucket("2026-12-02", [split("bil/c", 50, 0, true)]),
    ]);
    const [, day2] = mixColumns(r, mixPlan(r.totals.models, undefined), "tokens");
    expect(day2.segments).toEqual([{ series: "bil/c", value: 50, className: "model-mix-0" }]);
    expect(day2.details.figures?.[0].sub).toBe("100.0% · No price data");
    // On Cost that day has nothing to stack, and its details say why.
    const [, cost2] = mixColumns(r, mixPlan(r.totals.models, undefined), "cost");
    expect(cost2.segments).toEqual([]);
    expect(cost2.details.figures).toEqual([{ label: "Total", value: formatCredits(0), sub: "No billed model spent credits" }]);
  });

  it("says so under the total when a day had usage but no tokens to stack", () => {
    const r = report([bucket("2026-12-01", [split("bil/c", 100, 1)]), bucket("2026-12-02", [split("bil/c", 0, 0)])]);
    const [day1, day2] = mixColumns(r, mixPlan(r.totals.models, undefined), "tokens");
    expect(day1.details.figures?.at(-1)).toEqual({ label: "Total", value: "100 tokens" });
    expect(day2.segments).toEqual([]);
    expect(day2.details.figures).toEqual([{ label: "Total", value: "0 tokens", sub: "No tokens were recorded" }]);
  });

  it("names a week by its days inside the window", () => {
    const r = report([bucket("2026-11-30", [split("bil/c", 10, 1)])], "week", "2026-12-02T00:00:00Z", "2026-12-14T00:00:00Z");
    const columns = mixColumns(r, mixPlan(r.totals.models, undefined), "tokens");
    expect(columns.map((c) => c.key)).toEqual(["2026-11-30", "2026-12-07"]);
    // Intl puts thin spaces around the range's dash.
    const plainSpaces = (s: string) => s.replace(/\s/g, " ");
    expect(plainSpaces(columns[0].details.title)).toBe("Dec 2 – 6, 2026");
    expect(plainSpaces(columns[1].details.title)).toBe("Dec 7 – 13, 2026");
    expect(columns[1].details.figures).toBeNull();
  });
});
