import { test, expect } from "@playwright/test";
import type { Locator, Page } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

// Every dialog the sidebar opens is drawn above it and takes its own clicks,
// wherever the sidebar floats over the page: the 640–900px overlay, the phone
// drawer and the drawer over a dashboard. Between 640 and 900px the overlay
// sidebar used to sit above most of them (z-[380]/z-[390] against DialogShell's
// z-50): "Delete chat?" opened behind it, and a click on Delete landed on the
// sidebar's scrim, which closed the sidebar and deleted nothing. The stacking
// layers in globals.css now put the sidebar below every dialog and menu
// (layers.test.ts keeps the order); these tests click through the real thing.

const PROJECT = {
  id: "p-team",
  owner_email: "e2e@example.com",
  name: "Research",
  team_id: "Platform",
  instructions: "",
  mcp_servers: [],
  created_at: 1_700_000_000,
  updated_at: 1_700_000_500,
};
const DRAFTS = { ...PROJECT, id: "p-private", name: "Drafts", team_id: "" };

const CONVERSATIONS = [
  { id: "c-open", title: "Acme Renewal" },
  { id: "c-loose", title: "Loose Recent" },
  { id: "c-shared", title: "Shared findings", project_id: PROJECT.id, team_visible: true },
];

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

async function boot(page: Page, width: number, path = "/chat") {
  await page.setViewportSize({ width, height: 900 });
  await mockChatBoot(page, { conversations: CONVERSATIONS });
  await page.route("**/api/me", (r) => r.fulfill({ json: { team_id: "Platform", email: "e2e@example.com", role: "member" } }));
  await page.route("**/api/conversations/*/queue", (r) => r.fulfill({ json: { messages: [] } }));
  await page.route("**/api/projects", (r) => r.fulfill({ json: { projects: [PROJECT, DRAFTS] } }));
  for (const id of [PROJECT.id, DRAFTS.id]) {
    await page.route(`**/api/projects/${id}/conversations`, (r) => r.fulfill({ json: { conversations: [] } }));
    await page.route(`**/api/projects/${id}/team-conversations`, (r) => r.fulfill({ json: { conversations: [] } }));
    await page.route(`**/api/projects/${id}/files`, (r) => r.fulfill({ json: { files: [], truncated: false } }));
    await page.route(`**/api/projects/${id}/memories`, (r) => r.fulfill({ json: { memories: [] } }));
    await page.route(`**/api/projects/${id}/impact`, (r) => r.fulfill({ json: { chats_from_teammates: 0 } }));
    await page.route(`**/api/projects/${id}/members`, (r) => r.fulfill({ json: { members: ["e2e@example.com"] } }));
  }
  await page.goto(path);
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });
}

// Opens the sidebar the way the width offers it, and waits until it is in
// place over the page.
async function openSidebar(page: Page) {
  const sidebar = page.getByRole("complementary", { name: "Primary navigation" });
  const expand = page.getByRole("button", { name: "Expand sidebar", exact: true });
  if (await expand.isVisible()) {
    await expand.click();
    await expect(page.getByRole("button", { name: "Collapse sidebar", exact: true })).toBeVisible();
    await expect.poll(async () => (await sidebar.boundingBox())?.width ?? 0).toBeGreaterThan(200);
  } else {
    await page.getByRole("button", { name: "Open sidebar", exact: true }).click();
    await expect.poll(async () => (await sidebar.boundingBox())?.x).toBe(0);
  }
  return sidebar;
}

// What a person clicks at the middle of `target` is `target`, not the sidebar
// or its scrim drawn over it.
async function expectOnTop(dialog: Locator, target: Locator) {
  await expect(dialog).toBeVisible();
  // Let the entrance animation settle (a looping one, a spinner, never does;
  // one whose element is replaced as the dialog loads is cancelled).
  await dialog.evaluate((el) =>
    Promise.allSettled(
      el
        .getAnimations({ subtree: true })
        .filter((a) => a.effect?.getTiming().iterations !== Infinity)
        .map((a) => a.finished),
    ),
  );
  const hit = await target.evaluate((el) => {
    const r = el.getBoundingClientRect();
    const at = document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2);
    return el.contains(at) ? "target" : `${at?.tagName ?? "nothing"} ${at?.getAttribute("aria-label") ?? ""}`.trim();
  });
  expect(hit).toBe("target");
}

async function rowMenu(page: Page, sidebar: Locator, title: string, item: string) {
  await sidebar.getByRole("button", { name: `Conversation options for ${title}` }).click();
  await page.getByRole("menuitem", { name: item }).click();
}

// The reported case, at each width where the sidebar floats over the page:
// the Delete button takes the click and the chat is deleted.
for (const width of [640, 768, 900, 390]) {
  test(`Delete chat? over the sidebar at ${width}px takes its click and deletes the chat`, async ({ page }) => {
    await boot(page, width);
    const sidebar = await openSidebar(page);
    await rowMenu(page, sidebar, "Loose Recent", "Delete…");
    const dialog = page.getByRole("dialog", { name: "Delete chat?" });
    const confirm = dialog.getByRole("button", { name: "Delete", exact: true });
    await expect(dialog).toBeVisible();
    // The sidebar is still open behind the dialog.
    await expect.poll(async () => (await sidebar.boundingBox())?.width ?? 0).toBeGreaterThan(200);
    await expectOnTop(dialog, confirm);
    await Promise.all([
      page.waitForRequest((r) => r.method() === "DELETE" && new URL(r.url()).pathname === "/api/conversations/c-loose"),
      confirm.click(),
    ]);
    await expect(dialog).toHaveCount(0);
  });
}

test("Delete chat? over the sidebar drawn over a dashboard takes its click", async ({ page }) => {
  await boot(page, 1280, "/chat?c=c-open");
  await page.getByTestId("dashboard-enter").click();
  await expect(page.getByTestId("dashboard-hud")).toBeVisible();
  await page.getByTestId("rail-expand").click();
  await expect(page.getByTestId("dashboard-rail-scrim")).toBeVisible();
  const sidebar = page.getByRole("complementary", { name: "Primary navigation" });
  await rowMenu(page, sidebar, "Loose Recent", "Delete…");
  const dialog = page.getByRole("dialog", { name: "Delete chat?" });
  const confirm = dialog.getByRole("button", { name: "Delete", exact: true });
  await expect(page.getByTestId("dashboard-rail-scrim")).toBeVisible();
  await expectOnTop(dialog, confirm);
  await Promise.all([
    page.waitForRequest((r) => r.method() === "DELETE" && new URL(r.url()).pathname === "/api/conversations/c-loose"),
    confirm.click(),
  ]);
  await expect(dialog).toHaveCount(0);
});

// Every other dialog the expanded overlay sidebar opens (or that opens while
// it is open), across the overlay's widths: each one is on top where its
// controls are, with the sidebar still open behind it.
for (const width of [640, 768, 900]) {
  test(`every dialog the overlay sidebar opens is above it at ${width}px`, async ({ page }) => {
    await boot(page, width);
    type Case = { name: string; open: (sidebar: Locator) => Promise<void>; dialog: Locator; target: Locator };
    const dialogNamed = (name: string | RegExp) => page.getByRole("dialog", { name });
    const cases: Case[] = [
      {
        name: "Share",
        open: (s) => rowMenu(page, s, "Loose Recent", "Share…"),
        dialog: dialogNamed("Share this chat"),
        target: dialogNamed("Share this chat").getByRole("button").first(),
      },
      {
        name: "Transfer ownership",
        open: (s) => rowMenu(page, s, "Loose Recent", "Transfer ownership…"),
        dialog: page.getByTestId("transfer-chat-dialog"),
        target: page.getByTestId("transfer-chat-email"),
      },
      {
        name: "Download chat",
        open: (s) => rowMenu(page, s, "Loose Recent", "Download chat…"),
        dialog: dialogNamed("Download chat"),
        target: page.getByRole("button", { name: "Close download dialog" }),
      },
      {
        name: "Move to project",
        open: async (s) => {
          await s.getByRole("button", { name: /^Project Research/ }).click();
          await s.getByRole("button", { name: "Conversation options for Shared findings" }).click();
          await page.getByRole("menuitem", { name: "Move to project", exact: true }).click();
          await page.getByRole("menuitem", { name: "Drafts", exact: true }).click();
        },
        dialog: page.getByTestId("move-chat-confirm"),
        target: page.getByTestId("move-chat-confirm").getByRole("button", { name: "Cancel", exact: true }),
      },
      {
        name: "Delete project",
        open: async (s) => {
          await s.getByRole("button", { name: "Project options for Research" }).click();
          await page.getByRole("menuitem", { name: "Delete project", exact: true }).click();
        },
        dialog: page.getByTestId("rail-delete-project-confirm"),
        target: page.getByTestId("rail-delete-project-confirm").getByRole("button", { name: "Cancel", exact: true }),
      },
      {
        name: "Project settings",
        open: async (s) => {
          await s.getByRole("button", { name: "Project options for Research" }).click();
          await page.getByRole("menuitem", { name: "Project settings…" }).click();
        },
        dialog: dialogNamed("Settings for Research"),
        target: dialogNamed("Settings for Research").getByRole("button", { name: "Cancel", exact: true }),
      },
      {
        name: "Select chats, then Delete selected",
        open: async (s) => {
          await s.getByTestId("recent-sort").click();
          await page.getByTestId("chats-menu-select").click();
          await s.getByRole("button", { name: /Loose Recent/ }).click();
          await s.getByRole("button", { name: "Delete selected" }).click();
        },
        dialog: dialogNamed(/^Delete 1 /),
        target: dialogNamed(/^Delete 1 /).getByRole("button", { name: "Cancel", exact: true }),
      },
      {
        name: "New project",
        open: async (s) => {
          await s.getByTestId("new-menu-button").click();
          await page.getByTestId("new-menu-project").click();
        },
        dialog: page.getByTestId("new-project-dialog"),
        target: page.getByTestId("new-project-dialog").getByRole("textbox").first(),
      },
      {
        name: "New patrol (the Patrol Launchpad)",
        open: async (s) => {
          await s.getByTestId("new-menu-button").click();
          await page.getByTestId("new-menu-patrol").click();
        },
        dialog: page.getByTestId("patrol-launchpad"),
        target: page.getByTestId("patrol-launchpad").getByRole("button").first(),
      },
      {
        name: "Customize sidebar",
        open: async (s) => {
          await s.getByTestId("account-menu-button").click();
          await page.getByTestId("customize-sidebar").click();
        },
        dialog: page.getByTestId("sidebar-customizer"),
        target: page.getByTestId("sidebar-customizer").getByRole("button").first(),
      },
      {
        name: "Keyboard shortcuts (opened while it is open)",
        open: async () => {
          await page.keyboard.press("Shift+Slash");
        },
        dialog: page.getByTestId("shortcuts-overlay"),
        target: page.getByTestId("shortcuts-close"),
      },
    ];
    for (const c of cases) {
      await test.step(c.name, async () => {
        const sidebar = page.getByRole("complementary", { name: "Primary navigation" });
        if (await page.getByRole("button", { name: "Expand sidebar", exact: true }).isVisible()) await openSidebar(page);
        await c.open(sidebar);
        // The sidebar is still open behind the dialog: the case the check is about.
        await expect(page.getByRole("button", { name: "Collapse sidebar", exact: true })).toBeVisible();
        await expectOnTop(c.dialog, c.target);
        await page.keyboard.press("Escape");
        await expect(c.dialog).toBeHidden();
        // Leave select mode, so the next step starts from the plain list.
        const exit = sidebar.getByRole("button", { name: "Exit selection" });
        if (await exit.isVisible()) await exit.click();
      });
    }
  });
}

// A second click-through, on a confirm the sidebar's own Chats menu opens:
// "Delete temporary chats…" over the overlay sidebar sends its request.
test("the Chats menu's Delete all over the overlay sidebar takes its click", async ({ page }) => {
  await boot(page, 768);
  const sidebar = await openSidebar(page);
  await sidebar.getByTestId("recent-sort").click();
  await page.getByTestId("delete-temporary-chats").click();
  const dialog = page.getByRole("dialog", { name: "Delete all temporary chats?" });
  const confirm = dialog.getByRole("button", { name: "Delete all", exact: true });
  await expectOnTop(dialog, confirm);
  await Promise.all([
    page.waitForRequest((r) => r.method() === "DELETE" && new URL(r.url()).pathname === "/api/conversations"),
    confirm.click(),
  ]);
  await expect(dialog).toHaveCount(0);
});
