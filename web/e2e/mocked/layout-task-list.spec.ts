import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { mockChatBoot } from "./_mocks";
import { loginViaCookie } from "./_session";

// Background tasks' Recent Tasks list at every width it is shown, in English,
// Spanish and Portuguese, with the sidebar at its default width, collapsed
// and at its widest, filled with the rows that make it widest: a title with
// no spaces, a long prompt, many tags and a long one, every status (Spanish
// "apartado por fallos repetidos"), an SLA breach and a ratio, a schedule in
// a long zone, a cron with a long description and a stopped schedule, a long
// creator, and every row button a task can show. The table was up to 700px
// wider than its frame on a laptop, and in Spanish at 1280px the row's
// buttons sat partly past the frame's edge (#2102 QA, follow-up FU-21): a
// title, a creator, a status and a schedule were each kept on one line, so
// the browser could not narrow their columns. Now every column gives way
// down to our own words and the row's buttons, and where the list is
// narrower than that it shows cards.
//
// At each width:
// - the page never scrolls sideways, and the list shows either the table or
//   the cards, never both;
// - the table, where it shows, fits its frame: it does not scroll sideways;
// - every button of every row or card (the task's name, its tag chips, run,
//   edit, stop and delete) and its logs badge sits wholly inside the frame
//   or the card and the window, and a click at its centre reaches it;
// - a row's or a card's run, edit, stop and delete buttons sit on one line
//   (on a card they had split, Delete alone on the next line);
// - no status, SLA or logs pill and no task name is cut short, a creator or a
//   tag that is cut short has a tooltip holding all of it, and an everyday
//   creator's address is not cut short;
// - the table shows where the list is wider than 55rem and the cards where
//   it is not (the list's own width, which the sidebar narrows as much as
//   the window does); 1280px with the sidebar at its default width shows the
//   table; and with the most room (1920px) every status is on one line.
// Then, at windows a few pixels apart around the width where the list turns
// from table to cards, and around the width where a status pill may wrap,
// the same holds at each step. Last, a status or a zone that may wrap after
// an underscore or a slash is read aloud and copied as one word.

test.use({ timezoneId: "America/New_York" });

const NOW = Date.now();
const iso = (hours: number) => new Date(NOW + hours * 3_600_000).toISOString();
const taskId = (n: number) => `${n.toString(16).padStart(8, "0")}-1111-4111-8111-111111111111`;

const TASKS = [
  {
    id: taskId(1),
    title: "Margin sweep for every Southern Cone advertiser and their agencies",
    prompt: "Sweep margins across the Southern Cone book and flag every advertiser below target for the weekly review",
    status: "scheduled",
    recurrence: "30 7 * * 1-5",
    timezone: "America/Argentina/Buenos_Aires",
    scheduled_for: iso(20),
    created_at: iso(-30),
    created_by_username: "someone.with.a.long.address@subsidiary.example-corporation.com",
    tags: ["finance", "southern-cone", "weekly-review", "margins", "agencies"],
    expected_duration_minutes: 30,
  },
  {
    id: taskId(2),
    title: "Ask the account owner which budget to cap",
    prompt: "Pause and ask before capping",
    status: "paused_awaiting_input",
    created_at: iso(-40),
    created_by_username: "olga@example.com",
    agent_session_id: "s2",
    tags: ["budgets"],
  },
  {
    id: taskId(3),
    title: "Wait for the warehouse export, then reconcile",
    prompt: "Wait for the export",
    status: "paused_awaiting_wake",
    created_at: iso(-45),
    agent_session_id: "s3",
  },
  {
    id: taskId(4),
    title: "Nightly reconciliation",
    prompt: "Reconcile yesterday's invoices against the ledger",
    status: "running",
    created_at: iso(-1),
    created_by_username: "e2e",
    agent_session_id: "s4",
    expected_duration_minutes: 10,
    actual_duration_seconds: 180,
  },
  { id: taskId(5), title: "Leased run", prompt: "Something leased", status: "leased", created_at: iso(-2), agent_session_id: "s5" },
  {
    id: taskId(6),
    title: "Pacing summary",
    prompt: "Pull yesterday's numbers and email the pacing summary",
    status: "success",
    created_at: iso(-3),
    agent_session_id: "s6",
    expected_duration_minutes: 120,
    actual_duration_seconds: 7_500,
    tags: ["ops", "billing"],
  },
  {
    id: taskId(7),
    title: "Invoice export",
    prompt: "Export invoices",
    status: "error",
    sla_breached: true,
    expected_duration_minutes: 5,
    created_at: iso(-4),
    agent_session_id: "s7",
  },
  {
    id: taskId(8),
    prompt: "Cancelled one-off with no title but a long prompt that goes on for a while to fill the cell",
    status: "cancelled",
    created_at: iso(-5),
  },
  {
    id: taskId(9),
    title: "One-off report",
    prompt: "Send the report",
    status: "pending",
    scheduled_for: iso(30),
    created_at: iso(-6),
    created_by_username: "maria.fernanda@example.com",
  },
  { id: taskId(10), title: "Dead-lettered run", prompt: "This died", status: "dead_lettered", created_at: iso(-7) },
  {
    id: taskId(11),
    title: "Dashboard refresh",
    prompt: "Refresh",
    status: "success",
    run_outcome: "blocked",
    created_at: iso(-8),
    agent_session_id: "s11",
  },
  {
    id: taskId(12),
    title: "Parked schedule",
    prompt: "Parked",
    status: "dead_lettered",
    recurrence: "0 9 * * *",
    timezone: "Europe/Prague",
    recurrence_parked_at: iso(-9),
    created_at: iso(-9),
  },
  {
    id: taskId(13),
    title: "nightly_export_of_every_connector_for_the_reporting_warehouse.csv",
    prompt: "Export",
    status: "scheduled",
    recurrence: "CRON_TZ=Asia/Tokyo 0 9 * * 1,2,3,4,5",
    timezone: "UTC",
    scheduled_for: iso(10),
    created_at: iso(-10),
    tags: ["a-very-long-tag-name-for-the-reporting-warehouse", "exports"],
  },
  {
    id: taskId(14),
    title: "Monthly close",
    prompt: "Close the month",
    status: "scheduled",
    recurrence: "0 9 1 * *",
    timezone: "America/Indiana/Indianapolis",
    scheduled_for: iso(100),
    created_at: iso(-12),
    created_by: "7f3c9e2a-1b2c-4d5e-8f90-123456789abc",
  },
  {
    id: taskId(15),
    title: "Queue watch",
    prompt: "Watch the queue",
    status: "scheduled",
    recurrence: "*/15 * * * *",
    timezone: "Europe/Prague",
    scheduled_for: iso(0.2),
    created_at: iso(-11),
  },
];

async function mockTasks(page: Page) {
  await mockChatBoot(page);
  await page.route("**/api/orchestrator/**", (r: Route) => {
    const path = new URL(r.request().url()).pathname.replace("/api/orchestrator", "");
    if (path === "/me") return r.fulfill({ json: { authenticated: true, username: "e2e" } });
    if (path === "/stats")
      return r.fulfill({ json: { pending_tasks: 3, running_tasks: 1, completed_tasks_today: 4, failed_tasks_today: 1 } });
    if (path === "/config") return r.fulfill({ json: { timezone: "America/New_York", default_task_timezone: "UTC" } });
    if (path === "/tasks") return r.fulfill({ json: { data: TASKS, total: 45, limit: 20, offset: 0 } });
    if (path === "/tasks/tags") return r.fulfill({ json: { tags: ["finance", "ops", "billing"] } });
    return r.fulfill({ json: {} });
  });
}

type Report = {
  view: "table" | "cards" | "none";
  // Which view the list's own width calls for (.recent-tasks: cards at 55rem
  // and narrower); "either" within half a pixel of it.
  want: "table" | "cards" | "either";
  problems: string[];
  wrappedStatuses: number;
};

// Everything wrong with the task list on screen, each said once.
async function taskListProblems(page: Page): Promise<Report> {
  return page.evaluate(() => {
    const out: string[] = [];
    const doc = document.documentElement;
    const vw = doc.clientWidth;
    if (doc.scrollWidth > vw + 1) out.push(`the page scrolls sideways (${doc.scrollWidth}px in a ${vw}px window)`);
    const list = document.querySelector<HTMLElement>('[aria-labelledby="tasksHeading"]');
    const table = document.querySelector<HTMLElement>("#tasksTable");
    const cards = document.querySelector<HTMLElement>('[data-testid="task-cards"]');
    if (!list || !table || !cards) {
      return { view: "none" as const, want: "either" as const, problems: ["the task list is not on the page"], wrappedStatuses: 0 };
    }
    // The width the list's container query reads: its content box.
    const ls = getComputedStyle(list);
    const listWidth =
      list.getBoundingClientRect().width -
      ["paddingLeft", "paddingRight", "borderLeftWidth", "borderRightWidth"].reduce((sum, k) => sum + parseFloat(ls[k as "paddingLeft"]), 0);
    const cardsUpTo = 55 * parseFloat(getComputedStyle(document.documentElement).fontSize);
    const want = Math.abs(listWidth - cardsUpTo) < 0.5 ? ("either" as const) : listWidth <= cardsUpTo ? ("cards" as const) : ("table" as const);
    const tableShown = table.checkVisibility();
    const cardsShown = cards.checkVisibility();
    if (tableShown === cardsShown) {
      return { view: "none" as const, want, problems: [`table shown: ${tableShown}, cards shown: ${cardsShown}`], wrappedStatuses: 0 };
    }
    const shown = (el: Element) => el.checkVisibility() && el.getBoundingClientRect().width > 0;
    const describe = (el: Element) => {
      const label = el.getAttribute("aria-label") ?? (el.textContent ?? "").trim();
      return `${el.tagName.toLowerCase()} "${label.replace(/\s+/g, " ").slice(0, 60)}"`;
    };
    const px = (n: number) => Math.round(n);
    const controls: HTMLElement[] = [];

    // Every control and logs badge of each row or card, inside its frame.
    const check = (holder: HTMLElement, frame: { left: number; right: number }, where: string) => {
      for (const el of Array.from(holder.querySelectorAll<HTMLElement>("button, .logs-badge")).filter(shown)) {
        const r = el.getBoundingClientRect();
        if (r.left < frame.left - 0.5 || r.right > frame.right + 0.5) {
          out.push(`${where}: ${describe(el)} spans ${px(r.left)}–${px(r.right)}, past the ${px(frame.left)}–${px(frame.right)} frame`);
        } else if (r.left < 0 || r.right > vw + 0.5) {
          out.push(`${where}: ${describe(el)} spans ${px(r.left)}–${px(r.right)}, past the ${vw}px window`);
        } else if (el.tagName === "BUTTON") {
          controls.push(el);
        }
      }
      // The run, edit, stop and delete buttons keep together on one line.
      const buttons = Array.from(holder.querySelectorAll<HTMLElement>(".task-run-now-btn, .task-edit-btn, .task-stop-btn, .task-delete-btn")).filter(shown);
      const lines = new Set(buttons.map((el) => Math.round(el.getBoundingClientRect().top)));
      if (lines.size > 1) out.push(`${where}: its ${buttons.length} buttons are on ${lines.size} lines`);
    };

    if (tableShown) {
      const box = table.parentElement as HTMLElement;
      if (box.scrollWidth > box.clientWidth + 1) {
        out.push(`the table is ${box.scrollWidth - box.clientWidth}px wider than its ${box.clientWidth}px frame`);
      }
      const b = box.getBoundingClientRect();
      const frame = { left: b.left + box.clientLeft, right: b.left + box.clientLeft + box.clientWidth };
      for (const row of Array.from(table.querySelectorAll<HTMLElement>("tbody tr[data-task-id]"))) {
        check(row, frame, `row ${row.dataset.taskId?.slice(0, 8)}`);
      }
    } else {
      for (const card of Array.from(cards.querySelectorAll<HTMLElement>(":scope > li[data-task-id]"))) {
        const where = `card ${card.dataset.taskId?.slice(0, 8)}`;
        if (card.scrollWidth > card.clientWidth + 1) out.push(`${where} is ${card.scrollWidth - card.clientWidth}px wider than its box`);
        const c = card.getBoundingClientRect();
        check(card, { left: c.left + card.clientLeft, right: c.left + card.clientLeft + card.clientWidth }, where);
      }
    }

    // Our words whole: every pill and every task's name.
    let wrappedStatuses = 0;
    for (const el of Array.from(list.querySelectorAll<HTMLElement>(".status-badge, .sla-badge, .logs-badge, .task-open, .task-card-open")).filter(shown)) {
      if (el.scrollWidth > el.clientWidth + 1 || el.scrollHeight > el.clientHeight + 1) out.push(`${describe(el)} is cut short`);
      if (el.matches(".status-badge")) {
        const range = document.createRange();
        range.selectNodeContents(el);
        const lines = new Set(Array.from(range.getClientRects()).filter((r) => r.width > 0).map((r) => Math.round(r.top)));
        if (lines.size > 1) wrappedStatuses += 1;
      }
    }
    // A value cut short says all of itself in its tooltip, and an everyday
    // address is not cut short: a creator has two lines (one cut
    // "olga@example.com" short up to 1366px).
    for (const el of Array.from(list.querySelectorAll<HTMLElement>(".task-owner-inline, .task-tag-chip")).filter(shown)) {
      const text = el.querySelector<HTMLElement>(".truncate") ?? el;
      const cut = text.scrollWidth > text.clientWidth + 1 || text.scrollHeight > text.clientHeight + 1;
      if (cut && el.title.trim() !== (el.textContent ?? "").trim()) out.push(`${describe(el)} is cut short with no tooltip holding all of it`);
      if (cut && el.textContent === "olga@example.com") out.push(`${describe(el)}, an everyday address, is cut short`);
    }

    // A click at each control's centre reaches it. Scrolled into view one at
    // a time, after every position above was read.
    for (const el of controls) {
      el.scrollIntoView({ block: "center", inline: "nearest" });
      const r = el.getBoundingClientRect();
      const top = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
      if (!top || !(top === el || el.contains(top))) {
        out.push(`${describe(el)} is covered by ${top ? describe(top) : "nothing"} at its centre`);
      }
    }
    return { view: tableShown ? ("table" as const) : ("cards" as const), want, problems: out, wrappedStatuses };
  });
}

const LANGUAGES = ["en", "es", "pt"] as const;
const WIDTHS = [1920, 1440, 1280, 1024, 768, 390];
const SIDEBARS = [
  { name: "default", prefs: {} },
  { name: "collapsed", prefs: { "rail-collapsed": "1" } },
  { name: "widest", prefs: { "rail-width": "480" } },
] as const;

// The view on screen is the one the list's width calls for.
function rightView(report: Report): Report {
  return report.want === "either" || report.view === report.want ? report : { ...report, problems: [...report.problems, `${report.view} shown where the list's width calls for ${report.want}`] };
}

async function open(page: Page, lang: string, width: number) {
  await page.setViewportSize({ width, height: width < 640 ? 844 : 900 });
  await page.goto(`/orchestrator?lang=${lang}`);
  await expect(page.locator("[data-task-id]").filter({ visible: true })).toHaveCount(TASKS.length, { timeout: 15_000 });
  await page.evaluate(() => document.fonts.ready);
}

test.beforeEach(async ({ context, page }) => {
  await loginViaCookie(context);
  await mockTasks(page);
});

for (const lang of LANGUAGES) {
  for (const sidebar of SIDEBARS) {
    test(`${lang}, ${sidebar.name} sidebar: the task list fits its frame with every button in view`, async ({ page }) => {
      await page.addInitScript((prefs) => {
        for (const [key, value] of Object.entries(prefs)) window.localStorage.setItem(key, value);
      }, sidebar.prefs);
      for (const width of WIDTHS) {
        // A fresh load at each width: at 900px and narrower the sidebar
        // collapses, and stays so when the window grows again.
        await open(page, lang, width);
        await expect
          .poll(async () => rightView(await taskListProblems(page)).problems, { message: `${lang}, ${sidebar.name} sidebar, ${width}px`, timeout: 3_000 })
          .toEqual([]);
        const report = await taskListProblems(page);
        // A laptop with the sidebar open has room for the table.
        if (width === 1280 && sidebar.name === "default") expect(report.view, "the view at 1280px").toBe("table");
        if (width === 1920) expect(report.wrappedStatuses, "statuses wrapped at 1920px").toBe(0);
      }
    });
  }

  test(`${lang}: the task list fits at every step around where it turns into cards and its statuses wrap`, async ({ page }) => {
    await page.addInitScript(() => window.localStorage.setItem("rail-collapsed", "1"));
    await open(page, lang, 1232);
    const views = new Set<string>();
    // With the sidebar collapsed, the list is 134px narrower than the window:
    // it turns into cards at 55rem (1014px) and its statuses may wrap below
    // 68rem of table (1224px).
    for (const width of [1232, 1230, 1228, 1226, 1224, 1222, 1220, 1218, 1216, 1024, 1022, 1020, 1018, 1016, 1014, 1012, 1010, 1008]) {
      await page.setViewportSize({ width, height: 900 });
      await expect
        .poll(async () => rightView(await taskListProblems(page)).problems, { message: `${lang} at ${width}px`, timeout: 3_000 })
        .toEqual([]);
      views.add((await taskListProblems(page)).view);
    }
    expect([...views].sort()).toEqual(["cards", "table"]);
  });
}

// A status shown as its name may wrap after an underscore, and a zone after a
// slash (BreakAfter). In pieces of their own, Chromium read them with a space
// after each ("paused_ awaiting_ input", "America/ Argentina/ Buenos_Aires");
// read aloud and copied, each is one word.
test("en: a status or a zone that may wrap is read aloud and copied as one word", async ({ context, page }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await open(page, "en", 1280);
  const table = page.locator("#tasksTable");
  await expect(table).toBeVisible();
  const row = (n: number) => table.locator(`tr[data-task-id="${taskId(n)}"]`);
  // The cells' accessible names (Status, Schedule).
  await expect(row(2).getByRole("cell", { name: /^paused_awaiting_input$/i })).toHaveCount(1);
  await expect(row(3).getByRole("cell", { name: /^paused_awaiting_wake$/i })).toHaveCount(1);
  await expect(row(1).getByRole("cell", { name: /America\/Argentina\/Buenos_Aires$/ })).toHaveCount(1);
  // What a Ctrl+C of the status and schedule cells puts on the clipboard.
  for (const [n, want] of [
    [2, "paused_awaiting_input"],
    [1, "America/Argentina/Buenos_Aires"],
  ] as const) {
    await row(n).evaluate((tr) => {
      const range = document.createRange();
      range.setStartBefore(tr.children[1]);
      range.setEndAfter(tr.children[3]);
      getSelection()?.removeAllRanges();
      getSelection()?.addRange(range);
    });
    await page.keyboard.press("ControlOrMeta+C");
    const copied = await page.evaluate(() => navigator.clipboard.readText());
    expect(copied, `copied from row ${n}`).toContain(want);
    expect(copied, `copied from row ${n}`).not.toMatch(/[\u200b\u00ad]/);
  }
});
