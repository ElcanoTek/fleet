import { test, expect, type Page, type Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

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

async function boot(page: Page, width: number, path: string) {
  await page.setViewportSize({ width, height: 860 });
  await mockChatBoot(page, { conversations: CONVERSATIONS });
  await page.route("**/api/me", (r: Route) => r.fulfill({ json: { email: "e2e@example.com", role: "member" } }));
  await page.route("**/api/projects", (r: Route) => r.fulfill({ json: { projects: [] } }));
  await page.route("**/api/sidebar", (r: Route) =>
    r.request().method() === "GET"
      ? r.fulfill({ json: { layout: null, workspace_default: null } })
      : r.fulfill({ json: { layout: r.request().postDataJSON() } }),
  );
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
  open: (page: Page) => Promise<{ isOpen: () => Promise<void>; isClosed: () => Promise<void>; opener: string }>;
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
        await expect(page.getByTestId(opened.opener)).toBeFocused();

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
