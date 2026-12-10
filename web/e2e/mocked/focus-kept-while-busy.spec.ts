import { test, expect, type Page, type Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

// A control pressed from the keyboard and then disabled while its work runs
// never drops the focus onto the page. Natively disabled, a focused control
// loses the focus in Chromium (it moves to <body>): the next Tab started at
// the top of the page behind the dialog, and a screen reader lost its place.
// Flag's Button keeps the focus (aria-disabled while busy); DialogShell puts
// a focus lost any other way (a raw button, a field) back on the dialog; the
// composer's Send keeps it and Stop hands it to the message field.

const OWN = { id: "own1", title: "Reklaim Opti workbench", user_email: "e2e@example.com", multiplayer: true };

async function boot(page: Page) {
  await mockChatBoot(page, { conversations: [OWN] });
  await page.route("**/api/me", (r: Route) => r.fulfill({ json: { email: "e2e@example.com", role: "member" } }));
  await page.route("**/api/admin/settings", (r: Route) => r.fulfill({ status: 403, body: "forbidden" }));
  await page.route("**/api/projects", (r: Route) => r.fulfill({ json: { projects: [] } }));
  await page.route("**/api/patrols", (r: Route) => r.fulfill({ json: { patrols: [] } }));
  await page.route("**/api/sidebar", (r: Route) => r.fulfill({ json: { layout: null, workspace_default: null } }));
}

// A request held open until the test lets it go: the action stays busy.
function hold(): { wait: Promise<void>; release: () => void } {
  let release = () => {};
  const wait = new Promise<void>((resolve) => {
    release = resolve;
  });
  return { wait, release };
}

// Where the focus is: an element's test id, label or tag ("BODY" when lost).
const focused = (page: Page) =>
  page.evaluate(() => {
    const el = document.activeElement as HTMLElement | null;
    if (!el) return "none";
    return el.dataset.testid ?? el.getAttribute("aria-label") ?? el.tagName;
  });

// Presses Tab until `isThere` (at most 12 times).
async function tabTo(page: Page, isThere: () => Promise<boolean>) {
  for (let i = 0; i < 12 && !(await isThere()); i++) await page.keyboard.press("Tab");
  expect(await isThere()).toBe(true);
}

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

test("a busy Button pressed from the keyboard in a dialog keeps the focus", async ({ page }) => {
  await boot(page);
  const gate = hold();
  await page.route("**/api/conversations/own1/transfer", async (r: Route) => {
    await gate.wait;
    await r.fulfill({ status: 400, contentType: "text/plain", body: "that person can't take this chat\n" });
  });
  await page.goto("/chat");
  await page.getByRole("button", { name: "Conversation options for Reklaim Opti workbench" }).click();
  await page.getByRole("menuitem", { name: "Transfer ownership…", exact: true }).click();
  const dialog = page.getByTestId("transfer-chat-dialog");
  await dialog.getByTestId("transfer-chat-email").fill("sam@reklaim.example");
  const confirm = dialog.getByTestId("transfer-chat-confirm");
  await tabTo(page, () => confirm.evaluate((el) => el === document.activeElement));

  await page.keyboard.press("Enter");
  await expect(confirm).toHaveText("Transferring…");
  // Long enough for Chromium to have dropped a natively disabled button's focus.
  await page.waitForTimeout(300);
  expect(await focused(page)).toBe("transfer-chat-confirm");
  await expect(confirm).toHaveAttribute("aria-disabled", "true");
  await expect(confirm).toBeDisabled();

  gate.release();
  await expect(dialog.getByTestId("transfer-chat-error")).toContainText("can't take this chat");
  await expect(confirm).toBeEnabled();
  await expect(confirm).toBeFocused();
});

test("a held Button ignores every press while busy: Enter, Space, a script click and a mouse click", async ({ page }) => {
  await boot(page);
  const gate = hold();
  let exports = 0;
  // Download's own click handler has no busy check: only the hold stops a
  // second export.
  await page.route("**/api/conversations/own1/export**", async (r: Route) => {
    exports++;
    await gate.wait;
    await r.fulfill({ status: 500, contentType: "text/plain", body: "the export failed\n" });
  });
  await page.goto("/chat");
  await page.getByRole("button", { name: "Conversation options for Reklaim Opti workbench" }).click();
  await page.getByRole("menuitem", { name: "Download chat…", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Download chat" });
  const download = dialog.getByRole("button", { name: "Download", exact: true });
  await tabTo(page, () => download.evaluate((el) => el === document.activeElement));

  await page.keyboard.press("Enter");
  const preparing = dialog.getByRole("button", { name: "Preparing…" });
  await expect(preparing).toHaveAttribute("aria-disabled", "true");
  await expect.poll(() => exports).toBe(1);
  await page.keyboard.press("Enter");
  await page.keyboard.press("Space");
  await preparing.evaluate((el) => (el as HTMLButtonElement).click());
  await page.waitForTimeout(300);
  expect(exports).toBe(1);
  await expect(preparing).toBeFocused();
  // A mouse click goes through the held button (pointer-events: none) to the
  // dialog under it, which takes the focus as a click on its text would.
  const box = (await preparing.boundingBox())!;
  await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2);
  await page.waitForTimeout(300);
  expect(exports).toBe(1);
  expect(await dialog.evaluate((el) => el.contains(document.activeElement))).toBe(true);

  gate.release();
  await expect(dialog.getByRole("alert")).toBeVisible();
  // The backdrop the rescue made focusable draws no ring round the screen
  // when it has the focus after keyboard use.
  const ring = await dialog.evaluate((el) => {
    (el as HTMLElement).focus();
    return { focused: document.activeElement === el, outline: getComputedStyle(el).outlineStyle };
  });
  expect(ring).toEqual({ focused: true, outline: "none" });
});

test("a field disabled while its dialog is busy gives the focus back to the dialog", async ({ page }) => {
  await boot(page);
  const gate = hold();
  let sent = 0;
  await page.route("**/api/conversations/own1/transfer", async (r: Route) => {
    sent++;
    await gate.wait;
    await r.fulfill({ status: 400, contentType: "text/plain", body: "that person can't take this chat\n" });
  });
  await page.goto("/chat");
  await page.getByRole("button", { name: "Conversation options for Reklaim Opti workbench" }).click();
  await page.getByRole("menuitem", { name: "Transfer ownership…", exact: true }).click();
  const dialog = page.getByTestId("transfer-chat-dialog");
  const email = dialog.getByTestId("transfer-chat-email");
  await expect(email).toBeFocused();
  await email.pressSequentially("sam@reklaim.example");

  // Enter in the field submits; the field is disabled while it sends.
  await page.keyboard.press("Enter");
  await expect(email).toBeDisabled();
  await expect(dialog).toBeFocused();
  await page.waitForTimeout(300);
  expect(await focused(page)).toBe("transfer-chat-dialog");
  // Tab goes on inside the dialog, not from the top of the page.
  await page.keyboard.press("Tab");
  expect(await dialog.evaluate((el) => el.contains(document.activeElement))).toBe(true);

  gate.release();
  await expect(dialog.getByTestId("transfer-chat-error")).toBeVisible();
  expect(sent).toBe(1);
});

test("a raw button disabled while it deletes gives the focus back to its dialog", async ({ page }) => {
  await boot(page);
  const gate = hold();
  await page.route("**/api/conversations/own1", async (r: Route) => {
    if (r.request().method() !== "DELETE") return r.fallback();
    await gate.wait;
    await r.fulfill({ status: 500, body: "the store is unavailable" });
  });
  await page.goto("/chat");
  await page.getByRole("button", { name: "Conversation options for Reklaim Opti workbench" }).click();
  await page.getByRole("menuitem", { name: "Delete…" }).click();
  const dialog = page.getByRole("dialog", { name: "Delete chat?" });
  const del = dialog.getByRole("button", { name: "Delete", exact: true });
  await tabTo(page, () => del.evaluate((el) => el === document.activeElement));

  await page.keyboard.press("Enter");
  await expect(dialog.getByRole("button", { name: "Deleting…" })).toBeDisabled();
  await expect(dialog).toBeFocused();
  await page.waitForTimeout(300);
  expect(await dialog.evaluate((el) => el.contains(document.activeElement))).toBe(true);
  gate.release();
});

test("Send pressed from the keyboard keeps the focus, and Stop hands it to the message field", async ({ page }) => {
  await boot(page);
  const gate = hold();
  await page.route("**/api/chat", async (r: Route) => {
    await gate.wait;
    await r.abort().catch(() => {});
  });
  await page.route("**/api/conversations/*/cancel", (r: Route) => r.fulfill({ json: {} }));
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });
  const field = page.getByRole("textbox").first();
  await field.fill("Run the checks");
  const send = page.getByRole("button", { name: "Send message" });
  await tabTo(page, () => send.evaluate((el) => el === document.activeElement));

  await page.keyboard.press("Enter");
  // The field is emptied, which disables Send: it keeps the focus.
  await expect(field).toHaveValue("");
  await page.waitForTimeout(300);
  expect(await focused(page)).toBe("Send message");
  await expect(send).toHaveAttribute("aria-disabled", "true");

  // Stop sits just before Send. Pressed from the keyboard, the turn ends and
  // the focus goes to the message field, not the page.
  const stop = page.getByRole("button", { name: "Stop generating" });
  await page.keyboard.press("Shift+Tab");
  await expect(stop).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(stop).toHaveCount(0);
  await expect(field).toBeFocused();
  gate.release();
});

test("Stop pressed with the mouse leaves the message field alone", async ({ page }) => {
  await boot(page);
  const gate = hold();
  await page.route("**/api/chat", async (r: Route) => {
    await gate.wait;
    await r.abort().catch(() => {});
  });
  await page.route("**/api/conversations/*/cancel", (r: Route) => r.fulfill({ json: {} }));
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });
  const field = page.getByRole("textbox").first();
  await field.fill("Run the checks");
  await page.getByRole("button", { name: "Send message" }).click();
  const stop = page.getByRole("button", { name: "Stop generating" });
  await stop.click();
  await expect(stop).toHaveCount(0);
  await page.waitForTimeout(300);
  // On a phone, focusing the field would open the on-screen keyboard.
  await expect(field).not.toBeFocused();
  gate.release();
});
