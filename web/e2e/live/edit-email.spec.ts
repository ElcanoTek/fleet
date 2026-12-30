import { readFileSync } from "node:fs";
import path from "node:path";
import type { Page } from "@playwright/test";
import { expect, test } from "./fixtures";

// LIVE: an email edited on its approval card (docs/APPROVAL-EMAIL-EDIT.md).
// The fake model stages an email with an attachment on the run's mail connector
// (cmd/fake-mail), which writes every email it is asked to send, with the
// attachment's content, to a file. Each test reads that file: what matters is
// what would have gone out, not what the page says.

type SentEmail = { arguments: Record<string, unknown>; files: Record<string, string> };

const ENV_FILE = process.env.E2E_ENV_FILE ?? path.join(__dirname, "../../.e2e-live.env");

function outbox(): SentEmail[] {
  return readFileSync(`${ENV_FILE}.mail.jsonl`, "utf8")
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line) as SentEmail);
}

async function stage(page: Page, scenario = "edit-email") {
  const composer = page.getByPlaceholder(/message .* ai/i);
  await composer.fill(`email the report to Alice [[scenario:${scenario}]]`);
  await composer.press("Enter");
  const conversation = page.getByRole("region", { name: "Conversation" });
  await expect(conversation).toContainText("FAKELLM_EMAIL_STAGED", { timeout: 90_000 });
  await expect(conversation).toContainText("Send this email?");
  // The finished reply gains its action row, which moves the card: a press in
  // that moment lands beside the button.
  await expect(conversation.getByRole("button", { name: "Regenerate" })).toBeVisible();
  return conversation;
}

const EDITED_BODY = "Hi Alice,\n\nThe report is attached.\n\nSam";

test.describe("live: an email edited on its approval card", () => {
  test.beforeEach(async ({ login }) => {
    test.setTimeout(180_000);
    await login();
  });

  test("the edited email is what goes out, with the original attachment, and the assistant is told", async ({ page }) => {
    const before = outbox().length;
    const conversation = await stage(page);
    await conversation.getByTestId("email-edit-open").click();

    const to = conversation.getByRole("textbox", { name: "To:", exact: true });
    await expect(to).toBeFocused();
    await expect(to).toHaveValue("alcie@client.example");
    const body = conversation.getByRole("textbox", { name: "Body:" });
    await expect(body).toHaveValue("Hi Alice,\n\nThe report is atached.\n\nSam");

    // Refused by fleet's own check: the card stays, with the person's text.
    await to.fill("alice@client");
    await conversation.getByRole("textbox", { name: "Subject:" }).fill("Weekly report");
    await body.fill(EDITED_BODY);
    await conversation.getByRole("button", { name: "Send edited email" }).click();
    const refusal = conversation.getByTestId("email-edit-error");
    await expect(refusal).toContainText('"alice@client" is not an email address');
    await expect(body).toHaveValue(EDITED_BODY);

    // Refused by the connector's own check (validate_email_content).
    await to.fill("alice@client.example, bob@client.example");
    await body.fill(`${EDITED_BODY}\nPLACEHOLDER`);
    await conversation.getByRole("button", { name: "Send edited email" }).click();
    await expect(refusal).toContainText("the text still contains the word PLACEHOLDER");
    expect(outbox()).toHaveLength(before);

    await body.fill(EDITED_BODY);
    await conversation.getByRole("button", { name: "Send edited email" }).click();
    await expect(conversation).toContainText("Email sent ✓", { timeout: 60_000 });

    // Exactly one email went out: the person's version, the file unchanged.
    const sent = outbox().slice(before);
    expect(sent).toHaveLength(1);
    expect(sent[0].arguments).toMatchObject({
      to_email: "alice@client.example, bob@client.example",
      cc_emails: ["sam@client.example"],
      subject: "Weekly report",
      content: EDITED_BODY,
      content_type: "text/plain",
    });
    expect(sent[0].files).toEqual({ "report.csv": "region,total\nnorth,42\n" });

    // The provider's answer reads as it does for any email, without the line
    // fleet adds to it for the model.
    await expect(conversation.getByText("Queued for delivery").first()).toBeVisible();
    await expect(conversation).not.toContainText("[fleet]");

    // The settled card shows the email as it was sent, with the original kept.
    await expect(conversation.getByTestId("email-edited")).toBeVisible();
    await expect(conversation.getByTestId("email-to")).toContainText("alice@client.example, bob@client.example");
    await expect(conversation).not.toContainText("PLACEHOLDER");
    await conversation.getByText("Original email").click();
    await expect(conversation.getByTestId("email-original")).toContainText("alcie@client.example");
    await expect(conversation.getByTestId("email-original")).toContainText("Wekly report");

    // So does the card read back from the database.
    await page.reload();
    const chats = page.getByRole("region", { name: "Chats" });
    await chats.getByRole("group", { name: "Today" }).getByRole("button").first().click();
    await expect(conversation.getByTestId("email-edited")).toBeVisible();
    await expect(conversation.getByTestId("email-to")).toContainText("alice@client.example, bob@client.example");

    // The model's next turn is told what was sent.
    const composer = page.getByPlaceholder(/message .* ai/i);
    await composer.fill("what did you send? [[quote:The person edited this email]]");
    await composer.press("Enter");
    await expect(conversation).toContainText("FAKELLM_QUOTE: [fleet] The person edited this email", { timeout: 60_000 });
    const reply = conversation.getByText("FAKELLM_QUOTE:");
    await expect(reply).toContainText("changed: To, subject, body");
    await expect(reply).toContainText('It is addressed to "alice@client.example", "bob@client.example"; Cc "sam@client.example", subject "Weekly report"');
  });

  test("an edited email the provider rejects reads as not sent, and the assistant gets the person's text", async ({ page }) => {
    const before = outbox().length;
    const conversation = await stage(page);
    await conversation.getByTestId("email-edit-open").click();
    await conversation.getByRole("textbox", { name: "Subject:" }).fill("Weekly report REJECTED");
    await conversation.getByRole("textbox", { name: "Body:" }).fill(EDITED_BODY);
    await conversation.getByRole("button", { name: "Send edited email" }).click();

    const reads = async () => {
      await expect(conversation.getByText("Not sent", { exact: true }).first()).toBeVisible({ timeout: 60_000 });
      await expect(conversation.getByText("Send failed", { exact: true })).toBeVisible();
      await expect(conversation).not.toContainText("Email sent");
      await expect(conversation.getByTestId("email-send-detail").first()).toHaveText("sender not verified");
      await expect(conversation).not.toContainText("Queued for delivery");
      await expect(conversation).not.toContainText("[fleet]");
    };
    await reads();
    expect(outbox()).toHaveLength(before);
    await page.reload();
    const chats = page.getByRole("region", { name: "Chats" });
    await chats.getByRole("group", { name: "Today" }).getByRole("button").first().click();
    await reads();

    const composer = page.getByPlaceholder(/message .* ai/i);
    await composer.fill("try again [[quote:version of the email body]]");
    await composer.press("Enter");
    const reply = conversation.getByText("FAKELLM_QUOTE:");
    await expect(reply).toContainText("The report is attached.", { timeout: 60_000 });
    await expect(reply).toContainText("start from that text");
  });

  test("a draft survives another chat, and Cancel edit sends the staged email", async ({ page }) => {
    const before = outbox().length;
    const conversation = await stage(page);
    await conversation.getByTestId("email-edit-open").click();
    const subject = conversation.getByRole("textbox", { name: "Subject:" });
    await subject.fill("A subject nobody sends");

    // Leave for a new chat and come back: the card mounts again.
    await page.getByRole("button", { name: /new chat/i }).first().click();
    await expect(subject).toHaveCount(0);
    const chats = page.getByRole("region", { name: "Chats" });
    await chats.getByRole("group", { name: "Today" }).getByRole("button").first().click();
    await expect(subject).toHaveValue("A subject nobody sends");

    await conversation.getByRole("button", { name: "Cancel edit" }).click();
    await expect(conversation).toContainText("Wekly report");
    await conversation.getByRole("button", { name: "Send", exact: true }).click();
    await expect(conversation).toContainText("Email sent ✓", { timeout: 60_000 });
    const sent = outbox().slice(before);
    expect(sent).toHaveLength(1);
    expect(sent[0].arguments).toMatchObject({ to_email: "alcie@client.example", subject: "Wekly report" });
    await expect(conversation.getByTestId("email-edited")).toHaveCount(0);
  });

  test("a declined email sends nothing, and a draft open elsewhere says its changes were not sent", async ({ page, context }) => {
    const before = outbox().length;
    const conversation = await stage(page);
    await conversation.getByTestId("email-edit-open").click();
    await conversation.getByRole("textbox", { name: "Subject:" }).fill("Too late");

    // The same person declines it in another tab.
    const other = await context.newPage();
    await other.goto(page.url());
    const chats = other.getByRole("region", { name: "Chats" });
    await chats.getByRole("group", { name: "Today" }).getByRole("button").first().click();
    const there = other.getByRole("region", { name: "Conversation" });
    await there.getByRole("button", { name: "Cancel", exact: true }).click();
    await expect(there).toContainText("Send cancelled");
    await other.close();

    await conversation.getByRole("button", { name: "Send edited email" }).click();
    const unsent = conversation.getByTestId("email-edit-unsent");
    await expect(unsent).toContainText("so they were not sent");
    await expect(unsent).toContainText("Too late");
    await expect(conversation).toContainText("Send cancelled");
    expect(outbox()).toHaveLength(before);
  });

  test("on a phone, a designed email offers its recipients and subject only", async ({ page }) => {
    await page.setViewportSize({ width: 360, height: 780 });
    const before = outbox().length;
    const conversation = await stage(page, "edit-email-html");
    await conversation.getByTestId("email-edit-open").click();
    await expect(conversation.getByTestId("email-edit-body-locked")).toBeVisible();
    await expect(conversation.getByRole("textbox", { name: "Body:" })).toHaveCount(0);
    await conversation.getByRole("textbox", { name: "Bcc:" }).fill("archive@client.example");
    await conversation.getByRole("textbox", { name: "To:", exact: true }).fill("alice@client.example");
    // Nothing on the card is wider than the phone.
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(360);
    await conversation.getByRole("button", { name: "Send edited email" }).click();
    await expect(conversation).toContainText("Email sent ✓", { timeout: 60_000 });
    const sent = outbox().slice(before);
    expect(sent).toHaveLength(1);
    expect(sent[0].arguments).toMatchObject({
      to_email: "alice@client.example",
      bcc_emails: ["archive@client.example"],
      subject: "Wekly report",
      content_type: "text/html",
    });
    expect(String(sent[0].arguments.content)).toContain("<table");
  });
});
