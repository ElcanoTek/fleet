import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockShellBasics } from "./_mocks";

// Mocked e2e for the settings shell (fleet-unified settings redesign): every
// /settings/* page renders inside the unified NavRail + "Settings" topbar with
// the sticky sub-nav. Admin visibility is probed from /api/admin/settings —
// 200 shows the expandable Admin parent, 403 hides it and
// bounces /settings/admin/* back to /settings.

async function mockShell(page: Page, opts: { admin: boolean }) {
  await mockShellBasics(page, opts);
  // The admin Overview's data endpoints (visited in the admin variant).
  await page.route("**/api/admin/stats", (r: Route) => r.fulfill({ json: { users: [] } }));
  await page.route("**/api/admin/health-summary", (r: Route) =>
    r.fulfill({
      json: {
        fleet_version: "test",
        uptime_seconds: 60,
        db: { chat: "healthy", pool_size: 5, in_use: 1, idle: 4 },
        workers: null,
        llm: { calls_today: 0, cost_today_usd: 0, avg_cost_per_call: 0 },
        mcp_servers: [],
        conversations_active: 0,
        sandbox_pool: null,
        memory_mb: 1,
        goroutines: 1,
      },
    }),
  );
}

// mockSectionData feeds Connections + Skills enough catalog rows that both
// sections overflow the viewport (as they do in production), while General
// and the Admin overview fit — the height mix that made the width jump below
// reproducible in a real browser.
async function mockSectionData(page: Page) {
  await page.route("**/api/remote-mcp-servers", (r: Route) =>
    r.fulfill({ json: { servers: [], shares: {}, shared_with_me: [] } }),
  );
  await page.route("**/api/mcp-catalog", (r: Route) =>
    r.fulfill({
      json: {
        bundled: Array.from({ length: 8 }, (_, i) => ({
          name: `conn-${i}`,
          display_name: `Connector ${i}`,
          description: `Bundled connector ${i} with a description long enough to wrap.`,
          tool_count: 3,
          optional: true,
        })),
        third_party: Array.from({ length: 12 }, (_, i) => ({
          name: `tp-${i}`,
          display_name: `Third Party ${i}`,
          description: `Hosted server ${i}.`,
          url: `https://example.com/${i}`,
          provenance: "official",
          category: "development",
        })),
        remote_mcp_enabled: true,
      },
    }),
  );
  await page.route("**/api/connector-prefs", (r: Route) => r.fulfill({ json: { prefs: [] } }));
  await page.route("**/api/skills", (r: Route) =>
    r.fulfill({
      json: {
        skills: Array.from({ length: 25 }, (_, i) => ({
          name: `skill-${i}`,
          description: `Test skill ${i} with enough text to give the row realistic height.`,
          source: "bundle",
        })),
      },
    }),
  );
  await page.route("**/api/user-skills", (r: Route) => r.fulfill({ json: { skills: [] } }));
}

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

test("settings render inside the unified shell with the section sub-nav", async ({ page }) => {
  await mockShell(page, { admin: true });
  await page.goto("/settings");

  // The unified chrome: the same sidebar as every page (its pen and its top
  // items are the way back) + a "Settings" topbar; no legacy pill buttons.
  await expect(page.getByRole("heading", { name: "Settings" })).toBeVisible({ timeout: 15_000 });
  await expect(page.getByTestId("new-chat-button")).toBeVisible();
  await expect(page.getByTestId("nav-to-patrols")).toBeVisible();
  await expect(page.getByTestId("nav-to-orchestrator")).toBeVisible();
  await expect(page.getByRole("link", { name: "Back to chat" })).toHaveCount(0);

  const nav = page.getByRole("navigation", { name: "Settings sections" });
  await expect(nav.getByRole("link", { name: "General" })).toHaveAttribute("aria-current", "page");
  await expect(nav.getByRole("link", { name: "Connections" })).toBeVisible();
  await expect(nav.getByRole("link", { name: "Skills" })).toBeVisible();
  await expect(nav.getByRole("link", { name: "Personas" })).toBeVisible();
  await expect(nav.getByRole("link", { name: "Memories" })).toBeVisible();
  await expect(nav.getByRole("link", { name: "Prompts" })).toBeVisible();

  // General's preference rows.
  await expect(page.getByRole("group", { name: "Theme" })).toBeVisible();
  await expect(page.getByRole("switch", { name: "Send on Enter" })).toBeVisible();
  await expect(page.getByRole("switch", { name: "Browser notifications" })).toBeVisible();
});

test("the Admin group displays its sections for admins", async ({ page }) => {
  await mockShell(page, { admin: true });
  await page.goto("/settings");

  const nav = page.getByRole("navigation", { name: "Settings sections" });
  await expect(page.getByTestId("setnav-group-workspace")).toBeVisible({ timeout: 15_000 });
  await expect(page.getByTestId("setnav-group-context")).toBeVisible();
  await expect(page.getByTestId("setnav-group-admin")).toBeVisible();
  const admin = page.getByTestId("setnav-admin");
  await expect(admin).toBeVisible();

  for (const child of ["Overview", "Server", "Users", "Features", "Providers"]) {
    await expect(nav.getByRole("link", { name: child })).toBeVisible();
  }

  // Clicking Overview lands on /settings/admin and marks it active.
  await admin.click();
  await page.waitForURL("**/settings/admin");
  await expect(nav.getByRole("link", { name: "Overview" })).toHaveAttribute(
    "aria-current",
    "page",
  );
});

// The settings shell must not change width across sections. Sections differ in
// height (General/Admin fit the viewport; Connections/Skills scroll), and the
// shell's <main> is the scroll container — without a reserved scrollbar gutter,
// classic-scrollbar platforms (Windows/Linux) resize the centered wrap whenever
// the scrollbar appears, so the sub-nav and content jump between sections.
// Headless Chromium only has overlay (zero-width) scrollbars, so the spec
// forces a classic 15px one and checks the gutter is reserved even where
// nothing scrolls, then walks every section asserting identical geometry.
test("sections keep identical geometry (scrollbar gutter is reserved)", async ({ page }) => {
  await mockShell(page, { admin: true });
  await mockSectionData(page);
  await page.goto("/settings");
  await page.addStyleTag({
    content: "main::-webkit-scrollbar { width: 15px; }",
  });

  const geometry = () =>
    page.evaluate(() => {
      const nav = document.querySelector('nav[aria-label="Settings sections"]');
      const content = nav?.parentElement?.querySelector(":scope > div:last-child");
      const box = (el: Element | null) => {
        const r = el?.getBoundingClientRect();
        return r ? { x: r.x, w: r.width } : null;
      };
      const main = document.querySelector("main");
      return { nav: box(nav ?? null), content: box(content ?? null), main: main?.clientWidth };
    });

  await expect(page.getByRole("switch", { name: "Send on Enter" })).toBeVisible({
    timeout: 15_000,
  });
  // General doesn't scroll, yet the gutter must already be reserved: with the
  // forced 15px scrollbar, clientWidth sits 15px inside offsetWidth. This is
  // the assertion that fails if [scrollbar-gutter:stable] is dropped.
  await expect
    .poll(() =>
      page.evaluate(() => {
        const main = document.querySelector("main");
        return main ? main.offsetWidth - main.clientWidth : null;
      }),
    )
    .toBe(15);
  const general = await geometry();

  const nav = page.getByRole("navigation", { name: "Settings sections" });

  await nav.getByRole("link", { name: "Connections" }).click();
  await expect(page.getByText("Connector 0").first()).toBeVisible({ timeout: 15_000 });
  expect(await geometry()).toEqual(general);

  await nav.getByRole("link", { name: "Skills" }).click();
  await expect(page.getByText("skill-0").first()).toBeVisible({ timeout: 15_000 });
  expect(await geometry()).toEqual(general);

  await page.getByTestId("setnav-admin").click();
  await page.waitForURL("**/settings/admin");
  await expect(page.getByRole("link", { name: "Overview" })).toBeVisible({ timeout: 15_000 });
  expect(await geometry()).toEqual(general);

  await nav.getByRole("link", { name: "General" }).click();
  await expect(page.getByRole("switch", { name: "Send on Enter" })).toBeVisible({
    timeout: 15_000,
  });
  expect(await geometry()).toEqual(general);
});

// The shell stays mounted across the sections and <main> is its scroller, so
// a section opened from the sub-nav came up at the offset the one before had
// been read to. Each section starts at its top, as a page load does, and so
// does one reached with Back.
test("a section opened from the sub-nav, or with Back, starts at its top", async ({ page }) => {
  await mockShell(page, { admin: false });
  await mockSectionData(page);
  await page.route("**/api/memories*", (r: Route) => r.fulfill({ json: { memories: [] } }));
  await page.setViewportSize({ width: 1280, height: 420 });
  await page.goto("/settings");
  await expect(page.getByRole("switch", { name: "Send on Enter" })).toBeVisible({ timeout: 15_000 });

  const main = page.locator("main");
  const scrollTop = () => main.evaluate((el) => el.scrollTop);
  const nav = page.getByRole("navigation", { name: "Settings sections" });
  // General read to its end (about 200px down at this height).
  await main.evaluate((el) => (el.scrollTop = el.scrollHeight));
  await expect.poll(scrollTop).toBeGreaterThan(150);

  await nav.getByRole("link", { name: "Memories" }).click();
  await page.waitForURL("**/settings/memories");
  await expect(page.getByRole("heading", { name: "Memories", exact: true })).toBeVisible({ timeout: 15_000 });
  await expect.poll(scrollTop).toBe(0);

  await nav.getByRole("link", { name: "Skills" }).click();
  await expect(page.getByText("skill-0").first()).toBeVisible({ timeout: 15_000 });
  await main.evaluate((el) => (el.scrollTop = 300));
  await expect.poll(scrollTop).toBe(300);
  await page.goBack();
  await page.waitForURL("**/settings/memories");
  await expect(page.getByRole("heading", { name: "Memories", exact: true })).toBeVisible();
  await expect.poll(scrollTop).toBe(0);
});

test("non-admins see no Admin section and admin routes bounce to /settings", async ({ page }) => {
  await mockShell(page, { admin: false });
  await page.goto("/settings");

  await expect(page.getByRole("switch", { name: "Send on Enter" })).toBeVisible({
    timeout: 15_000,
  });
  await expect(page.getByTestId("setnav-admin")).toHaveCount(0);

  await page.goto("/settings/admin");
  await page.waitForURL(/\/settings$/, { timeout: 15_000 });
});
