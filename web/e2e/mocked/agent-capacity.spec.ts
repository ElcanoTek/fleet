import { test, expect } from "@playwright/test";
import type { Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { loginViaCookie } from "./_session";
import { mockChatBoot, mockShellBasics } from "./_mocks";

// The sidebar's agent-capacity indicator (docs/SIDEBAR.md): "N of M agents
// busy" pinned above the account menu on every page, red when every slot is
// taken (the moment a chat message meets "the workspace is at capacity"), with
// a breakdown behind it. GET /api/agent-capacity is intercepted.

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

test("the indicator shows busy and free agents on Chat and opens the breakdown", async ({ page }) => {
  await mockChatBoot(page);
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });

  const indicator = page.getByTestId("agent-capacity");
  await expect(indicator).toContainText("2 of 8 agents busy");
  await expect(indicator).toContainText("6 free");
  await expect(indicator).toHaveAttribute("data-tone", "ok");

  // A full box: the next read (opening the breakdown re-reads) turns it red.
  await page.route("**/api/agent-capacity", (r: Route) =>
    r.fulfill({ json: { total: 8, in_use: 8, available: 0, scheduled: 6, interactive: 2, scheduled_max: 6 } }),
  );
  await indicator.click();
  const details = page.getByTestId("agent-capacity-details");
  await expect(details).toBeVisible();
  await expect(details.getByRole("heading")).toHaveText("All 8 agents busy");
  await expect(details).toContainText("Background tasks6");
  await expect(details).toContainText("Chats and patrols2");
  await expect(details).toContainText("Wait a minute and send it again");
  await expect(indicator).toHaveAttribute("data-tone", "full");

  await page.keyboard.press("Escape");
  await expect(details).toBeHidden();
  await expect(indicator).toBeFocused();
});

test("the icon strip keeps a busy/total square that names the full sentence", async ({ page }) => {
  await mockChatBoot(page);
  await page.route("**/api/agent-capacity", (r: Route) =>
    r.fulfill({ json: { total: 8, in_use: 7, available: 1, scheduled: 6, interactive: 1, scheduled_max: 6 } }),
  );
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });

  await page.getByTestId("rail-collapse").click();
  const indicator = page.getByTestId("agent-capacity");
  await expect(indicator).toBeVisible();
  // The sentence is only visually hidden in the strip, so the button's name
  // still says it, and includes the "7/8" it shows (axe label-in-name).
  await expect(indicator).toHaveAccessibleName(/^7 of 8 agents busy.*1 free.*7\/8.*agent capacity details$/);
  // Only "busy/total" is drawn in the strip; the sentence is visually hidden.
  await expect(indicator.getByText("7/8", { exact: true })).toBeVisible();
  const sentence = await indicator.getByText("7 of 8 agents busy", { exact: true }).boundingBox();
  expect(sentence?.width ?? 0).toBeLessThanOrEqual(1);
  await expect(indicator).toHaveAttribute("data-tone", "busy");
  const box = await indicator.boundingBox();
  expect(box?.width).toBeLessThanOrEqual(41);
});

test("the indicator is on pages other than Chat too", async ({ page }) => {
  await mockShellBasics(page);
  await page.route("**/api/orchestrator/**", (r: Route) => r.fulfill({ json: {} }));
  await page.goto("/help");
  await expect(page.getByTestId("agent-capacity")).toContainText("2 of 8 agents busy");
});

test("a server without the endpoint shows no indicator", async ({ page }) => {
  await mockChatBoot(page);
  await page.route("**/api/agent-capacity", (r: Route) =>
    r.fulfill({ status: 501, json: { error: "agent_capacity_unavailable" } }),
  );
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });
  await expect(page.getByTestId("account-menu-button")).toBeVisible();
  await expect(page.getByTestId("agent-capacity")).toHaveCount(0);
});

// The composer's warning: a strip along the top of the message box, drawn only
// while every agent is busy, from the same reading as the sidebar.
const FULL = { total: 8, in_use: 8, available: 0, scheduled: 6, interactive: 2, scheduled_max: 6 };

test("the message box says so while every agent is busy, and only then", async ({ page }) => {
  await mockChatBoot(page);
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });
  // The default pool has room: no warning, but the sidebar reads it.
  await expect(page.getByTestId("agent-capacity")).toContainText("2 of 8 agents busy");
  await expect(page.getByTestId("composer-capacity-warning")).toHaveCount(0);

  // Opening the sidebar's breakdown re-reads a full pool; the composer, on
  // the same store, warns at once.
  await page.route("**/api/agent-capacity", (r: Route) => r.fulfill({ json: FULL }));
  await page.getByTestId("agent-capacity").click();
  await page.keyboard.press("Escape");
  const warning = page.getByTestId("composer-capacity-warning");
  await expect(warning).toHaveText(
    "All 8 agents are busy, so a message sent now may be turned away. If it is, wait a minute and send it again.",
  );
  // It sits above the text box, inside the composer.
  const warningBox = await warning.boundingBox();
  const inputBox = await page.locator("#promptInput").boundingBox();
  expect(warningBox && inputBox && warningBox.y + warningBox.height <= inputBox.y + 1).toBe(true);
});

for (const scheme of ["light", "dark"] as const) {
  test(`the message box warning has no axe violations (${scheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await mockChatBoot(page);
    await page.route("**/api/agent-capacity", (r: Route) => r.fulfill({ json: FULL }));
    await page.goto("/chat");
    await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });
    await expect(page.getByTestId("composer-capacity-warning")).toBeVisible();
    const results = await new AxeBuilder({ page })
      .include('[data-testid="composer-capacity-warning"]')
      .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"])
      .analyze();
    const summary = results.violations.map(
      (v) => `${v.id} (${v.impact}): ${v.help}: ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`,
    );
    expect(summary, summary.join("\n")).toEqual([]);
  });
}
