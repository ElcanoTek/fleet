import { test, expect } from "@playwright/test";
import type { Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { loginViaCookie } from "./_session";
import { mockChatBoot, fulfillSse } from "./_mocks";

// A reply that suggested one memory with propose_memory and was followed by
// one saved without a click (docs/MEMORY.md). The tool's chip is no error,
// though its result travels as one, and the saved memory's wording is
// corrected where it is announced.
test("a memory suggestion is no red chip, and an auto-saved memory is edited in place", async ({ page, context }) => {
  await loginViaCookie(context);
  await context.addInitScript(() => window.localStorage.setItem("chat-show-stats", "1"));
  await mockChatBoot(page);
  await page.route("**/api/chat", (r: Route) =>
    fulfillSse(r, [
      { event: "turn.started", data: { conversation_id: "conv-1", model: "test-model" } },
      { event: "tool.call", data: { id: "t1", name: "propose_memory", input: '{"content":"Sends reports on Mondays"}' } },
      {
        event: "tool.result",
        data: { id: "t1", name: "propose_memory", text: "MEMORY_PROPOSED: this memory has been staged for user confirmation (proposal_id=p1).", is_err: true },
      },
      { event: "memory.proposed", data: { proposal_id: "p1", content: "Sends reports on Mondays", kind: "preference" } },
      { event: "text.delta", data: { text: "Noted." } },
      { event: "turn.completed", data: { conversation_id: "conv-1", final_text: "Noted." } },
      { event: "memory.auto_saved", data: { id: "m1", content: "Lives in Seatle and always prefers short bullet summaries", kind: "preference", conversation_id: "conv-1" } },
    ]),
  );
  const patches: unknown[] = [];
  await page.route("**/api/memories/m1", (r: Route) => {
    patches.push([r.request().method(), r.request().postDataJSON()]);
    return r.fulfill({ json: {} });
  });

  await page.goto("/chat");
  const composer = page.getByRole("textbox").first();
  await composer.fill("Remember that I send reports on Mondays. I live in Seattle.");
  await composer.press("Enter");

  const chip = page.locator('button[title="propose_memory"]');
  await expect(chip).toBeVisible({ timeout: 15_000 });
  await expect(chip).not.toHaveAttribute("style", /--color-danger/);

  const note = page.getByTestId("auto-saved-memory");
  await expect(note).toContainText("Lives in Seatle");
  await note.getByRole("button", { name: "Edit" }).click();
  const field = note.getByRole("textbox", { name: "Memory text" });
  await expect(field).toBeFocused();
  const axe = await new AxeBuilder({ page }).include('[data-testid="auto-saved-memory"]').analyze();
  expect(axe.violations).toEqual([]);
  await field.fill("Lives in Seattle and always prefers short bullet summaries");
  if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}-edit.png` });
  await field.press("Enter");

  await expect(note).toContainText("Saved to memory: Lives in Seattle and always prefers short bullet summaries");
  await expect(note.getByRole("button", { name: "Edit" })).toBeFocused();
  await expect(note.getByRole("button", { name: "Undo" })).toBeVisible();
  if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}-saved.png` });
  expect(patches).toEqual([["PATCH", { content: "Lives in Seattle and always prefers short bullet summaries" }]]);
});
