import { test, expect } from "@playwright/test";
import type { Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockShellBasics } from "./_mocks";

// A page opened by its URL (a reload, a bookmark, a link from outside the app)
// is answered by the Go gateway's page list (pagePaths in internal/webui/spa.go),
// not by the app's own router. Settings → Admin → Task sweep opened from the
// settings nav, but its URL on its own got the not-found page with a 404: the
// page list lacked it. internal/webui TestServerPagesMatchAppRoutes now holds
// that list to the app's route table (web/src/App.tsx).

test("Task sweep opens from its URL, and again on a reload", async ({ page, context }) => {
  await loginViaCookie(context);
  await mockShellBasics(page, { admin: true });
  await page.route("**/api/admin/sweep?*", (r: Route) =>
    r.fulfill({
      json: {
        generated_at: Math.floor(Date.now() / 1000),
        lookback_days: 14,
        total_active_patrols: 0,
        total_active_tasks: 0,
        flagged_count: 0,
        flagged_spend_usd: 0,
        candidates: [],
      },
    }),
  );

  const first = await page.goto("/settings/admin/sweep");
  expect(first?.status()).toBe(200);
  await expect(page.getByTestId("admin-sweep-page")).toBeVisible({ timeout: 15_000 });
  await expect(page.getByText("This page could not be found.")).toHaveCount(0);

  const reloaded = await page.reload();
  expect(reloaded?.status()).toBe(200);
  await expect(page.getByTestId("admin-sweep-page")).toBeVisible({ timeout: 15_000 });
  await expect(page.getByText("This page could not be found.")).toHaveCount(0);
});
