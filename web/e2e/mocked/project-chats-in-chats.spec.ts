import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

// Customize's "Project chats in Chats too" (docs/SIDEBAR.md): the person's
// filed chats are listed in Chats with their project's name in front. A chat
// then has two rows while its project is open, and j/k must still step past it.

const ME = "e2e@example.com";
const LONG = "Weather Company spring retargeting and measurement";

async function openChat(page: Page) {
  let layout: Record<string, unknown> | null = null;
  await page.route("**/api/projects", (r: Route) =>
    r.fulfill({
      json: {
        projects: [["p-dell", "Dell"], ["p-long", LONG]].map(([id, name]) => ({
          id, name, owner_email: ME, instructions: "", mcp_servers: [], created_at: 1_600_000_000, updated_at: 1_600_000_000,
        })),
      },
    }),
  );
  await mockChatBoot(page, {
    conversations: [
      { id: "c1", title: "Budget review" },
      { id: "c2", title: "Pacing check", project_id: "p-dell" },
      { id: "c3", title: "Deal names", project_id: "p-long" },
    ],
  });
  await page.route("**/api/me", (r: Route) => r.fulfill({ json: { email: ME, role: "member", team_id: "" } }));
  await page.route("**/api/sidebar", (r: Route) => {
    if (r.request().method() === "PUT") layout = r.request().postDataJSON() as Record<string, unknown>;
    return r.fulfill({ json: { layout, workspace_default: null } });
  });
  await page.goto("/chat");
}

for (const scheme of ["light", "dark"] as const) {
  test(`project chats join Chats from Customize, and j/k walks past each once (${scheme})`, async ({ page, context }, info) => {
    await loginViaCookie(context);
    await page.emulateMedia({ colorScheme: scheme });
    await openChat(page);
    const chats = page.getByTestId("chats-section").locator("[data-conversation-id]");
    await expect(chats).toHaveText([/Budget review/]);

    await page.getByTestId("customize-sidebar-button").click();
    await page.getByTestId("customize-more").click();
    await page.getByTestId("sidebar-editor-project-chats").click();
    await page.keyboard.press("Escape");
    await expect(chats).toHaveText([/Budget review/, /Dell › Pacing check/, /Weather Company.* › Deal names/]);

    // The long project name is cut, and the title keeps its room.
    const long = chats.nth(2);
    const box = (await long.boundingBox())!;
    const title = await long.locator("[data-rail-row]").evaluate((row) => {
      const text = [...row.querySelectorAll("span")].flatMap((s) => [...s.childNodes]).find((n) => n.nodeValue === "Deal names")!;
      const range = document.createRange();
      range.selectNodeContents(text);
      const r = range.getBoundingClientRect();
      return { left: r.left, right: r.right };
    });
    expect(title.right).toBeLessThanOrEqual(box.x + box.width);
    await page.getByRole("button", { name: "Project Dell (1 chat)" }).click();
    await page.screenshot({ path: info.outputPath("both.png"), clip: { x: 0, y: 0, width: 420, height: 520 } });

    // Dell is open, so Pacing check has two rows: j lands on it once.
    await page.getByRole("heading", { level: 1 }).click();
    const marked = page.locator("[data-focused]");
    for (const id of ["c1", "c2", "c3"]) {
      await page.keyboard.press("j");
      await expect(marked).toHaveCount(1);
      await expect(marked).toHaveAttribute("data-conversation-id", id);
    }
  });
}
