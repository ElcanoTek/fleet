import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";

// Mocked e2e for the Background tasks tabs (#2105 QA): the SLA report's
// window and the week the Upcoming board was paged to are still there after a
// visit to another tab, and the report asked for on the way back is the one
// for the kept window. A reload starts from the defaults. The vitest suite
// (src/app/orchestrator/orchestratorTabs.test.tsx) covers the rest; this
// checks the real tab switching in a browser.

// The page's clock: a Wednesday, so this week and next both have days ahead.
const NOW = new Date("2026-06-17T12:00:00");

// A run each day for the next twelve days, so every board has something on it.
const UPCOMING = Array.from({ length: 12 }, (_, i) => ({
  task_id: `t${i}`,
  prompt: `Run on day ${i}`,
  next_run: new Date(NOW.getFullYear(), NOW.getMonth(), NOW.getDate() + i, 18, 0).toISOString(),
  recurring: false,
}));

// The SLA windows the page asked for, in order.
async function mockOrchestrator(page: Page): Promise<number[]> {
  const slaDays: number[] = [];
  await page.route("**/api/orchestrator/**", async (route: Route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/orchestrator", "");
    if (path === "/me") return route.fulfill({ json: { authenticated: true, username: "e2e", role: "admin" } });
    if (path === "/stats") {
      return route.fulfill({
        json: { pending_tasks: 0, running_tasks: 0, completed_tasks_today: 0, failed_tasks_today: 0, active_agents: 0, agent_slots: 8 },
      });
    }
    if (path === "/tasks") return route.fulfill({ json: { data: [], total: 0, limit: 20, offset: 0 } });
    if (path === "/tasks/upcoming") return route.fulfill({ json: { upcoming: UPCOMING } });
    if (path === "/sla-report") {
      const days = Number(url.searchParams.get("days"));
      slaDays.push(days);
      return route.fulfill({
        json: {
          period: `last_${days}_days`,
          window_days: days,
          tasks: [{ task_name: "daily-report", expected_minutes: 15, p50_actual_minutes: 12, p95_actual_minutes: 28, breach_rate_pct: 0, sample_count: 3 }],
        },
      });
    }
    return route.fulfill({ json: {} });
  });
  return slaDays;
}

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

test("the SLA window and the Upcoming week stay across tab switches, not across a reload", async ({ page }) => {
  const slaDays = await mockOrchestrator(page);
  await page.clock.setFixedTime(NOW);
  await page.goto("/orchestrator?tab=sla");
  await expect(page.getByTestId("sla-report-table")).toBeVisible();
  await page.locator("#slaWindow").selectOption("30");
  await expect.poll(() => slaDays.at(-1)).toBe(30);

  await page.getByRole("tab", { name: "Upcoming" }).click();
  await expect(page.locator("#slaWindow")).toHaveCount(0);
  await page.getByTestId("upcoming-view-week").click();
  await expect(page.getByTestId("week-label")).toHaveText("This week");
  await page.getByTestId("week-next").click();
  await expect(page.getByTestId("week-label")).toHaveText("Next week");

  await page.getByRole("tab", { name: "Recent Tasks" }).click();
  await expect(page.getByTestId("upcoming-week")).toHaveCount(0);

  const asked = slaDays.length;
  await page.getByRole("tab", { name: "SLA" }).click();
  await expect(page.getByTestId("sla-report-table")).toBeVisible();
  await expect(page.locator("#slaWindow")).toHaveValue("30");
  // The report fetched on the way back is the one for the kept window.
  await expect.poll(() => slaDays.length).toBeGreaterThan(asked);
  expect(slaDays.slice(asked)).toEqual([30]);

  await page.getByRole("tab", { name: "Upcoming" }).click();
  await expect(page.getByTestId("week-label")).toHaveText("Next week");

  // A reload starts from the defaults (the list/week choice is a saved
  // preference, as it was before; the week paged to is not).
  await page.reload();
  await expect(page.getByTestId("week-label")).toHaveText("This week");
  await page.getByRole("tab", { name: "SLA" }).click();
  await expect(page.getByTestId("sla-report-table")).toBeVisible();
  await expect(page.locator("#slaWindow")).toHaveValue("7");
});
