import { test, expect, type Page, type Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

// The customizable sidebar (docs/SIDEBAR.md): the default layout is Patrols
// and Background tasks at the top, then Pinned, Projects and Chats; a saved
// layout keeps shortcuts at the top (chats, dashboards, projects, pages),
// hides, renames and reorders the top items and the sections, and names a
// start page that opens when fleet is opened; the Customize panel edits it
// live and saves it with PUT /api/sidebar; a workspace default applies to
// anyone without their own.
//
// SIDEBAR_SHOTS=<dir> also saves a screenshot of each configuration there
// (how the PR's screenshots were made); the assertions are the test.

const SHOTS = process.env.SIDEBAR_SHOTS ?? "";

const CONVERSATIONS = [
  { id: "c1", title: "Q3 pipeline review", pinned: true },
  { id: "c2", title: "Revenue board", pinned: true },
  { id: "c3", title: "Ops standup", pinned: false, project_id: "p1" },
  { id: "c4", title: "Draft launch email", pinned: false },
  { id: "c5", title: "Vendor comparison", pinned: false },
  {
    id: "c9",
    title: "All-hands war room",
    pinned: false,
    multiplayer: true,
    user_email: "ops@example.com",
  },
];

type Layout = Record<string, unknown>;

async function setup(
  page: Page,
  opts: { own?: Layout | null; workspace?: Layout | null; admin?: boolean; role?: string } = {},
) {
  const puts: Layout[] = [];
  await mockChatBoot(page, { conversations: CONVERSATIONS });
  if (opts.admin) {
    await page.route("**/api/admin/settings", (r: Route) => r.fulfill({ json: { settings: [] } }));
  }
  await page.route("**/api/me", (r: Route) =>
    r.fulfill({ json: { email: "e2e@example.com", role: opts.role ?? "member" } }),
  );
  await page.route("**/api/projects", (r: Route) =>
    r.fulfill({
      json: {
        projects: [
          { id: "p1", owner_email: "e2e@example.com", name: "Launch plan", mcp_servers: [], created_at: 1, updated_at: 1 },
        ],
      },
    }),
  );
  await page.route("**/api/patrols", (r: Route) =>
    r.fulfill({
      json: {
        patrols: [
          {
            id: "pt1",
            conversation_id: "c9",
            title: "Hourly incident sweep",
            conversation_title: "All-hands war room",
            cron: "0 * * * *",
            timezone: "UTC",
            status: "active",
          },
        ],
      },
    }),
  );
  await page.route("**/api/orchestrator/tasks?*", (r: Route) =>
    r.fulfill({
      json: {
        data: [{ id: "t1", title: "Nightly revenue export", prompt: "Export", status: "completed" }],
        total: 1,
        limit: 50,
        offset: 0,
      },
    }),
  );
  let own = opts.own ?? null;
  await page.route("**/api/sidebar", (r: Route) => {
    const method = r.request().method();
    if (method === "PUT") {
      own = r.request().postDataJSON() as Layout;
      puts.push(own);
      return r.fulfill({ json: { layout: own } });
    }
    if (method === "DELETE") {
      own = null;
      return r.fulfill({ json: { layout: null } });
    }
    return r.fulfill({ json: { layout: own, workspace_default: opts.workspace ?? null } });
  });
  return { puts };
}

async function shot(page: Page, name: string) {
  if (!SHOTS) return;
  await page.waitForTimeout(250);
  await page.screenshot({ path: `${SHOTS}/${name}.png` });
}

function railNames(page: Page) {
  // A kept shortcut sits in a row with its ⋯ button beside it; the built-in
  // rows are the nav's own children.
  return page
    .getByTestId("rail-nav")
    .locator(':scope > a, :scope > button, :scope > [data-testid="rail-shortcut-row"] > a')
    .allInnerTexts();
}

// An entry of the Add / Pin picker (a searchable list). Scoped to the list:
// the panel's "Fleet opens to" select has options of its own, and a chat can
// be named in both.
function pickerOption(page: Page, name: string | RegExp, exact = false) {
  return page.getByRole("listbox").getByRole("option", { name, exact });
}

test.beforeEach(async ({ context, page }) => {
  await loginViaCookie(context);
  await page.setViewportSize({ width: 1360, height: 860 });
});

test("the default layout: Patrols and Background tasks at the top, then Pinned, Projects and Chats", async ({ page }) => {
  await setup(page);
  await page.goto("/chat");
  await expect(page.getByTestId("nav-to-patrols")).toBeVisible();
  await expect(page.getByTestId("nav-to-orchestrator")).toBeVisible();
  // Chat is not a row: the pen beside the search field starts one.
  await expect(page.getByTestId("nav-to-chat")).toHaveCount(0);
  await expect(page.getByTestId("new-chat-button")).toBeVisible();
  await expect(page.getByTestId("rail-shortcut")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Projects", exact: true })).toBeVisible();
  // The lists, in the default order, all inside the one scroller.
  const sections = await page
    .getByTestId("rail-body")
    .locator('section[data-testid$="-section"]')
    .evaluateAll((els) => els.map((el) => el.getAttribute("data-testid")));
  expect(sections).toEqual(["pinned-section", "projects-section", "chats-section"]);
  await shot(page, "01-default");
});

test("a saved layout pins shortcuts, renames, hides, reorders and marks Home", async ({ page }) => {
  await setup(page, {
    own: {
      version: 1,
      items: [
        { id: "s-board", kind: "chat", ref: "c2", title: "Revenue board", view: "dashboard" },
        { id: "s-war", kind: "chat", ref: "c9", title: "All-hands war room", icon: "activity" },
        { id: "chat", kind: "builtin", label: "Ask anything" },
        { id: "tasks", kind: "builtin", label: "Automations" },
        { id: "s-proj", kind: "project", ref: "p1", title: "Launch plan" },
        { id: "patrols", kind: "builtin", hidden: true },
      ],
      sections: [{ id: "chats" }, { id: "team" }, { id: "projects", hidden: true }],
      home: "s-board",
    },
  });
  await page.goto("/chat?c=c4");
  const nav = page.getByTestId("rail-nav");
  await expect(nav.getByText("Revenue board")).toBeVisible();
  await expect(nav.getByText("Automations")).toBeVisible();
  // The "chat" destination is kept in every layout but is never a row (so a
  // name saved for it shows nowhere); a hidden destination is not drawn.
  await expect(nav.getByText("Ask anything")).toHaveCount(0);
  await expect(page.getByTestId("nav-to-patrols")).toHaveCount(0);
  await expect(nav.getByText("(Start page)")).toHaveCount(1);
  const names = await railNames(page);
  expect(names[0]).toContain("Revenue board");
  // A row is its name; what it is rides its tooltip.
  await expect(page.getByTestId("rail-shortcut").first()).toHaveAttribute("title", "Revenue board · Dashboard");
  // The Projects section is hidden; the chats still list.
  await expect(page.getByRole("button", { name: "Projects", exact: true })).toHaveCount(0);
  await expect(page.getByTestId("pinned-section")).toBeVisible();
  await shot(page, "02-pinned-shortcuts");
});

test("Home opens when fleet is opened, and only then", async ({ page }) => {
  await setup(page, {
    own: {
      version: 1,
      items: [
        { id: "s-board", kind: "chat", ref: "c5", title: "Vendor comparison" },
        { id: "chat", kind: "builtin" },
        { id: "patrols", kind: "builtin" },
        { id: "tasks", kind: "builtin" },
      ],
      sections: [],
      home: "s-board",
    },
  });
  const opened = page.waitForRequest((r) => new URL(r.url()).pathname === "/api/conversations/c5" && r.method() === "GET");
  await page.goto("/chat");
  await opened;
  await expect(page.getByTestId("rail-shortcut")).toHaveAttribute("aria-current", "page");
});

test("a link to a chat wins over Home", async ({ page }) => {
  await setup(page, {
    own: {
      version: 1,
      items: [{ id: "s-board", kind: "chat", ref: "c5", title: "Vendor comparison" }],
      sections: [],
      home: "s-board",
    },
  });
  const homeReads: string[] = [];
  page.on("request", (r) => {
    if (new URL(r.url()).pathname === "/api/conversations/c5") homeReads.push(r.url());
  });
  const opened = page.waitForRequest((r) => new URL(r.url()).pathname === "/api/conversations/c4");
  await page.goto("/chat?c=c4");
  await opened;
  await page.waitForTimeout(400);
  expect(homeReads).toEqual([]);
});

test("the workspace default applies to people without their own", async ({ page }) => {
  await setup(page, {
    workspace: {
      version: 1,
      items: [
        { id: "s-war", kind: "chat", ref: "c9", title: "All-hands war room", icon: "🛰️", label: "War room" },
        { id: "chat", kind: "builtin" },
        { id: "patrols", kind: "builtin" },
        { id: "tasks", kind: "builtin", hidden: true },
      ],
      sections: [{ id: "team" }, { id: "chats" }, { id: "projects", collapsed: true }],
      compact: true,
    },
  });
  await page.goto("/chat");
  const nav = page.getByTestId("rail-nav");
  await expect(nav.getByText("War room")).toBeVisible();
  await expect(page.getByTestId("nav-to-orchestrator")).toHaveCount(0);
  // Compact: no subtitles.
  await expect(nav.getByText("Talk it through")).toHaveCount(0);
  await shot(page, "03-workspace-default-team-room");
});

test("Customize: presets, adding a shortcut and renaming save to the account", async ({ page }) => {
  const { puts } = await setup(page);
  await page.goto("/chat");
  await page.getByTestId("account-menu-button").click();
  await page.getByTestId("customize-sidebar").click();
  const panel = page.getByTestId("sidebar-customizer");
  await expect(panel).toBeVisible();
  await shot(page, "04-customize-panel");

  // The top of the sidebar lists what is at the top: Patrols and Background
  // tasks. (Chat is not a row there, so it is not a row here.)
  await expect(panel.getByTestId("sidebar-editor-item")).toHaveCount(2);

  // Add a dashboard: pick the chat, then make it open as a dashboard.
  await panel.getByTestId("sidebar-add-shortcut").click();
  await pickerOption(page, /Revenue board/).click();
  const row = panel.getByTestId("sidebar-editor-item").filter({ has: page.getByPlaceholder("Revenue board") });
  await row.getByRole("button", { name: "Dashboard" }).click();
  await row.getByTestId("sidebar-item-home").click();
  // The sidebar shows it at once, among the top items, as the start page; the
  // panel's "Fleet opens to" says the same.
  const nav = page.getByTestId("rail-nav");
  await expect(nav.getByText("Revenue board")).toBeVisible();
  await expect(nav.getByText("(Start page)")).toHaveCount(1);
  await expect(panel.getByTestId("sidebar-home-select").locator("option:checked")).toHaveText("Revenue board · Dashboard");
  expect((await railNames(page)).at(-1)).toContain("Revenue board");

  // A preset rearranges the top items and keeps the shortcut and the start
  // page: Dashboards first puts what the person kept above Patrols.
  await panel.getByTestId("sidebar-preset-dashboards").click();
  await expect(panel.getByTestId("sidebar-preset-dashboards")).toHaveAttribute("aria-pressed", "true");
  await expect.poll(async () => (await railNames(page))[0]).toContain("Revenue board");
  await expect(page.getByTestId("nav-to-patrols")).toBeVisible();
  await expect(nav.getByText("(Start page)")).toHaveCount(1);

  // Rename a destination.
  const tasksRow = panel.getByTestId("sidebar-editor-item").filter({ has: page.getByPlaceholder("Background tasks", { exact: true }) });
  await tasksRow.getByTestId("sidebar-item-name").fill("Automations");
  await expect(page.getByTestId("nav-to-orchestrator")).toContainText("Automations");
  await shot(page, "05-customize-live-preview");

  await expect.poll(() => puts.length).toBeGreaterThan(0);
  await expect
    .poll(() => {
      const last = puts[puts.length - 1] as { items?: { kind: string; ref?: string; view?: string; label?: string }[]; home?: string };
      const board = last.items?.find((i) => i.kind === "chat" && i.ref === "c2");
      const tasks = last.items?.find((i) => i.kind === "builtin" && (i as { id?: string }).id === "tasks");
      return [board?.view, tasks?.label, Boolean(last.home)];
    })
    .toEqual(["dashboard", "Automations", true]);

  const results = await new AxeBuilder({ page })
    .include('[data-testid="sidebar-customizer"]')
    .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"])
    .analyze();
  expect(results.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`)).toEqual([]);

  await panel.getByTestId("sidebar-done").click();
  await expect(panel).toHaveCount(0);
  await shot(page, "06-dashboards-first");
});

// The panel's close button is ours, not Flag's, whose screen-reader "Close"
// stayed English on Spanish and Portuguese pages (QA #2102). It sits where
// Flag's did, at the panel's top right, and says its name in the interface
// language.
for (const [lang, name] of [["en", "Close"], ["es", "Cerrar"], ["pt", "Fechar"]] as const) {
  test(`Customize: the close button is at the top right and named "${name}" in ${lang}`, async ({ page }) => {
    await setup(page);
    await page.goto(`/chat?lang=${lang}`);
    await page.getByTestId("account-menu-button").click();
    await page.getByTestId("customize-sidebar").click();
    const panel = page.getByTestId("sidebar-customizer");
    await expect(panel).toBeVisible();
    const close = panel.getByRole("button", { name, exact: true });
    await expect(close).toBeVisible();
    await expect(panel.getByText("Close", { exact: true })).toHaveCount(0);
    // Both boxes in one frame: the panel slides in, so two separate reads
    // can land on two places of the slide.
    const gap = await close.evaluate((el) => {
      const box = el.closest('[data-testid="sidebar-customizer"]')!.getBoundingClientRect();
      const at = el.getBoundingClientRect();
      return { top: at.top - box.top, right: box.right - at.right };
    });
    expect(gap.top).toBeLessThan(40);
    expect(gap.right).toBeLessThan(40);
    await close.click();
    await expect(panel).toHaveCount(0);
  });
}

test("a chat's menu adds it to the sidebar", async ({ page }) => {
  const { puts } = await setup(page);
  await page.goto("/chat");
  await page.getByRole("button", { name: "Options for Vendor comparison" }).click();
  await page.getByTestId("add-to-sidebar").click();
  await expect(page.getByTestId("rail-shortcut")).toContainText("Vendor comparison");
  await expect.poll(() => puts.length).toBeGreaterThan(0);
});

test("Settings → Admin → Sidebar edits the workspace default", async ({ page }) => {
  await setup(page, { admin: true });
  const saves: Layout[] = [];
  await page.route("**/api/admin/sidebar", (r: Route) => {
    if (r.request().method() === "PUT") {
      const layout = r.request().postDataJSON() as Layout;
      saves.push(layout);
      return r.fulfill({ json: { layout, updated_by: "e2e@example.com", updated_at: 1_763_000_000 } });
    }
    return r.fulfill({ json: { layout: null, updated_by: "", updated_at: 0 } });
  });
  await page.goto("/settings/admin/sidebar");
  await expect(page.getByRole("heading", { name: "Sidebar", exact: true })).toBeVisible();
  await page.getByTestId("sidebar-preset-team").click();
  await page.getByTestId("admin-sidebar-save").click();
  await expect.poll(() => saves.length).toBe(1);
  await expect(page.getByTestId("admin-sidebar-provenance")).toContainText("e2e@example.com");
  await shot(page, "07-admin-workspace-default");
});

// A teammate's chats, the way the Team chats tests below need them.
const TEAM_CHATS = [
  { id: "c1", title: "My own notes" },
  { id: "m1", title: "Incident room", multiplayer: true, user_email: "ops@example.com" },
  { id: "t1", title: "Q4 planning", team_visible: true, user_email: "pm@example.com" },
];

// Long titles, a Live badge and long owner names: everything a Team chats row
// can carry, pressed up against the row's ⋯.
const CROWDED_TEAM_CHATS = [
  { id: "m1", title: "Incident room for the big outage review", multiplayer: true, user_email: "operations.team@example.com" },
  { id: "t1", title: "Q4 planning and budget review for everyone", team_visible: true, user_email: "pm@example.com" },
  { id: "m2", title: "Short", multiplayer: true, team_visible: true, user_email: "averyveryverylongmailbox@example.com" },
];

async function setupTeamChats(page: Page, conversations: Record<string, unknown>[] = TEAM_CHATS) {
  const puts: Layout[] = [];
  await mockChatBoot(page, { conversations });
  await page.route("**/api/me", (r: Route) => r.fulfill({ json: { email: "e2e@example.com", role: "member" } }));
  await page.route("**/api/projects", (r: Route) => r.fulfill({ json: { projects: [] } }));
  await page.route("**/api/patrols", (r: Route) => r.fulfill({ json: { patrols: [] } }));
  await page.route("**/api/orchestrator/tasks?*", (r: Route) => r.fulfill({ json: { data: [], total: 0, limit: 50, offset: 0 } }));
  let own: Layout | null = null;
  await page.route("**/api/sidebar", (r: Route) => {
    if (r.request().method() === "PUT") {
      own = r.request().postDataJSON() as Layout;
      puts.push(own);
      return r.fulfill({ json: { layout: own } });
    }
    return r.fulfill({ json: { layout: own, workspace_default: null } });
  });
  return { puts };
}

// The gap between a Team chats row's badges (title, Live, owner) and its ⋯ —
// both the drawn button and its invisible tap box (2rem with a mouse, 44px on
// a touch screen). Negative means they overlap.
async function teamRowGaps(page: Page) {
  return page.evaluate(() =>
    [...document.querySelectorAll('[data-testid="team-shared-conv-row"]')].map((row) => {
      const kebab = row.parentElement!.querySelector('[data-testid="team-chat-options"]') as HTMLElement;
      const k = kebab.getBoundingClientRect();
      const tap = parseFloat(getComputedStyle(kebab, "::before").width) || k.width;
      const content = Math.max(...[...row.querySelectorAll("span")].map((s) => s.getBoundingClientRect().right));
      return { drawn: k.left - content, tap: k.left + k.width / 2 - tap / 2 - content };
    }),
  );
}

test("a teammate's row's status steps aside for its ⋯, and the title keeps clear of it", async ({ page }) => {
  await setupTeamChats(page, CROWDED_TEAM_CHATS);
  await page.goto("/chat");
  const rows = page.getByTestId("team-shared-conv-row");
  await expect(rows).toHaveCount(3);
  for (let i = 0; i < 3; i++) {
    const row = rows.nth(i);
    const kebab = row.locator("..").getByTestId("team-chat-options");
    // At rest (a mouse elsewhere): the status shows, the ⋯ is not drawn.
    await page.mouse.move(900, 500);
    await expect(row.getByTestId("row-status")).toBeVisible();
    await expect.poll(() => kebab.evaluate((el) => getComputedStyle(el).opacity)).toBe("0");
    // Under the pointer: the ⋯ takes the status's place (one or the other,
    // never one over the other), and the title ends before it.
    await row.hover();
    await expect.poll(() => kebab.evaluate((el) => getComputedStyle(el).opacity)).toBe("1");
    await expect(row.getByTestId("row-status")).toBeHidden();
    const gap = await row.evaluate((el) => {
      const title = el.querySelector(".truncate")!.getBoundingClientRect();
      const k = el.parentElement!.querySelector('[data-testid="team-chat-options"]')!.getBoundingClientRect();
      return k.left - title.right;
    });
    expect(gap).toBeGreaterThanOrEqual(4);
  }
});

test("a teammate's row has a menu: pin it, keep it at the top, or copy the link that opens it", async ({ page, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const { puts } = await setupTeamChats(page);
  await page.goto("/chat");
  const row = page.getByTestId("team-shared-conv-row").filter({ hasText: "Incident room" }).locator("..");
  await row.hover();
  await row.getByTestId("team-chat-options").click();
  const menu = page.getByRole("menu", { name: "Options for Incident room" });
  // Only what a teammate can do with someone else's chat.
  // (Download is for a Multiplayer chat the person takes part in, as this is.)
  await expect(menu.getByRole("menuitem")).toHaveText([
    "Pin",
    "Move to the top",
    "Set as start page",
    "Copy link",
    "Download chat…",
  ]);

  // A chat reached only through Multiplayer copies its chat link (a team
  // link would refuse it)...
  const origin = new URL(page.url()).origin;
  await menu.getByRole("menuitem", { name: "Copy link" }).click();
  await expect(menu.getByRole("menuitem", { name: "Copied ✓" })).toBeVisible();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(`${origin}/chat?c=m1`);
  await expect(menu).toBeHidden();

  // ...and a chat shared with the team copies the team link.
  const shared = page.getByTestId("team-shared-conv-row").filter({ hasText: "Q4 planning" }).locator("..");
  await shared.hover();
  await shared.getByTestId("team-chat-options").click();
  // Read-only for this person: no download.
  await expect(page.getByRole("menu", { name: "Options for Q4 planning" }).getByRole("menuitem")).toHaveText([
    "Pin",
    "Move to the top",
    "Set as start page",
    "Copy link",
  ]);
  await page.getByRole("menu", { name: "Options for Q4 planning" }).getByRole("menuitem", { name: "Copy link" }).click();
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(`${origin}/chat?team=t1`);
  await expect(page.getByRole("menu", { name: "Options for Q4 planning" })).toBeHidden();

  // Move to the top keeps it among the top items, saved to the account, and
  // the menu then offers the way back.
  await row.hover();
  await row.getByTestId("team-chat-options").click();
  await menu.getByTestId("add-to-sidebar").click();
  await expect(page.getByTestId("rail-shortcut")).toContainText("Incident room");
  await expect.poll(() => puts.length).toBeGreaterThan(0);
});

test("copying a Team chats link from the keyboard returns focus to the row's menu button", async ({ page, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await setupTeamChats(page);
  await page.goto("/chat");
  const row = page.getByTestId("team-shared-conv-row").filter({ hasText: "Q4 planning" }).locator("..");
  const kebab = row.getByTestId("team-chat-options");
  await kebab.focus();
  await page.keyboard.press("Enter");
  const menu = page.getByRole("menu", { name: "Options for Q4 planning" });
  await menu.getByRole("menuitem", { name: "Copy link" }).focus();
  await page.keyboard.press("Enter");
  await expect(menu).toBeHidden();
  await expect(kebab).toBeFocused();
});

test("when the clipboard refuses, a Team chats row's menu shows the link to copy by hand", async ({ page }) => {
  await page.addInitScript(() => {
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText: () => Promise.reject(new Error("denied")) },
    });
  });
  await setupTeamChats(page);
  await page.goto("/chat");
  const row = page.getByTestId("team-shared-conv-row").filter({ hasText: "Q4 planning" }).locator("..");
  await row.hover();
  await row.getByTestId("team-chat-options").click();
  const menu = page.getByRole("menu", { name: "Options for Q4 planning" });
  await menu.getByRole("menuitem", { name: "Copy link" }).click();
  await expect(menu.getByRole("menuitem", { name: "Copy failed" })).toBeVisible();
  const origin = new URL(page.url()).origin;
  // The link sits in a read-only field, focused, so the keyboard can copy it too.
  const field = page.getByTestId("team-chat-link-fallback").getByRole("textbox", { name: "Copy link" });
  await expect(field).toHaveValue(`${origin}/chat?team=t1`);
  await expect(field).toBeFocused();
  // It stays open, so the link can be selected.
  await expect(menu).toBeVisible();
});

test("a copy that finishes after the menu closed does not touch the next opening", async ({ page }) => {
  await page.addInitScript(() => {
    const w = window as unknown as { finishCopy?: () => void };
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      // Pending until the test lets it finish, like a browser asking for permission.
      value: { writeText: () => new Promise<void>((resolve) => (w.finishCopy = resolve)) },
    });
  });
  await setupTeamChats(page);
  await page.goto("/chat");
  const row = page.getByTestId("team-shared-conv-row").filter({ hasText: "Q4 planning" }).locator("..");
  await row.hover();
  const options = row.getByTestId("team-chat-options");
  const menu = page.getByRole("menu", { name: "Options for Q4 planning" });
  await options.click();
  await menu.getByRole("menuitem", { name: "Copy link" }).click();
  await page.keyboard.press("Escape");
  await expect(menu).toBeHidden();
  await options.click();
  await page.evaluate(() => (window as unknown as { finishCopy?: () => void }).finishCopy?.());
  // The old attempt neither relabels nor closes the menu opened since.
  await page.waitForTimeout(1200);
  await expect(menu).toBeVisible();
  await expect(menu.getByRole("menuitem", { name: "Copy link" })).toBeVisible();
});

test("pressing Copy link twice: only the latest press reports", async ({ page }) => {
  await page.addInitScript(() => {
    const w = window as unknown as { finishFirst?: () => void; calls?: number };
    w.calls = 0;
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      // The first press waits (a permission prompt); the second is refused.
      value: {
        writeText: () => {
          w.calls = (w.calls ?? 0) + 1;
          return w.calls === 1
            ? new Promise<void>((resolve) => (w.finishFirst = resolve))
            : Promise.reject(new Error("denied"));
        },
      },
    });
  });
  await setupTeamChats(page);
  await page.goto("/chat");
  const row = page.getByTestId("team-shared-conv-row").filter({ hasText: "Q4 planning" }).locator("..");
  await row.hover();
  await row.getByTestId("team-chat-options").click();
  const menu = page.getByRole("menu", { name: "Options for Q4 planning" });
  await menu.getByRole("menuitem", { name: "Copy link" }).click();
  await menu.getByRole("menuitem", { name: "Copy link" }).click();
  await expect(menu.getByRole("menuitem", { name: "Copy failed" })).toBeVisible();
  // The older press finishing late neither relabels nor closes the menu.
  await page.evaluate(() => (window as unknown as { finishFirst?: () => void }).finishFirst?.());
  await page.waitForTimeout(1200);
  await expect(menu).toBeVisible();
  await expect(menu.getByRole("menuitem", { name: "Copy failed" })).toBeVisible();
  await expect(page.getByTestId("team-chat-link-fallback")).toBeVisible();
});

test("a second Copy link press calls off the first one's close", async ({ page }) => {
  await page.addInitScript(() => {
    let calls = 0;
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      // The first press succeeds (and schedules the menu's close); the second is refused.
      value: { writeText: () => (++calls === 1 ? Promise.resolve() : Promise.reject(new Error("denied"))) },
    });
  });
  await setupTeamChats(page);
  await page.goto("/chat");
  const row = page.getByTestId("team-shared-conv-row").filter({ hasText: "Q4 planning" }).locator("..");
  await row.hover();
  await row.getByTestId("team-chat-options").click();
  const menu = page.getByRole("menu", { name: "Options for Q4 planning" });
  await menu.getByRole("menuitem", { name: "Copy link" }).click();
  await menu.getByRole("menuitem", { name: "Copied ✓" }).click();
  await expect(menu.getByRole("menuitem", { name: "Copy failed" })).toBeVisible();
  // Past the first press's 900ms: the menu and its fallback stay.
  await page.waitForTimeout(1200);
  await expect(menu).toBeVisible();
  await expect(page.getByTestId("team-chat-link-fallback")).toBeVisible();
});

test.describe("on a short touch screen", () => {
  test.use({ hasTouch: true });

  test("a long row menu scrolls inside the screen, so its last item stays reachable", async ({ page }) => {
    await setupTeamChats(page);
    await page.setViewportSize({ width: 1100, height: 360 });
    await page.goto("/chat");
    // At this height the account footer covers the row, so it opens from the
    // keyboard; the touch-screen styles apply either way.
    await page.getByRole("button", { name: "Conversation options for My own notes" }).focus();
    await page.keyboard.press("Enter");
    const menu = page.getByRole("menu").first();
    await expect(menu).toBeVisible();
    const box = await menu.boundingBox();
    expect(box).not.toBeNull();
    expect(box!.y).toBeGreaterThanOrEqual(0);
    expect(box!.y + box!.height).toBeLessThanOrEqual(360);
    const last = menu.getByRole("menuitem").last();
    await last.scrollIntoViewIfNeeded();
    const lb = await last.boundingBox();
    expect(lb!.y + lb!.height).toBeLessThanOrEqual(360);
    await expect(last).toBeInViewport();
  });
});

test.describe("on a touch screen", () => {
  test.use({ hasTouch: true, isMobile: true, viewport: { width: 1280, height: 900 } });

  test("a Team chats row's 44px ⋯ tap box stays clear of its badges", async ({ page }) => {
    await setupTeamChats(page, CROWDED_TEAM_CHATS);
    await page.goto("/chat");
    await expect(page.getByTestId("team-shared-conv-row")).toHaveCount(3);
    for (const g of await teamRowGaps(page)) {
      expect(g.drawn).toBeGreaterThanOrEqual(4);
      expect(g.tap).toBeGreaterThanOrEqual(4);
    }
  });

  test("row menus are shown without a hover", async ({ page }) => {
    await setupTeamChats(page);
    await page.goto("/chat");
    const team = page.getByTestId("team-shared-conv-row").filter({ hasText: "Incident room" }).locator("..");
    await expect(team).toBeVisible();
    const opacity = (l: ReturnType<Page["locator"]>) => l.evaluate((el) => getComputedStyle(el).opacity);
    await expect.poll(() => opacity(team.getByTestId("team-chat-options"))).toBe("1");
    await expect
      .poll(() => opacity(page.getByRole("button", { name: "Conversation options for My own notes" })))
      .toBe("1");
    // A finger-sized row (44px), so each row's tap box stays its own.
    const height = await team.getByTestId("team-shared-conv-row").evaluate((el) => el.getBoundingClientRect().height);
    expect(height).toBeGreaterThanOrEqual(44);
    // ...and so are the items of the menu it opens.
    await team.getByTestId("team-chat-options").tap();
    const items = page.getByRole("menu", { name: "Options for Incident room" }).getByRole("menuitem");
    await expect(items).toHaveCount(5); // Pin, Move to the top, Set as start page, Copy link, Download chat…
    for (const item of await items.all()) {
      expect((await item.boundingBox())?.height ?? 0).toBeGreaterThanOrEqual(44);
    }
  });
});

test("pinning is per item: one of many multiplayer chats, two of many dashboards, each renamed", async ({ page }) => {
  const many = [
    { id: "d1", title: "Revenue board", pinned: true },
    { id: "d2", title: "Pipeline board", pinned: true },
    { id: "d3", title: "Churn board", pinned: true },
    { id: "d4", title: "Hiring board", pinned: true },
    { id: "m1", title: "Incident room", multiplayer: true, user_email: "ops@example.com" },
    { id: "m2", title: "Launch war room", multiplayer: true, user_email: "pm@example.com" },
    { id: "m3", title: "Support swarm", multiplayer: true, user_email: "cs@example.com" },
  ];
  const puts: Layout[] = [];
  await mockChatBoot(page, { conversations: many });
  await page.route("**/api/me", (r: Route) => r.fulfill({ json: { email: "e2e@example.com", role: "member" } }));
  await page.route("**/api/projects", (r: Route) => r.fulfill({ json: { projects: [] } }));
  await page.route("**/api/patrols", (r: Route) => r.fulfill({ json: { patrols: [] } }));
  await page.route("**/api/orchestrator/tasks?*", (r: Route) => r.fulfill({ json: { data: [], total: 0, limit: 50, offset: 0 } }));
  let own: Layout | null = null;
  await page.route("**/api/sidebar", (r: Route) => {
    if (r.request().method() === "PUT") {
      own = r.request().postDataJSON() as Layout;
      puts.push(own);
      return r.fulfill({ json: { layout: own } });
    }
    return r.fulfill({ json: { layout: own, workspace_default: null } });
  });
  await page.goto("/chat");

  // Team chats rows carry no pin button: pinning is the Customize panel's job.
  // Checked once the row is there and the account may customize (the Add
  // picker is enabled), when the old button would have been rendered.
  const incident = page.getByTestId("team-shared-conv-row").filter({ hasText: "Incident room" });
  await expect(incident).toBeVisible();
  await page.getByTestId("account-menu-button").click();
  await page.getByTestId("customize-sidebar").click();
  const panel = page.getByTestId("sidebar-customizer");
  await expect(panel.getByTestId("sidebar-add-shortcut")).toBeEnabled();
  await incident.hover();
  await expect(page.getByTestId("team-chat-pin")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Add Incident room to the sidebar" })).toHaveCount(0);

  // One multiplayer chat, from the Customize panel's picker.
  await panel.getByTestId("sidebar-add-shortcut").click();
  await pickerOption(page, "Incident room", true).click();
  await expect(page.getByTestId("rail-shortcut")).toHaveCount(1);

  // Two of the four dashboards, from the same picker.
  for (const name of ["Revenue board", "Churn board"]) {
    await panel.getByTestId("sidebar-add-shortcut").click();
    await pickerOption(page, new RegExp(name)).click();
    const row = panel.getByTestId("sidebar-editor-item").filter({ has: page.getByPlaceholder(name) });
    await row.getByRole("button", { name: "Dashboard" }).click();
  }
  // Each gets a name of its own.
  await panel
    .getByTestId("sidebar-editor-item")
    .filter({ has: page.getByPlaceholder("Incident room") })
    .getByTestId("sidebar-item-name")
    .fill("🚨 On-call");
  await panel
    .getByTestId("sidebar-editor-item")
    .filter({ has: page.getByPlaceholder("Revenue board") })
    .getByTestId("sidebar-item-name")
    .fill("Revenue");
  // The rest of the team's chats stay where they were, unpinned.
  const rail = page.getByTestId("rail-nav");
  await expect(page.getByTestId("rail-shortcut")).toHaveCount(3);
  await expect(rail.getByText("🚨 On-call")).toBeVisible();
  await expect(rail.getByText("Revenue", { exact: true })).toBeVisible();
  await expect(rail.getByText("Churn board")).toBeVisible();
  await expect(rail.getByText("Launch war room")).toHaveCount(0);
  await expect(rail.getByText("Pipeline board")).toHaveCount(0);
  await shot(page, "08-granular-editing");
  await panel.getByTestId("sidebar-done").click();
  await shot(page, "09-granular-result");
  await expect.poll(() => (puts[puts.length - 1]?.items as unknown[] | undefined)?.length).toBe(6);
});

test("a workspace pin this account cannot open is hidden on every page", async ({ page }) => {
  await setup(page, {
    workspace: {
      version: 1,
      items: [
        { id: "s-war", kind: "chat", ref: "c9", title: "All-hands war room" },
        { id: "s-secret", kind: "chat", ref: "admins-private", title: "Admin's private chat" },
        { id: "s-gone", kind: "project", ref: "p-gone", title: "Someone else's project" },
      ],
      sections: [],
    },
  });
  for (const path of ["/chat", "/settings"]) {
    await page.goto(path);
    const rail = page.getByTestId("rail-nav");
    await expect(rail.getByText("All-hands war room")).toBeVisible();
    await expect(rail.getByText("Admin's private chat")).toHaveCount(0);
    await expect(rail.getByText("Someone else's project")).toHaveCount(0);
  }
});

test("with separate lists, Team chats stay visible when Chats starts folded", async ({ page }) => {
  await setup(page, {
    own: {
      version: 1,
      items: [],
      sections: [{ id: "projects" }, { id: "chats", collapsed: true }, { id: "team" }],
      separate_lists: true,
    },
  });
  await page.goto("/chat");
  await expect(page.getByRole("button", { name: "Chats", exact: true })).toHaveAttribute("aria-expanded", "false");
  await expect(page.getByTestId("team-chats-section")).toBeVisible();
  await expect(page.getByTestId("team-shared-conv-row")).toContainText("All-hands war room");
});

test("One list for all chats is the default: teammates' chats are in Chats, and Customize gives them a list of their own or hides them", async ({ page }) => {
  const { puts } = await setupTeamChats(page);
  await page.goto("/chat");

  // No saved layout: no Team chats section, one list holding both.
  const list = page.getByTestId("unified-chat-list");
  await expect(list.getByTestId("team-shared-conv-row")).toHaveCount(2);
  await expect(page.getByTestId("team-chats-section")).toHaveCount(0);
  await expect(list).toContainText("My own notes");
  await expect(list).toContainText("Incident room");
  // The person's own chat is temporary with months left: its row is its
  // title and nothing else. A teammate's row says whose it is.
  const mine = list.getByRole("button", { name: "My own notes", exact: true });
  await expect(mine.getByTestId("row-status")).toHaveCount(0);
  await expect(mine).not.toHaveAttribute("aria-describedby");
  await expect(list.getByTestId("team-shared-conv-row").filter({ hasText: "Incident room" })).toHaveAccessibleDescription(
    /Shared by ops@example\.com/,
  );
  // With teammates' chats in the list, chips narrow it to one or the other.
  await page.getByTestId("chat-scope-shared").click();
  await expect(list.locator("[data-rail-row]")).toHaveCount(2);
  await page.getByTestId("chat-scope-mine").click();
  await expect(list.locator("[data-rail-row]")).toHaveText(["My own notes"]);
  await page.getByTestId("chat-scope-all").click();

  await page.getByTestId("account-menu-button").click();
  await page.getByTestId("customize-sidebar").click();
  const panel = page.getByTestId("sidebar-customizer");
  // The panel shows where teammates' chats are.
  const mode = panel.getByTestId("sidebar-editor-team-mode");
  await expect(mode).toHaveAttribute("data-value", "chats");
  await expect(mode.getByRole("button", { name: "In Chats" })).toHaveAttribute("aria-pressed", "true");

  const results = await new AxeBuilder({ page })
    .include('[data-testid="unified-chat-list"]')
    .include('[data-testid="sidebar-customizer"]')
    .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"])
    .analyze();
  expect(results.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`)).toEqual([]);

  // A list of their own is one press away, and saved to the account.
  await mode.getByRole("button", { name: "Own list" }).click();
  await expect(page.getByTestId("team-chats-section").getByTestId("team-shared-conv-row")).toHaveCount(2);
  // Chats is the person's own again, so it has nothing to narrow: no chips.
  await expect(page.getByTestId("chat-scope")).toHaveCount(0);
  await expect.poll(() => (puts.at(-1) as { separate_lists?: boolean } | undefined)?.separate_lists).toBe(true);

  // Hidden: not listed at all.
  await mode.getByRole("button", { name: "Hidden" }).click();
  await expect(page.getByTestId("team-chats-section")).toHaveCount(0);
  await expect(page.getByTestId("team-shared-conv-row")).toHaveCount(0);
  await expect
    .poll(() => (puts.at(-1) as { sections?: { id: string; hidden?: boolean }[] } | undefined)?.sections?.find((x) => x.id === "team")?.hidden)
    .toBe(true);

  // And back.
  await mode.getByRole("button", { name: "In Chats" }).click();
  await expect(page.getByTestId("unified-chat-list").getByTestId("team-shared-conv-row")).toHaveCount(2);
  await expect.poll(() => (puts.at(-1) as { separate_lists?: boolean } | undefined)?.separate_lists).toBeUndefined();
});

test("a read-only Viewer can look at the panel but not change the sidebar", async ({ page }) => {
  const { puts } = await setup(page, { role: "viewer" });
  await page.goto("/chat");
  await page.getByRole("button", { name: "Options for Vendor comparison" }).click();
  await expect(page.getByTestId("add-to-sidebar")).toHaveCount(0);
  await page.keyboard.press("Escape");
  await page.getByTestId("account-menu-button").click();
  await page.getByTestId("customize-sidebar").click();
  const panel = page.getByTestId("sidebar-customizer");
  await expect(panel.getByTestId("sidebar-read-only")).toBeVisible();
  await expect(panel.getByTestId("sidebar-add-shortcut")).toBeDisabled();
  await expect(panel.getByTestId("sidebar-preset-chat")).toBeDisabled();
  expect(puts).toEqual([]);
});

test("a failed account check is not read-only: opening Customize tries again", async ({ page }) => {
  await setup(page);
  let fail = true;
  await page.route("**/api/me", (r: Route) =>
    fail ? r.fulfill({ status: 502, body: "down" }) : r.fulfill({ json: { email: "e2e@example.com", role: "member" } }),
  );
  await page.goto("/chat");
  await page.getByTestId("account-menu-button").click();
  await page.getByTestId("customize-sidebar").click();
  const panel = page.getByTestId("sidebar-customizer");
  await expect(panel.getByTestId("sidebar-account-unknown")).toBeVisible();
  await expect(panel.getByTestId("sidebar-read-only")).toHaveCount(0);
  await expect(panel.getByTestId("sidebar-add-shortcut")).toBeDisabled();
  fail = false;
  await panel.getByRole("button", { name: "Try again" }).click();
  await expect(panel.getByTestId("sidebar-account-unknown")).toHaveCount(0);
  await expect(panel.getByTestId("sidebar-add-shortcut")).toBeEnabled();
});

test("the sidebar over a dashboard is a modal drawer: Escape closes it, not the view", async ({ page }) => {
  await setup(page);
  await page.goto("/chat?c=c2");
  await page.getByTestId("dashboard-enter").click();
  await expect(page.getByTestId("dashboard-hud")).toBeVisible();
  // Beside the board the sidebar is its icon strip (there is always a way
  // back to a chat); the header's own sidebar button is the phone's.
  await expect(page.getByTestId("rail-nav")).toBeVisible();
  await expect(page.getByTestId("dashboard-sidebar-button")).toBeHidden();
  await expect(page.getByTestId("search-input")).toBeHidden();
  const opener = page.getByTestId("rail-expand");
  await opener.click();
  // Opened, the whole sidebar slides in over the board, above a scrim.
  await expect(page.getByTestId("search-input")).toBeVisible();
  await expect(page.getByTestId("dashboard-rail-scrim")).toBeVisible();
  // The focus moves into it, to its first control (the Customize gear). The
  // button that opened it stays in it as its Collapse button, so the focus
  // being somewhere in the drawer would not show the move.
  await expect(page.getByTestId("customize-sidebar-button")).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(page.getByTestId("search-input")).toBeHidden();
  await expect(page.getByTestId("dashboard-rail-scrim")).toHaveCount(0);
  await expect(page.getByTestId("dashboard-hud")).toBeVisible();
  await expect(page.getByTestId("rail-expand")).toBeFocused();
});

test("over a dashboard, a focus moved before the opening sidebar's first frame stays where it was moved", async ({ page }) => {
  await setup(page);
  await page.goto("/chat?c=c2");
  await page.getByTestId("dashboard-enter").click();
  await expect(page.getByTestId("dashboard-hud")).toBeVisible();
  // Open the drawer and move the focus to a chat row's ⋯ in one task, so no
  // animation frame comes between: what Enter on the expand button and a few
  // quick Tabs do on a busy machine (a voice-control or macro tool sends
  // them that fast). Only microtasks are awaited, for React to commit the
  // open.
  const moved = await page.evaluate(async () => {
    document.querySelector<HTMLElement>('[data-testid="rail-expand"]')!.click();
    let row: HTMLElement | null = null;
    for (let i = 0; i < 20 && !row; i++) {
      await Promise.resolve();
      row = document.querySelector<HTMLElement>('[data-dashboard-rail-wrapper] button[aria-label^="Conversation options for "]');
    }
    row?.focus();
    return document.activeElement === row ? row!.getAttribute("aria-label") : null;
  });
  expect(moved).toMatch(/^Conversation options for /);
  await expect(page.getByTestId("dashboard-rail-scrim")).toBeVisible();
  // Let the drawer's frame come and go: the focus stays on the row.
  await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
  expect(await page.evaluate(() => document.activeElement?.getAttribute("aria-label") ?? null)).toBe(moved);
});

test("over a dashboard, the sidebar's menus open in front of it", async ({ page }) => {
  await setup(page);
  await page.goto("/chat?c=c2");
  await page.getByTestId("dashboard-enter").click();
  await expect(page.getByTestId("dashboard-hud")).toBeVisible();
  const openDrawer = async () => {
    await page.getByTestId("rail-expand").click();
    await expect(page.getByTestId("dashboard-rail-scrim")).toBeVisible();
    // The drawer puts the focus on its first control (the Customize gear) a
    // frame after it opens. Wait for that frame: a focus given to a chat row
    // before it would be moved to the gear, and Enter would then open the
    // Customize popover instead of the row's menu.
    await expect(page.getByTestId("customize-sidebar-button")).toBeFocused();
  };
  await openDrawer();
  // What a person sees at a menu's centre is the menu, not the drawer or its scrim.
  const onTop = (menu: ReturnType<Page["locator"]>) =>
    menu.evaluate((el) => {
      const r = el.getBoundingClientRect();
      return el.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2));
    });
  // The account menu (the person's name at the foot of the sidebar)...
  await page.getByTestId("account-menu-button").click();
  const account = page.getByRole("menu").filter({ has: page.getByTestId("customize-sidebar") });
  await expect(account).toBeVisible();
  expect(await onTop(account)).toBe(true);
  // ...and its items take the click (Playwright refuses a covered target).
  await page.getByTestId("customize-sidebar").click();
  await expect(page.getByTestId("sidebar-customizer")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByTestId("sidebar-customizer")).toBeHidden();
  // That Escape closed the panel only: the sidebar is still open over the
  // board, with the focus back on the button that opened the panel
  // (escape-one-layer.spec.ts has every case).
  await expect(page.getByTestId("dashboard-rail-scrim")).toBeVisible();
  await expect(page.getByTestId("account-menu-button")).toBeFocused();
  // A chat row's ⋯ menu too.
  const kebab = page.getByRole("button", { name: /^Conversation options for / }).first();
  await kebab.focus();
  await page.keyboard.press("Enter");
  const rowMenu = page.getByRole("menu", { name: /^Options for / });
  await expect(rowMenu).toBeVisible();
  expect(await onTop(rowMenu)).toBe(true);
});

test("the admin page never saves over a workspace sidebar it could not load", async ({ page }) => {
  await setup(page, { admin: true });
  let fail = true;
  await page.route("**/api/admin/sidebar", (r: Route) =>
    fail
      ? r.fulfill({ status: 503, body: "unavailable" })
      : r.fulfill({ json: { layout: null, updated_by: "", updated_at: 0 } }),
  );
  await page.goto("/settings/admin/sidebar");
  await expect(page.getByTestId("admin-sidebar-retry")).toBeVisible();
  await expect(page.getByTestId("sidebar-preset-team")).toBeDisabled();
  await expect(page.getByTestId("admin-sidebar-save")).toBeDisabled();
  fail = false;
  await page.getByTestId("admin-sidebar-retry").click();
  await expect(page.getByTestId("sidebar-preset-team")).toBeEnabled();
  await page.getByTestId("sidebar-preset-team").click();
  await expect(page.getByTestId("admin-sidebar-save")).toBeEnabled();
});

test("Start from my sidebar never copies a sidebar that failed to load", async ({ page }) => {
  await setup(page, { admin: true });
  let ownFails = true;
  await page.route("**/api/sidebar", (r: Route) =>
    ownFails
      ? r.fulfill({ status: 502, body: "down" })
      : r.fulfill({
          json: {
            layout: { version: 1, items: [{ id: "patrols", kind: "builtin", label: "Ops" }], sections: [] },
            workspace_default: null,
          },
        }),
  );
  await page.route("**/api/admin/sidebar", (r: Route) =>
    r.fulfill({
      json: {
        // (Named on Patrols, the editor's first row: Chat is not a row.)
        layout: { version: 1, items: [{ id: "patrols", kind: "builtin", label: "Team default" }], sections: [] },
        updated_by: "boss@example.com",
        updated_at: 1_763_000_000,
      },
    }),
  );
  await page.goto("/settings/admin/sidebar");
  const names = page.getByTestId("admin-sidebar-editor").getByTestId("sidebar-item-name");
  await expect(names.first()).toHaveValue("Team default");
  await page.getByTestId("admin-sidebar-copy-mine").click();
  await expect(page.getByText("Couldn't load your sidebar, so nothing was copied. Try again.")).toBeVisible();
  await expect(names.first()).toHaveValue("Team default");
  await expect(page.getByTestId("admin-sidebar-save")).toBeDisabled();
  // Once the read recovers, the copy is retried and lands.
  ownFails = false;
  await page.getByTestId("admin-sidebar-copy-mine").click();
  await expect(names.first()).toHaveValue("Ops");
});

test("your own sidebar can pin a private chat; the workspace sidebar offers only what the team can see", async ({ page }) => {
  await setup(page, { admin: true });
  // Personal: a private chat (c5) is offered and pins.
  await page.goto("/chat");
  await page.getByTestId("account-menu-button").click();
  await page.getByTestId("customize-sidebar").click();
  const panel = page.getByTestId("sidebar-customizer");
  await panel.getByTestId("sidebar-add-shortcut").click();
  await expect(pickerOption(page, /Vendor comparison/)).toBeVisible();
  await pickerOption(page, /Vendor comparison/).click();
  await expect(page.getByTestId("rail-nav").getByText("Vendor comparison")).toBeVisible();

  // Workspace: the same private chat is not offered; the multiplayer chat is.
  await page.route("**/api/admin/sidebar", (r: Route) =>
    r.fulfill({
      json: {
        layout: { version: 1, items: [{ id: "s-p", kind: "chat", ref: "c5", title: "Vendor comparison" }], sections: [] },
        updated_by: "e2e@example.com",
        updated_at: 1_763_000_000,
      },
    }),
  );
  await page.goto("/settings/admin/sidebar");
  const editor = page.getByTestId("admin-sidebar-editor");
  // A private pin already in the workspace default is flagged.
  await expect(editor.getByTestId("sidebar-item-not-shared")).toHaveCount(1);
  await editor.getByTestId("sidebar-add-shortcut").click();
  await expect(pickerOption(page, /All-hands war room/).first()).toBeVisible();
  await expect(pickerOption(page, /Vendor comparison/)).toHaveCount(0);
  await expect(pickerOption(page, /Draft launch email/)).toHaveCount(0);
});

test("the sidebar cannot be changed until the saved one has loaded", async ({ page }) => {
  const { puts } = await setup(page);
  let fail = true;
  await page.route("**/api/sidebar", (r: Route) =>
    fail ? r.fulfill({ status: 502, body: "down" }) : r.fulfill({ json: { layout: null, workspace_default: null } }),
  );
  await page.goto("/chat");
  await page.getByRole("button", { name: "Options for Vendor comparison" }).click();
  await expect(page.getByTestId("add-to-sidebar")).toHaveCount(0);
  await page.keyboard.press("Escape");
  await page.getByTestId("account-menu-button").click();
  await page.getByTestId("customize-sidebar").click();
  const panel = page.getByTestId("sidebar-customizer");
  await expect(panel.getByTestId("sidebar-unavailable")).toBeVisible();
  await expect(panel.getByTestId("sidebar-preset-chat")).toBeDisabled();
  expect(puts).toEqual([]);
  fail = false;
  await panel.getByRole("button", { name: "Try again" }).click();
  await expect(panel.getByTestId("sidebar-preset-chat")).toBeEnabled();
});

test("Analytics is never pinned for the whole team", async ({ page }) => {
  await setup(page, { admin: true });
  await page.route("**/api/admin/sidebar", (r: Route) => r.fulfill({ json: { layout: null, updated_by: "", updated_at: 0 } }));
  await page.goto("/settings/admin/sidebar");
  await page.getByTestId("admin-sidebar-editor").getByTestId("sidebar-add-shortcut").click();
  await expect(page.getByRole("option", { name: /Guides/ })).toBeVisible();
  await expect(page.getByRole("option", { name: /Analytics/ })).toHaveCount(0);
});

test("a workspace pin to a chat that is plainly here shows even when the team list fails", async ({ page }) => {
  await setup(page, {
    workspace: { version: 1, items: [{ id: "s-own", kind: "chat", ref: "c4", label: "Launch email" }], sections: [] },
  });
  await page.route("**/api/conversations?*", (r: Route) => {
    const url = new URL(r.request().url());
    if (url.searchParams.get("scope") === "team") return r.fulfill({ status: 500, body: "down" });
    if (url.searchParams.get("archived") === "true") return r.fulfill({ json: { conversations: [] } });
    return r.fulfill({ json: { conversations: [] } });
  });
  await page.goto("/chat");
  await expect(page.getByTestId("rail-nav").getByText("Launch email")).toBeVisible();
});

test("a pin to a deleted project reads as not available once projects have loaded", async ({ page }) => {
  await setup(page, {
    own: { version: 1, items: [{ id: "s-gone", kind: "project", ref: "p-gone", title: "Old project" }], sections: [] },
  });
  await page.route("**/api/projects", (r: Route) => r.fulfill({ json: { projects: [] } }));
  await page.goto("/chat");
  // The row keeps its name (so it can be found and removed), dimmed, and
  // says why in its tooltip.
  const gone = page.getByTestId("rail-shortcut");
  await expect(gone).toHaveText("Old project");
  await expect(gone).toHaveAttribute("title", "Old project — not available to you");
  await expect(gone).toHaveClass(/opacity-55/);
});

test("the workspace editor flags an archived chat pinned there, and never copies Analytics", async ({ page }) => {
  await setup(page, { admin: true });
  await page.route("**/api/conversations?*", (r: Route) => {
    const url = new URL(r.request().url());
    if (url.searchParams.get("archived") === "true")
      return r.fulfill({ json: { conversations: [{ id: "c-old", title: "Old board", archived_at: 1 }] } });
    return r.fulfill({ json: { conversations: [] } });
  });
  await page.route("**/api/admin/sidebar", (r: Route) =>
    r.fulfill({
      json: {
        layout: { version: 1, items: [{ id: "s-old", kind: "chat", ref: "c-old", title: "Old board" }], sections: [] },
        updated_by: "e2e@example.com",
        updated_at: 1_763_000_000,
      },
    }),
  );
  await page.route("**/api/sidebar", (r: Route) =>
    r.fulfill({
      json: { layout: { version: 1, items: [{ id: "s-a", kind: "page", ref: "analytics" }], sections: [] }, workspace_default: null },
    }),
  );
  await page.goto("/settings/admin/sidebar");
  const editor = page.getByTestId("admin-sidebar-editor");
  await expect(editor.getByTestId("sidebar-item-not-shared")).toHaveCount(1);
  await page.getByTestId("admin-sidebar-copy-mine").click();
  await expect(editor.getByTestId("sidebar-item-not-shared")).toHaveCount(0);
  await expect(editor.getByPlaceholder("Analytics")).toHaveCount(0);
});

test("a dashboard shortcut's link opens as a dashboard, even in a new tab", async ({ page }) => {
  await setup(page, {
    own: { version: 1, items: [{ id: "s-board", kind: "chat", ref: "c2", title: "Revenue board", view: "dashboard" }], sections: [] },
  });
  await page.goto("/chat?c=c4");
  const href = await page.getByTestId("rail-shortcut").getAttribute("href");
  expect(href).toBe("/chat?c=c2&view=dashboard");
  // Following the raw URL (a new tab, a copied link) honours the view too.
  await page.goto(href!);
  await expect(page.getByTestId("dashboard-hud")).toBeVisible();
  await expect(page).toHaveURL(/\/chat$/);
});
