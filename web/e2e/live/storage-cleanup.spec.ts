import type { Page } from "@playwright/test";
import { expect, test } from "./fixtures";

// LIVE: Settings → Admin → Server → Storage, "Delete old data". A cutoff in
// days past what the server's duration holds (106752 and up) once wrapped
// negative and deleted every unprotected conversation, the one in use
// included. The form now caps the cutoff at 100 years (36500 days) and the
// server refuses anything larger, so a cleanup at the cap keeps a chat used a
// moment ago.

const REPLY = "storage cleanup keeps me";
const origin = (page: Page) => ({ Origin: new URL(page.url()).origin });

async function chatIds(page: Page): Promise<string[]> {
  const list = (await (await page.request.get("/api/conversations")).json()) as { conversations: { id: string }[] | null };
  return (list.conversations ?? []).map((c) => c.id);
}

test.describe("live storage cleanup cutoff", () => {
  test("a six-digit cutoff is capped in the form, refused by the server, and deletes nothing recent", async ({ page, login }) => {
    test.setTimeout(120_000);
    await login();

    const composer = page.getByPlaceholder(/message .* ai/i);
    await composer.fill(`[[echo:${REPLY}]]`);
    await composer.press("Enter");
    await expect(page.getByRole("region", { name: /conversation/i }).getByText(REPLY, { exact: true }).first()).toBeVisible({
      timeout: 60_000,
    });
    let ids: string[] = [];
    await expect
      .poll(async () => {
        ids = await chatIds(page);
        return ids.length;
      })
      .toBe(1);

    // The server refuses an overflowing cutoff outright.
    for (const days of [106752, 110000]) {
      const res = await page.request.post("/api/admin/storage/cleanup", {
        headers: origin(page),
        data: { older_than_days: days, delete_conversations: true, sweep_files: true },
      });
      expect(res.status(), await res.text()).toBe(400);
    }
    expect(await chatIds(page)).toEqual(ids);

    // The form caps what is typed and the cleanup it runs keeps the chat.
    await page.goto("/settings/admin/server");
    const cutoff = page.getByLabel(/Cutoff/);
    await cutoff.fill("110000");
    await expect(cutoff).toHaveValue("36500");

    const run = page.getByTestId("storage-cleanup-run");
    await run.click();
    const posted = page.waitForResponse((r) => r.url().endsWith("/api/admin/storage/cleanup") && r.request().method() === "POST");
    await run.click();
    const res = await posted;
    expect(res.status()).toBe(200);
    expect((res.request().postDataJSON() as { older_than_days: number }).older_than_days).toBe(36500);
    expect(((await res.json()) as { deleted_conversations: number }).deleted_conversations).toBe(0);
    await expect(page.getByTestId("storage-cleanup-result")).toBeVisible();
    expect(await chatIds(page)).toEqual(ids);
  });
});
