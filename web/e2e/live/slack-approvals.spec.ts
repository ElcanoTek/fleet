import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import {
  buttons, messageSaying, nextMessage, sentMail, slackCommand, slackMessages, slackPress, words, type SlackMessage,
} from "./support/slack";

// LIVE: approving from Slack (docs/SLACK-APPROVALS.md). fleet, Postgres, the
// connector broker and the browser are real; the model is cmd/fake-llm, and
// Slack and the mailbox are support/outside.mjs, which records what reached
// it. Each test checks the outcome there: which emails were really sent, and
// what the direct message says.

const ME = "U0AVERY1";
const conversation = (page: Page) => page.getByRole("region", { name: "Conversation" });

async function link(page: Page) {
  await page.goto("/settings");
  const row = page.getByTestId("approval-messenger-slack");
  await expect(row).toBeVisible();
  if (await page.getByTestId("messenger-unlink-slack").isVisible()) return;
  await page.getByTestId("messenger-link-slack").click();
  const command = await page.getByTestId("messenger-link-command").innerText();
  expect(command).toMatch(/^\/fleet link [0-9A-Z]{5}-[0-9A-Z]{5}$/);
  const code = command.replace("/fleet ", "");
  expect(await slackCommand(page, ME, code)).toContain("Linked.");
  // The open settings page notices by itself; the code is spent.
  await expect(row).toContainText("Linked as avery in Acme Test.", { timeout: 15_000 });
  await expect(page.getByTestId("messenger-link-command")).toHaveCount(0);
  expect(await slackCommand(page, "U0STRANGER", code)).toContain("not valid");
}

// Has the model stage an email in a new chat; answers its direct message.
async function stageEmail(page: Page): Promise<SlackMessage> {
  const before = (await slackMessages(page.request)).length;
  await page.goto("/");
  const composer = page.getByPlaceholder(/message .* ai/i);
  await composer.fill("mail the numbers [[scenario:email-card]]");
  await composer.press("Enter");
  await expect(conversation(page)).toContainText("FAKELLM_EMAIL_STAGED", { timeout: 60_000 });
  // The finished reply gains its action row, which moves the card: a press in
  // that moment lands beside the button.
  await expect(conversation(page).getByRole("button", { name: "Regenerate" })).toBeVisible();
  return nextMessage(page.request, before);
}

const settledInTab = (page: Page, text: string) =>
  expect(page.getByTestId("approval-decided-via")).toHaveText(text, { timeout: 30_000 });

test.describe("live: approve from Slack", () => {
  test.beforeEach(async ({ page, login }) => {
    test.setTimeout(150_000);
    await login();
    await link(page);
  });

  test("the direct message shows the whole email, and Approve there sends it once and settles the open tab", async ({ page }) => {
    const sent = (await sentMail(page.request)).length;
    const dm = await stageEmail(page);

    expect(dm.member).toBe(ME);
    const text = words(dm);
    for (const part of [
      "Send this email?", "alice@client.example", "bob@client.example", "Q4 numbers &lt;!channel&gt;",
      "the *final* numbers are at &lt;https://client.example/q4|this page&gt;.", "Regards &amp; thanks",
    ]) {
      expect(text).toContain(part);
    }
    expect(buttons(dm).map((b) => b.text.text)).toEqual(["Approve", "Reject", "Open in Fleet"]);
    expect(buttons(dm)[2].url).toContain("/chat?c=");
    expect(dm.text).not.toContain("alice");

    // Two presses at once, as an impatient person or a repeated request makes.
    expect(await Promise.all([slackPress(page, dm, "approve"), slackPress(page, dm, "approve")])).toEqual([200, 200]);
    await settledInTab(page, "Approved in Slack.");
    const done = await messageSaying(page.request, dm.ts, "Approved in Slack. It ran.");
    expect(buttons(done).map((b) => b.text.text)).toEqual(["Open in Fleet"]);

    // A press on the old buttons later says the same and sends nothing.
    expect(await slackPress(page, dm, "approve")).toBe(200);
    await expect.poll(async () => (await slackMessages(page.request)).find((m) => m.ts === dm.ts)!.updates).toBeGreaterThan(done.updates);
    const mails = await sentMail(page.request);
    expect(mails).toHaveLength(sent + 1);
    expect(mails[sent]).toMatchObject({ to_email: "alice@client.example", subject: "Q4 numbers <!channel>" });
  });

  test("Reject there sends nothing and settles the open tab", async ({ page }) => {
    const sent = (await sentMail(page.request)).length;
    const dm = await stageEmail(page);
    expect(await slackPress(page, dm, "reject")).toBe(200);
    await settledInTab(page, "Rejected in Slack.");
    await messageSaying(page.request, dm.ts, "Rejected in Slack. Nothing ran.");
    expect(await sentMail(page.request)).toHaveLength(sent);
  });

  test("another Slack person and a bad signature decide nothing; the web decision reaches Slack", async ({ page }) => {
    const sent = (await sentMail(page.request)).length;
    const dm = await stageEmail(page);

    expect(await slackPress(page, dm, "approve", { user: "U0STRANGER" })).toBe(200);
    expect(await slackPress(page, dm, "approve", { secret: "not-the-secret" })).toBe(401);
    // Long enough for a wrong decision to have shown itself in the tab.
    await page.waitForTimeout(7_000);
    await expect(page.getByTestId("approval-decided-via")).toHaveCount(0);
    expect(await sentMail(page.request)).toHaveLength(sent);

    await conversation(page).getByRole("button", { name: /^(approve|send)/i }).first().click();
    const done = await messageSaying(page.request, dm.ts, "Approved in Fleet. It ran.");
    expect(buttons(done).map((b) => b.text.text)).toEqual(["Open in Fleet"]);
    expect(await sentMail(page.request)).toHaveLength(sent + 1);

    // Too late in Slack.
    expect(await slackPress(page, dm, "reject")).toBe(200);
    await expect.poll(async () => (await slackMessages(page.request)).find((m) => m.ts === dm.ts)!.updates).toBeGreaterThan(done.updates);
    await messageSaying(page.request, dm.ts, "Approved in Fleet. It ran.");
    expect(await sentMail(page.request)).toHaveLength(sent + 1);
  });

  test("an email edited in the browser shows in Slack as it was sent", async ({ page }) => {
    const sent = (await sentMail(page.request)).length;
    const dm = await stageEmail(page);
    expect(words(dm)).toContain("alice@client.example");
    await conversation(page).getByTestId("email-edit-open").click();
    await conversation(page).getByRole("textbox", { name: "To:", exact: true }).fill("carol@client.example");
    await conversation(page).getByRole("textbox", { name: "Subject:" }).fill("Q4 figures");
    await conversation(page).getByRole("button", { name: "Send edited email" }).click();
    const done = words(await messageSaying(page.request, dm.ts, "Approved in Fleet. It ran."));
    expect(done).toContain("The email was edited in Fleet before it was approved. This is the approved version.");
    expect(done).toContain("carol@client.example");
    expect(done).toContain("Q4 figures");
    for (const gone of ["alice@client.example", "Q4 numbers", "[fleet]"]) expect(done).not.toContain(gone);
    const mails = await sentMail(page.request);
    expect(mails).toHaveLength(sent + 1);
    expect(mails[sent]).toMatchObject({ to_email: "carol@client.example", subject: "Q4 figures" });
  });

  test("Approve in Slack during an edit in the browser sends the email as asked and keeps the changes on the card", async ({ page }) => {
    const sent = (await sentMail(page.request)).length;
    const dm = await stageEmail(page);
    await conversation(page).getByTestId("email-edit-open").click();
    await conversation(page).getByRole("textbox", { name: "Subject:" }).fill("Q4 figures");
    expect(await slackPress(page, dm, "approve")).toBe(200);
    await settledInTab(page, "Approved in Slack.");
    const unsent = conversation(page).getByTestId("email-edit-unsent");
    await expect(unsent).toContainText("This card was approved without your changes, so they were not sent.");
    await expect(unsent).toContainText("Q4 figures");
    const mails = await sentMail(page.request);
    expect(mails).toHaveLength(sent + 1);
    expect(mails[sent]).toMatchObject({ to_email: "alice@client.example", subject: "Q4 numbers <!channel>" });
  });

  test("Unlink takes the buttons and the content off a waiting message", async ({ page }) => {
    const dm = await stageEmail(page);
    await page.goto("/settings");
    await page.getByTestId("messenger-unlink-slack").click();
    await page.getByRole("button", { name: "Confirm unlink" }).click();
    await expect(page.getByTestId("messenger-link-slack")).toBeVisible();
    const gone = await messageSaying(page.request, dm.ts, "no longer linked");
    expect(buttons(gone)).toHaveLength(0);
    expect(words(gone)).not.toContain("alice@client.example");
  });
});
