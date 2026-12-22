import { test, expect } from "@playwright/test";
import type { BrowserContext, Locator, Page, Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { loginViaCookie } from "./_session";
import { mockShellBasics } from "./_mocks";

// FU-85 (QA #2102): toasts are on the toast layer, above every dialog. A toast
// up when a dialog opened lay over it (on a phone over the dialog's close
// button), and its own close button was out of the keyboard's reach, behind
// the dialog's Tab trap. A failed connection sign-in left one on Settings →
// Connections that stayed until it was dismissed, which on a phone also lay
// over the top bar's "Open sidebar". (With motion, the settings section's
// entrance animation made a stacking context that held a toast under a
// dialog portalled to the page body, the dialog's own toast included.)
//
// Now the failed sign-in is a notice at the top of the page, in the reading
// and tab order; a toast up when a dialog, or the phone drawer, opens waits
// behind it and comes back when it closes; and a dialog's own toast is drawn
// over it.

const ACCESS_DENIED =
  "Access wasn’t granted: the sign-in was cancelled, or the service refused it. To connect, sign in again and allow access. If you can’t, tell your administrator.";

// Enough workspace connectors for the "Show all" popup, and for it to be as
// tall as the screen lets it be.
const bundled = Array.from({ length: 10 }, (_, i) => ({
  name: `workspace-source-${i + 1}`,
  display_name: `Workspace source ${i + 1}`,
  description: "Reads the reports and records this workspace keeps for its team.",
  tool_count: 3,
  optional: true,
}));

// Microsoft 365, not set up yet: adding it opens the Entra app setup dialog.
const ms365 = {
  name: "microsoft-365",
  display_name: "Microsoft 365",
  description: "Mail, calendar and files.",
  url: "",
  vendor: "Microsoft",
  provenance: "official",
  category: "productivity",
  auth: "oauth",
};

async function mockConnections(page: Page) {
  await mockShellBasics(page);
  await page.route("**/api/mcp-servers", (r: Route) => r.fulfill({ json: { servers: [] } }));
  // Reading the choices works; saving one fails.
  await page.route("**/api/connector-prefs**", (r: Route) =>
    r.request().method() === "GET"
      ? r.fulfill({ json: { prefs: [] } })
      : r.fulfill({ status: 500, body: "db locked" }),
  );
  await page.route("**/api/mcp-catalog", (r: Route) =>
    r.fulfill({
      json: {
        bundled,
        third_party: [ms365],
        remote_mcp_enabled: true,
        ms365_config: {
          configured: false,
          source: "none",
          can_edit: true,
          authorize_redirect_uri: "https://fleet.example.test/api/mcp/oauth/callback",
        },
      },
    }),
  );
  await page.route("**/api/mcp/ms365-config", (r: Route) =>
    r.fulfill({ status: 500, body: "settings store unavailable" }),
  );
  await page.route("**/api/remote-mcp-servers", (r: Route) =>
    r.fulfill({ json: { servers: [], shares: {}, shared_with_me: [] } }),
  );
}

// What the point at the centre of `box` hits, and whether that is inside
// `selector`.
async function hitAtCentre(
  page: Page,
  box: { x: number; y: number; width: number; height: number } | null,
  selector: string,
) {
  expect(box).not.toBeNull();
  return page.evaluate(
    ({ x, y, selector }) => {
      const el = document.elementFromPoint(x, y);
      return {
        inside: Boolean(el?.closest(selector)),
        what: el ? `${el.tagName.toLowerCase()}.${String(el.className).slice(0, 80)}` : "nothing",
      };
    },
    { x: box!.x + box!.width / 2, y: box!.y + box!.height / 2, selector },
  );
}

const pageToast = (page: Page) => page.locator(".toast").filter({ hasText: "db locked" });
// Gone at once, not once its 6 s are up.
const HIDDEN_AT_ONCE = { timeout: 1000 };

// A failed save on the page itself (not in a dialog): a toast for 6 s.
async function failASaveOnThePage(page: Page) {
  await page.getByTestId("bundled-card-workspace-source-1").getByRole("switch").first().click();
  await expect(pageToast(page)).toBeVisible();
}

test.describe("a failed sign-in, on a phone", () => {
  test.use({ viewport: { width: 320, height: 640 }, reducedMotion: "reduce" });

  test("is a notice at the top of the page, under nothing and over nothing", async ({ page, context }) => {
    await loginViaCookie(context);
    await mockConnections(page);
    await page.goto("/settings/connections?error=access_denied");

    const notice = page.getByTestId("connections-callback-error");
    await expect(notice).toBeVisible({ timeout: 15_000 });
    await expect(notice).toHaveText(ACCESS_DENIED);
    await expect(notice).toHaveAttribute("role", "alert");
    await expect(page.locator(".toast")).toHaveCount(0);

    // The top bar's menu button is not covered.
    const menu = page.getByRole("button", { name: "Open sidebar" });
    const menuHit = await hitAtCentre(page, await menu.boundingBox(), 'button[aria-label="Open sidebar"]');
    expect(menuHit.inside, `"Open sidebar"'s centre hits ${menuHit.what}`).toBe(true);

    await page.getByRole("button", { name: `Show all (${bundled.length})` }).click();
    const dialog = page.getByRole("dialog", { name: "Included with your workspace" });
    await expect(dialog).toBeVisible();
    // The popup is about its own list: it does not repeat the sign-in error.
    await expect(dialog.getByRole("alert")).toHaveCount(0);
    const close = dialog.getByRole("button", { name: "Close", exact: true });
    const closeHit = await hitAtCentre(page, await close.boundingBox(), '[role="dialog"] button[aria-label="Close"]');
    expect(closeHit.inside, `the close button's centre hits ${closeHit.what}`).toBe(true);

    // Tab stays in the dialog and never lands on a control drawn outside it.
    for (let i = 0; i < 40; i++) {
      await page.keyboard.press("Tab");
      expect(await page.evaluate(() => Boolean(document.activeElement?.closest('[role="dialog"]')))).toBe(true);
    }
    await expect(async () => {
      const results = await new AxeBuilder({ page })
        .include('[role="dialog"]')
        .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"])
        .analyze();
      expect(results.violations.map((v) => v.id)).toEqual([]);
    }).toPass({ timeout: 10_000 });

    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(notice).toBeVisible();

    // The notice comes before the page's controls: from "Show all", where
    // focus went back, Shift+Tab reaches its close button.
    const dismiss = notice.getByRole("button", { name: "Dismiss notification" });
    let reached = false;
    for (let i = 0; i < 60 && !reached; i++) {
      await page.keyboard.press("Shift+Tab");
      reached = await dismiss.evaluate((el) => el === document.activeElement);
    }
    expect(reached, "Shift+Tab reaches the notice's close button").toBe(true);
    await page.keyboard.press("Enter");
    await expect(notice).toHaveCount(0);
    // The keyboard goes on from the page, not from the top of the document.
    expect(await page.evaluate(() => Boolean(document.activeElement?.closest("main")))).toBe(true);
  });
});

for (const reducedMotion of ["reduce", "no-preference"] as const) {
  test.describe(`a toast and a dialog opened after it, on a phone, reduced motion: ${reducedMotion}`, () => {
    test.use({ viewport: { width: 320, height: 640 }, reducedMotion });

    test("the toast waits behind the dialog and comes back when it closes", async ({ page, context }) => {
      await loginViaCookie(context);
      await mockConnections(page);
      await page.goto("/settings/connections");
      await failASaveOnThePage(page);

      await page.getByRole("button", { name: `Show all (${bundled.length})` }).click();
      const dialog = page.getByRole("dialog", { name: "Included with your workspace" });
      await expect(dialog).toBeVisible();
      await expect(pageToast(page)).toHaveCount(0, HIDDEN_AT_ONCE);
      // The page's failure is not the popup's either.
      await expect(dialog.getByRole("alert")).toHaveCount(0);
      const close = dialog.getByRole("button", { name: "Close", exact: true });
      const hit = await hitAtCentre(page, await close.boundingBox(), '[role="dialog"] button[aria-label="Close"]');
      expect(hit.inside, `the close button's centre hits ${hit.what}`).toBe(true);

      // A failure in the popup is said once, in the popup.
      await dialog.getByRole("switch").first().click();
      await expect(dialog.getByRole("alert")).toHaveText("db locked");
      await expect(page.getByRole("alert").filter({ hasText: "db locked" })).toHaveCount(1);

      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
      // An error keeps its time while it waits: it is back.
      await expect(pageToast(page)).toBeVisible();
      await pageToast(page).getByRole("button", { name: "Dismiss notification" }).focus();
      await page.keyboard.press("Enter");
      await expect(pageToast(page)).toHaveCount(0);
    });
  });
}

test.describe("a dialog's own toast, with motion", () => {
  test.use({ viewport: { width: 1280, height: 800 }, reducedMotion: "no-preference" });

  // The Microsoft 365 setup dialog says a failed save only in a toast, and
  // stays open. With motion (the default), the settings section's entrance
  // animation made a stacking context that held that toast under the
  // dialog's scrim: the failure said nothing on screen.
  test("a toast raised in a dialog is drawn over it", async ({ page, context }) => {
    await loginViaCookie(context);
    await mockConnections(page);
    await page.goto("/settings/connections");
    await page.getByTestId("dir-add-microsoft-365").click();
    const dialog = page.getByRole("dialog", { name: "Set up Microsoft 365" });
    await expect(dialog).toBeVisible();
    await dialog.getByTestId("ms365-client-id-input").fill("00000000-0000-0000-0000-000000000000");
    await dialog.getByTestId("ms365-save-config-btn").click();

    const toast = page.locator(".toast").filter({ hasText: "settings store unavailable" });
    await expect(toast).toBeVisible();
    const hit = await hitAtCentre(page, await toast.boundingBox(), ".toast");
    expect(hit.inside, `the toast's centre hits ${hit.what}`).toBe(true);
    await expect(dialog).toBeVisible();
  });
});

test.describe("the phone drawer and a window made wider", () => {
  test.use({ viewport: { width: 390, height: 760 }, reducedMotion: "reduce" });

  // FU-85 review: the drawer stays open when the window gets wider (a phone
  // turned on its side), where it is no longer a drawer, and a toast waited
  // behind it for good.
  test("a toast waits behind the drawer only while it is one", async ({ page, context }) => {
    await loginViaCookie(context);
    await mockConnections(page);
    await page.goto("/settings/connections");
    await failASaveOnThePage(page);

    const menu = page.getByRole("button", { name: "Open sidebar" });
    await menu.focus();
    await page.keyboard.press("Enter");
    await expect(pageToast(page)).toHaveCount(0, HIDDEN_AT_ONCE);

    await page.setViewportSize({ width: 844, height: 390 });
    await expect(pageToast(page)).toBeVisible();
    await page.setViewportSize({ width: 1280, height: 800 });
    await expect(pageToast(page)).toBeVisible();

    // Narrow again, the drawer is still open, and the toast waits again.
    await page.setViewportSize({ width: 390, height: 760 });
    await expect(pageToast(page)).toHaveCount(0, HIDDEN_AT_ONCE);
    await page.keyboard.press("Escape");
    await expect(pageToast(page)).toBeVisible();
  });
});

test.describe("the 640–900px overlay and a window made narrower", () => {
  test.use({ viewport: { width: 768, height: 900 }, reducedMotion: "reduce" });

  // FU-85, Codex: the overlay stays expanded when the window gets narrower
  // than sm, where it is not shown (the phone drawer, closed, is what is on
  // screen instead). A toast waited behind it for good.
  test("a toast waits behind the overlay only while it is shown", async ({ page, context }) => {
    await loginViaCookie(context);
    await mockConnections(page);
    await page.goto("/settings/connections");
    await failASaveOnThePage(page);

    await page.getByRole("button", { name: "Expand sidebar" }).click();
    await expect(page.getByRole("button", { name: "Close navigation" })).toBeVisible();
    await expect(pageToast(page)).toHaveCount(0, HIDDEN_AT_ONCE);

    await page.setViewportSize({ width: 390, height: 760 });
    await expect(pageToast(page)).toBeVisible();

    // Wider again, the overlay is back, and the toast waits again.
    await page.setViewportSize({ width: 768, height: 900 });
    await expect(page.getByRole("button", { name: "Close navigation" })).toBeVisible();
    await expect(pageToast(page)).toHaveCount(0, HIDDEN_AT_ONCE);
    await page.keyboard.press("Escape");
    await expect(pageToast(page)).toBeVisible();
  });
});

// FU-85 review: the task log viewer's finished record and its live view are
// two components drawing one dialog, which keeps its place on the dialog
// stack when one replaces the other. Here the run starts while the record's
// delete confirm is open, so the live view is drawn under the confirm. It
// took the focus out of the confirm (Enter would then press the live view's
// Stop), and because its key listener now came after the confirm's, one
// Escape closed the confirm and then, the confirm gone, the viewer too. This
// needs a real browser: React commits the confirm's close between the two
// listeners only there.
const TASK_ID = "11111111-1111-1111-1111-111111111111";

function mockOrchestrator(page: Page, state: { running: boolean }) {
  return page.route("**/api/orchestrator/**", async (route: Route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/orchestrator", "");
    const method = route.request().method();
    const task = {
      id: TASK_ID,
      prompt: "Run the optimization protocol",
      status: state.running ? "running" : "success",
      created_at: new Date().toISOString(),
      agent_session_id: "sess-1",
      created_by_username: "e2e",
    };
    if (path === "/me") return route.fulfill({ json: { authenticated: true, username: "e2e" } });
    if (path === "/stats")
      return route.fulfill({ json: { pending_tasks: 0, running_tasks: 1, completed_tasks_today: 1, failed_tasks_today: 0 } });
    if (path === "/mcp-servers") return route.fulfill({ json: { servers: [] } });
    if (path === "/config") return route.fulfill({ json: { timezone: "America/New_York" } });
    if (path === "/tasks" && method === "GET")
      return route.fulfill({ json: { data: [task], total: 1, limit: 20, offset: 0 } });
    if (path === `/tasks/${TASK_ID}/rerun` && method === "POST") {
      state.running = true;
      return route.fulfill({ json: { ...task, id: "99999999-9999-4999-8999-999999999999", status: "pending" } });
    }
    // Held open: the live view stays.
    if (path === `/tasks/${TASK_ID}/stream`) return new Promise<void>(() => {});
    if (path === `/tasks/${TASK_ID}`) return route.fulfill({ json: task });
    if (path.startsWith("/logs/") && path.endsWith("/history")) return route.fulfill({ json: { entries: [] } });
    if (path.startsWith("/logs/"))
      return route.fulfill({
        json: { id: "sess-1", title: "Optimization run", messages: [{ id: "m1", role: "user", content: "Run" }] },
      });
    return route.fulfill({ json: {} });
  });
}

test.describe("the task log viewer drawn again", () => {
  test.use({ viewport: { width: 1280, height: 800 }, reducedMotion: "reduce" });

  test("Resubmit's toast stays on screen when the live view takes over", async ({ page, context }) => {
    await loginViaCookie(context);
    const state = { running: false };
    await mockOrchestrator(page, state);
    await page.goto("/orchestrator");
    await page.locator("#tasksTable").getByText("Run the optimization protocol").click();
    await expect(page.getByRole("dialog", { name: "Task Logs" })).toBeVisible();
    await page.getByTestId("resubmit-task-button").click();
    const toast = page.locator(".toast").filter({ hasText: "Resubmitted as task" });
    await expect(toast).toBeVisible();
    await expect(page.getByRole("dialog", { name: "Live task activity" })).toBeVisible({ timeout: 10_000 });
    await expect(toast).toBeVisible(HIDDEN_AT_ONCE);
  });

  // Opens the record, its delete confirm, and has the run start under it.
  async function confirmOverTheLiveView(page: Page, context: BrowserContext) {
    await loginViaCookie(context);
    const state = { running: false };
    await mockOrchestrator(page, state);
    await page.goto("/orchestrator");
    await page.locator("#tasksTable").getByText("Run the optimization protocol").click();
    await expect(page.getByRole("dialog", { name: "Task Logs" })).toBeVisible();
    await page.getByTestId("delete-task-button").click();
    const confirm = page.getByRole("dialog", { name: "Delete task" });
    await expect(confirm).toBeVisible();

    // The board's next read (it polls) finds the task running again.
    state.running = true;
    const live = page.getByRole("dialog", { name: "Live task activity" });
    await expect(live).toBeVisible({ timeout: 15_000 });
    await expect(confirm).toBeVisible();
    return { confirm, live };
  }

  // The confirm gives the focus back to the record's Delete button, which
  // went away with the record. The live view, on top again, takes it rather
  // than the page behind it.
  async function expectFocusIn(page: Page, live: Locator) {
    await expect
      .poll(
        () =>
          live.evaluate(
            (el) => document.activeElement !== document.body && el.contains(document.activeElement),
          ),
        { message: "the focus is in the live view, not on the page", timeout: 1000 },
      )
      .toBe(true);
  }

  test("under a confirm: the confirm keeps the focus, and one Escape closes the confirm only", async ({ page, context }) => {
    const { confirm, live } = await confirmOverTheLiveView(page, context);
    expect(
      await page.evaluate(() => document.activeElement?.closest('[role="dialog"]')?.getAttribute("aria-label")),
      "the focus stays in the confirm",
    ).toBe("Delete task");

    await page.keyboard.press("Escape");
    await expect(confirm).toHaveCount(0);
    await expectFocusIn(page, live);
    // Give a second close the time it took before.
    await page.waitForTimeout(300);
    await expect(live).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(live).toHaveCount(0);
  });

  test("under a confirm: Cancel leaves the focus in the live view", async ({ page, context }) => {
    const { confirm, live } = await confirmOverTheLiveView(page, context);
    await confirm.getByRole("button", { name: "Cancel" }).click();
    await expect(confirm).toHaveCount(0);
    await expectFocusIn(page, live);
    await page.keyboard.press("Escape");
    await expect(live).toHaveCount(0);
  });
});
