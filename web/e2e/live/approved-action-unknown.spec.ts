import type { Page } from "@playwright/test";
import { expect, test } from "./fixtures";
import { dbRows } from "./liveDb";
import { sentMail } from "./support/slack";

// LIVE: an approved action whose answer never came (docs/APPROVAL-CARDS.md,
// "What an approved action's end is called"). The email connector is
// support/outside.mjs: it takes the email and never answers, or refuses it.
// The connector's calls have five seconds in this run (e2e-boot-server.sh).
// What it was given, and the stored row, decide each test, not the page alone.

const conversation = (page: Page) => page.getByRole("region", { name: "Conversation" });

async function approve(page: Page, scenario: string): Promise<string> {
  const composer = page.getByPlaceholder(/message .* ai/i);
  await composer.fill(`mail the numbers [[scenario:${scenario}]]`);
  await composer.press("Enter");
  await expect(conversation(page)).toContainText("FAKELLM_EMAIL_STAGED", { timeout: 90_000 });
  // The finished reply gains its action row, which moves the card: a press in
  // that moment lands beside the button.
  await expect(conversation(page).getByRole("button", { name: "Regenerate" })).toBeVisible();
  const card = conversation(page).locator("[data-approval-id]");
  const id = (await card.getAttribute("data-approval-id")) ?? "";
  await card.getByRole("button", { name: "Send", exact: true }).click();
  return id;
}

/** The row's outcome bit, its automatic-continue state, and the continue turns queued in its chat. */
const stored = (id: string) =>
  dbRows(
    `SELECT coalesce(is_err::text, 'none'), resume_state,
            (SELECT count(*) FROM chat.chat_input_queue q WHERE q.conversation_id = a.conversation_id AND q.mode = 'resume')
       FROM chat.approvals a WHERE id = :'id'`,
    { id },
  )[0];

test.describe("live: an approved action with no answer", () => {
  test.beforeEach(async ({ login }) => {
    test.setTimeout(180_000);
    await login();
  });
  // Signing in wipes the chats: auth.spec.ts, which runs after this file,
  // expects to land on an empty composer.
  test.afterEach(({ login }) => login());

  test("it may have taken effect: the card says so, nothing runs again, and the assistant is told to look", async ({ page }) => {
    const before = (await sentMail(page.request)).length;
    const id = await approve(page, "email-no-answer");

    const reads = async () => {
      await expect(conversation(page)).toContainText("Email may have been sent", { timeout: 60_000 });
      await expect(page.getByTestId("approval-outcome-unknown")).toHaveText(
        "This action may have taken effect. Check whether it did before running it again.",
      );
      await expect(conversation(page)).not.toContainText(/Send failed|Email sent ✓/);
    };
    await reads();
    expect(stored(id)).toEqual(["none", "", "0"]);

    // A failed action's turn starts within a second or two; none does here.
    await page.waitForTimeout(6_000);
    await expect(conversation(page)).not.toContainText(/FAKELLM_CONTINUED|Continued automatically/);
    expect(stored(id)).toEqual(["none", "", "0"]);
    expect((await sentMail(page.request)).slice(before)).toMatchObject([{ to_email: "alice@client.example" }]);

    await page.reload();
    await page.getByRole("region", { name: "Chats" }).getByRole("group", { name: "Today" }).getByRole("button").first().click();
    await reads();

    const composer = page.getByPlaceholder(/message .* ai/i);
    await composer.fill("did it go out? [[quote:The outcome is unknown]]");
    await composer.press("Enter");
    const reply = conversation(page).getByText("FAKELLM_QUOTE:");
    await expect(reply).toContainText("First look up whether it did. Do not run it again unless", { timeout: 60_000 });
    expect((await sentMail(page.request)).length).toBe(before + 1);
  });

  test("a clear refusal is a failure, and the chat still continues by itself", async ({ page }) => {
    const before = (await sentMail(page.request)).length;
    const id = await approve(page, "email-refused");
    await expect(conversation(page)).toContainText("Send failed", { timeout: 60_000 });
    await expect(conversation(page)).toContainText("sender not verified");
    await expect(page.getByTestId("approval-outcome-unknown")).toHaveCount(0);
    await expect(conversation(page)).toContainText("FAKELLM_CONTINUED", { timeout: 60_000 });
    expect(stored(id)).toEqual(["true", "claimed", "1"]);
    expect((await sentMail(page.request)).length).toBe(before);
  });
});
