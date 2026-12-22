import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

// The Session expired dialog's two ways back, driven through the real gateway
// (/login, the parked return path) with only /api/* mocked: a new-tab sign-in
// resumes the page in place, and a same-tab one brings the draft text back.

const DRAFT = "Compare Q3 and Q4 pacing";

test.beforeEach(async ({ context, page }) => {
  await loginViaCookie(context);
  // An existing chat, so a plain landing on /chat would open it and not the
  // new chat the draft belongs to.
  await mockChatBoot(page, { conversations: [{ id: "conv-1", title: "Older chat" }] });
});

async function openNewChatWithDraft(page: Page) {
  await page.goto("/chat?persona=default");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });
  await page.getByRole("textbox").first().fill(DRAFT);
}

// expireSession makes the next wake find the session gone; the returned
// function is the new sign-in.
async function expireSession(page: Page) {
  let live = false;
  await page.route("**/api/session", (r: Route) =>
    live
      ? r.fulfill({ json: { email: "e2e@example.com" } })
      : r.fulfill({ status: 401, json: { error: "Unauthorized" } }),
  );
  await expect(async () => {
    await page.evaluate(() => window.dispatchEvent(new Event("online")));
    await expect(page.getByRole("dialog", { name: "Session expired" })).toBeVisible({ timeout: 500 });
  }).toPass({ timeout: 40_000 });
  return () => {
    live = true;
  };
}

test("signing in from a new tab resumes the page with its draft and attached file", async ({ page }) => {
  await openNewChatWithDraft(page);
  await page.locator('input[type="file"]').first().setInputFiles({
    name: "pacing.csv",
    mimeType: "text/csv",
    buffer: Buffer.from("a,b\n1,2\n"),
  });
  await expect(page.getByText("pacing.csv")).toBeVisible();

  const signIn = await expireSession(page);
  const dialog = page.getByRole("dialog", { name: "Session expired" });
  const popup = page.waitForEvent("popup");
  await dialog.getByRole("link", { name: "Sign in in a new tab" }).click();
  await (await popup).close();
  signIn();
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));

  await expect(dialog).toHaveCount(0);
  await expect(page.getByRole("textbox").first()).toHaveValue(DRAFT);
  await expect(page.getByText("pacing.csv")).toBeVisible();
});

test("signing in on the same tab reopens the chat with the draft text", async ({ page }) => {
  await openNewChatWithDraft(page);
  const signIn = await expireSession(page);
  signIn();
  // The cookie is still valid at the gateway, so /login goes straight on, as
  // it does after a real sign-in.
  await Promise.all([
    page.waitForEvent("load"),
    page.getByRole("button", { name: "Sign in again" }).click(),
  ]);

  await expect(page.getByRole("heading", { name: /what can i help with/i })).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("dialog", { name: "Session expired" })).toHaveCount(0);
  await expect(page.getByRole("textbox").first()).toHaveValue(DRAFT);
  expect(await page.evaluate(() => sessionStorage.getItem("fleet.chat.draftRecovery.v1"))).toBeNull();
});
