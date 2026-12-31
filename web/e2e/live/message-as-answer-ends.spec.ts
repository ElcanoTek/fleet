import type { Page } from "@playwright/test";
import { expect, test } from "./fixtures";
import { conversation, idle, sendNow, stopButton } from "./support/chat";

// LIVE: a message sent just as an answer ends (docs/CHAT-STREAM-RECOVERY.md,
// "A message sent just as an answer ends"). The server is done with the turn
// and the page is still closing its stream, so the page sends the message for
// the queue and the server starts its turn at once. It must appear in the open
// chat by itself.
//
// The moment lasts milliseconds, so the spec holds it open: the page's fetch
// gives the first answer's stream its end only when told to. Everything else,
// the second turn included, is the real server's.

// No echo marker: the fake would answer it again instead of the next message.
const FIRST = "hello";
const FIRST_REPLY = "fake-llm reply (no scenario marker matched).";

type Held = Window & { holdNextEnd?: boolean; serverClosed?: boolean; letGo?: () => void; notReloaded?: boolean };

test.beforeEach(async ({ page, login }) => {
  test.setTimeout(180_000);
  await page.addInitScript(() => {
    const w = window as Held;
    const real = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const res = await real(input, init);
      const url = new URL(input instanceof Request ? input.url : String(input), window.location.href);
      if (url.pathname !== "/api/chat" || !w.holdNextEnd || !res.body) return res;
      w.holdNextEnd = false;
      const reader = res.body.getReader();
      const body = new ReadableStream<Uint8Array>({
        start(c) {
          init?.signal?.addEventListener("abort", () => {
            try {
              c.error(new DOMException("aborted", "AbortError"));
            } catch {
              // Closed already.
            }
          });
        },
        async pull(c) {
          const { done, value } = await reader.read();
          if (!done) return c.enqueue(value);
          w.serverClosed = true;
          await new Promise<void>((resolve) => (w.letGo = resolve));
          if (!init?.signal?.aborted) c.close();
        },
      });
      return new Response(body, { status: res.status, headers: res.headers });
    };
  });
  await login();
});

async function chatId(page: Page): Promise<string> {
  const list = (await (await page.request.get("/api/conversations")).json()) as { conversations: { id: string }[] };
  expect(list.conversations).toHaveLength(1);
  return list.conversations[0].id;
}

/** The first answer is on screen, its turn over on the server, its stream still open here. */
async function answerEnding(page: Page): Promise<string> {
  await page.evaluate(() => {
    (window as Held).holdNextEnd = true;
    (window as Held).notReloaded = true;
  });
  await sendNow(page, FIRST);
  await expect(conversation(page).getByText(FIRST_REPLY, { exact: true })).toBeVisible({ timeout: 60_000 });
  await page.waitForFunction(() => (window as Held).serverClosed, undefined, { timeout: 60_000 });
  const id = await chatId(page);
  await expect
    .poll(async () => ((await (await page.request.get(`/api/conversations/${id}/inflight`)).json()) as { inflight: boolean }).inflight)
    .toBe(false);
  await expect(stopButton(page)).toBeVisible();
  return id;
}

/** Sends in that moment; the server must have started a turn for it, not queued it. */
async function sendIntoTheEnd(page: Page, text: string) {
  const answered = page.waitForResponse((r) => new URL(r.url()).pathname === "/api/chat");
  await sendNow(page, text);
  const headers = (await answered).headers();
  expect(headers["content-type"]).toContain("text/event-stream");
  // Without its name the page can only guess at the turn, and finds it seconds later.
  expect(headers["x-fleet-turn-id"]).toBeTruthy();
}

const letGo = (page: Page) => page.evaluate(() => (window as Held).letGo?.());

/** What the server stores: the texts the person sent, in order. */
async function storedPrompts(page: Page, id: string): Promise<string[]> {
  const chat = (await (await page.request.get(`/api/conversations/${id}`)).json()) as {
    history: { role: string; type: string; content: { text?: string } }[];
  };
  return chat.history.filter((e) => e.role === "user" && e.type === "text").map((e) => e.content.text ?? "");
}

test.describe("live chat: a message sent just as an answer ends", () => {
  test("appears once the old stream closes, streams its answer, and frees the composer", async ({ page }) => {
    const id = await answerEnding(page);
    await sendIntoTheEnd(page, "two, slowly [[scenario:slow-reply]]");
    await letGo(page);

    const mine = conversation(page).getByText("two, slowly", { exact: false });
    await expect(mine).toHaveCount(1, { timeout: 10_000 });
    await expect(stopButton(page)).toBeVisible();
    await expect(conversation(page)).toContainText("FAKELLM_SLOW_REPLY_DONE", { timeout: 60_000 });
    await expect(stopButton(page)).toHaveCount(0, { timeout: 30_000 });
    await expect(mine).toHaveCount(1);
    await expect(conversation(page).getByText(FIRST_REPLY, { exact: true })).toHaveCount(1);
    expect(await storedPrompts(page, id)).toEqual([FIRST, "two, slowly [[scenario:slow-reply]]"]);
    expect(await page.evaluate(() => (window as Held).notReloaded)).toBe(true);
  });

  test("its approval card shows and works", async ({ page }) => {
    const id = await answerEnding(page);
    // Not a scenario: the fake skips a scenario's tool call in a chat that
    // already has an answer.
    await sendIntoTheEnd(page, "write to him [[mail:dan@client.example]]");
    await letGo(page);

    await expect(conversation(page).getByTestId("email-to")).toContainText("dan@client.example", { timeout: 60_000 });
    await idle(page, id);
    const approve = conversation(page).getByRole("button", { name: "Send", exact: true });
    await expect(approve).toHaveCount(1);
    await approve.click();
    await expect(conversation(page)).toContainText("Email sent ✓", { timeout: 60_000 });
    await expect(stopButton(page)).toHaveCount(0, { timeout: 30_000 });
  });

  test("appears although the old stream never closes", async ({ page }) => {
    await answerEnding(page);
    await sendIntoTheEnd(page, "two [[echo:SECOND_ANSWER]]");
    await expect(conversation(page).getByText("SECOND_ANSWER", { exact: true })).toBeVisible({ timeout: 15_000 });
    await expect(conversation(page).getByText("two [[echo:SECOND_ANSWER]]", { exact: true })).toHaveCount(1);
    await expect(stopButton(page)).toHaveCount(0, { timeout: 30_000 });
  });

  test("messages sent the moment each reply is complete all show, once, in order", async ({ page }) => {
    // Tall enough that the transcript renders every row, not just the last ones.
    await page.setViewportSize({ width: 1280, height: 5000 });
    const texts = Array.from({ length: 8 }, (_, i) => `[[echo:QUICK_${i}_DONE]]`);
    for (const [i, text] of texts.entries()) {
      await sendNow(page, text);
      await expect(conversation(page).getByText(`QUICK_${i}_DONE`, { exact: true })).toBeVisible({ timeout: 30_000 });
    }
    await expect(stopButton(page)).toHaveCount(0, { timeout: 30_000 });
    for (const [i, text] of texts.entries()) {
      await expect(conversation(page).getByText(text, { exact: true })).toHaveCount(1);
      await expect(conversation(page).getByText(`QUICK_${i}_DONE`, { exact: true })).toHaveCount(1);
    }
    const said = await conversation(page).innerText();
    expect(said.match(/QUICK_\d_DONE(\]\])?/g)).toEqual(texts.flatMap((_, i) => [`QUICK_${i}_DONE]]`, `QUICK_${i}_DONE`]));
    expect(await storedPrompts(page, await chatId(page))).toEqual(texts);
  });
});
