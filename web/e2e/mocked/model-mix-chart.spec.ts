import { test, expect } from "@playwright/test";
import type { Locator, Page, Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { loginViaCookie } from "./_session";

// Mocked e2e for the model mix over time on Analytics → Models & Cost
// (#2105 QA): one stacked column per day (per week over 90 days), the top
// five models by the chosen measure, Other and No price data, with a legend
// and each column's details on hover, a tap and keyboard focus. jsdom cannot
// lay out text, paint a fill or position a tooltip, so this measures the
// rendered chart in a real browser at phone to desktop widths, in every
// interface language. The vitest suites (modelMix.test.ts,
// TimeColumns.test.tsx, analytics.test.tsx) pin what each column holds.

const DAY_MS = 86_400_000;
// The window ends here whatever range is picked, as on the rig on Dec 8.
const END = Date.parse("2026-12-08T14:00:00Z");

type Cell = { key: string; tokens: number; cost: number; unpriced?: boolean };

const OPUS = "anthropic/claude-opus-4-6";
const QWEN = "qwen/qwen3.6-plus:free";
const GPT = "openai/gpt-5.2";
const GEMINI = "google/gemini-3-pro-preview";
// A long slug with no spaces, as some providers name their models: the
// legend and the tooltip wrap it inside the phone's width.
const DEEPSEEK = "openrouter/deepseek/deepseek-v3.2-speciale-reasoning-preview-20261201";
const MISTRAL = "mistralai/mistral-large-2512";
const GROK = "x-ai/grok-4.1-fast";
const LLAMA = "meta-llama/llama-4-maverick";

// The days with usage. Dec 3 is the spike, nearly all Opus. Over 30 days the
// five largest by tokens are Opus, Qwen (included), GPT, Gemini and
// DeepSeek; Mistral and Grok are Other; Llama and the deleted chats ("") have
// no price data. By cost: Opus, GPT, Gemini, Mistral, DeepSeek; Grok is Other.
const DAYS: Record<string, Cell[]> = {
  "2026-10-14": [{ key: OPUS, tokens: 50_000, cost: 0.75 }],
  "2026-11-30": [
    { key: OPUS, tokens: 120_000, cost: 1.8 },
    { key: QWEN, tokens: 300_000, cost: 0 },
    { key: GPT, tokens: 50_000, cost: 0.6 },
  ],
  "2026-12-01": [
    { key: QWEN, tokens: 280_000, cost: 0 },
    { key: GEMINI, tokens: 90_000, cost: 0.9 },
    { key: LLAMA, tokens: 40_000, cost: 0, unpriced: true },
  ],
  "2026-12-02": [
    { key: DEEPSEEK, tokens: 30_000, cost: 0.05 },
    { key: MISTRAL, tokens: 20_000, cost: 0.2 },
    { key: GROK, tokens: 10_000, cost: 0.01 },
  ],
  "2026-12-03": [
    { key: OPUS, tokens: 900_000, cost: 13.5 },
    { key: QWEN, tokens: 100_000, cost: 0 },
    { key: "", tokens: 5_000, cost: 0, unpriced: true },
  ],
  "2026-12-08": [
    { key: QWEN, tokens: 200_000, cost: 0 },
    { key: GPT, tokens: 60_000, cost: 0.7 },
  ],
};

function split(cells: Cell[]) {
  const byKey = new Map<string, Cell>();
  for (const c of cells) {
    const t = byKey.get(c.key) ?? { key: c.key, tokens: 0, cost: 0, unpriced: true };
    byKey.set(c.key, { key: c.key, tokens: t.tokens + c.tokens, cost: t.cost + c.cost, unpriced: t.unpriced && !!c.unpriced });
  }
  return [...byKey.values()]
    .sort((a, b) => b.tokens - a.tokens)
    .map((c) => ({
      key: c.key,
      cost_usd: c.cost,
      prompt_tokens: c.tokens * 0.75,
      completion_tokens: c.tokens * 0.25,
      ...(c.unpriced ? { unpriced: true } : {}),
    }));
}

function bucket(key: string, cells: Cell[]) {
  const tokens = cells.reduce((sum, c) => sum + c.tokens, 0);
  const cost = cells.reduce((sum, c) => sum + c.cost, 0);
  return {
    key,
    cost_usd: cost,
    prompt_tokens: tokens * 0.75,
    completion_tokens: tokens * 0.25,
    cached_tokens: 0,
    uncached_tokens: 0,
    cache_hit_rate_pct: 0,
    task_cost_usd: cost / 2,
    chat_cost_usd: cost / 2,
    task_iterations: 2,
    chat_turns: 3,
  };
}

function mondayOf(day: string): string {
  const ms = Date.parse(`${day}T00:00:00Z`);
  return new Date(ms - ((new Date(ms).getUTCDay() + 6) % 7) * DAY_MS).toISOString().slice(0, 10);
}

function usageReport(groupBy: string, splitBy: string | null, rangeDays: number) {
  const from = new Date(END - rangeDays * DAY_MS).toISOString().slice(0, 10);
  const days = Object.entries(DAYS).filter(([day]) => day >= from);
  const all = days.flatMap(([, cells]) => cells);
  const base = {
    group_by: groupBy,
    from: `${from}T00:00:00Z`,
    to: new Date(END).toISOString(),
    sources: ["tasks", "chat"],
    note: "Cost figures cover only runs with model pricing available.",
  };
  if (splitBy === "model") {
    const groups = new Map<string, Cell[]>();
    for (const [day, cells] of days) {
      const key = groupBy === "week" ? mondayOf(day) : day;
      groups.set(key, [...(groups.get(key) ?? []), ...cells]);
    }
    return {
      ...base,
      split: "model",
      buckets: [...groups].map(([key, cells]) => ({ ...bucket(key, cells), models: split(cells) })),
      totals: { ...bucket("", all), models: split(all) },
    };
  }
  // The table's report, by model.
  return {
    ...base,
    buckets: split(all).map((m) => ({ ...bucket(m.key, all.filter((c) => c.key === m.key)), label: "" })),
    totals: bucket("", all),
  };
}

async function mockAnalytics(page: Page) {
  await page.route("**/api/orchestrator/**", async (route: Route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/orchestrator", "");
    if (path === "/me") return route.fulfill({ json: { authenticated: true, username: "e2e", role: "admin" } });
    if (path === "/admin/usage") {
      // The tab asks from= today minus the picked range, at midnight UTC.
      const from = Date.parse(`${url.searchParams.get("from")}T00:00:00Z`);
      const rangeDays = Math.floor((Date.now() - from) / DAY_MS);
      return route.fulfill({
        json: usageReport(url.searchParams.get("group_by") ?? "model", url.searchParams.get("split"), rangeDays),
      });
    }
    return route.fulfill({ json: {} });
  });
}

const TEXT: Record<string, { noUsage: string; noPrice: string; other: string; cost: string }> = {
  en: { noUsage: "No usage", noPrice: "No price data", other: "Other", cost: "Cost figures cover only runs" },
  es: { noUsage: "Sin uso", noPrice: "Sin datos de precios", other: "Otros", cost: "" },
  pt: { noUsage: "Sem utilização", noPrice: "Sem dados de preços", other: "Outros", cost: "" },
};

// expectTicksReadable: the chart's date labels name its slots in the
// interface language, none overlaps the next, all inside the chart, which
// is drawn at its real width.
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
}

// The open tooltip: its title, its rows' names in order, each row's colour
// key painted as that model's segment, and the whole inside the viewport,
// beside its column.
async function expectTip(page: Page, chart: Locator, slot: string, title: string, rows: string[]) {
  const tip = page.getByTestId("chart-tip");
  await expect(tip).toBeVisible();
  await expect(tip.locator(".chart-tip-title")).toHaveText(title);
  await expect(tip.locator("dt")).toHaveText(rows);
  await tip.evaluate((el) => Promise.all(el.getAnimations().map((a) => a.finished)));
  const body = await tip.getByTestId("chart-tip-body").evaluate((el) => ({ scroll: el.scrollWidth, width: el.clientWidth }));
  expect(body.scroll, `tooltip for ${slot}: its rows fit its width`).toBeLessThanOrEqual(body.width);
  const box = await tip.boundingBox();
  const vp = page.viewportSize();
  const col = await chart.locator(`rect.chart-slot-hit[data-slot='${slot}']`).boundingBox();
  expect(box && vp && col).toBeTruthy();
  if (!box || !vp || !col) return;
  expect(box.x, `tooltip for ${slot} starts inside the viewport`).toBeGreaterThanOrEqual(0);
  expect(box.y, `tooltip for ${slot} is not above the viewport`).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width, `tooltip for ${slot} ends inside the viewport`).toBeLessThanOrEqual(vp.width);
  expect(box.y + box.height, `tooltip for ${slot} is not below the viewport`).toBeLessThanOrEqual(vp.height);
  const beside = box.y + box.height <= col.y + 0.5 || box.y >= col.y + col.height - 0.5;
  expect(beside, `tooltip for ${slot} does not cover its column`).toBe(true);
}

// dayTitle is a day's details title, as the tooltip writes it.
async function dayTitle(page: Page, lang: string, day: string) {
  return page.evaluate(
    ([l, s]) => {
      const d = new Intl.DateTimeFormat(l, { weekday: "short", day: "numeric", month: "short", year: "numeric", timeZone: "UTC" }).format(
        Date.parse(`${s}T00:00:00Z`),
      );
      return d.charAt(0).toLocaleUpperCase(l) + d.slice(1);
    },
    [lang, day],
  );
}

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

// What the legend lists, and each entry's key colour by its series.
async function legendOf(mix: Locator) {
  return mix.getByTestId("model-mix-legend").evaluate((ul) =>
    [...ul.querySelectorAll<HTMLLIElement>("li")].map((li) => ({
      series: li.dataset.series ?? "",
      label: li.textContent ?? "",
      colour: getComputedStyle(li.querySelector(".chart-key") as Element).backgroundColor,
      image: getComputedStyle(li.querySelector(".chart-key") as Element).backgroundImage,
    })),
  );
}

// Every segment's painted colour, by series: one colour per series.
async function segmentColours(chart: Locator) {
  return chart.evaluate((svg) => {
    const out: Record<string, string[]> = {};
    for (const p of svg.querySelectorAll<SVGPathElement>("[data-testid='chart-segment']")) {
      const series = p.dataset.series ?? "";
      const fill = getComputedStyle(p).fill;
      out[series] = [...new Set([...(out[series] ?? []), fill])];
    }
    return out;
  });
}

// The page never scrolls sideways, and the legend's names stay inside it.
async function expectNoSidewaysScroll(page: Page, mix: Locator, what: string) {
  const g = await page.evaluate(() => ({ scroll: document.documentElement.scrollWidth, width: window.innerWidth }));
  expect(g.scroll, `${what}: no sideways scroll`).toBeLessThanOrEqual(g.width);
  const legend = await mix.getByTestId("model-mix-legend").boundingBox();
  const items = await mix.locator(".model-mix-legend-item").evaluateAll((els) =>
    els.map((el) => {
      const r = el.getBoundingClientRect();
      return { left: r.left, right: r.right };
    }),
  );
  for (const item of items) {
    expect(item.left, `${what}: legend entry inside the legend`).toBeGreaterThanOrEqual(legend!.x - 0.5);
    expect(item.right, `${what}: legend entry inside the legend`).toBeLessThanOrEqual(legend!.x + legend!.width + 0.5);
  }
}

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

// Touch is on so a tap is a real touch; the mouse still hovers.
test.use({ hasTouch: true });

for (const width of [390, 768, 1280]) {
  for (const lang of ["en", "es", "pt"]) {
    test(`${width}px ${lang}: the model mix stacks each day's models, with a legend, dates that fit and details on hover, tap and keyboard`, async ({
      page,
    }) => {
      const text = TEXT[lang];
      await page.setViewportSize({ width, height: 900 });
      await mockAnalytics(page);
      await page.goto(`/analytics?lang=${lang}`);
      await expect(page.locator("html")).toHaveAttribute("lang", lang);
      await page.evaluate(() => document.fonts.ready);

      const mix = page.getByTestId("model-mix");
      const chart = mix.locator("svg.model-mix-columns");
      // 30 days, by day, above the table.
      await expect(chart).toHaveAttribute("aria-label", /2026-11-08/);
      await expect(page.getByTestId("model-breakdown-table")).toBeVisible();
      const chartBox = (await mix.boundingBox())!;
      const tableBox = (await page.getByTestId("model-breakdown-table").boundingBox())!;
      expect(chartBox.y + chartBox.height, "the chart is above the table").toBeLessThanOrEqual(tableBox.y);
      await expectTicksReadable(chart, "30 days by day");
      await expectNoSidewaysScroll(page, mix, "30 days by tokens");
      // A finger still scrolls the page up and down and zooms over the chart.
      expect(await chart.evaluate((svg) => getComputedStyle(svg).touchAction)).toBe("pan-y pinch-zoom");

      // The legend: the five largest by tokens, Other, No price data; each
      // key painted as its model's segments, one colour per model.
      const tokensLegend = await legendOf(mix);
      expect(tokensLegend.map((e) => e.label)).toEqual([QWEN, OPUS, GPT, GEMINI, DEEPSEEK, `${text.other} (2)`, text.noPrice]);
      const colours = await segmentColours(chart);
      for (const entry of tokensLegend.slice(0, 6)) {
        expect(colours[entry.series], `${entry.label}'s segments`).toEqual([entry.colour]);
      }
      expect(new Set(tokensLegend.slice(0, 6).map((e) => e.colour)).size, "six fills, six colours").toBe(6);
      // No price data is hatched, not a flat grey, in the chart and its key.
      expect(colours.__unpriced__).toEqual(['url("#model-mix-unpriced-hatch")']);
      expect(tokensLegend[6].image).toMatch(/^repeating-linear-gradient/);

      // Hover: the spike, nearly all Opus; then an empty day.
      await chart.scrollIntoViewIfNeeded();
      let p = await slotCenter(chart, "2026-12-03");
      await page.mouse.move(p.x, p.y);
      await expectTip(page, chart, "2026-12-03", await dayTitle(page, lang, "2026-12-03"), [QWEN, OPUS, text.noPrice, "Total"]);
      const keys = await page
        .getByTestId("chart-tip")
        .locator("dt .chart-key")
        .evaluateAll((els) => els.map((el) => getComputedStyle(el).backgroundColor));
      expect(keys).toEqual([tokensLegend[0].colour, tokensLegend[1].colour, expect.any(String)]);
      p = await slotCenter(chart, "2026-11-20");
      await page.mouse.move(p.x, p.y);
      await expectTip(page, chart, "2026-11-20", await dayTitle(page, lang, "2026-11-20"), []);
      await expect(page.getByTestId("chart-tip-body")).toContainText(text.noUsage);
      await page.mouse.move(0, 0);
      await expect(page.getByTestId("chart-tip")).toBeHidden();

      // Tap: one day, then another; a tap outside closes it.
      p = await slotCenter(chart, "2026-12-02");
      await page.touchscreen.tap(p.x, p.y);
      await expectTip(page, chart, "2026-12-02", await dayTitle(page, lang, "2026-12-02"), [DEEPSEEK, `${text.other} (2)`, "Total"]);
      p = await slotCenter(chart, "2026-12-01");
      await page.touchscreen.tap(p.x, p.y);
      await expectTip(page, chart, "2026-12-01", await dayTitle(page, lang, "2026-12-01"), [QWEN, GEMINI, text.noPrice, "Total"]);
      const heading = (await page.locator("#modelUsageHeading").boundingBox())!;
      await page.touchscreen.tap(heading.x + 4, heading.y + 4);
      await expect(page.getByTestId("chart-tip")).toBeHidden();

      // Keyboard: one tab stop after the measure, on the first day with
      // usage; the arrow keys move between days.
      await page.locator("#modelMixMeasure").focus();
      await page.keyboard.press("Tab");
      expect(await focusedSlot(page)).toBe("2026-11-30");
      await expectTip(page, chart, "2026-11-30", await dayTitle(page, lang, "2026-11-30"), [QWEN, OPUS, GPT, "Total"]);
      await page.keyboard.press("ArrowRight");
      expect(await focusedSlot(page)).toBe("2026-12-01");
      await expect(page.getByTestId("chart-tip")).toHaveCount(1);
      await page.keyboard.press("Escape");
      await expect(page.getByTestId("chart-tip")).toBeHidden();

      // Cost: the billed models only, each in the colour it had on Tokens,
      // with the pricing note.
      await page.locator("#modelMixMeasure").selectOption("cost");
      await expect(chart).toHaveAttribute("aria-label", /2026-11-08/);
      const costLegend = await legendOf(mix);
      expect(costLegend.map((e) => e.label)).toEqual([OPUS, GPT, GEMINI, DEEPSEEK, MISTRAL, `${text.other} (1)`]);
      for (const entry of costLegend) {
        const before = tokensLegend.find((e) => e.series === entry.series);
        if (before && entry.series !== "__other__") expect(entry.colour, `${entry.label} keeps its colour`).toBe(before.colour);
      }
      await expect(mix.getByTestId("model-mix-cost-note")).toBeVisible();
      if (text.cost) await expect(mix.getByTestId("model-mix-cost-note")).toContainText(text.cost);
      await expectNoSidewaysScroll(page, mix, "30 days by cost");

      // 90 days: a column per week, named by its days inside the window.
      await page.locator("#modelUsageRange").selectOption("90");
      await expect(chart).toHaveAttribute("aria-label", /2026-09-07/);
      await page.evaluate(() => document.fonts.ready);
      await expectTicksReadable(chart, "90 days by week");
      await expectNoSidewaysScroll(page, mix, "90 days by cost");
      await chart.scrollIntoViewIfNeeded();
      p = await slotCenter(chart, "2026-12-07");
      await page.mouse.move(p.x, p.y);
      await expectTip(page, chart, "2026-12-07", await weekTitle(page, lang, "2026-12-07", "2026-12-08"), [GPT, "Total"]);
      p = await slotCenter(chart, "2026-10-12");
      await page.mouse.move(p.x, p.y);
      await expectTip(page, chart, "2026-10-12", await weekTitle(page, lang, "2026-10-12", "2026-10-18"), [OPUS, "Total"]);
      await page.mouse.move(0, 0);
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

    for (const lang of ["en", "es", "pt"]) {
      test(`${lang}: the model mix, its legend and an open tooltip have no axe violations`, async ({ page }) => {
        await page.setViewportSize({ width: 1280, height: 900 });
        await mockAnalytics(page);
        await page.goto(`/analytics?lang=${lang}`);
        await expect(page.locator("html")).toHaveAttribute("lang", lang);
        await expect(page.locator("html")).toHaveAttribute("data-theme", scheme);
        await expect(page.getByTestId("model-mix-legend")).toBeVisible();
        for (const measure of ["tokens", "cost"]) {
          await page.locator("#modelMixMeasure").selectOption(measure);
          await page.locator("#modelMixMeasure").focus();
          await page.keyboard.press("Tab");
          await expect(page.getByTestId("chart-tip")).toBeVisible();
          await expectNoViolations(page, "[data-testid='model-mix']", "[data-slot='tooltip-content']");
          await page.keyboard.press("Escape");
        }
      });
    }
  });
}
