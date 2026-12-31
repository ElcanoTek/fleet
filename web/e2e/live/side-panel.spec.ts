import { expect, test } from "./fixtures";

// LIVE: an email open in the side panel (docs/SIDE-PANEL.md). The next email
// the assistant stages takes over the panel while Send stays on the card, and
// each message tells the assistant what was open when it was sent.

test("live: the panel follows the newest email, and the assistant is told what is open", async ({ page, login }) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ width: 1440, height: 1200 });
  await login();
  const composer = page.getByPlaceholder(/message .* ai/i);
  const conversation = page.getByRole("region", { name: "Conversation" });
  const card = (to: string) => conversation.locator("[data-approval-id]").filter({ hasText: to });
  const say = async (text: string) => {
    await composer.fill(text);
    await composer.press("Enter");
  };

  // The fake model stages an email from a chat's second message on.
  await say("hello");
  await expect(conversation.getByRole("button", { name: "Regenerate" })).toBeVisible({ timeout: 90_000 });
  await say("email Ann the numbers [[mail:ann@client.example]]");
  await card("ann@client.example").getByTestId("email-open-beside").click({ timeout: 90_000 });
  const panel = page.getByTestId("side-panel");
  await expect(panel).toContainText("ann@client.example");
  await expect(panel).toContainText("All went well this week.");
  await expect(card("ann@client.example").getByRole("button", { name: "Send", exact: true })).toBeVisible();
  await expect(panel.getByRole("button", { name: "Send", exact: true })).toHaveCount(0);

  await say("send it to Bea instead [[mail:bea@client.example]]");
  await expect(panel).toContainText("bea@client.example", { timeout: 90_000 });
  await expect(card("bea@client.example").getByTestId("email-in-side-panel")).toBeVisible();

  await panel.getByTestId("side-panel-close").click();
  await expect(panel).toHaveCount(0);
  await expect(card("bea@client.example")).toContainText("All went well this week.");

  // What the model read with the second message.
  await say("what was open? [[quote:Side panel: beside this chat]]");
  await expect(conversation.getByText("FAKELLM_QUOTE:")).toContainText('the user has open the email "Weekly numbers" (approval card ', {
    timeout: 60_000,
  });
});
