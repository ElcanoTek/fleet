import { test, expect } from "@playwright/test";
import type { Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

// Deleting a chat stops a reply still being written in it, wherever it was
// started (QA #2102). The delete confirmations ask the server which of the
// owner's chats are replying (GET /api/conversations/inflight, one read for
// any selection) when they open, so a reply this page is not following (one
// started on another device, here) is named too. The line is a polite live
// region that is there from the moment the dialog opens, so a screen reader
// reads it out when the answer lands; it is part of the dialog's
// description too. The delete waits for the answer (and its countdown).

const CONVERSATIONS = [
  { id: "c-open", title: "Open here", updated_at: 1_700_000_300 },
  { id: "c-remote", title: "Replying elsewhere", updated_at: 1_700_000_200 },
  { id: "c-idle", title: "Idle chat", updated_at: 1_700_000_100 },
];

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

test("Delete selected names a reply running on another device, and reads it out when the answer lands", async ({ page }) => {
  await mockChatBoot(page, { conversations: CONVERSATIONS });
  let reads = 0;
  let release: () => void = () => {};
  const answered = new Promise<void>((resolve) => {
    release = resolve;
  });
  // Registered after the boot mocks, so it answers first: one chat is
  // replying on another device; this page never opened it. The answer is
  // held until the test lets it go.
  await page.route("**/api/conversations/inflight", async (route: Route) => {
    reads++;
    await answered;
    await route.fulfill({ json: { conversations: [{ id: "c-remote", started_by: "e2e@example.com" }] } });
  });
  await page.goto("/chat");
  await page.getByRole("heading", { name: /what can i help with/i }).waitFor({ timeout: 15_000 });
  const openSidebar = page.getByRole("button", { name: "Open sidebar", exact: true });
  if (await openSidebar.isVisible()) await openSidebar.click();

  const rail = page.locator("aside").first();
  await page.getByTestId("recent-sort").click();
  await page.getByTestId("chats-menu-select").click();
  await rail.getByRole("button", { name: /Replying elsewhere/ }).click();
  await rail.getByRole("button", { name: /Idle chat/ }).click();
  await expect(rail.getByText("2 selected")).toBeVisible();
  await rail.getByRole("button", { name: "Delete selected" }).click();

  const dialog = page.getByRole("dialog", { name: "Delete 2 conversations?" });
  const line = dialog.getByTestId("bulk-delete-replying");
  // At open, before the answer: the live region is there and empty, and the
  // delete waits, saying why, even after its countdown.
  await expect(line).toHaveAttribute("aria-live", "polite");
  await expect(line).toBeEmpty();
  await expect(dialog.getByRole("button", { name: "Checking…" })).toBeDisabled({ timeout: 10_000 });
  expect(reads).toBe(1);

  release();
  const text = "One of these chats is still replying; deleting it stops that reply.";
  await expect(line).toHaveText(text);
  // One read, for the whole selection.
  expect(reads).toBe(1);
  // It is part of what a screen reader reads as the dialog's description.
  const description = await dialog.evaluate((el) =>
    (el.getAttribute("aria-describedby") ?? "")
      .split(/\s+/)
      .map((id) => document.getElementById(id)?.textContent ?? "")
      .join(" "),
  );
  expect(description).toContain("2 conversations will be removed. This cannot be undone.");
  expect(description).toContain(text);
  await expect(dialog.getByRole("button", { name: "Delete 2" })).toBeEnabled();
});
