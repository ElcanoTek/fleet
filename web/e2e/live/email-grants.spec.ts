import { readFileSync } from "node:fs";
import path from "node:path";
import type { Page } from "@playwright/test";
import { expect, test } from "./fixtures";

// LIVE: "Don't ask again" for an email's recipients (docs/EMAIL-GRANTS.md).
// The fake model sends one email per message that carries a "[[mail:...]]"
// marker, on the run's mail connector (cmd/fake-mail), which writes every email
// it is asked to send to a file. What matters is what is in that file.

const ENV_FILE = process.env.E2E_ENV_FILE ?? path.join(__dirname, "../../.e2e-live.env");

type Sent = { to_email: string; cc_emails?: string[]; content: string };

function outbox(): Sent[] {
  return readFileSync(`${ENV_FILE}.mail.jsonl`, "utf8")
    .split("\n")
    .filter(Boolean)
    .map((line) => (JSON.parse(line) as { arguments: Sent }).arguments);
}

const conversationOf = (page: Page) => page.getByRole("region", { name: "Conversation" });
/** The card waiting for an answer: a new one replaces the last. */
const pending = (page: Page) => conversationOf(page).locator("[data-approval-id]").filter({ hasText: "Send this email?" });

async function say(page: Page, message: string) {
  const composer = page.getByPlaceholder(/message .* ai/i);
  await composer.fill(message);
  await composer.press("Enter");
}

/** Opens a chat and waits until no turn of it runs. */
async function openChat(page: Page, id: string) {
  await page.goto(`/chat?c=${id}`);
  await idle(page, id);
}

async function idle(page: Page, id: string) {
  await expect
    .poll(async () => ((await (await page.request.get(`/api/conversations/${id}/inflight`)).json()) as { inflight: boolean }).inflight, { timeout: 60_000 })
    .toBe(false);
  // The tab hears of the end a moment later. A message typed before that is
  // sent as an addition to a turn the server has already ended.
  await expect(page.getByRole("button", { name: "Stop generating" })).toHaveCount(0);
}

/** The finished reply gains its action row, which moves the card: a press in
 * that moment lands beside the button. */
async function settled(page: Page, id: string) {
  await expect(pending(page)).toHaveCount(1, { timeout: 90_000 });
  await idle(page, id);
  // A patrol's reply has no Regenerate, and a phone folds the rest away; every
  // finished reply has Copy.
  await expect(conversationOf(page).getByRole("article").last().getByRole("button", { name: "Copy", exact: true })).toBeVisible();
}

async function newChat(page: Page): Promise<string> {
  await say(page, "hello");
  let id = "";
  await expect
    .poll(async () => {
      const list = (await (await page.request.get("/api/conversations")).json()) as { conversations: { id: string }[] | null };
      return (id = list.conversations?.[0]?.id ?? "");
    }, { timeout: 60_000 })
    .not.toBe("");
  await idle(page, id);
  return id;
}

/** What this message makes the model send comes back as a card naming them. */
async function asks(page: Page, chat: string, message: string, line: "email-to" | "email-cc", address: string) {
  const before = outbox().length;
  await idle(page, chat);
  await say(page, message);
  await expect(pending(page).getByTestId(line)).toContainText(address, { timeout: 90_000 });
  await settled(page, chat);
  expect(outbox()).toHaveLength(before);
}

test.describe("live: emails that go without asking", () => {
  test.beforeEach(async ({ login }) => {
    test.setTimeout(300_000);
    await login();
  });

  test("a patrol's email asks once, then goes with a receipt; anyone else, or no grant, asks", async ({ page }) => {
    const chat = await newChat(page);
    const headers = { Origin: new URL(page.url()).origin };
    const made = await page.request.post(`/api/conversations/${chat}/schedules`, {
      headers,
      data: { title: "Weekly numbers", prompt: "Email the client the numbers [[mail:ann@client.example]]", cron: "0 6 * * 1", timezone: "UTC", approval_mode: "manual" },
    });
    expect(made.ok(), await made.text()).toBe(true);
    const start = outbox().length;
    const patrol = page.getByTestId("patrol-card");
    const runNow = async () => {
      await page.goto("/patrols");
      await patrol.getByTestId("patrol-run-now").click();
    };

    // The first run asks. The exact address is what the choice starts from.
    await runNow();
    await openChat(page, chat);
    const conversation = conversationOf(page);
    await settled(page, chat);
    expect(outbox()).toHaveLength(start);
    await conversation.getByTestId("email-grant-on").click();
    await expect(conversation.getByTestId("email-grant-exact")).toBeChecked();
    await expect(conversation.getByTestId("email-grant")).toContainText("Only ann@client.example");
    await expect(conversation.getByTestId("email-grant")).toContainText("Anyone with an address at client.example");
    await conversation.getByRole("button", { name: "Send", exact: true }).click();
    await expect(conversation.getByTestId("email-grant-given")).toContainText("ann@client.example", { timeout: 60_000 });
    await expect.poll(() => outbox().length).toBe(start + 1);
    // Fleet's own turn after the approval sends nothing more.
    await expect(conversation.getByText("FAKELLM_MAIL_DONE").nth(1)).toBeVisible({ timeout: 60_000 });
    await idle(page, chat);

    // The next run sends without a card, and leaves the receipt.
    await runNow();
    await expect.poll(() => outbox().length, { timeout: 90_000 }).toBe(start + 2);
    expect(outbox().at(-1)).toMatchObject({ to_email: "ann@client.example" });
    await openChat(page, chat);
    const receipt = conversation.getByTestId("email-grant-receipt");
    await expect(receipt).toHaveCount(1);
    await expect(receipt).toContainText("ann@client.example");
    await expect(conversation).toContainText("Email sent without asking");
    await expect(pending(page)).toHaveCount(0);
    await receipt.scrollIntoViewIfNeeded();

    // Each of these is one recipient the person did not allow.
    await asks(page, chat, "a second recipient [[mail:ann@client.example,bea@client.example]]", "email-to", "bea@client.example");
    await asks(page, chat, "a copy outside [[mail:ann@client.example cc:ann@else.example]]", "email-cc", "ann@else.example");
    await asks(page, chat, "a look-alike [[mail:ann@c1ient.example]]", "email-to", "ann@c1ient.example");
    // The same person, and a subject that is not one line of text.
    await asks(page, chat, "an odd subject [[mail:ann@client.example odd]]", "email-to", "ann@client.example");
    // And the owner's own message to the same address goes.
    await idle(page, chat);
    await say(page, "the same person [[mail:ann@client.example]]");
    await expect.poll(() => outbox().length, { timeout: 90_000 }).toBe(start + 3);
    await idle(page, chat);

    // Removing it on the Patrols page brings the card back.
    await page.goto("/patrols");
    await patrol.getByText("Weekly numbers").first().click();
    const grants = patrol.getByTestId("chat-email-grants");
    await expect(grants.getByTestId("email-grant-row")).toHaveCount(1);
    await grants.getByTestId("email-grant-remove").click();
    await expect(grants.getByTestId("email-grant-row")).toHaveCount(0);
    await expect(grants.getByTestId("chat-email-grants-gone")).toBeVisible();
    await runNow();
    await openChat(page, chat);
    await expect(pending(page).getByTestId("email-to")).toContainText("ann@client.example", { timeout: 90_000 });
    await expect(conversation.getByTestId("email-grant-removed").first()).toBeVisible();
    expect(outbox()).toHaveLength(start + 3);
  });

  test("on a phone: an edited recipient's domain is allowed, listed in Settings, and removed on the receipt", async ({ page }) => {
    await page.setViewportSize({ width: 360, height: 780 });
    const chat = await newChat(page);
    const start = outbox().length;
    const conversation = conversationOf(page);
    await asks(page, chat, "write to him [[mail:bob@gmail.com]]", "email-to", "bob@gmail.com");
    // A public mail provider is allowed one address at a time.
    await conversation.getByTestId("email-grant-on").click();
    await expect(conversation.getByTestId("email-grant")).toContainText("Only bob@gmail.com");
    await expect(conversation.getByTestId("email-grant-domains")).toHaveCount(0);

    // Nor can it go with Private changed: the next email would not be.
    await conversation.getByTestId("approval-private").click();
    await expect(conversation.getByTestId("email-grant")).toHaveCount(0);
    await expect(conversation.getByTestId("email-grant-not-private")).toBeVisible();
    await conversation.getByTestId("approval-private").click();

    // The choice follows the recipients as they are edited.
    await conversation.getByTestId("email-edit-open").click();
    await conversation.getByRole("textbox", { name: "To:", exact: true }).fill("ann@client.example");
    await expect(conversation.getByTestId("email-grant")).toContainText("Only ann@client.example");
    await conversation.getByTestId("email-grant-domains").click();
    await conversation.getByTestId("email-grant").scrollIntoViewIfNeeded();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(360);
    await conversation.getByRole("button", { name: "Send edited email" }).click();
    await expect(conversation.getByTestId("email-grant-given")).toContainText("Anyone with an address at client.example", { timeout: 60_000 });
    await expect.poll(() => outbox().map((m) => m.to_email).slice(start)).toEqual(["ann@client.example"]);
    await idle(page, chat);

    // Anyone there, but not at a subdomain, and not the address first staged.
    await say(page, "someone else there [[mail:carl@client.example]]");
    await expect.poll(() => outbox().map((m) => m.to_email).slice(start), { timeout: 90_000 }).toEqual(["ann@client.example", "carl@client.example"]);
    await asks(page, chat, "a subdomain [[mail:ann@mail.client.example]]", "email-to", "ann@mail.client.example");
    await asks(page, chat, "the first one [[mail:bob@gmail.com]]", "email-to", "bob@gmail.com");

    await page.goto("/settings");
    const settings = page.getByTestId("settings-email-grants");
    await expect(settings.getByTestId("email-grant-row")).toContainText("Anyone with an address at client.example");
    await settings.scrollIntoViewIfNeeded();

    await openChat(page, chat);
    const receipt = conversation.getByTestId("email-grant-receipt");
    await receipt.scrollIntoViewIfNeeded();
    await receipt.getByTestId("email-grant-remove").click();
    await expect(receipt.getByTestId("email-grant-removed")).toBeVisible();
    await asks(page, chat, "once more [[mail:carl@client.example]]", "email-to", "carl@client.example");
    expect(outbox()).toHaveLength(start + 2);
  });
});
