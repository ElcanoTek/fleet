import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { buttons, messageSaying, nextMessage, sentMail, slackCommand, slackMessages, slackPress, words } from "./support/slack";
import {
  cardButtons, cardNow, cards, cardSaying, cardWords, nextCard, OTHER_ID, teamsPress, teamsSay, type Fault, type TeamsMessage,
} from "./support/teams";

// LIVE: approving from Microsoft Teams (docs/TEAMS-APPROVALS.md). fleet,
// Postgres, the connector broker and the browser are real; the model is
// cmd/fake-llm, and Microsoft's services, Slack and the mailbox are
// support/outside.mjs, which records what reached it. Each test checks the
// outcome there: which emails were really sent, and what the card says.

const ME = "e2e00000-0000-4000-8000-0000000000a1";
const STRANGER = "e2e00000-0000-4000-8000-0000000000a2";
const conversation = (page: Page) => page.getByRole("region", { name: "Conversation" });

async function link(page: Page) {
  await page.goto("/settings");
  const row = page.getByTestId("approval-messenger-teams");
  await expect(row).toBeVisible();
  if (await page.getByTestId("messenger-unlink-teams").isVisible()) return;
  await page.getByTestId("messenger-link-teams").click();
  const message = await page.getByTestId("messenger-link-command").innerText();
  expect(message).toMatch(/^link [0-9A-Z]{5}-[0-9A-Z]{5}$/);
  expect(await teamsSay(page, ME, message)).toContain("Linked.");
  // The open settings page notices by itself; the code is spent.
  await expect(row).toContainText("Linked as Avery in Microsoft Teams.", { timeout: 15_000 });
  await expect(page.getByTestId("messenger-link-command")).toHaveCount(0);
  expect(await teamsSay(page, STRANGER, message)).toContain("not valid");
}

// Has the model stage an email in a new chat.
async function askForEmail(page: Page) {
  await page.goto("/");
  // Chat opens on the last conversation; the scenario needs one of its own.
  await page.getByRole("button", { name: "New chat", exact: true }).click();
  await expect(page.getByRole("heading", { name: /what can i help with/i })).toBeVisible();
  const composer = page.getByPlaceholder(/message .* ai/i);
  await composer.fill("mail the numbers [[scenario:email-card]]");
  await composer.press("Enter");
  await expect(conversation(page)).toContainText("FAKELLM_EMAIL_STAGED", { timeout: 60_000 });
  // The finished reply gains its action row, which moves the card: a press in
  // that moment lands beside the button.
  await expect(conversation(page).getByRole("button", { name: "Regenerate" })).toBeVisible();
}

async function stageEmail(page: Page): Promise<TeamsMessage> {
  const before = (await cards(page.request)).length;
  await askForEmail(page);
  return nextCard(page.request, before);
}

const settledInTab = (page: Page, text: string) =>
  expect(page.getByTestId("approval-decided-via")).toHaveText(text, { timeout: 30_000 });

test.describe("live: approve from Microsoft Teams", () => {
  test.beforeEach(async ({ page, login }) => {
    test.setTimeout(150_000);
    await login();
    await link(page);
  });

  test("the card shows the whole email, and Approve there sends it once and settles the open tab", async ({ page }) => {
    const sent = (await sentMail(page.request)).length;
    const card = await stageEmail(page);

    expect(card.conversation).toBe(`a:${ME}`);
    const text = cardWords(card);
    for (const part of [
      "Send this email?", "alice@client.example", "bob@client.example", "Q4 numbers <!channel>",
      "the *final* numbers are at <https://client.example/q4|this page>.", "Regards & thanks",
    ]) {
      expect(text).toContain(part);
    }
    // Teams reads Markdown in these two only.
    expect(JSON.stringify(card.activity)).not.toMatch(/"(TextBlock|FactSet)"/);
    expect(cardButtons(card).map((b) => b.title)).toEqual(["Approve", "Reject", "Open in Fleet"]);
    expect(cardButtons(card)[2].url).toContain("/chat?c=");
    expect(card.activity.summary).not.toContain("alice");

    // Two presses at once, as an impatient person or a repeated request makes.
    const presses = await Promise.all([teamsPress(page, card, "approve"), teamsPress(page, card, "approve")]);
    for (const p of presses) expect(p).toEqual({ status: 200, said: "Received. This message will show the result in a moment." });
    await settledInTab(page, "Approved in Microsoft Teams.");
    const done = await cardSaying(page.request, card.id, "Approved in Microsoft Teams. It ran.");
    expect(cardButtons(done).map((b) => b.title)).toEqual(["Open in Fleet"]);

    // A press on the old buttons later says the same and sends nothing.
    expect((await teamsPress(page, card, "approve")).status).toBe(200);
    await expect.poll(async () => (await cardNow(page.request, card.id)).updates).toBeGreaterThan(done.updates);
    const mails = await sentMail(page.request);
    expect(mails).toHaveLength(sent + 1);
    expect(mails[sent]).toMatchObject({ to_email: "alice@client.example", subject: "Q4 numbers <!channel>" });
  });

  test("Reject there sends nothing and settles the open tab", async ({ page }) => {
    const sent = (await sentMail(page.request)).length;
    const card = await stageEmail(page);
    expect((await teamsPress(page, card, "reject")).status).toBe(200);
    await settledInTab(page, "Rejected in Microsoft Teams.");
    await cardSaying(page.request, card.id, "Rejected in Microsoft Teams. Nothing ran.");
    expect(await sentMail(page.request)).toHaveLength(sent);
  });

  test("another person and a wrong token decide nothing; the web decision reaches Teams", async ({ page }) => {
    const sent = (await sentMail(page.request)).length;
    const card = await stageEmail(page);

    expect((await teamsPress(page, card, "approve", { member: STRANGER })).status).toBe(200);
    const now = Math.floor(Date.now() / 1000);
    const faults: Array<[string, Fault, number]> = [
      ["another key", { key: "another" }, 401],
      ["a key for another channel", { key: "webchat" }, 401],
      ["another bot", { claims: { aud: OTHER_ID } }, 401],
      ["another issuer", { claims: { iss: "https://issuer.example" } }, 401],
      ["another service address", { claims: { serviceurl: "https://service.example/" } }, 401],
      ["too old", { claims: { nbf: now - 7200, exp: now - 3600 } }, 401],
      ["another tenant", { tenant: OTHER_ID }, 403],
    ];
    for (const [name, fault, status] of faults) {
      expect((await teamsPress(page, card, "approve", { fault })).status, name).toBe(status);
    }
    // Long enough for a wrong decision to have shown itself in the tab.
    await page.waitForTimeout(7_000);
    await expect(page.getByTestId("approval-decided-via")).toHaveCount(0);
    expect(await sentMail(page.request)).toHaveLength(sent);

    await conversation(page).getByRole("button", { name: /^(approve|send)/i }).first().click();
    const done = await cardSaying(page.request, card.id, "Approved in Fleet. It ran.");
    expect(cardButtons(done).map((b) => b.title)).toEqual(["Open in Fleet"]);
    expect(await sentMail(page.request)).toHaveLength(sent + 1);

    // Too late in Teams.
    expect((await teamsPress(page, card, "reject")).status).toBe(200);
    await expect.poll(async () => (await cardNow(page.request, card.id)).updates).toBeGreaterThan(done.updates);
    await cardSaying(page.request, card.id, "Approved in Fleet. It ran.");
    expect(await sentMail(page.request)).toHaveLength(sent + 1);
  });

  test("an email edited in the browser shows in Teams as it was sent", async ({ page }) => {
    const sent = (await sentMail(page.request)).length;
    const card = await stageEmail(page);
    await conversation(page).getByTestId("email-edit-open").click();
    await conversation(page).getByRole("textbox", { name: "To:", exact: true }).fill("carol@client.example");
    await conversation(page).getByRole("textbox", { name: "Subject:" }).fill("Q4 figures");
    await conversation(page).getByRole("button", { name: "Send edited email" }).click();
    const done = cardWords(await cardSaying(page.request, card.id, "Approved in Fleet. It ran."));
    expect(done).toContain("This is the approved version.");
    expect(done).toContain("carol@client.example");
    expect(done).toContain("Q4 figures");
    for (const gone of ["alice@client.example", "Q4 numbers"]) expect(done).not.toContain(gone);
    const mails = await sentMail(page.request);
    expect(mails).toHaveLength(sent + 1);
    expect(mails[sent]).toMatchObject({ to_email: "carol@client.example", subject: "Q4 figures" });
  });

  test("with Slack linked too, both get a message and the first answer settles both", async ({ page }) => {
    await page.goto("/settings");
    await expect(page.getByTestId("approval-messenger-slack")).toBeVisible();
    if (!(await page.getByTestId("messenger-unlink-slack").isVisible())) {
      await page.getByTestId("messenger-link-slack").click();
      const command = await page.getByTestId("messenger-link-command").innerText();
      expect(await slackCommand(page, "U0AVERY1", command.replace("/fleet ", ""))).toContain("Linked.");
    }
    const sent = (await sentMail(page.request)).length;

    // Answered in Teams: the Slack message loses its buttons.
    let dms = (await slackMessages(page.request)).length;
    let card = await stageEmail(page);
    let dm = await nextMessage(page.request, dms);
    expect(buttons(dm)).toHaveLength(3);
    await teamsPress(page, card, "approve");
    await cardSaying(page.request, card.id, "Approved in Microsoft Teams. It ran.");
    dm = await messageSaying(page.request, dm.ts, "Approved in Microsoft Teams. It ran.");
    expect(buttons(dm).map((b) => b.text.text)).toEqual(["Open in Fleet"]);

    // Answered in Slack: the card in Teams loses them, and says where.
    dms = (await slackMessages(page.request)).length;
    card = await stageEmail(page);
    dm = await nextMessage(page.request, dms);
    expect(await slackPress(page, dm, "reject")).toBe(200);
    const done = await cardSaying(page.request, card.id, "Rejected in Slack. Nothing ran.");
    expect(cardButtons(done).map((b) => b.title)).toEqual(["Open in Fleet"]);
    await teamsPress(page, card, "approve"); // too late

    await page.waitForTimeout(3_000);
    expect(words(await messageSaying(page.request, dm.ts, "Rejected in Slack."))).not.toContain("Approved");
    expect(await sentMail(page.request)).toHaveLength(sent + 1);

    await page.goto("/settings");
    await page.getByTestId("messenger-unlink-slack").click();
    await page.getByRole("button", { name: "Confirm unlink" }).click();
    await expect(page.getByTestId("messenger-link-slack")).toBeVisible();
  });

  test("unlink, sent to the bot, takes the buttons and the content off a waiting card", async ({ page }) => {
    const card = await stageEmail(page);
    expect(await teamsSay(page, ME, "unlink")).toContain("Unlinked.");
    const gone = await cardSaying(page.request, card.id, "no longer linked");
    expect(cardButtons(gone)).toHaveLength(0);
    expect(cardWords(gone)).not.toContain("alice@client.example");
    await page.goto("/settings");
    await expect(page.getByTestId("messenger-link-teams")).toBeVisible();
  });
});
