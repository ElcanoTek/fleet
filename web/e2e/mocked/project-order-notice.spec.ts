import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

// Projects are listed by the person's own latest activity. Someone whose list
// moved is told over it, once, and Undo saves the old order with their sidebar
// (docs/PROJECTS.md). The notice ends on 2027-03-01, so the clock is fixed.

const ME = "e2e@example.com";
const project = (id: string, name: string, updated_at: number) => ({
  id, owner_email: ME, name, instructions: "", mcp_servers: [], created_at: 1_700_000_000, updated_at,
});

async function openChat(page: Page) {
  const saved: { projects_by_edit?: boolean }[] = [];
  await page.clock.setFixedTime(new Date("2027-01-10T12:00:00Z"));
  await page.route("**/api/projects", (r: Route) =>
    r.fulfill({ json: { projects: [project("p-idle", "Renamed today", 1_700_000_900), project("p-busy", "In use", 1_700_000_100)] } }),
  );
  await mockChatBoot(page, {
    conversations: [
      { id: "c1", title: "Budget review" },
      { id: "c2", title: "Pacing", project_id: "p-busy", updated_at: 1_700_001_000 },
    ],
  });
  await page.route("**/api/me", (r: Route) => r.fulfill({ json: { email: ME, role: "member", team_id: "" } }));
  await page.route("**/api/sidebar", (r: Route) => {
    if (r.request().method() === "PUT") saved.push(r.request().postDataJSON() as { projects_by_edit?: boolean });
    return r.fulfill({ json: { layout: saved.at(-1) ?? null, workspace_default: null } });
  });
  await page.goto("/chat");
  return saved;
}

for (const scheme of ["light", "dark"] as const) {
  test(`a moved project list says so, and Undo saves the old order (${scheme})`, async ({ page, context }, info) => {
    await loginViaCookie(context);
    await page.emulateMedia({ colorScheme: scheme });
    const saved = await openChat(page);
    const names = page.getByTestId("projects-section").getByRole("button", { name: /^Open project / });
    const notice = page.getByTestId("project-order-notice");
    await expect(notice).toBeVisible();
    await expect(names).toHaveText(["In use", "Renamed today"]);
    await page.screenshot({ path: info.outputPath("notice.png"), clip: { x: 0, y: 0, width: 420, height: 480 } });

    await notice.getByRole("button", { name: "Undo" }).click();
    await expect(names).toHaveText(["Renamed today", "In use"]);
    await expect(notice).toHaveCount(0);
    await expect.poll(() => saved.at(-1)?.projects_by_edit).toBe(true);
  });
}
