import { test, expect } from "@playwright/test";
import type { Locator, Page, Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { loginViaCookie } from "./_session";

// Mocked e2e for the pinned first column of wide tables (#2105 QA). On
// Analytics → Spend & Budgets grouped by API key, the usage table was wider
// than its box and scrolled sideways, and the column naming each row scrolled
// away with it, so a scrolled row could not be told from the next. Every wide
// table on /analytics (and the other tables built on the same Table
// component: the admin prompt-cache tables and the SLA report) now keeps the
// column that names its rows at the start edge of its box.
//
// For each table, at 390, 768, 1280 and 1920px as a window is resized, and in
// a desktop window opened at 1280px (where the navigation rail starts open),
// in English, Spanish and Portuguese, with short and with long names: after
// the box is scrolled all the way to the end, that column's header and every
// cell sit at the box's start edge, wholly inside it, painted over by no
// other cell, on an opaque background, no wider than half the box; no value
// in it is cut short (a long one wraps, so all of it can be read on a touch
// screen, where a title never shows, and a badge after it stays in view);
// nothing in it clips a link's focus ring; the page itself never scrolls
// sideways; a day key in the first column stays on one line; and a table
// that fits its box without the pinned column's width rules still fits with
// them. jsdom cannot lay out a table, so this is measured in a real browser.

const WIDTHS = [390, 768, 1280, 1920];
const LANGS = ["en", "es", "pt"] as const;

type Names = {
  keyLabel: string;
  email: string;
  model: string;
  conversation: string;
  task: string;
};

const SHORT: Names = {
  keyLabel: "qa-live",
  email: "alice@example.com",
  model: "openai/gpt-5-mini",
  conversation: "Weekly report",
  task: "Nightly sync",
};

// An unbroken key name, a long address, a long model slug and titles with
// and without spaces: the values that made the first column widest.
const LONG: Names = {
  keyLabel: "nightly-reporting-pipeline-production-eu-west-1-with-a-name-nobody-will-ever-type",
  email: "someone.with.a.really.long.address.for.layout.tests@subsidiary.example-corporation.com",
  model: "provider-with-a-long-name/a-model-identifier-that-goes-on-and-on-v20261201-preview",
  conversation:
    "Quarterly spend reconciliation for every API key in the production workspace, with the follow-up questions",
  task: "Nightly_sync_of_every_connector_for_the_production_workspace_and_the_reporting_warehouse",
};

function bucket(key: string, extra: Record<string, unknown> = {}) {
  return {
    key,
    cost_usd: 1234.5,
    prompt_tokens: 123_456_789,
    completion_tokens: 9_876_543,
    cached_tokens: 45_678_901,
    uncached_tokens: 77_777_888,
    cache_hit_rate_pct: 37,
    task_cost_usd: 1000.25,
    chat_cost_usd: 234.25,
    task_iterations: 12_345,
    chat_turns: 6_789,
    ...extra,
  };
}

function usageReport(groupBy: string, names: Names) {
  const buckets =
    groupBy === "day" || groupBy === "week"
      ? ["2026-11-30", "2026-12-01", "2026-12-02"].map((d) => bucket(d))
      : groupBy === "model"
        ? [bucket(names.model), bucket("anthropic/claude-sonnet-4.5"), bucket("")]
        : [
            bucket("key_9b09f8a6efef43ee", { label: names.keyLabel }),
            bucket("key_29d9802276309c02", { label: "(deleted key)", principal_deleted: true }),
            bucket(""),
          ];
  return {
    group_by: groupBy,
    from: "2026-11-09T00:00:00Z",
    to: "2026-12-09T00:00:00Z",
    buckets,
    totals: bucket(""),
    sources: ["tasks", "chat"],
    note: "Cost figures cover only runs with model pricing available.",
  };
}

function budgets(names: Names) {
  const base = {
    window: "month",
    created_at: "2026-11-01T00:00:00Z",
    updated_at: "2026-11-01T00:00:00Z",
    window_start: "2026-12-01T00:00:00Z",
    window_end: "2027-01-01T00:00:00Z",
    spend_usd: 123.45,
    spend_tokens: 12_345_678,
    soft_usd: 500,
    hard_usd: 1000,
    soft_tokens: 50_000_000,
    hard_tokens: 100_000_000,
    soft_alerted: false,
    stops: "new_tasks",
    exhausted: false,
  };
  return {
    budgets: [
      {
        ...base,
        id: "00000000-0000-4000-8000-000000000001",
        scope: "key",
        principal_id: "key_9b09f8a6efef43ee",
        principal_label: names.keyLabel,
      },
      { ...base, id: "00000000-0000-4000-8000-000000000002", scope: "user", principal_id: names.email },
    ],
  };
}

const DAYS = Array.from({ length: 14 }, (_, i) => `2026-11-${String(i + 17).padStart(2, "0")}`);

function adoptionUser(user: string) {
  return {
    user,
    cost_usd: 1234.5,
    task_cost_usd: 1000,
    chat_cost_usd: 234.5,
    prompt_tokens: 123_456_789,
    completion_tokens: 9_876_543,
    cached_tokens: 0,
    task_iterations: 12_345,
    chat_turns: 6_789,
    active_days: 9,
    last_active: "2026-11-30",
    prev_cost_usd: 1000,
    prev_tokens: 100_000_000,
    daily_tokens: DAYS.map((_, i) => 1_000_000 + i),
  };
}

function adoptionReport(names: Names) {
  return {
    from: "2026-11-17T00:00:00Z",
    to: "2026-12-01T00:00:00Z",
    prev_from: "2026-11-03T00:00:00Z",
    days: DAYS,
    users: [adoptionUser(names.email), adoptionUser("bob@example.com"), adoptionUser("")],
    inactive_users: [],
    daily: DAYS.map((day) => ({ day, cost_usd: 1, tokens: 1_000_000, actions: 3, active_users: 2 })),
    totals: {
      active_users: 2,
      prev_active_users: 2,
      new_active_users: 0,
      registered_users: 3,
      cost_usd: 2469,
      prev_cost_usd: 2000,
      tokens: 266_666_664,
      prev_tokens: 200_000_000,
      cached_tokens: 0,
      chat_turns: 13_578,
      task_iterations: 24_690,
    },
    sources: ["tasks", "chat", "accounts"],
    note: "Token volume is an adoption signal.",
  };
}

function adminStats(names: Names) {
  const user = (email: string) => ({
    email,
    conversation_count: 1234,
    pinned_count: 0,
    last_activity: 1_764_547_200,
    total_cost_usd: 1234.5,
    total_turns: 6_789,
    total_prompt_tokens: 123_456_789,
    total_cached_tokens: 45_678_901,
    uncached_prompt_tokens: 77_777_888,
    cache_hit_rate_pct: 37,
    frustrated_messages: 12,
    struggle_signals: 34,
    advanced_switches: 5,
  });
  const conversation = (id: string, title: string) => ({
    conversation_id: id,
    title,
    user_email: names.email,
    model: names.model,
    turns: 6_789,
    prompt_tokens: 123_456_789,
    completion_tokens: 9_876_543,
    cached_tokens: 45_678_901,
    cost_usd: 1234.5,
    frustrated_messages: 12,
    struggle_signals: 34,
    advanced_switches: 5,
    updated_at: 1_764_547_200,
  });
  const task = (id: string, title: string) => ({
    task_id: id,
    title,
    owner_email: names.email,
    status: "completed",
    model: names.model,
    // A repeat at a time of day names its zone in the badge; the longest one.
    recurrence: "30 7 * * 1-5",
    timezone: "America/Argentina/Buenos_Aires",
    iterations: 12_345,
    prompt_tokens: 123_456_789,
    completion_tokens: 9_876_543,
    cost_usd: 1234.5,
  });
  return {
    users: [user(names.email), user("bob@example.com")],
    top_conversations: [
      conversation("c0000000-0000-4000-8000-000000000001", names.conversation),
      conversation("c0000000-0000-4000-8000-000000000002", "Patrol: inbox"),
    ],
    top_tasks: [
      task("t0000000-0000-4000-8000-000000000001", names.task),
      task("t0000000-0000-4000-8000-000000000002", "Billing check"),
    ],
    daily_cache: ["2026-11-30", "2026-12-01"].map((day) => ({
      day,
      turns: 6_789,
      prompt_tokens: 123_456_789,
      cached_tokens: 45_678_901,
      uncached_prompt_tokens: 77_777_888,
      cache_hit_rate_pct: 37,
    })),
  };
}

function slaReport(names: Names) {
  const row = (task_name: string) => ({
    task_name,
    expected_minutes: 30,
    p50_actual_minutes: 41.5,
    p95_actual_minutes: 88.25,
    breach_rate_pct: 62.5,
    sample_count: 1_234,
  });
  return { period: "7d", window_days: 7, tasks: [row(names.task), row("Billing check")] };
}

async function mockBackends(page: Page, names: Names) {
  await page.route("**/api/orchestrator/**", (route: Route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/orchestrator", "");
    if (path === "/me") return route.fulfill({ json: { authenticated: true, username: "e2e", role: "admin" } });
    if (path === "/admin/usage")
      return route.fulfill({ json: usageReport(url.searchParams.get("group_by") ?? "user", names) });
    if (path === "/admin/usage/adoption") return route.fulfill({ json: adoptionReport(names) });
    if (path === "/admin/budgets") return route.fulfill({ json: budgets(names) });
    if (path === "/sla-report") return route.fulfill({ json: slaReport(names) });
    if (path === "/tasks") return route.fulfill({ json: { data: [], total: 0, limit: 20, offset: 0 } });
    if (path === "/config") return route.fulfill({ json: { timezone: "UTC" } });
    return route.fulfill({ json: {} });
  });
  await page.route("**/api/admin/stats", (r: Route) => r.fulfill({ json: adminStats(names) }));
  await page.route("**/api/admin/settings", (r: Route) => r.fulfill({ json: { settings: [] } }));
  await page.route("**/api/admin/health-summary", (r: Route) => r.fulfill({ status: 503, json: {} }));
  await page.route("**/api/session", (r: Route) => r.fulfill({ json: { email: "admin@example.com" } }));
  await page.route("**/api/client-config", (r: Route) => r.fulfill({ json: {} }));
}

type Measured = {
  overflows: boolean;
  // The table fits its box with the pinned cells' width rules undone (the
  // layout before the column was pinned), and the pinned column's width
  // with those rules and without them.
  fitsUnpinned: boolean;
  columnWidth: number;
  unpinnedWidth: number;
  underPinned: boolean;
  scrolledToEnd: boolean;
  boxWidth: number;
  cells: {
    text: string;
    // Distance of the cell's start side from the box's start edge (inside
    // its border), and of its end side from the box's end edge.
    fromStart: number;
    // Where its start side must be: at the box's start edge, unless the
    // columns before it (a rank, a scope) are wider than the whole scroll,
    // when it stands where it did unscrolled, less the scroll.
    expectedFromStart: number;
    beyondEnd: number;
    width: number;
    opaque: boolean;
    lines: number;
    // Its content is wider than the block that holds it (cut short or
    // hidden), and the block clips a link in it.
    cutShort: boolean;
    clipsLink: boolean;
  }[];
  // Boxes around the table that scroll sideways: the page itself.
  sidewaysAncestors: string[];
};

// measure scrolls the table's box all the way to its end and reads the
// pinned column (1-based `column`) where it stands then.
async function measure(table: Locator, column: number): Promise<Measured> {
  return table.evaluate((t: HTMLTableElement, col: number) => {
    const box = t.parentElement as HTMLElement;
    const rtl = getComputedStyle(box).direction === "rtl";
    const r = box.getBoundingClientRect();
    const innerLeft = r.left + box.clientLeft;
    const innerRight = innerLeft + box.clientWidth;
    const pinned = [...t.querySelectorAll<HTMLElement>(`:scope > * > tr > :nth-child(${col})`)];
    const blocks = [...t.querySelectorAll<HTMLElement>('[data-slot="table-cell-pin"]')];
    for (const b of blocks) {
      b.style.setProperty("width", "auto", "important");
      b.style.setProperty("max-width", "none", "important");
      b.style.setProperty("white-space", "inherit", "important");
    }
    const fitsUnpinned = box.scrollWidth - box.clientWidth <= 1;
    const unpinnedWidth = pinned[0].getBoundingClientRect().width;
    for (const b of blocks) b.style.cssText = "";
    const columnWidth = pinned[0].getBoundingClientRect().width;
    const fromStart = (c: DOMRect) => (rtl ? innerRight - c.right : c.left - innerLeft);
    box.scrollLeft = 0;
    const unscrolled = pinned.map((cell) => fromStart(cell.getBoundingClientRect()));
    box.scrollLeft = rtl ? -box.scrollWidth : box.scrollWidth;
    const max = box.scrollWidth - box.clientWidth;
    // A colour's opacity, whatever form the theme writes it in: paint it.
    const paint = document.createElement("canvas").getContext("2d", { willReadFrequently: true });
    const alpha = (colour: string) => {
      if (!paint) return 0;
      paint.clearRect(0, 0, 1, 1);
      // A colour the canvas cannot read leaves the last one set: transparent.
      paint.fillStyle = "transparent";
      paint.fillStyle = colour;
      paint.fillRect(0, 0, 1, 1);
      return paint.getImageData(0, 0, 1, 1).data[3];
    };
    const cells = pinned.map((cell, i) => {
      const c = cell.getBoundingClientRect();
      const block = cell.querySelector<HTMLElement>(':scope > [data-slot="table-cell-pin"]');
      // Lines of text: the distinct tops of the text's own boxes.
      const tops: number[] = [];
      const walker = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        const range = document.createRange();
        range.selectNodeContents(node);
        for (const q of range.getClientRects()) {
          if (q.width > 0 && !tops.some((top) => Math.abs(top - q.top) < 4)) tops.push(q.top);
        }
      }
      return {
        text: (cell.textContent ?? "").trim().slice(0, 40),
        fromStart: fromStart(c),
        expectedFromStart: Math.max(0, unscrolled[i] - max),
        beyondEnd: rtl ? innerLeft - c.left : c.right - innerRight,
        width: c.width,
        opaque: alpha(getComputedStyle(cell).backgroundColor) === 255,
        lines: tops.length,
        cutShort: block !== null && block.scrollWidth > block.clientWidth + 1,
        clipsLink:
          block !== null &&
          block.querySelector("a[href], button") !== null &&
          getComputedStyle(block).overflowX !== "visible",
      };
    });
    // The page scrolls sideways when the document is wider than the window,
    // or when a box around the table that can scroll (the page's own
    // scrolling pane) is wider inside than out.
    const sidewaysAncestors: string[] = [];
    for (let el = box.parentElement; el; el = el.parentElement) {
      if (/auto|scroll/.test(getComputedStyle(el).overflowX) && el.scrollWidth > el.clientWidth + 1) {
        sidewaysAncestors.push(`${el.tagName.toLowerCase()}.${[...el.classList].slice(0, 3).join(".")}`);
      }
    }
    const page = document.documentElement;
    if (page.scrollWidth > page.clientWidth + 1) sidewaysAncestors.push("html (page)");
    return {
      overflows: max > 1,
      fitsUnpinned,
      columnWidth,
      unpinnedWidth,
      // Rows are scrolled under the column once the scroll passes where the
      // column stood (the columns before it scroll away first).
      underPinned: max > unscrolled[0] + 1,
      scrolledToEnd: Math.abs(Math.abs(box.scrollLeft) - max) <= 1,
      boxWidth: box.clientWidth,
      cells,
      sidewaysAncestors,
    };
  }, column);
}

// coveringElements brings each pinned cell into view (scrolling the page
// up or down only, never the table's box) and asks the browser which element
// is painted at points across it. Anything that is not the cell or inside it
// is another cell painted over the pinned column.
async function coveringElements(table: Locator, column: number): Promise<string[]> {
  return table.evaluate((t: HTMLTableElement, col: number) => {
    const box = t.parentElement as HTMLElement;
    let scroller: HTMLElement | null = box.parentElement;
    while (scroller && !(scroller.scrollHeight > scroller.clientHeight + 1 && /auto|scroll/.test(getComputedStyle(scroller).overflowY))) {
      scroller = scroller.parentElement;
    }
    const scrollEl = scroller ?? (document.scrollingElement as HTMLElement);
    const found: string[] = [];
    for (const cell of t.querySelectorAll<HTMLElement>(`:scope > * > tr > :nth-child(${col})`)) {
      const view = scroller ? scroller.getBoundingClientRect() : { top: 0, height: window.innerHeight };
      const c0 = cell.getBoundingClientRect();
      scrollEl.scrollTop += c0.top - view.top - view.height / 2 + c0.height / 2;
      const c = cell.getBoundingClientRect();
      const y = c.top + c.height / 2;
      for (const x of [c.left + 2, c.left + c.width / 2, c.right - 2]) {
        const hit = document.elementFromPoint(x, y);
        if (!hit || !cell.contains(hit)) {
          found.push(`${(cell.textContent ?? "").trim().slice(0, 30)} @${Math.round(x - c.left)}px: ${hit?.outerHTML.slice(0, 80) ?? "nothing"}`);
        }
      }
    }
    return found;
  }, column);
}

// `overflows`: the table is wider than its box at every width (a long API
// key name, as the desktop report had), not only on a phone.
type Pinned = { name: string; table: Locator; column: number; dates?: boolean; overflows?: boolean };

// settle lets a resize land: the box's ResizeObserver re-reads the overflow,
// and the navigation rail finishes sliding in or out of view.
async function settle(page: Page) {
  await page.evaluate(async () => {
    await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
    const finite = document
      .getAnimations()
      .filter((a) => Number.isFinite(Number(a.effect?.getComputedTiming().endTime)));
    await Promise.all(finite.map((a) => a.finished.catch(() => undefined)));
  });
}

async function expectPinned(page: Page, tables: Pinned[], width: number, mustOverflow: boolean) {
  await page.setViewportSize({ width, height: 900 });
  for (const { name, table, column, dates, overflows } of tables) {
    await expect(table, `${name} is shown`).toBeVisible();
    const where = `${name} at ${width}px`;
    await settle(page);
    const m = await measure(table, column);
    if (mustOverflow || overflows) expect(m.overflows, `${where} is wider than its box`).toBe(true);
    expect(m.columnWidth, `${where}: the pinned column is no wider than it was unpinned`).toBeLessThanOrEqual(
      m.unpinnedWidth + 1,
    );
    if (m.fitsUnpinned) {
      expect(m.overflows, `${where} fits its box, as it does without the pinned column's width rules`).toBe(false);
    }
    expect(m.scrolledToEnd, `${where} scrolled to its end`).toBe(true);
    expect(m.sidewaysAncestors, `${where}: the page does not scroll sideways`).toEqual([]);
    expect(m.cells.length, `${where} has a header and rows`).toBeGreaterThan(1);
    for (const cell of m.cells) {
      const what = `${where}, "${cell.text}"`;
      expect(cell.fromStart, `${what} starts inside the box`).toBeGreaterThanOrEqual(-1);
      expect(
        Math.abs(cell.fromStart - cell.expectedFromStart),
        `${what} sits at the box's start edge (or, after narrower earlier columns, where they leave it)`,
      ).toBeLessThanOrEqual(1);
      expect(cell.beyondEnd, `${what} ends inside the box`).toBeLessThanOrEqual(1);
      expect(cell.opaque, `${what} has an opaque background`).toBe(true);
      expect(cell.width, `${what} takes at most half the box`).toBeLessThanOrEqual(m.boxWidth / 2);
      expect(cell.cutShort, `${what} shows all of its value`).toBe(false);
      expect(cell.clipsLink, `${what} does not clip its link's focus ring`).toBe(false);
      if (dates) expect(cell.lines, `${what} stays on one line`).toBe(1);
    }
    expect(await coveringElements(table, column), `${where}: no other cell paints over the pinned column`).toEqual([]);
    if (!m.underPinned) {
      await expect(table.locator("xpath=.."), `${where}: no shade, nothing is under the column`).not.toHaveAttribute(
        "data-scrolled",
        /.*/,
      );
    } else {
      // The edge shade beside the pinned column shows once rows are scrolled under it.
      await expect(table.locator("xpath=..")).toHaveAttribute("data-scrolled", "true");
      await expect
        .poll(() =>
          table.evaluate((t: HTMLTableElement, col: number) => {
            const head = t.querySelector(`thead tr > :nth-child(${col})`);
            return head ? getComputedStyle(head, "::after").opacity : "missing";
          }, column),
        )
        .toBe("1");
    }
  }
}

// goto opens a view in a window of the given width (a phone's by default).
async function goto(page: Page, path: string, lang: string, width = WIDTHS[0]) {
  await page.setViewportSize({ width, height: 900 });
  await page.goto(`${path}${path.includes("?") ? "&" : "?"}lang=${lang}`);
  await expect(page.locator("html")).toHaveAttribute("lang", lang);
}

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

// A view and the tables it holds. `setup` puts the view in the state to
// measure (a Group by choice); `phone` is whether its tables must be wider
// than their boxes at phone width.
type View = {
  name: string;
  path: string;
  setup?: (page: Page) => Promise<void>;
  tables: (page: Page) => Pinned[];
  phone: boolean;
};

// checkView opens a view at phone width and measures it there and at each
// wider width, as a window is resized; then opens it afresh in a desktop
// window, where the navigation rail starts open and the tables' boxes are
// narrower than after a resize.
async function checkView(page: Page, lang: string, view: View) {
  await goto(page, view.path, lang);
  await view.setup?.(page);
  for (const width of WIDTHS) {
    await expectPinned(page, view.tables(page), width, view.phone && width === WIDTHS[0]);
  }
  await goto(page, view.path, lang, 1280);
  await view.setup?.(page);
  await expectPinned(page, view.tables(page), 1280, false);
}

const groupBy = (value: string, firstKey: string) => async (page: Page) => {
  await page.locator("#usageGroupBy").selectOption(value);
  await expect(page.getByTestId("usage-row").first()).toContainText(firstKey);
};

for (const lang of LANGS) {
  for (const [size, names] of [
    ["short", SHORT],
    ["long", LONG],
  ] as const) {
    test(`${lang}, ${size} names: the column naming each row stays pinned while a wide table scrolls`, async ({ page }) => {
      test.setTimeout(300_000);
      await mockBackends(page, names);
      const views: View[] = [
        // Spend & Budgets: usage by API key (the reported table), the budgets
        // (named by their second column, Principal), then usage by day.
        {
          name: "usage by API key",
          path: "/analytics?tab=usage",
          setup: groupBy("key", "key_9b09f8a6efef43ee"),
          tables: (p) => [
            { name: "usage by API key", table: p.getByTestId("usage-table"), column: 1, overflows: size === "long" },
            { name: "budgets", table: p.getByTestId("budgets-table"), column: 2 },
          ],
          phone: true,
        },
        {
          name: "usage by day",
          path: "/analytics?tab=usage",
          setup: groupBy("day", "2026-11-30"),
          tables: (p) => [{ name: "usage by day", table: p.getByTestId("usage-table"), column: 1, dates: true }],
          phone: true,
        },
        {
          name: "Models & Cost",
          path: "/analytics",
          tables: (p) => [{ name: "model breakdown", table: p.getByTestId("model-breakdown-table"), column: 1 }],
          phone: true,
        },
        {
          name: "Problem Chats & Friction",
          path: "/analytics?tab=outliers",
          tables: (p) => [
            { name: "top chats", table: p.getByTestId("outliers-conversations-table"), column: 1 },
            { name: "top tasks", table: p.getByTestId("outliers-tasks-table"), column: 1 },
            { name: "user signals", table: p.getByTestId("outliers-user-signals-table"), column: 1 },
          ],
          phone: true,
        },
        // Team Adoption: the leaderboard is named by its second column, User.
        {
          name: "Team Adoption",
          path: "/analytics?tab=adoption",
          tables: (p) => [{ name: "adoption leaderboard", table: p.getByTestId("adoption-table"), column: 2 }],
          phone: true,
        },
        // The same Table elsewhere: the admin prompt-cache tables and the SLA report.
        {
          name: "Settings → Admin",
          path: "/settings/admin",
          tables: (p) => [
            {
              name: "prompt cache by date",
              table: p.locator("table").filter({ has: p.locator('[data-testid^="cache-day-"]') }),
              column: 1,
              dates: true,
            },
            {
              name: "prompt cache by user",
              table: p.locator("table").filter({ has: p.locator('[data-testid^="cache-user-"]') }),
              column: 1,
            },
          ],
          phone: false,
        },
        {
          name: "SLA report",
          path: "/orchestrator?tab=sla",
          tables: (p) => [{ name: "SLA report", table: p.getByTestId("sla-report-table"), column: 1 }],
          phone: true,
        },
      ];
      for (const view of views) {
        await test.step(view.name, () => checkView(page, lang, view));
      }
    });
  }
}

// axe on the tables themselves, at phone width where they scroll sideways
// (each box is then a labelled group that takes the keyboard focus), in both
// colour schemes: the pinned column's surface must keep its text legible.
for (const scheme of ["light", "dark"] as const) {
  test.describe(`${scheme} theme`, () => {
    test.use({ colorScheme: scheme });

    test("the tables with a pinned column have no axe violations", async ({ page }) => {
      test.setTimeout(120_000);
      await page.setViewportSize({ width: 390, height: 900 });
      await mockBackends(page, LONG);
      const byTestId = (id: string) => page.getByTestId(id);
      const cacheTable = (prefix: string) =>
        page.locator("table").filter({ has: page.locator(`[data-testid^="${prefix}"]`) });
      // The tables at each path, and whether they scroll sideways on a phone
      // (then each box is a labelled group that takes the keyboard focus).
      for (const [path, tables, scroll] of [
        ["/analytics?tab=usage", () => [byTestId("usage-table"), byTestId("budgets-table")], true],
        ["/analytics", () => [byTestId("model-breakdown-table")], true],
        [
          "/analytics?tab=outliers",
          () => ["outliers-conversations-table", "outliers-tasks-table", "outliers-user-signals-table"].map(byTestId),
          true,
        ],
        ["/analytics?tab=adoption", () => [byTestId("adoption-table")], true],
        ["/orchestrator?tab=sla", () => [byTestId("sla-report-table")], true],
        ["/settings/admin", () => [cacheTable("cache-day-"), cacheTable("cache-user-")], false],
      ] as const) {
        await page.goto(path);
        for (const table of tables()) {
          await expect(table).toBeVisible();
          await table.evaluate((t: HTMLTableElement) => {
            const box = t.parentElement as HTMLElement;
            box.scrollLeft = box.scrollWidth;
          });
          if (scroll) await expect(table.locator("xpath=..")).toHaveAttribute("role", "group");
        }
        const results = await new AxeBuilder({ page })
          .include('[data-slot="table-container"]')
          .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"])
          .analyze();
        const summary = results.violations.map(
          (v) => `${path} ${v.id} (${v.impact}): ${v.help} — ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`,
        );
        expect(summary, summary.join("\n")).toEqual([]);
      }
    });
  });
}
