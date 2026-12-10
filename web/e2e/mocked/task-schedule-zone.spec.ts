import { test, expect } from "@playwright/test";
import type { Locator, Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";

// A background task's repeat fires at its times in its own zone, so the board
// names that zone beside a time of day, as every patrol surface does
// (shared/lib/cadenceZone.ts): "10:00 AM · Daily" saved in Europe/Prague is
// 4:00 AM for this New York viewer. An interval names none. Checked on the
// Schedule column (zone on its own line), the card (where the list is too
// narrow for its table), the task summary and the Upcoming tab's chip, in
// en/es/pt at phone to desktop widths: the zone is named and nothing it adds
// is cut off, past its cell or card, or pushes the page sideways.

test.use({ timezoneId: "America/New_York" });

const NOW = Date.now();
const iso = (hours: number) => new Date(NOW + hours * 3_600_000).toISOString();

const TASKS = [
  {
    id: "aaaaaaaa-1111-4111-8111-111111111111",
    title: "Prague pacing check",
    prompt: "Check yesterday's pacing for every Prague advertiser",
    status: "scheduled",
    recurrence: "0 10 * * *",
    timezone: "Europe/Prague",
    scheduled_for: iso(20),
    created_at: iso(-30),
    created_by_username: "olga@example.com",
  },
  {
    // The longest zone a row carries.
    id: "bbbbbbbb-2222-4222-8222-222222222222",
    title: "Margin Sweep for every Southern Cone advertiser",
    prompt: "Sweep margins across the Southern Cone book",
    status: "scheduled",
    recurrence: "30 7 * * 1-5",
    timezone: "America/Argentina/Buenos_Aires",
    scheduled_for: iso(22),
    created_at: iso(-50),
    created_by_username: "dave@example.com",
  },
  {
    // A cron that names its own zone, which wins over the task's.
    id: "cccccccc-3333-4333-8333-333333333333",
    title: "Tokyo morning digest",
    prompt: "Digest overnight alerts",
    status: "scheduled",
    recurrence: "CRON_TZ=Asia/Tokyo 0 9 * * *",
    timezone: "UTC",
    scheduled_for: iso(10),
    created_at: iso(-70),
  },
  {
    id: "dddddddd-4444-4444-8444-444444444444",
    title: "Queue watch",
    prompt: "Watch the queue",
    status: "scheduled",
    recurrence: "*/15 * * * *",
    timezone: "Europe/Prague",
    scheduled_for: iso(0.2),
    created_at: iso(-90),
  },
];

const UPCOMING = TASKS.map((t) => ({
  task_id: t.id,
  title: t.title,
  prompt: t.prompt,
  recurrence: t.recurrence,
  timezone: t.timezone,
  next_run: t.scheduled_for,
  recurring: true,
}));

async function mockBoard(page: Page) {
  await page.route("**/api/orchestrator/**", async (route: Route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/orchestrator", "");
    if (path === "/me") return route.fulfill({ json: { authenticated: true, username: "e2e" } });
    if (path === "/stats")
      return route.fulfill({ json: { pending_tasks: 4, running_tasks: 0, completed_tasks_today: 0, failed_tasks_today: 0 } });
    if (path === "/config")
      return route.fulfill({ json: { timezone: "America/New_York", default_task_timezone: "UTC" } });
    if (path === "/tasks") return route.fulfill({ json: { data: TASKS, total: TASKS.length, limit: 20, offset: 0 } });
    if (path.startsWith("/tasks/upcoming")) return route.fulfill({ json: { upcoming: UPCOMING } });
    if (path.startsWith("/logs/")) return route.fulfill({ json: { id: "s", messages: [] } });
    return route.fulfill({ json: { data: [] } });
  });
}

// What is wrong with the elements matching `sel` at this width: cut off, past
// the box of their `inside` ancestor, or past the window; and whether the page
// scrolls sideways.
async function problems(page: Page, sel: string, inside: string): Promise<string[]> {
  return page.evaluate(
    ({ sel, inside }) => {
      const out: string[] = [];
      const vw = document.documentElement.clientWidth;
      if (document.documentElement.scrollWidth > vw + 1) out.push("the page scrolls sideways");
      for (const el of Array.from(document.querySelectorAll<HTMLElement>(sel))) {
        if (!el.checkVisibility()) continue;
        const text = el.textContent ?? "";
        if (el.scrollWidth > el.clientWidth + 1) out.push(`"${text}" is cut off`);
        const box = el.getBoundingClientRect();
        const outer = el.closest<HTMLElement>(inside)?.getBoundingClientRect();
        if (outer && (box.right > outer.right + 1 || box.left < outer.left - 1)) out.push(`"${text}" is past its ${inside}`);
        if (box.right > vw + 1 || box.left < 0) out.push(`"${text}" is past the window`);
      }
      return out;
    },
    { sel, inside },
  );
}

// copied is the text a person gets on selecting the element and copying it.
// A zone they copy must paste as the zone (into TZ=, the API or the CLI):
// whatever lets it break after a slash must not add a character.
async function copied(el: Locator): Promise<string> {
  return el.evaluate((node) => {
    const range = document.createRange();
    range.selectNodeContents(node);
    const sel = window.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);
    const text = sel.toString();
    sel.removeAllRanges();
    return text;
  });
}

const WIDTHS = [320, 390, 768, 1024, 1280, 1440];
const LANGS = [
  { code: "en", recent: "Recent Tasks", upcoming: "Upcoming", every: "Every 15 minutes" },
  { code: "es", recent: "Tareas recientes", upcoming: "Próximas", every: "Cada 15 minutos" },
  { code: "pt", recent: "Tarefas recentes", upcoming: "Próximas", every: "A cada 15 minutos" },
];

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

for (const lang of LANGS) {
  test(`${lang.code}: the board, the task summary and Upcoming name a repeat's zone and fit at every width`, async ({ page }) => {
    await mockBoard(page);
    const found: string[] = [];
    for (const width of WIDTHS) {
      await page.setViewportSize({ width, height: 900 });
      await page.goto(`/orchestrator?lang=${lang.code}`);
      await page.getByRole("tab", { name: lang.recent }).click();
      // Cards where the list is too narrow for its table (55rem: with the
      // sidebar open the list is 374px narrower than the window, so up to a
      // 1254px window), the table elsewhere.
      await expect(page.locator("[data-task-id]").filter({ visible: true })).toHaveCount(4, { timeout: 15_000 });
      const asCards = await page.getByTestId("task-cards").isVisible();
      expect(asCards, `cards at ${width}px`).toBe(width <= 1024);
      if (asCards) {
        const cards = page.getByTestId("task-card-schedule");
        await expect(cards).toHaveCount(4, { timeout: 15_000 });
        const texts = await cards.allTextContents();
        expect(texts[0]).toMatch(/ · Europe\/Prague$/);
        expect(texts[1]).toMatch(/ · America\/Argentina\/Buenos_Aires$/);
        expect(texts[2]).toMatch(/ · Asia\/Tokyo$/);
        expect(texts[3]).toBe(`🔄 ${lang.every}`);
        expect(await copied(cards.nth(1))).toMatch(/ · America\/Argentina\/Buenos_Aires$/);
        for (const p of await problems(page, '[data-testid="task-card-schedule"]', "li")) found.push(`card ${width}px: ${p}`);
      } else {
        const zones = page.locator("#tasksTable").getByTestId("task-schedule-zone");
        await expect(zones).toHaveCount(3, { timeout: 15_000 });
        expect(await zones.allTextContents()).toEqual([
          " · Europe/Prague",
          " · America/Argentina/Buenos_Aires",
          " · Asia/Tokyo",
        ]);
        expect(await copied(zones.nth(1))).toBe("America/Argentina/Buenos_Aires");
        for (const p of await problems(page, '#tasksTable [data-testid="task-schedule-zone"]', "td")) found.push(`table ${width}px: ${p}`);
      }

      // The task summary in the log viewer: the schedule on one line.
      if (asCards) await page.getByTestId("task-card-schedule").nth(1).click();
      else await page.locator("#tasksTable").getByText("Margin Sweep for every Southern Cone advertiser").click();
      const summary = page.getByTestId("task-summary");
      await expect(summary).toContainText("· America/Argentina/Buenos_Aires", { timeout: 15_000 });
      for (const p of await problems(page, '[data-testid="task-summary"] .task-summary-value', '[data-testid="task-summary"]'))
        found.push(`summary ${width}px: ${p}`);
      await page.keyboard.press("Escape");
      await expect(summary).toHaveCount(0);

      // Upcoming: the run's time is the viewer's, the chip's cadence the task's.
      await page.getByRole("tab", { name: lang.upcoming }).click();
      const chips = page.locator(".upcoming-run-kind-recurring");
      await expect(chips).toHaveCount(4, { timeout: 15_000 });
      const chipTexts = await chips.allTextContents();
      expect(chipTexts.filter((c) => c.endsWith(" · Europe/Prague"))).toHaveLength(1);
      expect(chipTexts.filter((c) => c.endsWith(" · America/Argentina/Buenos_Aires"))).toHaveLength(1);
      expect(chipTexts.filter((c) => c.endsWith(" · Asia/Tokyo"))).toHaveLength(1);
      expect(chipTexts).toContain(lang.every);
      expect(await copied(chips.filter({ hasText: "Buenos_Aires" }))).toMatch(/ · America\/Argentina\/Buenos_Aires$/);
      for (const p of await problems(page, ".upcoming-run-kind-recurring", ".upcoming-run-row")) found.push(`upcoming ${width}px: ${p}`);
      // The chip leaves the task's name room to be read.
      const starved = await page.evaluate(() =>
        Array.from(document.querySelectorAll<HTMLElement>(".upcoming-run-name"))
          .filter((n) => n.getBoundingClientRect().width < 64)
          .map((n) => n.textContent),
      );
      for (const n of starved) found.push(`upcoming ${width}px: the name "${n}" has no room`);
    }
    expect(found).toEqual([]);
  });
}
