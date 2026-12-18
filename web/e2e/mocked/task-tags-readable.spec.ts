import { test, expect } from "@playwright/test";
import type { Locator, Page, Route } from "@playwright/test";
import { mockChatBoot } from "./_mocks";
import { loginViaCookie } from "./_session";

// A task's values that its card cuts short are read whole on a phone, by
// tapping, with no hover (#2102 QA, follow-up FU-38). A tag chip cuts a long
// tag short with an ellipsis and held the rest in a tooltip, which a touch
// screen never shows: the task's summary did not list its tags, and the
// filter bar's chip, once the tag was the board's filter, cut it short too,
// so a 60-character tag could not be read on a phone at all.
//
// In a phone window (320 and 390px, touch, no hover), in English, Spanish
// and Portuguese:
// - the card's chip does cut the long tag short (so the case is real);
// - tapping the task's name opens its record, whose summary lists every tag
//   under its label, the long one whole: all of its text in the chip's box,
//   the strip and the window, nothing scrolling sideways; and shows the
//   whole creator and the whole ID the card leaves out or cuts short;
// - the record's title shows the task's whole 120-character title, and the
//   record of a task that has not run shows its prompt;
// - tapping the long tag's chip on the card filters the board by it, and the
//   filter bar's chip shows the tag whole, in the window.

test.use({ timezoneId: "America/New_York", hasTouch: true, isMobile: true });

const LONG_TAG = "weekly-pacing-summary-for-every-emea-and-apac-client-account";
const TITLE =
  "Quarterly margin review for every Southern Cone advertiser, their agencies and the regional finance team in Buenos Aires";
const CREATOR = "someone.with.a.long.address@subsidiary.example-corporation.com";
const PROMPT = "Pull the quarter's margins for every advertiser in the Southern Cone book and email the review.";
const TASK_ID = "0000000a-1111-4111-8111-111111111111";

const TASKS = [
  {
    id: TASK_ID,
    title: TITLE,
    prompt: PROMPT,
    status: "success",
    created_at: new Date(Date.now() - 3_600_000).toISOString(),
    created_by_username: CREATOR,
    tags: ["finance", LONG_TAG, "q4"],
  },
];

async function mockBoard(page: Page) {
  await mockChatBoot(page);
  await page.route("**/api/orchestrator/**", (r: Route) => {
    const path = new URL(r.request().url()).pathname.replace("/api/orchestrator", "");
    if (path === "/me") return r.fulfill({ json: { authenticated: true, username: "e2e" } });
    if (path === "/stats")
      return r.fulfill({ json: { pending_tasks: 0, running_tasks: 0, completed_tasks_today: 1, failed_tasks_today: 0 } });
    if (path === "/config") return r.fulfill({ json: { timezone: "America/New_York", default_task_timezone: "UTC" } });
    if (path === "/tasks") return r.fulfill({ json: { data: TASKS, total: TASKS.length, limit: 20, offset: 0 } });
    if (path === "/tasks/tags") return r.fulfill({ json: { tags: ["finance", "q4", LONG_TAG] } });
    // A task that has not run: no transcript, no history.
    if (path.startsWith("/logs/")) return r.fulfill({ status: 404, json: { error: "not found" } });
    return r.fulfill({ json: {} });
  });
}

// What keeps the element's text from being read whole where it is: cut
// short or clipped by itself, by a box around it that clips, or by the
// window, or the page scrolling sideways.
async function hidden(el: Locator): Promise<string[]> {
  return el.evaluate((node) => {
    const out: string[] = [];
    const vw = document.documentElement.clientWidth;
    if (document.documentElement.scrollWidth > vw + 1) out.push(`the page scrolls sideways (${document.documentElement.scrollWidth}px in ${vw}px)`);
    const own = node as HTMLElement;
    for (const box of [own, ...Array.from(own.querySelectorAll<HTMLElement>("*"))]) {
      if (box.scrollWidth > box.clientWidth + 1 || box.scrollHeight > box.clientHeight + 1) {
        out.push(`<${box.tagName.toLowerCase()} class="${box.className}"> cuts its text short`);
      }
    }
    const range = document.createRange();
    range.selectNodeContents(own);
    const rects = Array.from(range.getClientRects()).filter((r) => r.width > 0);
    if (rects.length === 0) out.push("its text is not on screen");
    const clips: HTMLElement[] = [];
    for (let p = own.parentElement; p; p = p.parentElement) {
      const s = getComputedStyle(p);
      if (/hidden|clip|auto|scroll/.test(s.overflowX + s.overflowY)) clips.push(p);
    }
    for (const r of rects) {
      if (r.left < -0.5 || r.right > vw + 0.5) out.push(`its text spans ${Math.round(r.left)}–${Math.round(r.right)}, past the ${vw}px window`);
      for (const c of clips) {
        const b = c.getBoundingClientRect();
        if (r.left < b.left - 0.5 || r.right > b.right + 0.5) {
          out.push(`its text spans ${Math.round(r.left)}–${Math.round(r.right)}, past <${c.tagName.toLowerCase()} class="${c.className}"> (${Math.round(b.left)}–${Math.round(b.right)})`);
        }
      }
    }
    return [...new Set(out)];
  });
}

const LANGS = [
  { code: "en", recent: "Recent Tasks", tags: "Tags", createdBy: "Created by", prompt: "Task prompt", close: "Close modal" },
  { code: "es", recent: "Tareas recientes", tags: "Etiquetas", createdBy: "Creado por", prompt: "Prompt de la tarea", close: "Cerrar ventana" },
  { code: "pt", recent: "Tarefas recentes", tags: "Etiquetas", createdBy: "Criado por", prompt: "Prompt da tarefa", close: "Fechar janela" },
] as const;

test.beforeEach(async ({ context, page }) => {
  await loginViaCookie(context);
  await mockBoard(page);
});

for (const lang of LANGS) {
  for (const width of [320, 390]) {
    test(`${lang.code}, ${width}px: a long tag, the creator and the title are read whole by tapping`, async ({ page }) => {
      await page.setViewportSize({ width, height: 844 });
      await page.goto(`/orchestrator?lang=${lang.code}`);
      await page.getByRole("tab", { name: lang.recent }).tap();
      const card = page.getByTestId("task-cards").locator(`li[data-task-id="${TASK_ID}"]`);
      await expect(card).toBeVisible({ timeout: 15_000 });
      await page.evaluate(() => document.fonts.ready);

      // The card's chip cuts the long tag short: the case this is about.
      const chip = card.locator(".task-tag-chip", { hasText: LONG_TAG.slice(0, 12) });
      expect(await hidden(chip), "the card's chip").not.toEqual([]);

      // The record, by a tap on the task's name.
      await card.locator(".task-card-open").tap();
      const summary = page.getByTestId("task-summary");
      await expect(summary).toBeVisible({ timeout: 15_000 });
      const tagsItem = summary.locator(".task-summary-item", { has: page.locator(".task-summary-label", { hasText: lang.tags }) });
      await expect(tagsItem.locator("li")).toHaveText(["finance", LONG_TAG, "q4"]);
      expect(await hidden(tagsItem.locator("li", { hasText: LONG_TAG })), "the summary's tag").toEqual([]);
      expect(await summary.evaluate((s) => s.scrollWidth - s.clientWidth), "the summary scrolls sideways by").toBeLessThanOrEqual(1);

      const creator = summary.locator(".task-summary-item", { has: page.locator(".task-summary-label", { hasText: lang.createdBy }) }).locator(".task-summary-value");
      await expect(creator).toHaveText(CREATOR);
      expect(await hidden(creator), "the summary's creator").toEqual([]);
      const id = summary.getByTestId("summary-task-id");
      await expect(id).toHaveText(TASK_ID);
      expect(await hidden(id), "the summary's ID").toEqual([]);

      const title = page.locator(".modal-log-title");
      await expect(title).toContainText(TITLE);
      expect(await hidden(title), "the record's title").toEqual([]);

      // A task that has not run shows what it will do.
      const prompt = page.getByTestId("log-task-prompt");
      await expect(prompt).toContainText(lang.prompt);
      await expect(prompt).toContainText(PROMPT);

      // Filtered by the long tag from its chip, the filter bar shows it whole.
      await page.getByRole("dialog").getByRole("button", { name: lang.close, exact: true }).tap();
      await expect(summary).toHaveCount(0);
      await chip.tap();
      const filterChip = page.getByTestId("tag-filter-chips").locator("button");
      await expect(filterChip).toHaveText(LONG_TAG);
      expect(await hidden(filterChip), "the filter bar's chip").toEqual([]);
      await expect(card.locator(".task-tag-chip", { hasText: LONG_TAG.slice(0, 12) })).toHaveAttribute("aria-pressed", "true");
    });
  }
}

// The live view of a running task keeps its steps in view on a phone. Its
// summary (with every tag, the creator and the ID whole) and the prompt used
// to sit above the scrolling steps: with a long tag and creator they left
// one step in view at 320×568, and following the newest step scrolled the
// dialog itself, hiding its header. They scroll with the steps now, above
// them, and only the steps' box scrolls.
const LIVE_TAG = "weekly-pacing-summary-for-every-emea-and-apac-client-account-and-their-regional-finance-teams-q4";
const LIVE_PROMPT =
  "Pull the quarter's margins for every advertiser in the Southern Cone book, compare them with the previous quarter and the same quarter last year, flag every account whose margin moved by more than two points, and email the review to the regional finance team with a short summary at the top and one table per country.";

function liveFrames(): string {
  const frames: unknown[] = [{ type: "status", status: "running" }];
  for (let i = 0; i < 10; i++) {
    frames.push({ type: "tool_call", name: `mcp__finance__query_margins_${i}`, call_id: `c${i}`, input: JSON.stringify({ q: `select ${i}` }) });
    frames.push({ type: "tool_result", name: `mcp__finance__query_margins_${i}`, call_id: `c${i}`, output: `{"rows": ${i}}` });
  }
  return frames.map((f, i) => `id: ${i + 1}\ndata: ${JSON.stringify(f)}\n\n`).join("");
}

async function mockLiveTask(page: Page) {
  let streamed = false;
  await page.route("**/api/orchestrator/**", (r: Route) => {
    const path = new URL(r.request().url()).pathname.replace("/api/orchestrator", "");
    if (path === "/tasks") {
      const task = { ...TASKS[0], status: "running", prompt: LIVE_PROMPT, tags: ["finance", LIVE_TAG, "q4"] };
      return r.fulfill({ json: { data: [task], total: 1, limit: 20, offset: 0 } });
    }
    if (path.endsWith("/stream")) {
      // The run's steps so far, then a stream that stays open.
      if (streamed) return;
      streamed = true;
      return r.fulfill({ status: 200, headers: { "content-type": "text/event-stream" }, body: liveFrames() });
    }
    return r.fallback();
  });
}

for (const lang of LANGS) {
  for (const [width, height] of [[320, 568], [390, 844]] as const) {
    test(`${lang.code}, ${width}×${height}: the live view keeps its steps and its header in view`, async ({ page }) => {
      await mockLiveTask(page);
      await page.setViewportSize({ width, height });
      await page.goto(`/orchestrator?lang=${lang.code}`);
      await page.getByRole("tab", { name: lang.recent }).tap();
      const card = page.getByTestId("task-cards").locator(`li[data-task-id="${TASK_ID}"]`);
      await expect(card).toBeVisible({ timeout: 15_000 });
      await card.locator(".task-card-open").tap();
      const body = page.getByTestId("live-activity-body");
      await expect(page.getByTestId("live-tool-entry")).toHaveCount(10, { timeout: 15_000 });
      await page.evaluate(() => document.fonts.ready);

      // The steps' box has most of the window, and the newest step is in it.
      await expect
        .poll(async () => body.evaluate((b) => b.clientHeight), { message: "the steps' box height" })
        .toBeGreaterThanOrEqual(Math.max(300, height / 2));
      await expect
        .poll(async () =>
          body.evaluate((b) => {
            const last = Array.from(b.querySelectorAll('[data-testid="live-tool-entry"]')).pop()!.getBoundingClientRect();
            const box = b.getBoundingClientRect();
            return last.top >= box.top - 1 && last.bottom <= box.bottom + 1;
          }),
          { message: "the newest step is in view" },
        )
        .toBe(true);

      // The dialog did not scroll: its header is whole, in the window.
      const placed = await page.locator(".live-activity-modal").evaluate((modal) => {
        const header = modal.querySelector(":scope > .modal-header")!.getBoundingClientRect();
        const box = modal.getBoundingClientRect();
        return { scrollTop: modal.scrollTop, headerTop: header.top - box.top, headerBottom: header.bottom, vh: window.innerHeight };
      });
      expect(placed.scrollTop, "the dialog scrolled by").toBe(0);
      expect(placed.headerTop, "the header's top inside the dialog").toBeGreaterThanOrEqual(0);
      expect(placed.headerBottom, "the header's bottom").toBeLessThanOrEqual(placed.vh);
      await expect(page.getByRole("button", { name: lang.close, exact: true })).toBeInViewport();

      // Above the steps, the summary still shows the long tag whole.
      await body.evaluate((b) => {
        b.scrollTop = 0;
      });
      const tag = body.getByTestId("summary-tags").locator("li", { hasText: LIVE_TAG });
      await expect(tag).toHaveText(LIVE_TAG);
      expect(await hidden(tag), "the live summary's tag").toEqual([]);
    });
  }
}
