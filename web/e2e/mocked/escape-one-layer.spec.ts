import { test, expect, type Locator, type Page, type Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { fulfillRecordedTurn, mockChatBoot } from "./_mocks";

// One Escape closes one layer: the one on top (docs/WEB-UI-RULES.md,
// "Keyboard and focus"). A menu, popover or panel opened from a sidebar that floats over
// the page (the drawer over a dashboard, the phone drawer, the 640–900px
// overlay) closes on its own, and the sidebar under it stays open with the
// focus back on the control that opened the layer. The next Escape closes the
// sidebar. Before this, chat's catch-all Escape shortcut also ran for the
// Escape a menu or panel had already used, and closed the sidebar behind it
// (over a dashboard, a panel button's Escape even left dashboard view).
//
// Every case below runs on each sidebar: that table is the lasting check that
// a new layer, or a new Escape handler under one, keeps to the rule.

const CONVERSATIONS = [
  { id: "c1", title: "Q3 pipeline review", pinned: true },
  { id: "c2", title: "Revenue board" },
  { id: "c3", title: "Scratch notes", temporary: true },
];

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

async function boot(
  page: Page,
  width: number,
  path: string,
  routes?: (page: Page) => Promise<unknown>,
  conversations = CONVERSATIONS,
) {
  await page.setViewportSize({ width, height: 860 });
  await mockChatBoot(page, { conversations });
  await page.route("**/api/me", (r: Route) => r.fulfill({ json: { email: "e2e@example.com", role: "member" } }));
  await page.route("**/api/projects", (r: Route) => r.fulfill({ json: { projects: [] } }));
  await page.route("**/api/sidebar", (r: Route) =>
    r.request().method() === "GET"
      ? r.fulfill({ json: { layout: null, workspace_default: null } })
      : r.fulfill({ json: { layout: r.request().postDataJSON() } }),
  );
  // A test's own routes go last: Playwright asks the latest first.
  await routes?.(page);
  await page.goto(path);
}

const aside = (page: Page) => page.getByRole("complementary", { name: "Primary navigation" });

type Drawer = {
  name: string;
  width: number;
  path: string;
  open: (page: Page) => Promise<void>;
  // Resolves once the sidebar is open (or closed) and, over a dashboard, the
  // view is still on.
  expectOpen: (page: Page, open: boolean) => Promise<void>;
};

const DRAWERS: Drawer[] = [
  {
    name: "the sidebar over a dashboard",
    width: 1360,
    path: "/chat?c=c2",
    open: async (page) => {
      await page.getByTestId("dashboard-enter").click();
      await expect(page.getByTestId("dashboard-hud")).toBeVisible();
      await page.getByTestId("rail-expand").click();
      await expect(page.getByTestId("dashboard-rail-scrim")).toBeVisible();
      // The drawer's own first move (to the gear) comes a frame after it
      // opens: wait for it, so it cannot land after the test's own.
      await expect(page.getByTestId("customize-sidebar-button")).toBeFocused();
    },
    expectOpen: async (page, open) => {
      await expect(page.getByTestId("dashboard-rail-scrim")).toHaveCount(open ? 1 : 0);
      await expect(page.getByTestId("dashboard-hud")).toBeVisible();
    },
  },
  {
    name: "the phone drawer",
    width: 390,
    path: "/chat",
    open: async (page) => {
      await page.getByRole("button", { name: "Open sidebar", exact: true }).click();
      await expect.poll(async () => (await aside(page).boundingBox())?.x).toBe(0);
      await expect(aside(page).locator(":focus")).toHaveCount(1);
    },
    expectOpen: async (page, open) => {
      if (open) await expect(aside(page)).toHaveAttribute("data-drawer-open", "true");
      else await expect(aside(page)).not.toHaveAttribute("data-drawer-open");
    },
  },
  {
    name: "the overlay sidebar",
    width: 800,
    path: "/chat",
    open: async (page) => {
      await page.getByRole("button", { name: "Expand sidebar", exact: true }).click();
      await expect(page.getByRole("button", { name: "Collapse sidebar", exact: true })).toBeVisible();
      await expect.poll(async () => (await aside(page).boundingBox())?.width ?? 0).toBeGreaterThan(200);
    },
    expectOpen: async (page, open) => {
      await expect(page.getByRole("button", { name: open ? "Collapse sidebar" : "Expand sidebar", exact: true })).toBeVisible();
    },
  },
];

type Layer = {
  name: string;
  // Opens the layer from inside the open sidebar, moves the focus where the
  // case puts it, and returns the test id (or role) of the control the focus
  // must come back to.
  open: (page: Page) => Promise<{ isOpen: () => Promise<void>; isClosed: () => Promise<void>; opener: string | Locator }>;
};

const panel = (page: Page) => page.getByTestId("sidebar-customizer");

async function openPanelFromAccountMenu(page: Page) {
  await page.getByTestId("account-menu-button").click();
  await page.getByTestId("customize-sidebar").click();
  await expect(panel(page)).toBeVisible();
}

async function openPanelFromGear(page: Page) {
  await page.getByTestId("customize-sidebar-button").click();
  await expect(page.getByTestId("customize-popover")).toBeVisible();
  await page.getByTestId("customize-popover").getByRole("button", { name: "More options" }).click();
  await expect(panel(page)).toBeVisible();
}

const panelState = (page: Page) => ({
  isOpen: () => expect(panel(page)).toBeVisible(),
  isClosed: () => expect(panel(page)).toHaveCount(0),
});

const LAYERS: Layer[] = [
  {
    name: "the account menu",
    open: async (page) => {
      await page.getByTestId("account-menu-button").click();
      const menu = page.getByRole("menu", { name: "Account" });
      await expect(menu).toBeVisible();
      await expect(menu.locator(":focus")).toHaveCount(1);
      return {
        isOpen: () => expect(menu).toBeVisible(),
        isClosed: () => expect(menu).toHaveCount(0),
        opener: "account-menu-button",
      };
    },
  },
  {
    name: "the gear's Customize popover",
    open: async (page) => {
      await page.getByTestId("customize-sidebar-button").click();
      const popover = page.getByTestId("customize-popover");
      await expect(popover).toBeVisible();
      await expect(popover.locator(":focus")).toHaveCount(1);
      return {
        isOpen: () => expect(popover).toBeVisible(),
        isClosed: () => expect(popover).toHaveCount(0),
        opener: "customize-sidebar-button",
      };
    },
  },
  {
    // Not a layer drawn over the sidebar, but one Escape is used by it all
    // the same: it ends the rename, and the field gives the focus back to
    // the row's ⋯ button, where Rename was chosen.
    name: "a chat's rename field",
    open: async (page) => {
      const kebab = page.getByRole("button", { name: "Conversation options for Revenue board" });
      await kebab.click();
      await page.getByRole("menuitem", { name: /^Rename/ }).click();
      const field = page.getByRole("textbox", { name: "Rename Revenue board" });
      await expect(field).toBeFocused();
      return {
        isOpen: () => expect(field).toBeVisible(),
        isClosed: () => expect(field).toHaveCount(0),
        opener: kebab,
      };
    },
  },
  {
    name: "the Customize panel, with the focus on its start-page select",
    open: async (page) => {
      await openPanelFromAccountMenu(page);
      await panel(page).getByTestId("sidebar-home-select").focus();
      return { ...panelState(page), opener: "account-menu-button" };
    },
  },
  {
    name: "the Customize panel, with the focus on its Done button",
    open: async (page) => {
      await openPanelFromAccountMenu(page);
      await panel(page).getByTestId("sidebar-done").focus();
      return { ...panelState(page), opener: "account-menu-button" };
    },
  },
  {
    name: "the Customize panel opened from the gear's More options",
    open: async (page) => {
      await openPanelFromGear(page);
      await expect(panel(page).locator(":focus")).toHaveCount(1);
      return { ...panelState(page), opener: "customize-sidebar-button" };
    },
  },
];

for (const drawer of DRAWERS) {
  test.describe(`${drawer.name} (${drawer.width}px)`, () => {
    for (const layer of LAYERS) {
      test(`one Escape in ${layer.name} closes only that layer, and the focus goes back to its opener`, async ({ page }) => {
        await boot(page, drawer.width, drawer.path);
        await drawer.open(page);
        const opened = await layer.open(page);
        await opened.isOpen();

        await page.keyboard.press("Escape");
        await opened.isClosed();
        await drawer.expectOpen(page, true);
        // Radix hands the focus back after the layer unmounts (a timer):
        // wait for it rather than read it at once.
        await expect(typeof opened.opener === "string" ? page.getByTestId(opened.opener) : opened.opener).toBeFocused();

        // The next Escape is the sidebar's.
        await page.keyboard.press("Escape");
        await drawer.expectOpen(page, false);
      });
    }
  });
}

// The Customize panel hands the focus back to what opened it when it closes
// by its own buttons too, in chat view and over a dashboard.
test.describe("closing the Customize panel by keyboard", () => {
  const closers = [
    { name: "its close button", testId: "sidebar-customizer-close" },
    { name: "Done", testId: "sidebar-done" },
  ];
  for (const closer of closers) {
    test(`in chat view, ${closer.name} puts the focus back on the account menu button`, async ({ page }) => {
      await boot(page, 1360, "/chat");
      await openPanelFromAccountMenu(page);
      await panel(page).getByTestId(closer.testId).focus();
      await page.keyboard.press("Enter");
      await expect(panel(page)).toHaveCount(0);
      await expect(page.getByTestId("account-menu-button")).toBeFocused();
    });

    test(`in chat view, ${closer.name} after More options puts the focus back on the gear`, async ({ page }) => {
      await boot(page, 1360, "/chat");
      await openPanelFromGear(page);
      await panel(page).getByTestId(closer.testId).focus();
      await page.keyboard.press("Enter");
      await expect(panel(page)).toHaveCount(0);
      await expect(page.getByTestId("customize-sidebar-button")).toBeFocused();
    });

    test(`over a dashboard, ${closer.name} puts the focus back in the open sidebar`, async ({ page }) => {
      await boot(page, 1360, "/chat?c=c2");
      await DRAWERS[0].open(page);
      await openPanelFromAccountMenu(page);
      await panel(page).getByTestId(closer.testId).focus();
      await page.keyboard.press("Enter");
      await expect(panel(page)).toHaveCount(0);
      await DRAWERS[0].expectOpen(page, true);
      await expect(page.getByTestId("account-menu-button")).toBeFocused();
    });
  }
});

// Every dialog opened from one of the sidebar's menus hands the focus back to
// that menu's button when it closes. The item that opened it goes away with
// the menu, and the focus went with it to the page: the dialog then had
// nowhere to hand it back to.
test.describe("a dialog opened from a sidebar menu", () => {
  const cases = [
    {
      name: "a chat's Delete…",
      menu: (page: Page) => page.getByRole("button", { name: "Conversation options for Revenue board" }),
      item: /^Delete…/,
      dialog: "Delete chat?",
    },
    {
      name: "the chat list's Delete temporary chats…",
      menu: (page: Page) => page.getByRole("button", { name: /^Chat list options/ }),
      item: /^Delete temporary chats…/,
      dialog: "Delete all temporary chats?",
    },
    {
      name: "the New menu's New project",
      menu: (page: Page) => page.getByTestId("new-menu-button"),
      item: /^New project/,
      dialog: null,
    },
  ];
  for (const c of cases) {
    test(`${c.name} closes on Escape with the focus back on the menu's button`, async ({ page }) => {
      await boot(page, 1360, "/chat");
      const button = c.menu(page);
      await button.click();
      await page.getByRole("menuitem", { name: c.item }).click();
      const dialog = c.dialog ? page.getByRole("dialog", { name: c.dialog }) : page.getByRole("dialog");
      await expect(dialog).toBeVisible();
      // The dialog has taken the focus (on itself or a control in it).
      await expect.poll(() => dialog.evaluate((el) => el.contains(document.activeElement))).toBe(true);
      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
      await expect(button).toBeFocused();
    });
  }
});

// The Customize panel stays open beside the page while the sidebar is used
// (it is not modal), so a menu or dialog can open from the sidebar on top of
// it. That layer, holding the focus, takes the Escape; the panel stays for
// the next one. The panel is a Radix layer and hears Escape before the menu
// or dialog does, so it closed instead (a chat's Delete…: the panel behind
// closed and the dialog stayed), or with it (a menu, Download chat…).
test.describe("a layer opened from the sidebar over the open Customize panel", () => {
  const places = [
    { name: "in chat view", path: "/chat", drawer: null },
    { name: "over a dashboard", path: "/chat?c=c2", drawer: DRAWERS[0] },
  ];
  const rowMenu = (page: Page) => page.getByRole("button", { name: "Conversation options for Revenue board" });
  const layers = [
    {
      name: "a chat's menu",
      open: async (page: Page) => {
        await rowMenu(page).click();
        const menu = page.getByRole("menu");
        await expect(menu.locator(":focus")).toHaveCount(1);
        return menu;
      },
    },
    {
      name: "a chat's rename field",
      open: async (page: Page) => {
        await rowMenu(page).click();
        await page.getByRole("menuitem", { name: /^Rename/ }).click();
        const field = page.getByRole("textbox", { name: "Rename Revenue board" });
        await expect(field).toBeFocused();
        return field;
      },
    },
    {
      name: "a chat's Delete… dialog",
      open: async (page: Page) => {
        await rowMenu(page).click();
        await page.getByRole("menuitem", { name: /^Delete…/ }).click();
        const dialog = page.getByRole("dialog", { name: "Delete chat?" });
        await expect.poll(() => dialog.evaluate((el) => el.contains(document.activeElement))).toBe(true);
        return dialog;
      },
    },
    {
      name: "a chat's Download chat… dialog",
      open: async (page: Page) => {
        await rowMenu(page).click();
        await page.getByRole("menuitem", { name: /^Download chat…/ }).click();
        const dialog = page.getByRole("dialog", { name: "Download chat" });
        await expect.poll(() => dialog.evaluate((el) => el.contains(document.activeElement))).toBe(true);
        return dialog;
      },
    },
  ];
  for (const place of places) {
    for (const layer of layers) {
      test(`${place.name}, one Escape in ${layer.name} closes only it, and the panel stays`, async ({ page }) => {
        await boot(page, 1360, place.path);
        if (place.drawer) await place.drawer.open(page);
        await openPanelFromAccountMenu(page);
        const opened = await layer.open(page);

        await page.keyboard.press("Escape");
        await expect(opened).toHaveCount(0);
        await expect(panel(page)).toBeVisible();
        await expect(rowMenu(page)).toBeFocused();
        if (place.drawer) await place.drawer.expectOpen(page, true);

        // The next Escape is the panel's, and the one after, the drawer's.
        await page.keyboard.press("Escape");
        await expect(panel(page)).toHaveCount(0);
        if (place.drawer) {
          await place.drawer.expectOpen(page, true);
          await page.keyboard.press("Escape");
          await place.drawer.expectOpen(page, false);
        }
      });
    }
  }
});

// With the focus outside the open panel, Escape is first for what has the
// focus: one that uses it (a rename field, a chart's details) closes alone,
// and the next Escape, with nothing there to take it, closes the panel.
test.describe("Escape with the focus on the page beside the open Customize panel", () => {
  test("in the chat's title rename field, ends only the rename", async ({ page }) => {
    await boot(page, 1360, "/chat?c=c2");
    await openPanelFromAccountMenu(page);
    const title = page.getByRole("button", { name: "Revenue board", description: "Click to rename" });
    await title.click();
    const field = page.getByRole("textbox", { name: "Rename chat" });
    await expect(field).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(field).toHaveCount(0);
    await expect(panel(page)).toBeVisible();
    await expect(title).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(panel(page)).toHaveCount(0);
    await expect(title).toBeFocused();
  });

  test("in the sidebar search, empties the field, then closes the panel", async ({ page }) => {
    await boot(page, 1360, "/chat?c=c2");
    await openPanelFromAccountMenu(page);
    const search = page.getByTestId("search-input");
    await search.click();
    await search.fill("board");
    await page.keyboard.press("Escape");
    await expect(search).toHaveValue("");
    await expect(panel(page)).toBeVisible();
    await expect(search).toBeFocused();
    // An empty field has nothing to clear: this one is the panel's.
    await page.keyboard.press("Escape");
    await expect(panel(page)).toHaveCount(0);
    await expect(search).toBeFocused();
  });

  test("in a search field on the page, empties the field, then closes the panel", async ({ page }) => {
    const now = Math.floor(Date.now() / 1000);
    const patrol = {
      id: "pt-1",
      conversation_id: "c2",
      title: "Deal delivery check",
      conversation_title: "Revenue board",
      cron: "0 */2 * * *",
      timezone: "America/Detroit",
      status: "active",
      next_run_at: now + 1850,
      run_count: 4,
      approval_mode: "auto",
      mine: true,
    };
    await boot(page, 1360, "/patrols", (p) =>
      p.route("**/api/patrols", (r: Route) => r.fulfill({ json: { patrols: [patrol] } })),
    );
    const search = page.getByTestId("patrols-search");
    await expect(search).toBeVisible();
    await openPanelFromAccountMenu(page);
    await search.click();
    await search.fill("deal");
    await page.keyboard.press("Escape");
    await expect(search).toHaveValue("");
    await expect(panel(page)).toBeVisible();
    await expect(search).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(panel(page)).toHaveCount(0);
    await expect(search).toBeFocused();
  });

  test("on a bar of a usage chart (a list that is part of the page), closes its details, then the panel", async ({ page }) => {
    await page.setViewportSize({ width: 1360, height: 860 });
    await page.route("**/api/sidebar", (r: Route) => r.fulfill({ json: { layout: null, workspace_default: null } }));
    // Two users' spend, as usage-bars.spec.ts answers it.
    const bucket = (key: string, cost: number) => ({
      key,
      cost_usd: cost,
      prompt_tokens: 800_000,
      completion_tokens: 200_000,
      chat_prompt_tokens: 400_000,
      chat_completion_tokens: 100_000,
      cached_tokens: 160_000,
      uncached_tokens: 240_000,
      cache_hit_rate_pct: 40,
      task_cost_usd: cost / 2,
      chat_cost_usd: cost / 2,
      task_iterations: 12,
      chat_turns: 30,
    });
    await page.route("**/api/orchestrator/**", (r: Route) => {
      const url = new URL(r.request().url());
      const path = url.pathname.replace("/api/orchestrator", "");
      if (path === "/me") return r.fulfill({ json: { authenticated: true, username: "e2e", role: "admin" } });
      if (path === "/admin/usage") {
        const from = url.searchParams.get("from") ?? "";
        return r.fulfill({
          json: {
            group_by: url.searchParams.get("group_by") ?? "user",
            from: url.searchParams.get("to") ? from : `${from}T00:00:00Z`,
            to: url.searchParams.get("to") ?? new Date().toISOString(),
            buckets: [bucket("alice@example.com", 120), bucket("bob@example.com", 50)],
            totals: bucket("", 0),
            sources: ["tasks", "chat"],
            note: "Cost figures cover only runs with model pricing available.",
          },
        });
      }
      if (path === "/admin/budgets") return r.fulfill({ json: { budgets: [] } });
      return r.fulfill({ json: {} });
    });
    await page.goto("/analytics?tab=usage");
    const bar = page.getByRole("option", { name: /^alice@example\.com/ });
    await expect(bar).toBeVisible();
    await openPanelFromAccountMenu(page);
    await bar.focus();
    await expect(page.getByTestId("chart-tip")).toBeVisible();

    await page.keyboard.press("Escape");
    await expect(page.getByTestId("chart-tip")).toBeHidden();
    await expect(panel(page)).toBeVisible();
    // Nothing on the bar takes this one: it is the panel's.
    await page.keyboard.press("Escape");
    await expect(panel(page)).toHaveCount(0);
    await expect(bar).toBeFocused();
  });
});

// Reorder mode and the panel both stay open while the focus is elsewhere, and
// both close on an Escape nothing beside them took: the one opened last
// closes first, then the other.
test.describe("the Customize panel and reorder mode, with the focus in the composer", () => {
  const PINNED = [
    { id: "c1", title: "Q3 pipeline review", pinned: true },
    { id: "c2", title: "Revenue board", pinned: true },
  ];
  const list = (page: Page) => page.getByTestId("chat-reorder-list");
  const startReorder = async (page: Page) => {
    await page.getByTestId("pinned-reorder-toggle").click();
    await expect(list(page)).toBeVisible();
  };

  test("reorder mode, then the panel: Escape closes the panel, then ends reorder mode", async ({ page }) => {
    await boot(page, 1360, "/chat", undefined, PINNED);
    await startReorder(page);
    await openPanelFromAccountMenu(page);
    const composer = page.locator("#promptInput");
    await composer.click();
    await expect(composer).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(panel(page)).toHaveCount(0);
    await expect(list(page)).toBeVisible();
    await expect(composer).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(list(page)).toHaveCount(0);
  });

  test("the panel, then reorder mode: Escape ends reorder mode, then closes the panel", async ({ page }) => {
    await boot(page, 1360, "/chat", undefined, PINNED);
    await openPanelFromAccountMenu(page);
    await startReorder(page);
    const composer = page.locator("#promptInput");
    await composer.click();
    await expect(composer).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(list(page)).toHaveCount(0);
    await expect(panel(page)).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(panel(page)).toHaveCount(0);
  });
});

// An inline editor that goes away when Enter or Escape ends the edit hands the
// focus back to what it was opened from; it used to go with the editor, to
// the page, so the next Tab started from the top.
test.describe("an inline editor ended from the keyboard hands the focus back", () => {
  test("a sidebar chat's rename field, ended by Escape, to the row's ⋯ button", async ({ page }) => {
    await boot(page, 1360, "/chat");
    const kebab = page.getByRole("button", { name: "Conversation options for Revenue board" });
    await kebab.click();
    await page.getByRole("menuitem", { name: /^Rename/ }).click();
    const field = page.getByRole("textbox", { name: "Rename Revenue board" });
    await expect(field).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(field).toHaveCount(0);
    await expect(kebab).toBeFocused();
  });

  test("a sidebar chat's rename field, saved by Enter, to the row's ⋯ button where the saved name moves the row", async ({ page }) => {
    // The server bumps a renamed chat's last activity, so the row moves from
    // Older to Today: a new row, which the focus follows.
    await boot(page, 1360, "/chat", (p) =>
      p.route("**/api/conversations/c2/rename", (r: Route) => r.fulfill({ json: {} })),
    );
    const older = page.locator('[data-date-group="older"]');
    const today = page.locator('[data-date-group="today"]');
    await older.getByRole("button", { name: "Conversation options for Revenue board" }).click();
    await page.getByRole("menuitem", { name: /^Rename/ }).click();
    const field = page.getByRole("textbox", { name: "Rename Revenue board" });
    await expect(field).toBeFocused();
    await field.fill("Revenue board 2027");
    const renamed = page.waitForResponse("**/api/conversations/c2/rename");
    await page.keyboard.press("Enter");
    await renamed;
    const kebab = today.getByRole("button", { name: "Conversation options for Revenue board 2027" });
    await expect(kebab).toHaveCount(1);
    await expect(older.locator('[data-conversation-id="c2"]')).toHaveCount(0);
    await expect(kebab).toBeFocused();
  });

  for (const key of ["Escape", "Enter"]) {
    test(`the chat's title, ended by ${key}, to the title`, async ({ page }) => {
      await boot(page, 1360, "/chat?c=c2");
      const title = page.getByRole("button", { name: "Revenue board", description: "Click to rename" });
      await title.click();
      const field = page.getByRole("textbox", { name: "Rename chat" });
      await expect(field).toBeFocused();
      await page.keyboard.press(key);
      await expect(field).toHaveCount(0);
      await expect(title).toBeFocused();
    });
  }

  const history = (p: Page) => p.route(/\/api\/conversations\/c1(?:\?|$)/, (r: Route) =>
    r.request().method() !== "GET"
      ? r.fulfill({ json: {} })
      : r.fulfill({
          json: {
            conversation: { id: "c1", title: "Q3 pipeline review", persona: "default", model: "test-model", pinned: true },
            history: [
              { id: 1, role: "user", type: "text", content: { text: "Pull the pipeline", sender_email: "e2e@example.com" } },
              { id: 2, role: "assistant", type: "text", content: { text: "Here it is." } },
              { id: 3, role: "assistant", type: "turn_summary", content: { cost_usd: 0.001 } },
            ],
            pending_approvals: [],
            resolved_approvals: [],
            pending_memory_proposals: [],
          },
        }),
  );

  test("a message being edited, ended by Escape, to its Edit button", async ({ page }) => {
    await boot(page, 1360, "/chat?c=c1", history);
    const edit = page.getByRole("button", { name: "Edit", exact: true });
    await edit.click();
    await expect(page.getByRole("button", { name: "Resend" })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("button", { name: "Resend" })).toHaveCount(0);
    await expect(edit).toBeFocused();
  });

  test("a message resent by Enter, to the composer: Edit is hidden while the new turn runs", async ({ page }) => {
    await boot(page, 1360, "/chat?c=c1", async (p) => {
      await history(p);
      await p.route("**/api/conversations/c1/truncate*", (r: Route) => r.fulfill({ json: {} }));
      await p.route("**/api/chat", (r: Route) => fulfillRecordedTurn(r, "tool-loop", "c1"));
    });
    await page.getByRole("button", { name: "Edit", exact: true }).click();
    await expect(page.getByRole("button", { name: "Resend" })).toBeVisible();
    await page.keyboard.type(" by region");
    await page.keyboard.press("Enter");
    await expect(page.getByRole("button", { name: "Resend" })).toHaveCount(0);
    await expect(page.locator("#promptInput")).toBeFocused();
  });
});
