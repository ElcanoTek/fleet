import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";

// Mocked e2e for the /analytics tabs (#2105 QA): a tab's filters, and an
// unsaved budget, are still there after a visit to another tab, and the
// report requested when the tab opens again is the one for those filters.
// A reload starts from the defaults. The vitest suite
// (src/app/analytics/analyticsTabs.test.tsx) covers every tab; this checks
// the real tab switching in a browser.

const EMPTY_TOTALS = {
  key: "TOTAL",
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
};

const DAYS = ["2026-06-01", "2026-06-02"];
const ADOPTION_REPORT = {
  from: "2026-06-01T00:00:00Z",
  to: "2026-06-03T00:00:00Z",
  prev_from: "2026-05-30T00:00:00Z",
  days: DAYS,
  users: [],
  inactive_users: [],
  daily: DAYS.map((day) => ({ day, cost_usd: 0, tokens: 0, actions: 0, active_users: 0 })),
  totals: {
    active_users: 0,
    prev_active_users: 0,
    new_active_users: 0,
    registered_users: 0,
    cost_usd: 0,
    prev_cost_usd: 0,
    tokens: 0,
    prev_tokens: 0,
    cached_tokens: 0,
    chat_turns: 0,
    task_iterations: 0,
  },
  sources: ["tasks", "chat", "accounts"],
  note: "Token volume is an adoption signal.",
};

// The usage reports the page asked for, in order.
async function mockAnalytics(page: Page): Promise<URLSearchParams[]> {
  const usageQueries: URLSearchParams[] = [];
  await page.route("**/api/orchestrator/**", async (route: Route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/orchestrator", "");
    if (path === "/me") return route.fulfill({ json: { authenticated: true, username: "e2e", role: "admin" } });
    if (path === "/admin/usage") {
      usageQueries.push(url.searchParams);
      const groupBy = url.searchParams.get("group_by") ?? "user";
      return route.fulfill({
        json: {
          group_by: groupBy,
          from: "2026-06-01T00:00:00Z",
          to: "2026-07-01T00:00:00Z",
          buckets: [],
          totals: EMPTY_TOTALS,
          sources: ["tasks", "chat"],
          note: "Cost figures cover only runs with model pricing available.",
        },
      });
    }
    if (path === "/admin/usage/adoption") return route.fulfill({ json: ADOPTION_REPORT });
    if (path === "/admin/budgets") return route.fulfill({ json: { budgets: [] } });
    return route.fulfill({ json: {} });
  });
  return usageQueries;
}

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

test("Spend & Budgets keeps its filters and unsaved budget across a tab switch, not across a reload", async ({ page }) => {
  const usageQueries = await mockAnalytics(page);
  // The page's clock is pinned so the 90-day window's first day is known.
  await page.clock.setFixedTime(new Date("2026-06-15T12:00:00Z"));
  await page.goto("/analytics?tab=usage");
  await expect(page.getByTestId("usage-note")).toBeVisible();

  await page.locator("#usageRange").selectOption("90");
  await page.locator("#usageGroupBy").selectOption("model");
  await page.locator("#usageMeasure").selectOption("tokens");
  await page.locator("#budgetPrincipal").fill("alice@example.com");
  await page.locator("#budgetSoftUsd").fill("5");

  await page.getByRole("tab", { name: "Team Adoption" }).click();
  await expect(page.getByTestId("adoption-note")).toBeVisible();
  await expect(page.locator("#usageRange")).toHaveCount(0);

  const asked = usageQueries.length;
  await page.getByRole("tab", { name: "Spend & Budgets" }).click();
  await expect(page.getByTestId("usage-note")).toBeVisible();
  await expect(page.locator("#usageRange")).toHaveValue("90");
  await expect(page.locator("#usageGroupBy")).toHaveValue("model");
  await expect(page.locator("#usageMeasure")).toHaveValue("tokens");
  await expect(page.locator("#budgetPrincipal")).toHaveValue("alice@example.com");
  await expect(page.locator("#budgetSoftUsd")).toHaveValue("5");
  // The report fetched on the way back is the one for the kept filters (the
  // month summary above the tabs stays mounted and does not ask again).
  await expect.poll(() => usageQueries.length).toBeGreaterThan(asked);
  expect(usageQueries.slice(asked).map((q) => `${q.get("group_by")} ${q.get("from")}`)).toEqual(["model 2026-03-17"]);

  await page.reload();
  await expect(page.getByTestId("usage-note")).toBeVisible();
  await expect(page.locator("#usageRange")).toHaveValue("30");
  await expect(page.locator("#usageGroupBy")).toHaveValue("user");
  await expect(page.locator("#usageMeasure")).toHaveValue("cost");
  await expect(page.locator("#budgetPrincipal")).toHaveValue("");
  await expect(page.locator("#budgetSoftUsd")).toHaveValue("");
});
