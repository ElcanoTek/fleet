import { describe, expect, it } from "vitest";
import type { UsageBucket, UsageReport } from "@/app/shared/lib/orchestratorApi";
import type { SlotFigure } from "./TimeColumns";
import { formatShare, usageBarRows, type PreviousUsage, type UsageBarRow } from "./usageBars";

// Spend & Budgets' bars (#2105 QA): each bar split into tasks and chat, the
// row's share beside its value, and details that say what the table does
// not: the change against the previous period, the rank and how much of the
// total the bars up to it make, and an efficiency figure.

function bucket(overrides: Partial<UsageBucket>): UsageBucket {
  return {
    key: "",
    cost_usd: 0,
    prompt_tokens: 0,
    completion_tokens: 0,
    cached_tokens: 0,
    uncached_tokens: 0,
    cache_hit_rate_pct: 0,
    task_cost_usd: 0,
    chat_cost_usd: 0,
    task_iterations: 0,
    chat_turns: 0,
    ...overrides,
  };
}

function report(buckets: UsageBucket[], overrides: Partial<UsageReport> = {}): UsageReport {
  return {
    group_by: "user",
    from: "2026-06-01T00:00:00Z",
    to: "2026-07-01T00:00:00Z",
    buckets,
    totals: bucket({}),
    sources: ["tasks", "chat"],
    note: "",
    ...overrides,
  };
}

// Thirteen users spending 13, 12, … 1 credits (91 in all), three quarters
// on tasks; each used 1,200 tokens, 400 of them in chat, over 10 work units.
const USERS = Array.from({ length: 13 }, (_, i) => {
  const cost = 13 - i;
  return bucket({
    key: `u${i + 1}@example.com`,
    cost_usd: cost,
    task_cost_usd: cost * 0.75,
    chat_cost_usd: cost * 0.25,
    prompt_tokens: 1_000,
    completion_tokens: 200,
    chat_prompt_tokens: 300,
    chat_completion_tokens: 100,
    task_iterations: 4,
    chat_turns: 6,
  });
});

const READY_EMPTY: PreviousUsage = { state: "ready", report: report([]) };
const previousOf = (buckets: UsageBucket[]): PreviousUsage => ({
  state: "ready",
  report: report(buckets, { from: "2026-05-02T00:00:00Z", to: "2026-06-01T00:00:00Z" }),
});

function figure(row: UsageBarRow, label: string): SlotFigure | undefined {
  return row.details.figures?.find((f) => f.label === label);
}

describe("usageBarRows: split and share", () => {
  it("splits each cost bar into tasks and chat and gives its share of the total", () => {
    const rows = usageBarRows(report(USERS), "cost", READY_EMPTY);
    expect(rows).toHaveLength(12);
    expect(rows[0]).toMatchObject({ id: "b:u1@example.com", name: "u1@example.com", value: 13, split: { task: 9.75, chat: 3.25 } });
    // 13 of 91.
    expect(rows[0].share).toBe("14%");
    expect(figure(rows[0], "Tasks and chat")?.value).toBe("Tasks 75% · chat 25%");
    // The two past MAX_BARS fold into Other, which says how many it holds
    // and sums their parts and share: 2 + 1 of 91.
    const other = rows[11];
    expect(other).toMatchObject({ id: "other", name: "Other (2)", folded: 2, value: 3, split: { task: 2.25, chat: 0.75 } });
    expect(other.share).toBe("3%");
    expect(figure(other, "Groups")).toEqual({ label: "Groups", value: "2", sub: "#12 to #13 of 13" });
    expect(other.details.title).toBe("Other (2)");
  });

  it("splits tokens by the chat turns' prompt and completion tokens", () => {
    const rows = usageBarRows(report(USERS), "tokens", READY_EMPTY);
    expect(rows[0]).toMatchObject({ value: 1_200, split: { task: 800, chat: 400 } });
    // Every user used the same tokens: 1,200 of 15,600.
    expect(rows[0].share).toBe("8%");
    expect(figure(rows[0], "Tasks and chat")?.value).toBe("Tasks 67% · chat 33%");
    expect(rows[11]).toMatchObject({ name: "Other (2)", value: 2_400, split: { task: 1_600, chat: 800 }, share: "15%" });
  });

  it("gives a rate no split and no share", () => {
    const rows = usageBarRows(
      report([
        bucket({ key: "a@example.com", cost_usd: 2, prompt_tokens: 100, chat_prompt_tokens: 100, cached_tokens: 40, cache_hit_rate_pct: 40 }),
      ]),
      "cache",
      READY_EMPTY,
    );
    expect(rows[0]).toMatchObject({ value: 40, split: null, share: null });
    expect(figure(rows[0], "Tasks and chat")).toBeUndefined();
    expect(rows[0].label.startsWith("a@example.com, 40.0%: ")).toBe(true);
  });

  it("has no share, no rank and no change when the total is nothing (no priced spend)", () => {
    const free = [
      bucket({ key: "a@example.com", prompt_tokens: 100, task_iterations: 1 }),
      bucket({ key: "b@example.com", prompt_tokens: 50, chat_turns: 1 }),
    ];
    const then = previousOf([bucket({ key: "a@example.com", prompt_tokens: 80, task_iterations: 1 })]);
    for (const row of usageBarRows(report(free), "cost", then)) {
      expect(row.share, row.name).toBeNull();
      expect(row.details.figures, row.name).toEqual([]);
      expect(row.label, row.name).toBe(`${row.name}, 0.00 credits`);
    }
  });

  it("writes slivers and near-wholes as more or less than a percent", () => {
    expect(formatShare(1, 1_000)).toBe("<1%");
    expect(formatShare(999, 1_000)).toBe(">99%");
    expect(formatShare(1_000, 1_000)).toBe("100%");
    expect(formatShare(0, 1_000)).toBe("0%");
    expect(formatShare(5, 0)).toBeNull();
  });

  it("names the bar's value and share before its details", () => {
    const rows = usageBarRows(report(USERS), "cost", READY_EMPTY);
    expect(rows[1].label).toMatch(/^u2@example\.com, 12\.00 credits, 13% of the total: Tasks and chat Tasks 75% · chat 25%; /);
    expect(rows[1].label).toContain("Rank #2 of 13 (the top 2 are 27% of the total cost)");
  });
});

describe("usageBarRows: change against the previous period", () => {
  const previous = previousOf([
    bucket({ key: "u1@example.com", cost_usd: 10, prompt_tokens: 1_000, completion_tokens: 0 }),
    bucket({ key: "u2@example.com", cost_usd: 16, prompt_tokens: 2_400, completion_tokens: 0 }),
    // u3 had nothing then; u4 had tokens but no priced spend.
    bucket({ key: "u4@example.com", cost_usd: 0, prompt_tokens: 500, completion_tokens: 0 }),
    bucket({ key: "u12@example.com", cost_usd: 1, prompt_tokens: 300, completion_tokens: 0 }),
    // Someone who spent then and not now changes nothing on the chart.
    bucket({ key: "gone@example.com", cost_usd: 50 }),
  ]);

  it("says up, down or new, against the same rows then", () => {
    const rows = usageBarRows(report(USERS), "cost", previous);
    expect(figure(rows[0], "Change")).toEqual({
      label: "Change",
      value: "▲ 30%",
      spoken: "up by 30%",
      sub: "vs the previous 30 days (10.00 credits)",
    });
    expect(figure(rows[1], "Change")).toEqual({
      label: "Change",
      value: "▼ 25%",
      spoken: "down by 25%",
      sub: "vs the previous 30 days (16.00 credits)",
    });
    expect(figure(rows[2], "Change")).toEqual({ label: "Change", value: "▲ from zero", spoken: "up from zero", sub: "no usage in the previous 30 days" });
    expect(figure(rows[3], "Change")).toEqual({ label: "Change", value: "▲ from zero", spoken: "up from zero", sub: "no cost in the previous 30 days" });
    // Other (u12 and u13): 3 credits now against 1 then.
    expect(figure(rows[11], "Change")?.value).toBe("▲ 200%");
    expect(figure(rows[11], "Change")?.sub).toBe("vs the previous 30 days (1.00 credits)");
  });

  it("compares tokens in tokens", () => {
    const rows = usageBarRows(report(USERS), "tokens", previous);
    // 1,200 now against 1,000 then; 1,200 against 2,400.
    expect(figure(rows[0], "Change")).toMatchObject({ value: "▲ 20%", sub: "vs the previous 30 days (1K tokens)" });
    expect(figure(rows[1], "Change")).toMatchObject({ value: "▼ 50%", sub: "vs the previous 30 days (2.4K tokens)" });
    // u4 had tokens then: a change, not new.
    expect(figure(rows[3], "Change")).toMatchObject({ value: "▲ 140%" });
  });

  it("compares a rate in percentage points", () => {
    const now = report([bucket({ key: "a@example.com", chat_prompt_tokens: 100, cached_tokens: 45, cache_hit_rate_pct: 45 })]);
    const then = previousOf([bucket({ key: "a@example.com", chat_prompt_tokens: 100, cached_tokens: 40, cache_hit_rate_pct: 40 })]);
    expect(figure(usageBarRows(now, "cache", then)[0], "Change")).toEqual({
      label: "Change",
      value: "▲ 5.0 pts",
      spoken: "up by 5.0 percentage points",
      sub: "vs the previous 30 days (40.0%)",
    });
  });

  it("says so when the previous period recorded nothing, is loading or failed", () => {
    expect(figure(usageBarRows(report(USERS), "cost", READY_EMPTY)[0], "Change")).toEqual({
      label: "Change",
      value: "—",
      spoken: "No data",
      sub: "No usage was recorded in the previous 30 days",
    });
    expect(figure(usageBarRows(report(USERS), "cost", { state: "loading" })[0], "Change")).toMatchObject({
      value: "…",
      sub: "Comparing with the previous 30 days…",
    });
    expect(figure(usageBarRows(report(USERS), "cost", { state: "failed" })[0], "Change")).toMatchObject({
      value: "—",
      spoken: "Not available",
      sub: "The previous 30 days could not be loaded",
    });
  });

  it("says no change when the figure is the same, and nothing when there was nothing either time", () => {
    const now = report([
      bucket({ key: "same@example.com", cost_usd: 5, prompt_tokens: 100 }),
      bucket({ key: "free@example.com", prompt_tokens: 100 }),
    ]);
    const then = previousOf([
      bucket({ key: "same@example.com", cost_usd: 5, prompt_tokens: 80 }),
      bucket({ key: "free@example.com", prompt_tokens: 300 }),
    ]);
    const rows = usageBarRows(now, "cost", then);
    expect(figure(rows[0], "Change")).toEqual({ label: "Change", value: "No change", sub: "vs the previous 30 days (5.00 credits)" });
    // No cost now after some then is a fall to nothing.
    const stopped = usageBarRows(now, "cost", previousOf([bucket({ key: "free@example.com", cost_usd: 2 })]));
    expect(figure(stopped[1], "Change")).toMatchObject({ value: "▼ 100%", sub: "vs the previous 30 days (2.00 credits)" });
    // No cost now and none then: no basis for a change in cost.
    expect(figure(rows[1], "Change")).toBeUndefined();
    // In tokens it has one.
    expect(figure(usageBarRows(now, "tokens", then)[1], "Change")).toMatchObject({ value: "▼ 67%" });
  });

  it("says when a rate went down, and when it was not recorded then", () => {
    const now = report([
      bucket({ key: "a@example.com", chat_prompt_tokens: 100, cached_tokens: 30, cache_hit_rate_pct: 30 }),
      bucket({ key: "b@example.com", chat_prompt_tokens: 100, cached_tokens: 20, cache_hit_rate_pct: 20 }),
    ]);
    const then = previousOf([
      bucket({ key: "a@example.com", chat_prompt_tokens: 100, cached_tokens: 42.5, cache_hit_rate_pct: 42.5 }),
      // Tasks only then: no cache figures to compare with.
      bucket({ key: "b@example.com", cost_usd: 1, prompt_tokens: 500 }),
    ]);
    const rows = usageBarRows(now, "cache", then);
    expect(figure(rows[0], "Change")).toEqual({
      label: "Change",
      value: "▼ 12.5 pts",
      spoken: "down by 12.5 percentage points",
      sub: "vs the previous 30 days (42.5%)",
    });
    expect(figure(rows[1], "Change")).toEqual({
      label: "Change",
      value: "—",
      spoken: "Not recorded",
      sub: "cache not recorded in the previous 30 days",
    });
  });

  it("gives a rate no change from zero when the group had no usage then", () => {
    // No usage then is no rate, not 0%: a group absent then is not "up".
    const now = report([
      bucket({ key: "a@example.com", chat_prompt_tokens: 100, cached_tokens: 85, cache_hit_rate_pct: 85 }),
      bucket({ key: "b@example.com", chat_prompt_tokens: 100, cached_tokens: 85, cache_hit_rate_pct: 85 }),
    ]);
    const then = previousOf([bucket({ key: "b@example.com", chat_prompt_tokens: 100, cached_tokens: 0, cache_hit_rate_pct: 0 })]);
    const rows = usageBarRows(now, "cache", then);
    const a = rows.find((r) => r.name === "a@example.com")!;
    const b = rows.find((r) => r.name === "b@example.com")!;
    expect(figure(a, "Change")).toEqual({ label: "Change", value: "—", spoken: "No data", sub: "no usage in the previous 30 days" });
    // A measured 0% then is a change of points.
    expect(figure(b, "Change")?.value).toBe("▲ 85.0 pts");
  });

  it("names the window by the days the range covers", () => {
    // "Last 7 days" asks from midnight seven days ago until now.
    const rows = usageBarRows(report(USERS, { from: "2026-06-24T00:00:00Z", to: "2026-07-01T15:30:00Z" }), "cost", { state: "loading" });
    expect(figure(rows[0], "Change")?.sub).toBe("Comparing with the previous 7 days…");
  });
});

describe("usageBarRows: rank and cumulative share", () => {
  it("ranks each bar and says how much of the total the bars up to it make", () => {
    const rows = usageBarRows(report(USERS), "cost", READY_EMPTY);
    // The first bar's share is at its tip already.
    expect(figure(rows[0], "Rank")).toEqual({ label: "Rank", value: "#1 of 13", sub: undefined });
    // 13 + 12 of 91; 13 + 12 + 11 of 91.
    expect(figure(rows[1], "Rank")).toEqual({ label: "Rank", value: "#2 of 13", sub: "the top 2 are 27% of the total cost" });
    expect(figure(rows[2], "Rank")?.sub).toBe("the top 3 are 40% of the total cost");
    expect(figure(rows[11], "Rank")).toBeUndefined();
  });

  it("ranks no row that has nothing, and counts only the rows that have something", () => {
    const rows = usageBarRows(
      report([
        bucket({ key: "a@example.com", cost_usd: 3 }),
        bucket({ key: "b@example.com", cost_usd: 1 }),
        bucket({ key: "free@example.com", prompt_tokens: 900 }),
      ]),
      "cost",
      READY_EMPTY,
    );
    expect(rows.map((r) => figure(r, "Rank")?.value)).toEqual(["#1 of 2", "#2 of 2", undefined]);
  });

  it("says it in tokens on the tokens measure", () => {
    const rows = usageBarRows(report(USERS), "tokens", READY_EMPTY);
    expect(figure(rows[1], "Rank")?.sub).toBe("the top 2 are 15% of all tokens");
  });

  it("ranks a rate among the rows that have one, with no share", () => {
    const rows = usageBarRows(
      report([
        bucket({ key: "tasks@example.com", cost_usd: 5, prompt_tokens: 900, task_iterations: 3 }),
        bucket({ key: "a@example.com", chat_prompt_tokens: 100, cached_tokens: 30, cache_hit_rate_pct: 30 }),
        bucket({ key: "b@example.com", chat_prompt_tokens: 100, cached_tokens: 60, cache_hit_rate_pct: 60 }),
      ]),
      "cache",
      READY_EMPTY,
    );
    expect(rows.map((r) => r.name)).toEqual(["b@example.com", "a@example.com", "tasks@example.com"]);
    expect(figure(rows[1], "Rank")).toEqual({ label: "Rank", value: "#2 of 2", sub: "among the groups with cache figures" });
    expect(figure(rows[2], "Rank")).toBeUndefined();
    expect(rows[2].notRecorded).toBe(true);
    expect(figure(rows[2], "Cache hit %")).toMatchObject({ value: "—", spoken: "Not recorded", sub: "Counted for chat turns only" });
  });
});

describe("usageBarRows: efficiency", () => {
  it("gives a user's cost per work unit beside the figure across the users with a cost", () => {
    const rows = usageBarRows(report(USERS), "cost", READY_EMPTY);
    // 13 credits over 10 units; 91 over 130.
    expect(figure(rows[0], "Cost per work unit")).toEqual({
      label: "Cost per work unit",
      value: "1.30 credits",
      sub: "across users with a cost: 0.70 credits",
    });
    // Other: 3 credits over 20 units.
    expect(figure(rows[11], "Cost per work unit")?.value).toBe("0.15 credits");
    // The same figure whatever the measure.
    expect(figure(usageBarRows(report(USERS), "tokens", READY_EMPTY)[0], "Cost per work unit")?.value).toBe("1.30 credits");
  });

  it("names the grouping it compares with", () => {
    const keys = USERS.slice(0, 2).map((b) => ({ ...b, key: b.key.replace("@example.com", "") }));
    expect(figure(usageBarRows(report(keys, { group_by: "key" }), "cost", READY_EMPTY)[0], "Cost per work unit")?.sub).toBe(
      "across API keys with a cost: 1.25 credits",
    );
    expect(figure(usageBarRows(report(keys, { group_by: "project" }), "cost", READY_EMPTY)[0], "Cost per work unit")?.sub).toBe(
      "across projects with a cost: 1.25 credits",
    );
  });

  it("gives a model's effective cost per million tokens", () => {
    const rows = usageBarRows(
      report(
        [
          bucket({ key: "model-a", cost_usd: 3, prompt_tokens: 1_000_000, completion_tokens: 500_000, task_iterations: 2 }),
          bucket({ key: "model-b", cost_usd: 1, prompt_tokens: 500_000, task_iterations: 9 }),
          // A model with no price: no figure, and it does not pull the
          // comparison down.
          bucket({ key: "model-c", prompt_tokens: 8_500_000, task_iterations: 4 }),
        ],
        { group_by: "model" },
      ),
      "cost",
      READY_EMPTY,
    );
    expect(figure(rows[0], "Cost per 1M tokens")).toEqual({
      label: "Cost per 1M tokens",
      value: "2.00 credits",
      sub: "across models with a cost: 2.00 credits",
    });
    expect(figure(rows[1], "Cost per 1M tokens")?.value).toBe("2.00 credits");
    expect(rows[2].name).toBe("model-c");
    expect(figure(rows[2], "Cost per 1M tokens")).toBeUndefined();
    expect(figure(rows[0], "Cost per work unit")).toBeUndefined();
  });

  it("leaves the figure out where it has no basis", () => {
    const rows = usageBarRows(
      report([
        // No priced spend: not "0.00 per unit".
        bucket({ key: "free@example.com", prompt_tokens: 900, task_iterations: 3 }),
        // Spend with no work unit recorded.
        bucket({ key: "units@example.com", cost_usd: 2, prompt_tokens: 100 }),
      ]),
      "tokens",
      READY_EMPTY,
    );
    for (const row of rows) expect(figure(row, "Cost per work unit"), row.name).toBeUndefined();
    // A user with no units does not count in the others' comparison either.
    const mixed = usageBarRows(
      report([bucket({ key: "a@example.com", cost_usd: 4, task_iterations: 2 }), bucket({ key: "b@example.com", cost_usd: 6 })]),
      "cost",
      READY_EMPTY,
    );
    expect(figure(mixed[1], "Cost per work unit")?.sub).toBe("across users with a cost: 2.00 credits");
    const model = usageBarRows(report([bucket({ key: "m", cost_usd: 2 })], { group_by: "model" }), "cost", READY_EMPTY);
    expect(figure(model[0], "Cost per 1M tokens")).toBeUndefined();
  });

  it("gives Other the figure of its rows that have one", () => {
    // Eleven priced models, then a priced and an unpriced one folded into
    // Other: the unpriced model's tokens are not divided into Other's cost.
    const models = Array.from({ length: 11 }, (_, i) =>
      bucket({ key: `model-${i + 1}`, cost_usd: 20 - i, prompt_tokens: 1_000_000, task_iterations: 1 }),
    );
    const rows = usageBarRows(
      report(
        [
          ...models,
          bucket({ key: "model-cheap", cost_usd: 1, prompt_tokens: 500_000, task_iterations: 1 }),
          bucket({ key: "model-free", prompt_tokens: 9_500_000, task_iterations: 1 }),
        ],
        { group_by: "model" },
      ),
      "cost",
      READY_EMPTY,
    );
    expect(rows[11].name).toBe("Other (2)");
    // 1 credit over the cheap model's 0.5M tokens, not over all 10M.
    expect(figure(rows[11], "Cost per 1M tokens")?.value).toBe("2.00 credits");
    // The same for users: a folded user with spend but no work unit.
    const users = usageBarRows(
      report([...USERS.slice(0, 12), bucket({ key: "units@example.com", cost_usd: 1, prompt_tokens: 100 })]),
      "cost",
      READY_EMPTY,
    );
    const other = users.find((r) => r.id === "other");
    expect(other?.name).toBe("Other (2)");
    // u12 (2 credits, 10 units) alone: 0.20, not 3 credits over 10 units.
    expect(figure(other!, "Cost per work unit")?.value).toBe("0.20 credits");
  });
});
