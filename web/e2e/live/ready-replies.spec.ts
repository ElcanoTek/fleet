import { test, expect } from "./fixtures";
import type { Page } from "@playwright/test";

// LIVE "Ready" marks (docs/READY-REPLIES.md): a reply that finishes while the
// person is in another chat, on another page, or before a reload is marked in
// the sidebar by the real server, and opening the chat clears it for good.

async function send(page: Page, text: string) {
  const composer = page.getByPlaceholder(/message .* ai/i);
  await composer.fill(text);
  await composer.press("Enter");
}

const onlyChatId = async (page: Page) => {
  const { conversations } = (await (await page.request.get("/api/conversations")).json()) as {
    conversations: Array<{ id: string }>;
  };
  expect(conversations).toHaveLength(1);
  return conversations[0].id;
};

const status = (page: Page, id: string) =>
  page.locator(`[data-conversation-id="${id}"]`).getByTestId("row-status");

test.describe("live ready replies", () => {
  test("a reply that finished elsewhere is Ready until its chat is opened", async ({ page, login }) => {
    test.setTimeout(90_000);
    await login();
    await send(page, "take your time [[scenario:slow-reply]]");
    await expect(page.getByRole("button", { name: "Stop generating" })).toBeVisible({ timeout: 15_000 });
    const id = await onlyChatId(page);
    await expect(status(page, id)).toHaveAttribute("data-status", "working");

    // Leave for another page before it ends: that page's sidebar learns of it.
    await page.goto("/patrols");
    await expect(status(page, id)).toHaveAttribute("data-status", "ready", { timeout: 40_000 });
    await page.reload();
    await expect(status(page, id)).toHaveAttribute("data-status", "ready", { timeout: 15_000 });

    await page.locator(`[data-conversation-id="${id}"] [data-rail-row]`).click();
    await expect(page.getByRole("region", { name: "Conversation" })).toContainText("FAKELLM_SLOW_REPLY_DONE");
    await expect(status(page, id)).toHaveCount(0);
    await expect
      .poll(async () => (await (await page.request.get("/api/ready-replies")).json()) as unknown)
      .toEqual({ ready: {} });
  });

  test("a reply watched to its end is never Ready, and neither is a failed one", async ({ page, login }) => {
    await login();
    await send(page, "hello");
    await expect(page.getByRole("region", { name: "Conversation" })).toContainText(/reply/i, { timeout: 30_000 });
    const watched = await onlyChatId(page);
    await expect
      .poll(async () => (await (await page.request.get("/api/ready-replies")).json()) as unknown)
      .toEqual({ ready: {} });

    await page.getByRole("button", { name: /new chat/i }).first().click();
    await send(page, "fail please [[scenario:provider-error]]");
    await expect(page.getByRole("button", { name: "Stop generating" })).toBeHidden({ timeout: 30_000 });
    await expect(status(page, watched)).toHaveCount(0);
    const res = await page.request.get("/api/ready-replies");
    expect(await res.json()).toEqual({ ready: {} });
  });

  test("on a phone, a reply behind the board stays Ready until Chat is shown", async ({ page, login }) => {
    test.setTimeout(90_000);
    await login();
    await send(page, "hello");
    await expect(page.getByRole("region", { name: "Conversation" })).toContainText(/reply/i, { timeout: 30_000 });
    const id = await onlyChatId(page);
    const marks = async () =>
      Object.keys(((await (await page.request.get("/api/ready-replies")).json()) as { ready: object }).ready);
    await expect.poll(marks).toEqual([]);

    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(`/chat?c=${id}&view=dashboard`);
    const pane = (name: string) => page.getByRole("button", { name, exact: true });
    await pane("Chat").click();
    await send(page, "take your time [[scenario:slow-reply]]");
    await expect(page.getByRole("button", { name: "Stop generating" })).toBeVisible({ timeout: 15_000 });
    await pane("Board").click();
    await expect.poll(marks, { timeout: 40_000 }).toEqual([id]);
    await page.waitForTimeout(1_500); // the page has had its read of the marks
    expect(await marks()).toEqual([id]);

    await pane("Chat").click();
    await expect(page.getByRole("region", { name: "Conversation" })).toContainText("FAKELLM_SLOW_REPLY_DONE");
    await expect.poll(marks).toEqual([]);
  });
});
