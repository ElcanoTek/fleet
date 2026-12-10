import { test, expect } from "@playwright/test";
import type { Locator, Page, Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { loginViaCookie } from "./_session";

// Mocked e2e for the Patrol Launchpad (docs/PATROL-LAUNCHPAD.md): the
// sidebar's + menu ("New patrol") opens the wizard on any page (the Guides
// here), it walks to a launched patrol through the real bundle and Go
// gateway, and the dialog passes axe in both colour schemes. The Patrols page
// lists the patrols a person already has and is the other way in ("Use guided
// setup").

type Call = { url: string; method: string; body: unknown };

async function mockShell(page: Page, calls: Call[], patrols: unknown[] = []) {
  const record = (r: Route) => {
    const req = r.request();
    let body: unknown = undefined;
    try {
      body = req.postDataJSON();
    } catch {
      body = undefined;
    }
    calls.push({ url: new URL(req.url()).pathname, method: req.method(), body });
  };
  await page.route("**/api/session", (r) => r.fulfill({ json: { email: "e2e@example.com" } }));
  await page.route("**/api/version", (r) => r.fulfill({ json: { build_id: "test" } }));
  await page.route("**/api/client-config", (r) => r.fulfill({ json: {} }));
  await page.route("**/api/push/vapid-public-key", (r) => r.fulfill({ status: 501, json: { error: "not configured" } }));
  await page.route("**/api/mcp-servers", (r) =>
    r.fulfill({
      json: {
        servers: [
          { name: "gmail", display_name: "Gmail", description: "Read and search mail", enabled: true, tools: [], tool_count: 3 },
          { name: "dealdesk", display_name: "Deal Desk", description: "PMP deal management", enabled: false, tools: [], tool_count: 5 },
          { name: "trade", display_name: "Trade Desk", description: "DSP campaigns", status: "needs_setup", tools: [], tool_count: 0 },
        ],
      },
    }),
  );
  await page.route("**/api/memories", (r) => {
    if (r.request().method() === "POST") {
      record(r);
      return r.fulfill({ json: { id: "m1", content: "x" } });
    }
    return r.fulfill({ json: { memories: [{ id: "m0", content: "Report money in EUR." }] } });
  });
  await page.route("**/api/memories/*", (r) => {
    record(r);
    return r.fulfill({ json: { id: "m1" } });
  });
  await page.route("**/api/patrols", (r) => r.fulfill({ json: { patrols } }));
  await page.route("**/api/me", (r) => r.fulfill({ json: { email: "e2e@example.com", role: "member" } }));
  await page.route("**/api/personas", (r) =>
    r.fulfill({ json: { personas: ["assistant", "trader"], default: "assistant", user_personas: [] } }),
  );
  await page.route("**/api/conversations", (r) => {
    // The sidebar on every page reads the person's chats (none here); the
    // wizard's POST creates the patrol's chat.
    if (r.request().method() === "GET") return r.fulfill({ json: { conversations: [] } });
    record(r);
    return r.fulfill({ json: { id: "conv-9" } });
  });
  await page.route("**/api/conversations?*", (r) => r.fulfill({ json: { conversations: [] } }));
  await page.route("**/api/conversations/order", (r) => r.fulfill({ json: { orders: {} } }));
  await page.route("**/api/projects", (r) => r.fulfill({ json: { projects: [] } }));
  await page.route("**/api/server-config", (r) =>
    r.fulfill({ json: { lockdown_available: false, lockdown_only: false, lockdown_allowed_models: [] } }),
  );
  await page.route("**/api/sidebar", (r) => r.fulfill({ json: { layout: null, workspace_default: null } }));
  await page.route("**/api/conversations/conv-9/**", (r) => {
    record(r);
    const path = new URL(r.request().url()).pathname;
    if (path.endsWith("/schedules")) return r.fulfill({ json: { schedule: { id: "s-1" } } });
    return r.fulfill({ json: {} });
  });
}

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

test("the Launchpad walks from nothing to a launched patrol", async ({ page }) => {
  const calls: Call[] = [];
  await mockShell(page, calls);
  await page.goto("/help");

  // "New patrol" in the sidebar's + menu, on a page that is not Chat.
  const plus = page.getByTestId("new-menu-button");
  await expect(plus).toBeVisible({ timeout: 15_000 });
  await plus.click();
  await page.getByTestId("new-menu-patrol").click();

  const dialog = page.getByRole("dialog", { name: "Patrol Launchpad" });
  await expect(dialog).toBeVisible();
  await expect(dialog.getByTestId("launchpad-mind")).toBeVisible();
  await dialog.getByTestId("launchpad-next").click();
  await expect(dialog.getByText("2 tools ready")).toBeVisible();
  await dialog.getByTestId("launchpad-next").click();

  await expect(dialog.getByTestId("launchpad-tool-gmail")).toBeChecked();
  await dialog.getByTestId("launchpad-tool-dealdesk").check();
  await dialog.getByTestId("launchpad-next").click();

  await dialog.getByRole("button", { name: /Never send an email/ }).click();
  await dialog.getByTestId("launchpad-memory-add").click();
  await expect.poll(() => calls.filter((c) => c.url === "/api/memories/m1").length).toBe(1);
  await dialog.getByTestId("launchpad-next").click();

  await dialog.getByTestId("launchpad-goal-deals").click();
  await dialog.getByTestId("launchpad-goal-spend").click();
  await dialog.getByTestId("launchpad-next").click();

  await dialog.getByTestId("launchpad-cadence-twice-daily").click();
  await dialog.getByTestId("launchpad-next").click();

  await expect(dialog.getByTestId("launchpad-title")).toHaveValue("Deals & spend patrol");
  await dialog.getByTestId("launchpad-launch").click();
  await expect(dialog.getByTestId("launchpad-done")).toBeVisible();
  await expect(dialog.getByText(/Next rung of the ladder/)).toBeVisible();

  const writes = calls.filter((c) => c.method === "POST" && !c.url.startsWith("/api/memories")).map((c) => c.url);
  expect(writes).toEqual([
    "/api/conversations",
    "/api/conversations/conv-9/mcp-servers",
    "/api/conversations/conv-9/schedules",
    "/api/conversations/conv-9/schedules/s-1/run-now",
  ]);
  const sched = calls.find((c) => c.url.endsWith("/schedules"))?.body as Record<string, unknown>;
  // The chat is new, so its patrol is added, never one set there meanwhile
  // changed in place.
  expect(sched).toMatchObject({ cron: "0 9,16 * * 1-5", auto_approve: false, allow_multiple: true });
});

test("?launchpad=1 opens the Launchpad directly", async ({ page }) => {
  await mockShell(page, []);
  await page.goto("/help?launchpad=1");
  await expect(page.getByRole("dialog", { name: "Patrol Launchpad" })).toBeVisible({ timeout: 15_000 });
  await expect(page).toHaveURL(/\/help$/);
});

// The whole wizard by keyboard alone, with no mouse: after every key the
// focus is inside the dialog (it used to fall to the page behind it, e.g.
// with Enter on Next from Rules, where Watch's Next turns disabled), each
// step starts with the focus on its heading, the rhythm cards are one radio
// group, and every step passes axe.
test("the Launchpad works by keyboard alone, and the focus never leaves it", async ({ page }) => {
  const calls: Call[] = [];
  await mockShell(page, calls);
  await page.goto("/help?launchpad=1");
  const dialog = page.getByRole("dialog", { name: "Patrol Launchpad" });
  await expect(dialog.getByTestId("launchpad-mind")).toBeVisible({ timeout: 15_000 });
  await expect.poll(() => dialog.evaluate((el) => getComputedStyle(el).opacity)).toBe("1");

  const focusInDialog = () =>
    page.evaluate(() => {
      const panel = document.querySelector('[data-testid="patrol-launchpad"]');
      const active = document.activeElement;
      return panel !== null && active !== null && active !== document.body && panel.contains(active);
    });
  const press = async (key: string) => {
    await page.keyboard.press(key);
    expect(await focusInDialog(), `the focus left the dialog after ${key}`).toBe(true);
  };
  // Tab (and only Tab) until the control has the focus.
  const tabTo = async (target: Locator) => {
    for (let i = 0; i < 40; i++) {
      if (await target.evaluate((el) => el === document.activeElement)) return;
      await press("Tab");
    }
    throw new Error(`Tab never reached ${target}`);
  };
  const expectHeading = async (title: string) => {
    await expect(dialog.getByRole("heading", { level: 3, name: title })).toBeFocused();
    expect(await focusInDialog()).toBe(true);
  };
  const axe = async (step: string) => {
    const results = await new AxeBuilder({ page })
      .include('[data-testid="patrol-launchpad"]')
      .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"])
      .analyze();
    const summary = results.violations.map(
      (v) => `${step}: ${v.id} (${v.impact}): ${v.help} — ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`,
    );
    expect(summary, summary.join("\n")).toEqual([]);
  };
  const next = dialog.getByTestId("launchpad-next");

  await axe("why");
  await tabTo(next);
  await press("Enter");
  await expectHeading("Five steps, about two minutes");
  await axe("welcome");
  await tabTo(next);
  await press("Enter");

  await expectHeading("Hook up your tools");
  await expect(dialog.getByTestId("launchpad-tool-gmail")).toBeChecked();
  await axe("tools");
  await tabTo(dialog.getByTestId("launchpad-tool-dealdesk"));
  await press("Space");
  await expect(dialog.getByTestId("launchpad-tool-dealdesk")).toBeChecked();
  await tabTo(next);
  await press("Enter");

  await expectHeading("Set your ground rules");
  await axe("rules");
  await tabTo(dialog.getByRole("button", { name: /Never send an email/ }));
  await press("Enter");
  const save = dialog.getByTestId("launchpad-memory-add");
  await tabTo(save);
  await press("Enter");
  await expect.poll(() => calls.filter((c) => c.url === "/api/memories/m1").length).toBe(1);
  // Saved, Save is greyed out (nothing left to save) and still has the focus.
  await expect(save).toHaveAttribute("aria-disabled", "true");
  await expect(save).toBeFocused();
  // The finding: Enter on Next from Rules lands on Watch, whose Next is
  // disabled until something is picked.
  await tabTo(next);
  await press("Enter");
  await expectHeading("What should it keep an eye on?");
  await expect(next).toBeDisabled();
  await axe("watch");
  await tabTo(dialog.getByTestId("launchpad-goal-deals"));
  await press("Space");
  await expect(dialog.getByTestId("launchpad-goal-deals")).toHaveAttribute("aria-pressed", "true");
  // Next fades in from its disabled opacity; axe on the next step must not
  // measure it mid-fade (see the axe test below).
  await expect.poll(() => next.evaluate((el) => getComputedStyle(el).opacity)).toBe("1");
  await tabTo(next);
  await press("Enter");

  await expectHeading("How often should it patrol?");
  await axe("schedule");
  // The rhythm cards are one Tab stop, the checked card; the arrows move it.
  const rhythm = dialog.getByRole("radiogroup", { name: "Patrol rhythm" });
  await tabTo(rhythm.getByRole("radio", { name: /Weekday mornings/ }));
  await press("ArrowRight");
  const twice = rhythm.getByRole("radio", { name: /Twice a workday/ });
  await expect(twice).toBeFocused();
  await expect(twice).toHaveAttribute("aria-checked", "true");
  await press("Tab");
  await expect(dialog.getByTestId("launchpad-cadence-custom")).toBeFocused();
  // Back and forward again: Back puts the focus on Watch's heading.
  await tabTo(dialog.getByTestId("launchpad-back"));
  await press("Enter");
  await expectHeading("What should it keep an eye on?");
  await tabTo(next);
  await press("Enter");
  await expectHeading("How often should it patrol?");
  await tabTo(next);
  await press("Enter");

  await expectHeading("Ready for launch");
  await axe("launch");
  await tabTo(dialog.getByTestId("launchpad-launch"));
  await press("Enter");
  await expect(dialog.getByTestId("launchpad-done")).toBeVisible();
  await expect(dialog.getByTestId("launchpad-open")).toBeFocused();
  expect(await focusInDialog()).toBe(true);
  await axe("done");
  const sched = calls.find((c) => c.url.endsWith("/schedules"))?.body as Record<string, unknown>;
  expect(sched).toMatchObject({ cron: "0 9,16 * * 1-5" });
});

for (const scheme of ["light", "dark"] as const) {
  test.describe(`${scheme} theme`, () => {
    test.use({ colorScheme: scheme });

    test("the Launchpad has no axe violations", async ({ page }) => {
      await mockShell(page, []);
      await page.goto("/help?launchpad=1");
      const dialog = page.getByRole("dialog", { name: "Patrol Launchpad" });
      await expect(dialog.getByTestId("launchpad-mind")).toBeVisible({ timeout: 15_000 });
      // Visible can still mean mid-fade. Axe must measure the settled panel,
      // otherwise its entrance opacity blends text with the scrim behind it.
      await expect
        .poll(() => dialog.evaluate((el) => getComputedStyle(el).opacity))
        .toBe("1");
      const steps = ["why", "welcome", "tools", "rules", "watch", "schedule"];
      for (const step of steps) {
        await expect(dialog.getByTestId(`launchpad-step-${step}`)).toBeVisible();
        if (step === "watch") {
          await dialog.getByTestId("launchpad-goal-inbox").click();
          // Picking a goal enables Next, whose opacity then transitions from
          // the disabled 0.5 to 1. Axe measured mid-fade reads a contrast
          // failure no one ever sees at rest, so wait for the settled state.
          const nextButton = dialog.getByTestId("launchpad-next");
          await expect(nextButton).toBeEnabled();
          await expect
            .poll(() => nextButton.evaluate((el) => getComputedStyle(el).opacity))
            .toBe("1");
        }
        const results = await new AxeBuilder({ page })
          .include('[data-testid="patrol-launchpad"]')
          .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"])
          .analyze();
        const summary = results.violations.map(
          (v) => `${step}: ${v.id} (${v.impact}): ${v.help} — ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`,
        );
        expect(summary, summary.join("\n")).toEqual([]);
        await dialog.getByTestId("launchpad-next").click();
      }
      await expect(dialog.getByTestId("launchpad-step-launch")).toBeVisible();
      const results = await new AxeBuilder({ page })
        .include('[data-testid="patrol-launchpad"]')
        .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"])
        .analyze();
      expect(results.violations.map((v) => `launch: ${v.id}: ${v.help}`)).toEqual([]);
    });
  });
}

test("with patrols already running, the Patrols page lists them and offers the guided setup", async ({ page }) => {
  await mockShell(page, [], [
    { id: "s1", conversation_id: "c1", title: "Deal sweep", conversation_title: "Deals chat", cron: "0 8 * * 1-5", status: "active" },
    { id: "s2", conversation_id: "c2", title: "Inbox triage", conversation_title: "Inbox triage", cron: "0 */2 * * *", status: "paused" },
  ]);
  await page.goto("/help");
  // Patrols is a page now (it was a menu): the sidebar's row leads to it.
  await page.getByTestId("nav-to-patrols").click();
  await expect(page).toHaveURL(/\/patrols$/);
  const cards = page.getByTestId("patrol-card");
  await expect(cards).toHaveCount(2, { timeout: 15_000 });
  await expect(page.getByTestId("patrols-count")).toHaveText("2 patrols");
  await expect(cards.nth(0)).toContainText("Deal sweep");
  await expect(cards.nth(0)).toContainText("Deals chat");
  await expect(page.locator('[data-patrol-id="s2"]').getByTestId("patrol-next")).toHaveText("paused");
  // Listing them starts nothing: the wizard opens only when asked for.
  await expect(page.getByRole("dialog", { name: "Patrol Launchpad" })).toHaveCount(0);
  // New patrol opens the short form in the page; the wizard is one press on.
  await page.getByTestId("patrols-new").click();
  await page.getByTestId("patrols-guided").click();
  await expect(page.getByRole("dialog", { name: "Patrol Launchpad" })).toBeVisible();
});

test("a long list of patrols scrolls in the page, with New patrol always in reach", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 520 });
  const many = Array.from({ length: 40 }, (_, i) => ({
    id: `s${i}`, conversation_id: `c${i}`, title: `Patrol ${i}`, conversation_title: "x", cron: "0 8 * * *", status: "active",
  }));
  await mockShell(page, [], many);
  await page.goto("/patrols");
  const cards = page.getByTestId("patrol-card");
  await expect(cards).toHaveCount(40, { timeout: 15_000 });
  // The list is the page's to scroll (it was a menu that had to fit the
  // window): the header and its New patrol button stay put above it.
  const newPatrol = page.getByTestId("patrols-new");
  await expect(newPatrol).toBeInViewport();
  await cards.last().scrollIntoViewIfNeeded();
  await expect(cards.last()).toBeInViewport();
  await expect(newPatrol).toBeInViewport();
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  expect(overflow).toBeLessThanOrEqual(1);
  // Search narrows it.
  await page.getByTestId("patrols-search").fill("Patrol 37");
  await expect(cards).toHaveCount(1);
  await expect(page.getByTestId("patrols-count")).toHaveText("1 of 40");
});

test("on a phone, closing the wizard puts the focus on the visible Open sidebar button", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await mockShell(page, []);
  await page.goto("/help");
  await page.getByRole("button", { name: "Open sidebar", exact: true }).click();
  await page.getByTestId("new-menu-button").click();
  await page.getByTestId("new-menu-patrol").click(); // the wizard opens, the drawer closes
  const dialog = page.getByRole("dialog", { name: "Patrol Launchpad" });
  await expect(dialog).toBeVisible({ timeout: 15_000 });
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Open sidebar", exact: true })).toBeFocused();
});
