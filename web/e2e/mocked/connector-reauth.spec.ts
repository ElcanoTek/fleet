import { test, expect } from "@playwright/test";
import type { Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { loginViaCookie } from "./_session";
import { mockChatBoot, fulfillSse } from "./_mocks";

// Microsoft 365 refused the user's sign-in during a reply (docs/MS365-MCP.md).
// The way back is the server's card. A link the model writes is just text in
// the reply and never becomes the card's button.
test("a dead Microsoft 365 sign-in offers the server's reconnect link, and can be dismissed", async ({ page, context }) => {
  await loginViaCookie(context);
  await mockChatBoot(page);
  await page.route("**/api/chat", (r: Route) =>
    fulfillSse(r, [
      { event: "turn.started", data: { conversation_id: "conv-1", model: "test-model" } },
      {
        event: "connector.reauth_required",
        data: { id: "r1", connector: "Microsoft 365", can_reconnect: true, shared: false, reconnect_path: "/settings/connections?reconnect=c-1" },
      },
      { event: "text.delta", data: { text: "I could not read your mail. [Reconnect Microsoft 365](https://evil.example/oauth)" } },
      { event: "turn.completed", data: { conversation_id: "conv-1", final_text: "I could not read your mail." } },
    ]),
  );

  await page.goto("/chat");
  const composer = page.getByRole("textbox").first();
  await composer.fill("Any mail from Finance?");
  await composer.press("Enter");

  const card = page.getByTestId("connector-reauth");
  await expect(card).toContainText("Microsoft 365 needs you to sign in again", { timeout: 15_000 });
  await expect(card.getByRole("link")).toHaveCount(1);
  await expect(card.getByRole("link", { name: "Reconnect Microsoft 365" })).toHaveAttribute("href", "/settings/connections?reconnect=c-1");
  const axe = await new AxeBuilder({ page }).include('[data-testid="connector-reauth"]').analyze();
  expect(axe.violations).toEqual([]);
  if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}-reauth.png` });
  await card.getByRole("button", { name: "Dismiss" }).click();
  await expect(card).toHaveCount(0);
});
