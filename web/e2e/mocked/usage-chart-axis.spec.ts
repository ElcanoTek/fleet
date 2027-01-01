import { test, expect } from "@playwright/test";
import type { Locator, Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";

// Mocked e2e for the column charts on /analytics (#2105 QA): Spend & Budgets
// grouped by day puts each day at its real place on the window's time axis
// (the API returns only the days with usage), and on both that chart and the
// Team Adoption trends the gridline values sit in a gutter left of the
// columns, inside the chart, in every interface language. jsdom cannot
// measure text, so the rendered boxes are checked here in a real browser.

const USAGE_DAYS = ["2026-06-01", "2026-06-02", "2026-06-30"];

function usageBucket(key: string, cost: number, tokens: number) {
  return {
    key,
    cost_usd: cost,
    prompt_tokens: tokens * 0.8,
    completion_tokens: tokens * 0.2,
    cached_tokens: 0,
    uncached_tokens: 0,
    cache_hit_rate_pct: 0,
    task_cost_usd: cost,
    chat_cost_usd: 0,
    task_iterations: 3,
    chat_turns: 0,
  };
}

// The widest labels each measure draws: four integer digits, a group
// separator and the decimals plus the translated unit for cost; "2M" and
// "1M" (wide glyphs, few characters) for tokens; "100.0%" for cache hits.
const USAGE_REPORT = {
  group_by: "day",
  from: "2026-06-01T00:00:00Z",
  to: "2026-07-01T00:00:00Z",
  buckets: [
    usageBucket(USAGE_DAYS[0], 1234.56, 2_000_000),
    usageBucket(USAGE_DAYS[1], 600, 1_000_000),
    usageBucket(USAGE_DAYS[2], 1000, 500_000),
  ],
  totals: usageBucket("", 2834.56, 3_500_000),
  sources: ["tasks", "chat"],
  note: "Cost figures cover only runs with model pricing available.",
};

const ADOPTION_DAYS = Array.from({ length: 14 }, (_, i) => `2026-06-${String(i + 1).padStart(2, "0")}`);
const ADOPTION_REPORT = {
  from: "2026-06-01T00:00:00Z",
  to: "2026-06-15T00:00:00Z",
  prev_from: "2026-05-18T00:00:00Z",
  days: ADOPTION_DAYS,
  users: [
    {
      user: "alice@example.com",
      cost_usd: 14,
      task_cost_usd: 14,
      chat_cost_usd: 0,
      prompt_tokens: 14_000_000,
      completion_tokens: 3_283_938,
      cached_tokens: 0,
      task_iterations: 10,
      chat_turns: 40,
      active_days: 14,
      last_active: "2026-06-14",
      prev_cost_usd: 10,
      prev_tokens: 10_000_000,
      daily_tokens: ADOPTION_DAYS.map((_, i) => 1_234_567 + i),
    },
  ],
  inactive_users: [],
  daily: ADOPTION_DAYS.map((day, i) => ({
    day,
    cost_usd: 1,
    tokens: 1_234_567 + i,
    actions: 3,
    active_users: 12,
  })),
  totals: {
    active_users: 12,
    prev_active_users: 10,
    new_active_users: 2,
    registered_users: 20,
    cost_usd: 14,
    prev_cost_usd: 10,
    tokens: 17_283_938,
    prev_tokens: 10_000_000,
    cached_tokens: 0,
    chat_turns: 40,
    task_iterations: 10,
  },
  sources: ["tasks", "chat", "accounts"],
  note: "Token volume is an adoption signal.",
};

async function mockAnalytics(page: Page) {
  await page.route("**/api/orchestrator/**", async (route: Route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/orchestrator", "");
    if (path === "/me") return route.fulfill({ json: { authenticated: true, username: "e2e", role: "admin" } });
    if (path === "/admin/usage") return route.fulfill({ json: USAGE_REPORT });
    if (path === "/admin/usage/adoption") return route.fulfill({ json: ADOPTION_REPORT });
    if (path === "/admin/budgets") return route.fulfill({ json: { budgets: [] } });
    return route.fulfill({ json: {} });
  });
}

type Box = { x: number; y: number; width: number; height: number };

// chartGeometry reads, in the SVG's own viewBox units, each gridline value's
// rendered box and the columns' left edges.
async function chartGeometry(chart: Locator) {
  return chart.evaluate((svg: SVGSVGElement) => {
    const box = (el: SVGGraphicsElement): Box => {
      const b = el.getBBox();
      return { x: b.x, y: b.y, width: b.width, height: b.height };
    };
    return {
      viewBox: { width: svg.viewBox.baseVal.width, height: svg.viewBox.baseVal.height },
      labels: [...svg.querySelectorAll<SVGTextElement>("[data-testid='usage-grid-label']")].map((t) => ({
        text: t.textContent ?? "",
        box: box(t),
      })),
      // The attribute, not getBBox: Chromium 161 reports x = 0 for the box of a
      // column with no height (a value of 0).
      columns: [...svg.querySelectorAll<SVGRectElement>("rect.usage-bar-fill")].map((r) => r.x.baseVal.value),
    };
  });
}

function expectLabelsInGutter(geometry: Awaited<ReturnType<typeof chartGeometry>>) {
  expect(geometry.labels.length).toBeGreaterThan(0);
  const firstColumn = Math.min(...geometry.columns);
  for (const { text, box } of geometry.labels) {
    // Inside the chart: not clipped at the left or top edge.
    expect(box.x, `"${text}" starts inside the chart`).toBeGreaterThanOrEqual(0);
    expect(box.y, `"${text}" is not clipped at the top`).toBeGreaterThanOrEqual(0);
    // Left of every column, so it never covers one.
    expect(box.x + box.width, `"${text}" ends before the first column`).toBeLessThanOrEqual(firstColumn);
  }
}

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

for (const lang of ["en", "es", "pt"]) {
  test(`${lang}: the usage and adoption charts keep their gridline values in the gutter`, async ({ page }) => {
    await mockAnalytics(page);
    await page.goto(`/analytics?tab=usage&lang=${lang}`);
    await expect(page.locator("html")).toHaveAttribute("lang", lang);

    await page.locator("#usageGroupBy").selectOption("day");
    const usage = page.locator("svg.usage-columns");
    // The labels are measured with the real face, not a fallback font.
    await page.evaluate(() => document.fonts.ready);
    // The top gridline's value per measure, so each pass waits for its chart.
    const topLabel = { cost: /cr[ée]dit/, tokens: /^2\s?(M|mi)$/, cache: /^100[.,]0%$/ };
    for (const measure of ["cost", "tokens", "cache"] as const) {
      await page.locator("#usageMeasure").selectOption(measure);
      await expect(usage.getByTestId("usage-grid-label").first()).toHaveText(topLabel[measure]);
      await expect(usage).toHaveAttribute("aria-label", /: 3 (of|de) 30$/);
      const g = await chartGeometry(usage);
      expectLabelsInGutter(g);
      // The three days sit at their place on the 30-day axis: June 1 and 2
      // one slot apart, June 30 twenty-eight slots after June 2.
      expect(g.columns).toHaveLength(3);
      const slot = g.columns[1] - g.columns[0];
      expect(g.columns[2] - g.columns[1]).toBeCloseTo(28 * slot, 3);
    }

    await page.goto(`/analytics?tab=adoption&lang=${lang}`);
    const trends = page.locator("svg.adoption-trend-svg");
    await expect(trends).toHaveCount(2);
    await page.evaluate(() => document.fonts.ready);
    const [tokens, users] = await Promise.all((await trends.all()).map(chartGeometry));
    expectLabelsInGutter(tokens);
    expectLabelsInGutter(users);
    // The small multiples share one day axis: each day at the same place.
    expect(tokens.columns).toEqual(users.columns);
  });
}
