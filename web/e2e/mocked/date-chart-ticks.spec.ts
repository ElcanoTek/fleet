import { test, expect } from "@playwright/test";
import type { Locator, Page, Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { loginViaCookie } from "./_session";

// Mocked e2e for the day/week column charts on /analytics (#2105 QA): the x
// axis was labelled with only the window's first and last dates, so a
// column's day could not be read, and a column's figures were only in a
// native title. Now the axis carries as many dates as the chart's real width
// holds, and each day or week shows its details on mouse hover, a tap and
// keyboard focus. jsdom cannot lay out text or position a tooltip, so this
// measures the rendered boxes in a real browser at phone to wide-desktop
// widths, in every interface language.

const DAY_MS = 86_400_000;
// The window ends here whatever range is picked, as on the rig on Dec 8.
const END = Date.parse("2026-12-08T14:00:00Z");

function usageBucket(key: string, cost: number, tokens: number, chatPrompt: number) {
  return {
    key,
    cost_usd: cost,
    prompt_tokens: tokens * 0.8,
    completion_tokens: tokens * 0.2,
    ...(chatPrompt > 0 ? { chat_prompt_tokens: chatPrompt } : {}),
    cached_tokens: chatPrompt * 0.4,
    uncached_tokens: chatPrompt * 0.6,
    cache_hit_rate_pct: chatPrompt > 0 ? 40 : 0,
    task_cost_usd: cost * 0.7,
    chat_cost_usd: cost * 0.3,
    task_iterations: 3,
    chat_turns: chatPrompt > 0 ? 4 : 0,
  };
}

// The rig's month: four days with usage, the rest of the window empty.
const USED_DAYS: Record<string, number> = { "2026-11-30": 1.2, "2026-12-01": 3.5, "2026-12-02": 0.4, "2026-12-08": 2.1 };

function usageReport(groupBy: string, rangeDays: number) {
  const buckets =
    groupBy === "week"
      ? [usageBucket("2026-11-30", 5.1, 550_000, 70_000), usageBucket("2026-12-07", 2.1, 250_000, 0)]
      : Object.entries(USED_DAYS).map(([day, cost], i) => usageBucket(day, cost, 100_000 * (i + 1), i % 2 ? 0 : 50_000));
  return {
    group_by: groupBy,
    from: new Date(END - rangeDays * DAY_MS).toISOString(),
    to: new Date(END).toISOString(),
    buckets,
    totals: usageBucket("", 7.2, 800_000, 100_000),
    sources: ["tasks", "chat"],
    note: "Cost figures cover only runs with model pricing available.",
  };
}

const ADOPTION_DAYS = Array.from({ length: 30 }, (_, i) => new Date(Date.UTC(2026, 10, 9 + i)).toISOString().slice(0, 10));
const ADOPTION_REPORT = {
  from: "2026-11-09T00:00:00Z",
  to: "2026-12-09T00:00:00Z",
  prev_from: "2026-10-10T00:00:00Z",
  days: ADOPTION_DAYS,
  users: [
    {
      user: "alice@example.com",
      cost_usd: 7,
      task_cost_usd: 5,
      chat_cost_usd: 2,
      prompt_tokens: 600_000,
      completion_tokens: 200_000,
      cached_tokens: 0,
      task_iterations: 10,
      chat_turns: 40,
      active_days: 4,
      last_active: "2026-12-08",
      prev_cost_usd: 0,
      prev_tokens: 0,
      daily_tokens: ADOPTION_DAYS.map((d) => (d in USED_DAYS ? 200_000 : 0)),
    },
  ],
  inactive_users: [],
  daily: ADOPTION_DAYS.map((day) => ({
    day,
    cost_usd: day in USED_DAYS ? 1 : 0,
    tokens: day in USED_DAYS ? 200_000 : 0,
    actions: day in USED_DAYS ? 2 : 0,
    active_users: day in USED_DAYS ? 2 : 0,
  })),
  totals: {
    active_users: 2,
    prev_active_users: 0,
    new_active_users: 2,
    registered_users: 3,
    cost_usd: 7,
    prev_cost_usd: 0,
    tokens: 800_000,
    prev_tokens: 0,
    cached_tokens: 0,
    chat_turns: 40,
    task_iterations: 10,
  },
  sources: ["tasks", "chat", "accounts"],
  note: "Token volume is an adoption signal.",
};

async function mockAnalytics(page: Page) {
  await page.route("**/api/orchestrator/**", async (route: Route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/orchestrator", "");
    if (path === "/me") return route.fulfill({ json: { authenticated: true, username: "e2e", role: "admin" } });
    if (path === "/admin/usage") {
      const groupBy = url.searchParams.get("group_by") ?? "user";
      // The bars' previous period (by user, key, project or model): an
      // explicit window, answered as asked, with no usage.
      const to = url.searchParams.get("to");
      if (to) return route.fulfill({ json: { ...usageReport(groupBy, 30), from: url.searchParams.get("from"), to, buckets: [] } });
      // The panel asks from= today minus the picked range, at midnight UTC.
      const from = Date.parse(`${url.searchParams.get("from")}T00:00:00Z`);
      const rangeDays = Math.floor((Date.now() - from) / DAY_MS);
      return route.fulfill({ json: usageReport(groupBy, rangeDays) });
    }
    if (path === "/admin/usage/adoption") return route.fulfill({ json: ADOPTION_REPORT });
    if (path === "/admin/budgets") return route.fulfill({ json: { budgets: [] } });
    return route.fulfill({ json: {} });
  });
}

const NO_USAGE: Record<string, string> = { en: "No usage", es: "Sin uso", pt: "Sem utilização" };

// expectTicksReadable measures a chart's date labels: more than the first
// and last date, each naming one of the chart's slots in the interface
// language, none overlapping the next, all inside the chart. The chart draws
// one viewBox unit per CSS pixel, so the boxes are its real width.
async function expectTicksReadable(chart: Locator, what: string) {
  const g = await chart.evaluate((svg: SVGSVGElement) => {
    const lang = document.documentElement.lang;
    const fmt = new Intl.DateTimeFormat(lang, { month: "short", day: "numeric", timeZone: "UTC" });
    return {
      viewBoxWidth: svg.viewBox.baseVal.width,
      renderedWidth: svg.getBoundingClientRect().width,
      slots: [...svg.querySelectorAll<SVGRectElement>("rect.chart-slot-hit")].map((r) => r.dataset.slot ?? ""),
      ticks: [...svg.querySelectorAll<SVGTextElement>("[data-testid='chart-x-tick']")].map((t) => {
        const b = t.getBBox();
        const slot = t.dataset.slot ?? "";
        return { text: t.textContent ?? "", want: fmt.format(Date.parse(`${slot}T00:00:00Z`)), slot, x: b.x, width: b.width };
      }),
    };
  });
  expect(Math.abs(g.viewBoxWidth - g.renderedWidth), `${what}: drawn at its real width`).toBeLessThan(1.5);
  expect(g.ticks.length, `${what}: ${g.ticks.map((t) => t.text).join(", ")}`).toBeGreaterThanOrEqual(Math.min(3, g.slots.length));
  for (const t of g.ticks) {
    expect(g.slots, `${what}: "${t.text}" names a slot`).toContain(t.slot);
    expect(t.text, `${what}: the label of ${t.slot}`).toBe(t.want);
    expect(t.x, `${what}: "${t.text}" starts inside the chart`).toBeGreaterThanOrEqual(0);
    expect(t.x + t.width, `${what}: "${t.text}" ends inside the chart`).toBeLessThanOrEqual(g.viewBoxWidth);
  }
  for (let k = 1; k < g.ticks.length; k++) {
    const prev = g.ticks[k - 1];
    const cur = g.ticks[k];
    expect(cur.x - (prev.x + prev.width), `${what}: "${prev.text}" and "${cur.text}" do not overlap`).toBeGreaterThanOrEqual(2);
  }
  return g.ticks.map((t) => t.x);
}

// expectTip checks the open tooltip names the slot's date (a day in full, in
// the interface language, its weekday capitalised as the tooltip's first
// word: "Lun, 30 nov 2026"; or `title`) and the expected figure or "No
// usage", lies inside the viewport, and sits beside its column: over it
// horizontally, above or below its plot, never on it.
async function expectTip(page: Page, lang: string, chart: Locator, slot: string, contains: string, title?: string) {
  const tip = page.getByTestId("chart-tip");
  await expect(tip).toBeVisible();
  const want =
    title ??
    (await page.evaluate(([l, s]) => {
      const day = new Intl.DateTimeFormat(l, { weekday: "short", day: "numeric", month: "short", year: "numeric", timeZone: "UTC" }).format(
        Date.parse(`${s}T00:00:00Z`),
      );
      return day.charAt(0).toLocaleUpperCase(l) + day.slice(1);
    }, [lang, slot]));
  await expect(tip.locator(".chart-tip-title")).toHaveText(want);
  await expect(tip.getByTestId("chart-tip-body")).toContainText(contains);
  // Past its open animation (a zoom from 95%), then inside the viewport.
  await tip.evaluate((el) => Promise.all(el.getAnimations().map((a) => a.finished)));
  const box = await tip.boundingBox();
  const vp = page.viewportSize();
  const col = await chart.locator(`rect.chart-slot-hit[data-slot='${slot}']`).boundingBox();
  expect(box && vp && col).toBeTruthy();
  if (!box || !vp || !col) return;
  expect(box.x, `tooltip for ${slot} starts inside the viewport`).toBeGreaterThanOrEqual(0);
  expect(box.y, `tooltip for ${slot} is not above the viewport`).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width, `tooltip for ${slot} ends inside the viewport`).toBeLessThanOrEqual(vp.width);
  expect(box.y + box.height, `tooltip for ${slot} is not below the viewport`).toBeLessThanOrEqual(vp.height);
  expect(box.x, `tooltip for ${slot} is over its column`).toBeLessThanOrEqual(col.x + col.width);
  expect(box.x + box.width, `tooltip for ${slot} is over its column`).toBeGreaterThanOrEqual(col.x);
  const beside = box.y + box.height <= col.y + 0.5 || box.y >= col.y + col.height - 0.5;
  expect(beside, `tooltip for ${slot} does not cover its column`).toBe(true);
}

// weekTitle is a week's details title: its days as a range.
async function weekTitle(page: Page, lang: string, first: string, last: string) {
  return page.evaluate(
    ([l, a, b]) =>
      new Intl.DateTimeFormat(l, { day: "numeric", month: "short", year: "numeric", timeZone: "UTC" }).formatRange(
        Date.parse(`${a}T00:00:00Z`),
        Date.parse(`${b}T00:00:00Z`),
      ),
    [lang, first, last],
  );
}

// tipMiddle is the open tooltip's middle row, outside the chart (the
// tooltip sits above or below its column), at the column's x, and the row
// just inside the tooltip's edge nearest the column.
async function tipMiddle(page: Page, column: { x: number; y: number }) {
  const box = (await page.getByTestId("chart-tip").boundingBox())!;
  expect(column.x, "the tooltip spans its column's center").toBeGreaterThan(box.x + 2);
  expect(column.x, "the tooltip spans its column's center").toBeLessThan(box.x + box.width - 2);
  const above = box.y + box.height <= column.y;
  return { y: box.y + box.height / 2, edge: above ? box.y + box.height - 2 : box.y + 2 };
}

// onTooltip says whether the topmost element at a point is in the tooltip.
async function onTooltip(page: Page, x: number, y: number) {
  return page.evaluate(([px, py]) => !!document.elementFromPoint(px, py)?.closest("[data-testid='chart-tip']"), [x, y]);
}

async function slotCenter(chart: Locator, slot: string) {
  const box = await chart.locator(`rect.chart-slot-hit[data-slot='${slot}']`).boundingBox();
  expect(box, `slot ${slot}`).toBeTruthy();
  return { x: box!.x + box!.width / 2, y: box!.y + box!.height / 2 };
}

async function focusedSlot(page: Page) {
  return page.evaluate(() => {
    const el = document.activeElement;
    return el instanceof SVGElement && el.classList.contains("chart-slot-hit") ? (el.dataset.slot ?? "") : null;
  });
}

async function money(page: Page, lang: string, v: number) {
  return page.evaluate(([l, n]) => new Intl.NumberFormat(l, { minimumFractionDigits: 2 }).format(n), [lang, v] as const);
}

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

// Touch is on so a tap is a real touch; the mouse still hovers.
test.use({ hasTouch: true });

for (const width of [390, 768, 1280, 1920]) {
  for (const lang of ["en", "es", "pt"]) {
    test(`${width}px ${lang}: date labels fit, and hover, tap and keyboard show the day`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      await mockAnalytics(page);
      await page.goto(`/analytics?tab=usage&lang=${lang}`);
      await expect(page.locator("html")).toHaveAttribute("lang", lang);
      await page.evaluate(() => document.fonts.ready);

      // Spend & Budgets, by day and by week, over 30 and 90 days.
      const usage = page.locator("svg.usage-columns");
      await page.locator("#usageGroupBy").selectOption("day");
      await expect(usage).toHaveAttribute("aria-label", /2026-11-08/);
      await expectTicksReadable(usage, "30 days by day");
      await page.locator("#usageRange").selectOption("90");
      await expect(usage).toHaveAttribute("aria-label", /2026-09-09/);
      await expectTicksReadable(usage, "90 days by day");
      await page.locator("#usageGroupBy").selectOption("week");
      await expect(usage).toHaveAttribute("aria-label", /2026-09-07/);
      await expectTicksReadable(usage, "90 days by week");
      // A week's details name its days; the last week is cut at the window's
      // end (Dec 8).
      await usage.scrollIntoViewIfNeeded();
      let p = await slotCenter(usage, "2026-11-30");
      await page.mouse.move(p.x, p.y);
      await expectTip(page, lang, usage, "2026-11-30", await money(page, lang, 5.1), await weekTitle(page, lang, "2026-11-30", "2026-12-06"));
      p = await slotCenter(usage, "2026-12-07");
      await page.mouse.move(p.x, p.y);
      await expectTip(page, lang, usage, "2026-12-07", await money(page, lang, 2.1), await weekTitle(page, lang, "2026-12-07", "2026-12-08"));
      await page.mouse.move(0, 0);
      await expect(page.getByTestId("chart-tip")).toBeHidden();
      await page.locator("#usageRange").selectOption("30");
      await expect(usage).toHaveAttribute("aria-label", /2026-11-02/);
      await expectTicksReadable(usage, "30 days by week");
      await page.locator("#usageGroupBy").selectOption("day");
      await expect(usage).toHaveAttribute("aria-label", /2026-11-08/);

      // Hover: a day with usage, then an empty one.
      await usage.scrollIntoViewIfNeeded();
      p = await slotCenter(usage, "2026-12-01");
      await page.mouse.move(p.x, p.y);
      await expectTip(page, lang, usage, "2026-12-01", await money(page, lang, 3.5));
      // Task-only spend: the cache hit rate was not recorded.
      await expect(page.getByTestId("chart-tip-body")).toContainText("—");
      // The mouse can move from the column onto the details, off the chart,
      // and they stay; a tap on them does not reach what is beneath.
      const mid = await tipMiddle(page, p);
      await page.mouse.move(p.x, mid.edge, { steps: 6 });
      await page.mouse.move(p.x, mid.y, { steps: 6 });
      expect(await onTooltip(page, p.x, mid.y), "the mouse is on the tooltip, off the chart").toBe(true);
      await expectTip(page, lang, usage, "2026-12-01", await money(page, lang, 3.5));
      await page.touchscreen.tap(p.x, mid.y);
      await expectTip(page, lang, usage, "2026-12-01", await money(page, lang, 3.5));
      p = await slotCenter(usage, "2026-11-20");
      await page.mouse.move(p.x, p.y);
      await expectTip(page, lang, usage, "2026-11-20", NO_USAGE[lang]);
      await page.mouse.move(0, 0);
      await expect(page.getByTestId("chart-tip")).toBeHidden();

      // Tap: a finger opens a day, another tap moves it, a tap outside
      // closes it.
      p = await slotCenter(usage, "2026-12-08");
      await page.touchscreen.tap(p.x, p.y);
      await expectTip(page, lang, usage, "2026-12-08", await money(page, lang, 2.1));
      p = await slotCenter(usage, "2026-11-30");
      await page.touchscreen.tap(p.x, p.y);
      await expectTip(page, lang, usage, "2026-11-30", await money(page, lang, 1.2));
      const heading = await page.locator("#usageHeading").boundingBox();
      await page.touchscreen.tap(heading!.x + 4, heading!.y + 4);
      await expect(page.getByTestId("chart-tip")).toBeHidden();

      // Keyboard: the chart is one tab stop, on its first day with usage;
      // the arrow keys move between days, empty ones included.
      await page.getByTestId("usage-download-csv").focus();
      await page.keyboard.press("Tab");
      expect(await focusedSlot(page)).toBe("2026-11-30");
      await expectTip(page, lang, usage, "2026-11-30", await money(page, lang, 1.2));
      const ring = await page.evaluate(() => getComputedStyle(document.activeElement as Element).stroke);
      expect(ring, "keyboard focus draws a ring").not.toBe("none");
      await page.keyboard.press("ArrowRight");
      expect(await focusedSlot(page)).toBe("2026-12-01");
      await expectTip(page, lang, usage, "2026-12-01", await money(page, lang, 3.5));
      await page.keyboard.press("ArrowLeft");
      await page.keyboard.press("ArrowLeft");
      expect(await focusedSlot(page)).toBe("2026-11-29");
      await expectTip(page, lang, usage, "2026-11-29", NO_USAGE[lang]);
      await page.keyboard.press("Escape");
      await expect(page.getByTestId("chart-tip")).toBeHidden();
      await page.keyboard.press("Tab");
      expect(await focusedSlot(page), "Tab leaves the chart").toBeNull();

      // Team Adoption: the two daily trends share their date labels.
      await page.goto(`/analytics?tab=adoption&lang=${lang}`);
      const trends = page.locator("svg.adoption-trend-svg");
      await expect(trends).toHaveCount(2);
      await page.evaluate(() => document.fonts.ready);
      const tokenTicks = await expectTicksReadable(trends.nth(0), "tokens per day");
      const userTicks = await expectTicksReadable(trends.nth(1), "active users per day");
      expect(userTicks).toEqual(tokenTicks);

      const tokens = await page.evaluate((l) => new Intl.NumberFormat(l).format(200_000), lang);
      await trends.nth(1).scrollIntoViewIfNeeded();
      p = await slotCenter(trends.nth(1), "2026-12-02");
      await page.mouse.move(p.x, p.y);
      await expectTip(page, lang, trends.nth(1), "2026-12-02", tokens);
      await page.mouse.move(0, 0);
      p = await slotCenter(trends.nth(1), "2026-11-25");
      await page.touchscreen.tap(p.x, p.y);
      await expectTip(page, lang, trends.nth(1), "2026-11-25", NO_USAGE[lang]);
      // A tap on the details keeps them. On a phone the trends are stacked
      // and a day's details reach over the tokens chart above: a tap there
      // stays on the details, and that chart gets nothing.
      p = await slotCenter(trends.nth(1), "2026-12-02");
      await page.touchscreen.tap(p.x, p.y);
      await expectTip(page, lang, trends.nth(1), "2026-12-02", tokens);
      const tipBox = (await page.getByTestId("chart-tip").boundingBox())!;
      const upper = (await trends.nth(0).boundingBox())!;
      const over = {
        top: Math.max(tipBox.y, upper.y),
        bottom: Math.min(tipBox.y + tipBox.height, upper.y + upper.height),
        left: Math.max(tipBox.x, upper.x),
        right: Math.min(tipBox.x + tipBox.width, upper.x + upper.width),
      };
      const overlaps = over.bottom - over.top > 4 && over.right - over.left > 4;
      if (width === 390) expect(overlaps, "the stacked trends' details reach over the tokens chart").toBe(true);
      const at = overlaps
        ? { x: (over.left + over.right) / 2, y: (over.top + over.bottom) / 2 }
        : { x: p.x, y: (await tipMiddle(page, p)).y };
      expect(await onTooltip(page, at.x, at.y), "the tap lands on the details").toBe(true);
      await page.touchscreen.tap(at.x, at.y);
      await expectTip(page, lang, trends.nth(1), "2026-12-02", tokens);
      await expect(trends.nth(0).getByTestId("chart-slot-band")).toHaveCount(0);
      if (overlaps) {
        // The mouse on those details, over the tokens chart: Escape closes
        // them, and the tokens chart beneath does not open on the next small
        // move, only on another day.
        await page.mouse.move(p.x, p.y);
        const edge = (await tipMiddle(page, p)).edge;
        await page.mouse.move(p.x, edge, { steps: 6 });
        await page.mouse.move(at.x, at.y, { steps: 6 });
        await expectTip(page, lang, trends.nth(1), "2026-12-02", tokens);
        await page.keyboard.press("Escape");
        await expect(page.getByTestId("chart-tip")).toBeHidden();
        await page.mouse.move(at.x + 1, at.y);
        await page.waitForTimeout(300);
        await expect(page.getByTestId("chart-tip")).toBeHidden();
        // A day far from the one beneath the mouse.
        const other = await slotCenter(trends.nth(0), "2026-11-10");
        await page.mouse.move(other.x, other.y, { steps: 4 });
        await expectTip(page, lang, trends.nth(0), "2026-11-10", NO_USAGE[lang]);
        await page.mouse.move(0, 0);
      }

      await page.getByTestId("adoption-download-csv").focus();
      await page.keyboard.press("Tab");
      expect(await focusedSlot(page)).toBe("2026-11-30");
      await expectTip(page, lang, trends.nth(0), "2026-11-30", tokens);
      await page.keyboard.press("End");
      expect(await focusedSlot(page)).toBe("2026-12-08");
      await expectTip(page, lang, trends.nth(0), "2026-12-08", tokens);
      // One stop per chart: Tab reaches the second trend, then leaves.
      await page.keyboard.press("Tab");
      expect(await focusedSlot(page)).toBe("2026-11-30");
      await page.keyboard.press("Tab");
      expect(await focusedSlot(page)).toBeNull();
    });
  }
}

async function expectNoViolations(page: Page, ...include: string[]) {
  let builder = new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]);
  for (const selector of include) builder = builder.include(selector);
  const results = await builder.analyze();
  const summary = results.violations.map(
    (v) => `${v.id} (${v.impact}): ${v.help} — ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`,
  );
  expect(summary, summary.join("\n")).toEqual([]);
}

for (const scheme of ["light", "dark"] as const) {
  test.describe(`${scheme} theme`, () => {
    test.use({ colorScheme: scheme });

    test("the date charts and their open tooltip have no axe violations", async ({ page }) => {
      await page.setViewportSize({ width: 1280, height: 900 });
      await mockAnalytics(page);
      await page.goto("/analytics?tab=usage");
      await page.locator("#usageGroupBy").selectOption("day");
      await page.getByTestId("usage-download-csv").focus();
      await page.keyboard.press("Tab");
      await expect(page.getByTestId("chart-tip")).toBeVisible();
      await expectNoViolations(page, ".time-columns", "[data-slot='tooltip-content']");

      await page.goto("/analytics?tab=adoption");
      await expect(page.locator("svg.adoption-trend-svg")).toHaveCount(2);
      await page.getByTestId("adoption-download-csv").focus();
      await page.keyboard.press("Tab");
      await expect(page.getByTestId("chart-tip")).toBeVisible();
      await expectNoViolations(page, ".time-columns", "[data-slot='tooltip-content']");
    });
  });
}
