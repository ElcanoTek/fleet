import { test, expect } from "./fixtures";
import { turnOver } from "./support/chat";

// LIVE core chat journey: the default flows `make verify-live` walks (with
// auth.spec.ts) and that the e2e-live CI job runs with the rest of the suite.
// Everything is real except the model (cmd/fake-llm):
//
//   1. a plain message gets the fake's default reply, streamed over real SSE
//      and saved, so it is still there after a reload;
//   2. a risky bash call (scenario "approval-card": a git push, which chat
//      always stages) shows a real approval card; pressing Approve runs the
//      command in the real sandbox and the card shows its output.

test.describe("live chat: message, reply, approval card", () => {
  test("a sent message gets the model's reply, and the reply survives a reload", async ({ page, login }) => {
    await login();

    const composer = page.getByPlaceholder(/message .* ai/i);
    await composer.fill("hello from verify-live");
    await composer.press("Enter");

    const conversation = page.getByRole("region", { name: "Conversation" });
    await expect(conversation).toContainText("hello from verify-live");
    await expect(conversation).toContainText("fake-llm reply (no scenario marker matched).", { timeout: 60_000 });

    // The turn saved a conversation; reopening it after a reload reads the
    // transcript back from the database rather than from the live stream.
    await page.reload();
    const chats = page.getByRole("region", { name: "Chats" });
    await chats.getByRole("group", { name: "Today" }).getByRole("button").first().click();
    const reopened = page.getByRole("region", { name: "Conversation" });
    await expect(reopened).toContainText("hello from verify-live");
    await expect(reopened).toContainText("fake-llm reply (no scenario marker matched).");
  });

  test("a risky command waits on an approval card, and Approve runs it in the sandbox", async ({ page, login }) => {
    // Approving runs bash in a cold sandbox container.
    test.setTimeout(150_000);
    await login();

    const composer = page.getByPlaceholder(/message .* ai/i);
    await composer.fill("push my work [[scenario:approval-card]]");
    await composer.press("Enter");

    const conversation = page.getByRole("region", { name: "Conversation" });
    await expect(conversation).toContainText("FAKELLM_APPROVAL_STAGED", { timeout: 60_000 });

    // The shell-command card shows the exact command and waits for a person.
    await expect(conversation).toContainText("Run this shell command?");
    await expect(conversation).toContainText("git push");
    const approve = conversation.getByRole("button", { name: "Approve & run" });
    await expect(approve).toBeEnabled();
    await turnOver(page);
    await approve.click();

    // The card settles with the command's real output from the sandbox: the
    // marker comes from the echo that ran there, not from the command text,
    // which the settled card no longer shows in a result block.
    await expect(conversation).toContainText("Command executed", { timeout: 90_000 });
    await expect(approve).toHaveCount(0);
    await expect(conversation.getByTestId("approval-result")).toContainText("FAKELLM_APPROVED_RAN");
  });
});
