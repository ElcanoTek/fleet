import { test, expect } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

// Mocked e2e for the keyboard-shortcut layer (#306): "?" opens the discoverable
// help overlay, it lists the wired shortcuts grouped by area, an inline filter
// narrows the list, and Escape closes it. The sidebar "?" button is the mouse
// equivalent. Every /api/* call is intercepted by mockChatBoot, so the suite is
// deterministic (no Go chat-server).

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

test('"?" opens the shortcuts help overlay and Escape closes it', async ({ page }) => {
  await mockChatBoot(page);
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });

  // Press "?" from the document body (no input focused) — the overlay appears.
  await page.keyboard.press("?");
  await expect(page.getByTestId("shortcuts-overlay")).toBeVisible();
  // It documents the global actions, grouped.
  await expect(page.getByTestId("shortcuts-list")).toContainText("New conversation");
  await expect(page.getByTestId("shortcuts-list")).toContainText("Focus search");
  expect(await page.getByTestId("shortcut-row").count()).toBeGreaterThan(0);

  await page.keyboard.press("Escape");
  await expect(page.getByTestId("shortcuts-overlay")).toBeHidden();
});

test("the sidebar shortcuts button opens the overlay (mouse equivalent)", async ({ page }) => {
  await mockChatBoot(page);
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });

  await page.getByTestId("shortcuts-button").click();
  await expect(page.getByTestId("shortcuts-overlay")).toBeVisible();

  // Inline filter narrows the list to matching rows.
  await page.getByTestId("shortcuts-filter").fill("newline");
  const rows = page.getByTestId("shortcut-row");
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toContainText("newline");

  // A non-matching filter shows the empty state.
  await page.getByTestId("shortcuts-filter").fill("zzz-nope");
  await expect(page.getByTestId("shortcuts-empty")).toBeVisible();

  // The explicit close button dismisses it.
  await page.getByTestId("shortcuts-close").click();
  await expect(page.getByTestId("shortcuts-overlay")).toBeHidden();
});

// Nothing in the shortcut list takes the focus, so while the list is taller
// than its box the box itself is a Tab stop: without one, a keyboard could not
// scroll to the rows below the fold. A list short enough to fit is no stop.
test("a keyboard reaches the shortcut list while it scrolls, and scrolls it", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 640 });
  await mockChatBoot(page);
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });

  await page.keyboard.press("?");
  const filter = page.getByTestId("shortcuts-filter");
  await expect(filter).toBeFocused();
  // The rows' screen-reader text stays inside the box that scrolls: placed
  // against the panel, it made the clipped panel taller than it is.
  const panel = page.getByTestId("shortcuts-overlay");
  expect(await panel.evaluate((el) => el.scrollHeight - el.clientHeight)).toBeLessThanOrEqual(1);
  await expect(page.getByTestId("shortcuts-list")).toHaveAttribute("tabindex", "0");
  await page.keyboard.press("Tab");
  const list = page.getByRole("group", { name: "Shortcut list" });
  await expect(list).toBeFocused();
  expect(await list.evaluate((el) => el.scrollTop)).toBe(0);
  await page.keyboard.press("End");
  await expect.poll(() => list.evaluate((el) => el.scrollTop)).toBeGreaterThan(0);

  // Filtered to one row, the list fits: Tab goes from the filter round to Close.
  await filter.fill("newline");
  await expect(page.getByTestId("shortcut-row")).toHaveCount(1);
  await expect(page.getByTestId("shortcuts-list")).not.toHaveAttribute("tabindex");
  await page.keyboard.press("Tab");
  await expect(page.getByTestId("shortcuts-close")).toBeFocused();
});

test("j / k move the conversation focus cursor through the visible list", async ({ page }) => {
  await mockChatBoot(page, {
    conversations: [
      { id: "conv-alpha", title: "Alpha thread" },
      { id: "conv-bravo", title: "Bravo thread" },
    ],
  });
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });

  const alpha = page.locator('[data-conversation-id="conv-alpha"]');
  const bravo = page.locator('[data-conversation-id="conv-bravo"]');
  await expect(alpha).toBeVisible();

  // No cursor initially; first "j" lands on the first row.
  await expect(alpha).not.toHaveAttribute("data-focused", "true");
  await page.keyboard.press("j");
  await expect(alpha).toHaveAttribute("data-focused", "true");

  // "j" advances to the next row; "k" goes back.
  await page.keyboard.press("j");
  await expect(bravo).toHaveAttribute("data-focused", "true");
  await expect(alpha).not.toHaveAttribute("data-focused", "true");
  await page.keyboard.press("k");
  await expect(alpha).toHaveAttribute("data-focused", "true");

  // Enter opens the focused conversation (fires its GET).
  await page.keyboard.press("j"); // focus Bravo
  await expect(bravo).toHaveAttribute("data-focused", "true");
  const opened = page.waitForRequest((req) => req.url().includes("/api/conversations/conv-bravo"));
  await page.keyboard.press("Enter");
  await opened;

  // The help overlay documents the new list-navigation shortcuts.
  await page.keyboard.press("?");
  await expect(page.getByTestId("shortcuts-list")).toContainText("Focus next conversation");
  await expect(page.getByTestId("shortcuts-list")).toContainText("Rename the focused conversation");
});

test('"?" typed into the composer does NOT open the overlay (no hijack while typing)', async ({
  page,
}) => {
  await mockChatBoot(page);
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });

  const composer = page.getByRole("textbox").first();
  await composer.click();
  await composer.type("why? ");
  // The "?" landed in the textarea as text; no overlay was triggered.
  await expect(composer).toHaveValue("why? ");
  await expect(page.getByTestId("shortcuts-overlay")).toBeHidden();
});

test("j / k never put the cursor on a row the sidebar does not show", async ({ page }) => {
  await mockChatBoot(page, {
    conversations: [
      { id: "conv-alpha", title: "Alpha thread" },
      { id: "conv-bravo", title: "Bravo thread", pinned: true },
    ],
  });
  // Pinned and Chats folded: none of the person's chats is drawn.
  await page.route("**/api/sidebar", (r) =>
    r.fulfill({
      json: {
        layout: { version: 1, items: [], sections: [{ id: "pinned", collapsed: true }, { id: "projects" }, { id: "chats", collapsed: true }] },
        workspace_default: null,
      },
    }),
  );
  let opened = false;
  page.on("request", (req) => {
    if (/\/api\/conversations\/conv-(alpha|bravo)(\?|$)/.test(req.url())) opened = true;
  });
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });
  await expect(page.getByTestId("pinned-section")).toBeVisible();
  await expect(page.locator('[data-rail-body] [data-own-row][data-conversation-id]')).toHaveCount(0);

  // The page opens the most recent chat as it boots; that is not the
  // shortcut's doing.
  opened = false;
  await page.keyboard.press("j");
  await page.keyboard.press("k");
  await expect(page.locator('[data-focused="true"]')).toHaveCount(0);
  // With no cursor, Enter opens nothing.
  await page.keyboard.press("Enter");
  await page.waitForTimeout(300);
  expect(opened).toBe(false);
});
