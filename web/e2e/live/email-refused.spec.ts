import { readFileSync } from "node:fs";
import path from "node:path";
import type { Page } from "@playwright/test";
import { expect, test } from "./fixtures";

// LIVE: an approved email its provider refuses (docs/APPROVAL-CARDS.md, "An
// email its provider refused"). The run's mail connector (cmd/fake-mail)
// answers a subject with REJECTED in it as a provider does: a normal result
// with a status and a reason, and nothing written to its file of sent emails.

const ENV_FILE = process.env.E2E_ENV_FILE ?? path.join(__dirname, "../../.e2e-live.env");

const sentCount = () => readFileSync(`${ENV_FILE}.mail.jsonl`, "utf8").split("\n").filter(Boolean).length;
const conversationOf = (page: Page) => page.getByRole("region", { name: "Conversation" });
const cards = (page: Page) => conversationOf(page).locator("[data-approval-id]");

async function idle(page: Page, chat: string) {
  await expect
    .poll(async () => ((await (await page.request.get(`/api/conversations/${chat}/inflight`)).json()) as { inflight: boolean }).inflight, { timeout: 60_000 })
    .toBe(false);
  await expect(page.getByRole("button", { name: "Stop generating" })).toHaveCount(0);
}

async function say(page: Page, message: string) {
  const composer = page.getByPlaceholder(/message .* ai/i);
  await composer.fill(message);
  await composer.press("Enter");
}

type Row = { approval_id: string; status: string; is_err?: boolean; recorded?: boolean };

async function rows(page: Page, chat: string): Promise<Row[]> {
  const body = (await (await page.request.get(`/api/conversations/${chat}`)).json()) as { resolved_approvals: Row[] };
  return body.resolved_approvals;
}

test.describe("live: an email its provider refuses", () => {
  test.beforeEach(async ({ login }) => {
    test.setTimeout(180_000);
    await login();
  });

  test("the card says it failed, now and after a reload, and nothing went out", async ({ page }) => {
    const before = sentCount();
    // The fake model answers a chat's first message with text only.
    await say(page, "hello");
    let chat = "";
    await expect
      .poll(async () => {
        const list = (await (await page.request.get("/api/conversations")).json()) as { conversations: { id: string }[] | null };
        return (chat = list.conversations?.[0]?.id ?? "");
      }, { timeout: 60_000 })
      .not.toBe("");
    await idle(page, chat);
    await say(page, "write to her [[mail:ann@client.example rejected]]");
    const card = cards(page).first();
    await expect(card).toContainText("Send this email?", { timeout: 90_000 });
    await idle(page, chat);
    await expect(conversationOf(page).getByRole("article").last().getByRole("button", { name: "Copy", exact: true })).toBeVisible();

    // From here on emails to her go without asking, so the next one is a record.
    await card.getByTestId("email-grant-on").click();
    await card.getByRole("button", { name: "Send", exact: true }).click();

    const refused = async (nth: number) => {
      const el = cards(page).nth(nth);
      await expect(el.getByText("Send failed", { exact: true })).toBeVisible({ timeout: 60_000 });
      await expect(el).toHaveAttribute("style", /--color-danger-border/);
      await expect(el).not.toContainText("Email sent");
      await expect(el).not.toContainText("Queued for delivery");
      return el;
    };
    const readsRefused = async () => {
      const el = await refused(0);
      await expect(el.getByText("Not sent", { exact: true })).toBeVisible();
      await expect(el.getByTestId("email-send-detail")).toHaveText("sender not verified");
    };
    await readsRefused();
    expect(sentCount()).toBe(before);

    await page.goto(`/chat?c=${chat}`);
    await readsRefused();
    const [row] = await rows(page, chat);
    expect(row).toMatchObject({ status: "approved", is_err: true });

    // The same refusal of an email that went without asking.
    await idle(page, chat);
    await say(page, "and again [[mail:ann@client.example rejected]]");
    await expect(await refused(1)).toHaveAttribute("data-record-outcome", "failed");
    await idle(page, chat);
    await page.goto(`/chat?c=${chat}`);
    await readsRefused();
    await expect(await refused(1)).toHaveAttribute("data-record-outcome", "failed");
    expect((await rows(page, chat)).map((r) => r.is_err)).toEqual([true, true]);
    expect(sentCount()).toBe(before);

    // An email the provider takes still reads as sent.
    await say(page, "a good one [[mail:ann@client.example]]");
    await expect(cards(page).nth(2)).toContainText("Email sent without asking", { timeout: 90_000 });
    expect(sentCount()).toBe(before + 1);
  });
});
