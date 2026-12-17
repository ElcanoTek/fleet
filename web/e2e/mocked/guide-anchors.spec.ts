import { test, expect } from "@playwright/test";
import type { BrowserContext, Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";

// A link to a section of a guide (/help/chat#in-chat-patrols-and-timers) opens
// the guide AT that section, however the person got there: typed or
// bookmarked (a fresh load), the Launchpad's "How patrols work" (a new tab),
// a contents link, or the browser's back button. The guide renders after the
// page has loaded, so the browser's own jump to the #fragment finds nothing to
// jump to; the page does it once the guide is on screen (useSectionFromHash).
// The section's heading lands just under the top bar, and takes the focus so
// a screen reader starts reading there and Tab carries on from it.
//
// The anchors are the English headings' in every language, so the same link
// works in each (help/headings.ts).

const ANCHOR = "in-chat-patrols-and-timers";

const LANGUAGES = [
  { code: "en", heading: "In-chat patrols and timers", link: "How patrols work" },
  { code: "es", heading: "Patrullas y temporizadores dentro del chat", link: "Cómo funcionan las patrullas" },
] as const;

// The shell's reads, on the context, so the tab the Launchpad opens gets them
// too (page.route covers one page only).
async function mockShell(context: BrowserContext) {
  const json = (body: unknown) => (r: Route) => r.fulfill({ json: body });
  await context.route("**/api/session", json({ email: "e2e@example.com" }));
  await context.route("**/api/version", json({ build_id: "test" }));
  await context.route("**/api/client-config", json({}));
  await context.route("**/api/push/vapid-public-key", (r) =>
    r.fulfill({ status: 501, json: { error: "not configured" } }),
  );
  await context.route("**/api/admin/settings", (r) => r.fulfill({ status: 403, body: "forbidden" }));
  await context.route("**/api/agent-capacity", json({ total: 8, in_use: 0, available: 8 }));
  await context.route("**/api/me", json({ email: "e2e@example.com", role: "member" }));
  await context.route("**/api/personas", json({ personas: ["assistant"], default: "assistant", user_personas: [] }));
  await context.route("**/api/server-config", json({ lockdown_available: false, lockdown_only: false, lockdown_allowed_models: [] }));
  await context.route("**/api/mcp-servers", json({ servers: [] }));
  await context.route("**/api/memories", json({ memories: [] }));
  await context.route("**/api/patrols", json({ patrols: [] }));
  await context.route("**/api/conversations", json({ conversations: [] }));
  await context.route("**/api/conversations?*", json({ conversations: [] }));
  await context.route("**/api/conversations/order", json({ orders: {} }));
  await context.route("**/api/projects", json({ projects: [] }));
  await context.route("**/api/sidebar", json({ layout: null, workspace_default: null }));
}

// How far below the top bar's bottom edge the element's top is. (An id can
// start with a digit, which a #id selector cannot.)
async function gapBelowTopBar(page: Page, id: string): Promise<number | null> {
  const bar = await page.getByTestId("page-top-bar").boundingBox();
  const box = await page.locator(`[id="${id}"]`).boundingBox();
  return bar && box ? Math.round(box.y - (bar.y + bar.height)) : null;
}

// The section is where the person reads next: its heading in view just under
// the top bar (the 1.5rem scroll-margin, not underneath the bar and not
// further down the page), and focused.
async function expectAtSection(page: Page, id: string, heading: string) {
  const target = page.getByRole("heading", { name: heading, exact: true });
  await expect(target).toHaveAttribute("id", id, { timeout: 15_000 });
  await expect.poll(() => gapBelowTopBar(page, id)).toBeGreaterThanOrEqual(0);
  await expect.poll(() => gapBelowTopBar(page, id)).toBeLessThanOrEqual(48);
  await expect(target).toBeFocused();
}

for (const language of LANGUAGES) {
  test.describe(language.code, () => {
    test.beforeEach(async ({ context }) => {
      await loginViaCookie(context);
      await mockShell(context);
      await context.addInitScript((code) => localStorage.setItem("elcano.language", code), language.code);
    });

    test("a guide link with a section opens the guide at that section", async ({ page }) => {
      await page.goto(`/help/chat#${ANCHOR}`);
      await expect(page.locator("html")).toHaveAttribute("lang", language.code);
      await expectAtSection(page, ANCHOR, language.heading);
    });

    test("the Launchpad's “How patrols work” opens the guide at patrols in a new tab", async ({
      page,
      context,
    }) => {
      await page.goto("/help?launchpad=1");
      const dialog = page.getByRole("dialog", { name: /Patrol Launchpad|Panel de inicio de patrullas/ });
      const link = dialog.getByRole("link", { name: language.link });
      await expect(link).toBeVisible({ timeout: 15_000 });
      const [tab] = await Promise.all([context.waitForEvent("page"), link.click()]);
      await tab.waitForLoadState();
      expect(new URL(tab.url()).hash).toBe(`#${ANCHOR}`);
      await expectAtSection(tab, ANCHOR, language.heading);
    });
  });
}

// Within the guides: a contents link and the back button land on their
// section with the focus, and opening the other guide starts at its top.
test("contents links, back and a guide switch land where they should", async ({ page, context }) => {
  await loginViaCookie(context);
  await mockShell(context);
  await page.goto(`/help/chat#${ANCHOR}`);
  await expectAtSection(page, ANCHOR, "In-chat patrols and timers");

  await page.getByRole("navigation", { name: "Guides" }).getByRole("link", { name: "7. Memory and projects" }).click();
  await expect(page).toHaveURL(/#7-memory-and-projects$/);
  await expectAtSection(page, "7-memory-and-projects", "7. Memory and projects");

  await page.goBack();
  await expect(page).toHaveURL(new RegExp(`#${ANCHOR}$`));
  await expectAtSection(page, ANCHOR, "In-chat patrols and timers");

  await page.getByRole("navigation", { name: "Guides" }).getByRole("link", { name: "Background tasks" }).click();
  await expect(page.getByRole("heading", { name: "4. Run states" })).toBeAttached({ timeout: 15_000 });
  await expect.poll(() => page.locator("main").evaluate((el) => el.scrollTop)).toBe(0);
});
