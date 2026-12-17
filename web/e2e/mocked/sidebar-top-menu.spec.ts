import { test, expect, type Page, type Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

// A chat or project kept at the top of the sidebar keeps its ⋯ menu there
// (docs/SIDEBAR.md), so "Remove from the top" is on the row itself; the
// built-in Patrols and Background tasks rows have none.
//
// TOP_MENU_SHOTS=<dir> also saves screenshots (how the PR's were made).

const SHOTS = process.env.TOP_MENU_SHOTS ?? "";

async function setup(page: Page, theme: "light" | "dark") {
  await page.emulateMedia({ colorScheme: theme });
  await mockChatBoot(page, {
    conversations: [
      { id: "c1", title: "Nissan floor test", pinned: false, project_id: "p1" },
      { id: "c2", title: "Aldi floor readout", pinned: false, project_id: "p1" },
      { id: "c3", title: "Yesterday's deal performance", pinned: true },
    ],
  });
  await page.route("**/api/me", (r: Route) => r.fulfill({ json: { email: "e2e@example.com", role: "member" } }));
  await page.route("**/api/projects", (r: Route) =>
    r.fulfill({
      json: {
        projects: [
          { id: "p1", owner_email: "e2e@example.com", name: "Smart Floors", mcp_servers: [], created_at: 1, updated_at: 1 },
          { id: "p2", owner_email: "e2e@example.com", name: "IX Deals", mcp_servers: [], created_at: 1, updated_at: 1 },
        ],
      },
    }),
  );
  await page.route("**/api/patrols", (r: Route) => r.fulfill({ json: { patrols: [] } }));
  let own: Record<string, unknown> = {
    version: 1,
    items: [
      { id: "patrols", kind: "builtin" },
      { id: "tasks", kind: "builtin" },
      { id: "s-proj", kind: "project", ref: "p1", title: "Smart Floors" },
    ],
  };
  await page.route("**/api/sidebar", (r: Route) => {
    if (r.request().method() === "PUT") {
      own = r.request().postDataJSON() as Record<string, unknown>;
      return r.fulfill({ json: { layout: own } });
    }
    return r.fulfill({ json: { layout: own, workspace_default: null } });
  });
}

async function shot(page: Page, name: string) {
  if (!SHOTS) return;
  await page.waitForTimeout(250);
  await page.screenshot({ path: `${SHOTS}/${name}.png`, clip: { x: 0, y: 0, width: 340, height: 600 } });
}

test.beforeEach(async ({ context, page }) => {
  await loginViaCookie(context);
  await page.setViewportSize({ width: 1360, height: 860 });
});

for (const theme of ["light", "dark"] as const) {
  test(`a project kept at the top has its menu there, with Remove from the top (${theme})`, async ({ page }) => {
    await setup(page, theme);
    await page.goto("/chat");
    const nav = page.getByTestId("rail-nav");
    const row = nav.getByTestId("rail-shortcut-row");
    await expect(row).toHaveCount(1);
    await expect(row).toContainText("Smart Floors");
    // Patrols and Background tasks keep no menu.
    // The only ⋯ button at the top is the kept project's.
    await expect(nav.getByRole("button", { name: /options/i })).toHaveCount(1);
    await expect(nav.getByTestId("nav-to-patrols").locator("xpath=..")).not.toHaveAttribute("data-testid", "rail-shortcut-row");
    await page.mouse.move(700, 700);
    await shot(page, `${theme}-1-at-rest`);

    await row.hover();
    const options = row.getByRole("button", { name: "Project options for Smart Floors" });
    await expect(options).toBeVisible();
    await shot(page, `${theme}-2-hover`);

    await options.click();
    const remove = page.getByRole("menuitem", { name: "Remove from the top" });
    await expect(remove).toBeVisible();
    await shot(page, `${theme}-3-menu-open`);

    await remove.click();
    await expect(nav.getByTestId("rail-shortcut-row")).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Open project Smart Floors" })).toBeVisible();
    await page.mouse.move(700, 700);
    await shot(page, `${theme}-4-back-in-projects`);
  });
}
