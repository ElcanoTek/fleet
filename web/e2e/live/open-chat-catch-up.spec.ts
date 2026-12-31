import type { BrowserContext, Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// LIVE: a chat open in one browser catches up with what the same person did in
// another one (docs/CHAT-STREAM-RECOVERY.md, "Coming back to an idle chat").
//
// The server answers from the database, not from its memory of recent turns.
// Run with FLEET_SSE_BUFFER_DURATION=1s, the spec waits until that memory is
// gone before the first browser looks, as after a night or a restart.

const REPLY = "fake-llm reply (no scenario marker matched).";
const conversation = (page: Page) => page.getByRole("region", { name: "Conversation" });

async function send(page: Page, text: string) {
  const composer = page.getByPlaceholder(/message .* ai/i);
  await composer.fill(text);
  await composer.press("Enter");
}

// The reply's text is on screen a moment before its turn ends. A message sent
// in that moment steers the running turn instead of starting one of its own,
// and when that request fails the app puts the text back in the message box:
// not the path these tests are about, so they wait for the turn's end.
const turnEnded = (page: Page) =>
  expect(page.getByRole("button", { name: "Stop generating" })).toHaveCount(0, { timeout: 15_000 });

// The same person's other device, with the newest chat open.
async function otherDevice(context: BrowserContext, shows: string): Promise<Page> {
  const page = await context.newPage();
  await page.goto("/");
  await page
    .getByRole("region", { name: "Chats" })
    .getByRole("group", { name: "Today" })
    .getByRole("button")
    .first()
    .click();
  await expect(conversation(page)).toContainText(shows);
  return page;
}

async function conversationId(page: Page): Promise<string> {
  const body = (await (await page.request.get("/api/conversations")).json()) as {
    conversations: Array<{ id: string }>;
  };
  expect(body.conversations).toHaveLength(1);
  return body.conversations[0].id;
}

// With a short FLEET_SSE_BUFFER_DURATION, waits until the server no longer
// remembers the turn; either way, says which case this run covers.
async function turnForgotten(page: Page, id: string) {
  const remembered = async () => {
    const r = await page.request.get(`/api/conversations/${id}/inflight`);
    return Boolean(((await r.json()) as { turn_id?: string }).turn_id);
  };
  if (process.env.FLEET_SSE_BUFFER_DURATION) {
    await expect.poll(remembered, { timeout: 30_000 }).toBe(false);
  }
  console.log(`the server still remembers the turn: ${await remembered()}`);
}

// A headless page is never hidden, so the return is its window's focus event.
const comeBack = (page: Page) => page.evaluate(() => window.dispatchEvent(new Event("focus")));

// The requests a return makes for the chat itself and for the lists.
function watchRequests(page: Page, id: string) {
  const seen: string[] = [];
  page.on("request", (r) => {
    const url = new URL(r.url());
    if (r.method() === "GET" && url.pathname.startsWith("/api/conversations")) {
      seen.push((url.pathname + url.search).replace(id, "ID"));
    }
  });
  return seen;
}
const chatReads = (seen: string[]) => seen.filter((u) => /^\/api\/conversations\/ID(\?|$)/.test(u));

test.describe("live chat: an open chat catches up", () => {
  test("a turn sent from another browser shows up on return, and nothing is read when nothing changed", async ({
    page, login, browser, authenticatedCookies,
  }) => {
    test.setTimeout(120_000);
    await login();
    await send(page, "hello from the desk");
    await expect(conversation(page)).toContainText(REPLY, { timeout: 60_000 });
    const id = await conversationId(page);

    const phone = await browser.newContext({ baseURL: new URL(page.url()).origin });
    try {
      await phone.addCookies(authenticatedCookies);
      const other = await otherDevice(phone, "hello from the desk");
      await send(other, "sent from the phone");
      await expect(conversation(other).getByText(REPLY)).toHaveCount(2, { timeout: 60_000 });
      await turnForgotten(page, id);
      await expect(conversation(page)).not.toContainText("sent from the phone");

      const seen = watchRequests(page, id);
      await comeBack(page);
      await expect(conversation(page)).toContainText("sent from the phone", { timeout: 15_000 });
      await expect(conversation(page).getByText(REPLY)).toHaveCount(2);
      expect(chatReads(seen)).toHaveLength(1);

      // The next return finds nothing new: one small question, no chat read.
      await page.waitForTimeout(1_500);
      seen.length = 0;
      const asked = page.waitForResponse((r) => r.url().endsWith(`/${id}/inflight`));
      await comeBack(page);
      await asked;
      await page.waitForTimeout(1_000);
      expect(chatReads(seen)).toHaveLength(0);
      console.log(`requests on an idle return: ${seen.join(", ")}`);
    } finally {
      await phone.close();
    }
  });

  test("a message that never arrived stays, and one whose response was lost is shown once", async ({
    page, login, browser, authenticatedCookies,
  }) => {
    test.setTimeout(180_000);
    await login();
    await send(page, "hello from the desk");
    await expect(conversation(page)).toContainText(REPLY, { timeout: 60_000 });
    await turnEnded(page);
    const id = await conversationId(page);

    // The server runs the first and its response is lost; the second never
    // reaches it.
    await page.route("**/api/chat", async (route) => {
      await route.fetch();
      await route.abort();
    }, { times: 1 });
    await send(page, "answered unseen");
    await expect(conversation(page).getByText(REPLY)).toHaveCount(2, { timeout: 60_000 });
    await turnEnded(page);
    await page.route("**/api/chat", (route) => route.abort(), { times: 1 });
    await send(page, "say it twice");
    const retry = conversation(page).getByRole("button", { name: "Retry", exact: true });
    await expect(retry).toHaveCount(1, { timeout: 30_000 });

    const phone = await browser.newContext({ baseURL: new URL(page.url()).origin });
    try {
      await phone.addCookies(authenticatedCookies);
      const other = await otherDevice(phone, "answered unseen");
      await send(other, "say it twice");
      await expect(conversation(other).getByText(REPLY)).toHaveCount(3, { timeout: 60_000 });
      await turnForgotten(page, id);

      await comeBack(page);
      await expect(conversation(page).getByText(REPLY)).toHaveCount(3, { timeout: 15_000 });
      await expect(conversation(page).getByText("say it twice", { exact: true })).toHaveCount(2);
      await expect(conversation(page).getByText("answered unseen", { exact: true })).toHaveCount(1);
      await expect(retry).toHaveCount(1);

      // Sent for good, it takes nothing else with it.
      await retry.click();
      await expect(conversation(page).getByText(REPLY)).toHaveCount(4, { timeout: 60_000 });
      await expect(conversation(page).getByText("say it twice", { exact: true })).toHaveCount(2);
      await expect(retry).toHaveCount(0);
    } finally {
      await phone.close();
    }
  });

  test("a message that never arrived ends with Retry after a visit to Patrols", async ({ page, login }) => {
    test.setTimeout(120_000);
    await login();
    await send(page, "hello from the desk");
    await expect(conversation(page)).toContainText(REPLY, { timeout: 60_000 });
    await turnEnded(page);

    // Offline for the chat: the send is lost, and nobody can be asked about it.
    await page.route("**/api/chat", (route) => route.abort());
    await page.route("**/inflight", (route) => route.abort());
    await send(page, "sent while offline");
    await expect(conversation(page)).toContainText("sent while offline");
    await page.getByTestId("nav-to-patrols").click();
    await expect(page).toHaveURL(/\/patrols/);
    await page.unrouteAll();
    await page.goBack();

    const retry = conversation(page).getByRole("button", { name: "Retry", exact: true });
    await expect(retry).toBeVisible({ timeout: 15_000 });
    await expect(conversation(page).getByText(REPLY)).toHaveCount(1);
    await retry.click();
    await expect(conversation(page).getByText(REPLY)).toHaveCount(2, { timeout: 60_000 });
    await expect(conversation(page).getByText("sent while offline", { exact: true })).toHaveCount(1);
  });

  test("an approval answered in another browser is settled here on return", async ({
    page, login, browser, authenticatedCookies,
  }) => {
    test.setTimeout(180_000);
    await login();
    await send(page, "push my work [[scenario:approval-card]]");
    await expect(conversation(page)).toContainText("FAKELLM_APPROVAL_STAGED", { timeout: 60_000 });
    const approve = conversation(page).getByRole("button", { name: "Approve & run" });
    await expect(approve).toBeEnabled();
    const id = await conversationId(page);

    const phone = await browser.newContext({ baseURL: new URL(page.url()).origin });
    try {
      await phone.addCookies(authenticatedCookies);
      const other = await otherDevice(phone, "Run this shell command?");
      await conversation(other).getByRole("button", { name: "Approve & run" }).click();
      await expect(conversation(other)).toContainText("Command executed", { timeout: 90_000 });
      await turnForgotten(page, id);
      await expect(approve).toHaveCount(1);

      await comeBack(page);
      await expect(approve).toHaveCount(0, { timeout: 15_000 });
      await expect(conversation(page).getByTestId("approval-result")).toContainText("FAKELLM_APPROVED_RAN");
    } finally {
      await phone.close();
    }
  });
});
