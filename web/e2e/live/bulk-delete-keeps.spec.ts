import { test, expect } from "./fixtures";
import type { Page } from "@playwright/test";

// LIVE "delete all matching" (F-214): the all_matching bulk delete, with or
// without a ?label= filter, deletes only temporary chats. It used to delete an
// archived chat too, which the filtered list does not show (archiving always
// unpins, and the delete checked only the pin and the project). Driven through
// the real browser gateway (which forwards label=) to the real chat server and
// Postgres; the model is not involved.

async function api(page: Page) {
  const origin = new URL(page.url()).origin;
  const headers = { Origin: origin };
  const create = async (title: string) => {
    const res = await page.request.post("/api/conversations", { headers, data: { title } });
    expect(res.status()).toBe(200);
    return ((await res.json()) as { id: string }).id;
  };
  const list = async (query: string) => {
    const res = await page.request.get(`/api/conversations${query}`, { headers });
    expect(res.status()).toBe(200);
    const body = (await res.json()) as { conversations: Array<{ id: string }> | null };
    return (body.conversations ?? []).map((c) => c.id);
  };
  return { headers, create, list };
}

test.describe("live all_matching bulk delete keeps what Delete temporary chats keeps", () => {
  for (const path of ["/api/conversations?label=q4", "/api/conversations"]) {
    test(`DELETE ${path} with all_matching leaves an archived chat alone`, async ({ page, login }) => {
      await login();
      const { headers, create, list } = await api(page);

      const active = await create("q4 active");
      const archived = await create("q4 archived");
      const patch = await page.request.patch("/api/conversations/bulk", {
        headers,
        data: { conversation_ids: [active, archived], changes: { labels: ["q4"] } },
      });
      expect(patch.status()).toBe(200);
      const arch = await page.request.post(`/api/conversations/${archived}/archive`, {
        headers,
        data: { archived: true },
      });
      expect(arch.ok()).toBeTruthy();

      // The filtered list shows only the active chat.
      expect(await list("?label=q4")).toEqual([active]);

      const del = await page.request.delete(path, { headers, data: { all_matching: true, confirm: true } });
      expect(del.status()).toBe(200);
      expect(((await del.json()) as { deleted: number }).deleted).toBe(1);

      expect(await list("?label=q4")).toEqual([]);
      expect(await list("?archived=true")).toEqual([archived]);
    });
  }
});
