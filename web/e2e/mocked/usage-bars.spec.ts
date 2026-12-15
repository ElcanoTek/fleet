import { test, expect } from "@playwright/test";
import type { Locator, Page, Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { loginViaCookie } from "./_session";

// Mocked e2e for Spend & Budgets' entity bars on /analytics (#2105 QA): each
// bar is split into its tasks and chat parts, named by a text legend; the
// value at the bar's tip carries its share of the total; and a bar's details
// (change against the previous period, rank, an efficiency figure) show on
// mouse hover, a tap and keyboard focus. jsdom cannot lay out text or place a
// tooltip, so this measures the rendered boxes in a real browser at phone to
// desktop widths, in every interface language, with a long name and large
// values.

const DAY_MS = 86_400_000;

const LONG_NAME = "nightly-reporting-pipeline-service-account-for-the-finance-team@example.com";

function usageBucket(key: string, cost: number, tokens: number, chatShare: number, cached = true) {
  const chatTokens = tokens * chatShare;
  return {
    key,
    cost_usd: cost,
    prompt_tokens: tokens * 0.8,
    completion_tokens: tokens * 0.2,
    ...(chatShare > 0 ? { chat_prompt_tokens: chatTokens * 0.8, chat_completion_tokens: chatTokens * 0.2 } : {}),
    cached_tokens: cached ? chatTokens * 0.8 * 0.4 : 0,
    uncached_tokens: cached ? chatTokens * 0.8 * 0.6 : 0,
    cache_hit_rate_pct: cached && chatShare > 0 ? 40 : 0,
    task_cost_usd: cost * (1 - chatShare),
    chat_cost_usd: cost * chatShare,
    task_iterations: 12,
    chat_turns: chatShare > 0 ? 30 : 0,
  };
}

// Fourteen users: the first spends a lot (a large value at its tip), one has
// a long name, and the last three fold into Other.
const NOW_BUCKETS = [
  usageBucket("alice@example.com", 123_456.78, 9_870_000_000, 0.3),
  usageBucket(LONG_NAME, 48_000, 2_400_000_000, 0),
  usageBucket("bob@example.com", 12_400, 610_000_000, 0.55),
  ...Array.from({ length: 11 }, (_, i) => usageBucket(`user${i + 1}@example.com`, 900 - i * 70, 40_000_000 - i * 2_000_000, 0.4)),
];

// The previous period: alice spent less, the long-named account more, bob
// nothing at all.
const PREVIOUS_BUCKETS = [
  usageBucket("alice@example.com", 82_304.52, 7_000_000_000, 0.3),
  usageBucket(LONG_NAME, 60_000, 3_000_000_000, 0),
  ...Array.from({ length: 11 }, (_, i) => usageBucket(`user${i + 1}@example.com`, 800, 30_000_000, 0.4)),
];

function report(groupBy: string, from: string, to: string, buckets: ReturnType<typeof usageBucket>[]) {
  return {
    group_by: groupBy,
    from,
    to,
    buckets,
    totals: usageBucket("", 0, 0, 0),
    sources: ["tasks", "chat"],
    note: "Cost figures cover only runs with model pricing available.",
  };
}

async function mockUsage(page: Page) {
  await page.route("**/api/orchestrator/**", async (route: Route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/orchestrator", "");
    if (path === "/me") return route.fulfill({ json: { authenticated: true, username: "e2e", role: "admin" } });
    if (path === "/admin/usage") {
      const groupBy = url.searchParams.get("group_by") ?? "user";
      const to = url.searchParams.get("to");
      const from = url.searchParams.get("from") ?? "";
      // The bars' previous period: an explicit window, answered as asked.
      if (to) return route.fulfill({ json: report(groupBy, from, to, PREVIOUS_BUCKETS) });
      // The picked range: from midnight UTC that many days ago until now.
      return route.fulfill({ json: report(groupBy, `${from}T00:00:00Z`, new Date().toISOString(), NOW_BUCKETS) });
    }
    if (path === "/admin/budgets") return route.fulfill({ json: { budgets: [] } });
    return route.fulfill({ json: {} });
  });
}

const WORDS = {
  en: { tasks: "Tasks", chat: "Chat", other: "Other (3)", change: "Change", rank: "Rank", fourth: "#4 of 14", perUnit: "Cost per work unit", isNew: "▲ from zero" },
  es: { tasks: "Tareas", chat: "Chat", other: "Otros (3)", change: "Cambio", rank: "Posición", fourth: "n.º 4 de 14", perUnit: "Coste por unidad de trabajo", isNew: "▲ desde cero" },
  pt: { tasks: "Tarefas", chat: "Chat", other: "Outros (3)", change: "Variação", rank: "Posição", fourth: "n.º 4 de 14", perUnit: "Custo por unidade de trabalho", isNew: "▲ desde zero" },
} as const;

// expectBarsFit measures every bar row: its name, track and value inside the
// chart and the viewport, none overlapping another, the value never cut off
// (the name may ellipsize; its full text is in the details and the
// accessible name), and the bars on one scale.
async function expectBarsFit(page: Page, what: string, scale: "largest" | "percent" = "largest") {
  const g = await page.getByTestId("usage-bars").evaluate((list) => {
    const box = (el: Element | null) => {
      const r = el!.getBoundingClientRect();
      return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width };
    };
    return {
      list: box(list),
      viewport: document.documentElement.clientWidth,
      pageOverflows: document.documentElement.scrollWidth > document.documentElement.clientWidth,
      rows: [...list.querySelectorAll<HTMLElement>("[data-testid='usage-bar-row']")].map((row) => {
        const value = row.querySelector<HTMLElement>("[data-testid='usage-bar-value']")!;
        const stack = row.querySelector(".usage-bar-stack");
        return {
          id: row.dataset.row ?? "",
          name: box(row.querySelector(".usage-bar-name")),
          track: box(row.querySelector(".usage-bar-track")),
          value: box(value),
          valueText: value.textContent ?? "",
          valueClipped: value.scrollWidth > value.clientWidth + 0.5,
          stack: stack ? box(stack) : null,
          segs: [...row.querySelectorAll<HTMLElement>("[data-testid='usage-bar-seg']")].map((s) => ({
            part: s.dataset.part ?? "",
            width: s.getBoundingClientRect().width,
            color: getComputedStyle(s).backgroundColor,
          })),
        };
      }),
    };
  });
  expect(g.pageOverflows, `${what}: the page does not scroll sideways`).toBe(false);
  expect(g.rows.length, what).toBe(12);
  const overlaps = (a: { left: number; right: number; top: number; bottom: number }, b: typeof a) =>
    Math.min(a.right, b.right) - Math.max(a.left, b.left) > 0.5 && Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 0.5;
  const longest = Math.max(...g.rows.map((r) => r.stack?.width ?? 0));
  for (const r of g.rows) {
    const where = `${what}, ${r.id}`;
    expect(r.valueClipped, `${where}: "${r.valueText}" is not cut off`).toBe(false);
    for (const part of [r.name, r.track, r.value]) {
      expect(part.left, `${where}: inside the chart`).toBeGreaterThanOrEqual(g.list.left - 0.5);
      expect(part.right, `${where}: inside the chart`).toBeLessThanOrEqual(g.list.right + 0.5);
      expect(part.right, `${where}: inside the viewport`).toBeLessThanOrEqual(g.viewport);
    }
    expect(overlaps(r.name, r.track), `${where}: the name and the bar do not overlap`).toBe(false);
    expect(overlaps(r.name, r.value), `${where}: the name and "${r.valueText}" do not overlap`).toBe(false);
    expect(overlaps(r.track, r.value), `${where}: the bar and "${r.valueText}" do not overlap`).toBe(false);
    if (r.stack) expect(r.stack.right, `${where}: the bar stays in its track`).toBeLessThanOrEqual(r.track.right + 0.5);
    // On a phone the name and value share a line, the bar the chart's
    // whole width beneath them.
    if (g.viewport <= 480) {
      expect(Math.abs(r.track.width - g.list.width), `${where}: the bar takes the whole width`).toBeLessThan(1);
      expect(r.track.top, `${where}: the bar is under its name`).toBeGreaterThanOrEqual(r.name.bottom - 0.5);
    }
  }
  // Every bar starts at the same x; the largest fills its track, or a rate
  // is drawn against 100%.
  expect(new Set(g.rows.map((r) => Math.round(r.track.left))).size, `${what}: the bars start together`).toBe(1);
  const full = scale === "largest" ? g.rows[0].track.width : g.rows[0].track.width * 0.4;
  expect(Math.abs(longest - full), `${what}: the largest bar's length`).toBeLessThan(1);
  return g.rows;
}

// expectTip checks the open details name the bar and say what is expected,
// lie inside the viewport and do not cover the bar's row: its name, bar and
// value (on a phone, its two lines).
async function expectTip(page: Page, row: Locator, title: string, ...contains: string[]) {
  const tip = page.getByTestId("chart-tip");
  await expect(tip).toBeVisible();
  await expect(tip.locator(".chart-tip-title")).toHaveText(title);
  for (const text of contains) await expect(tip.getByTestId("chart-tip-body")).toContainText(text);
  await tip.evaluate((el) => Promise.all(el.getAnimations().map((a) => a.finished)));
  const box = (await tip.boundingBox())!;
  const vp = page.viewportSize()!;
  const bar = (await row.boundingBox())!;
  expect(box.x, `details for ${title} start inside the viewport`).toBeGreaterThanOrEqual(0);
  expect(box.y, `details for ${title} are not above the viewport`).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width, `details for ${title} end inside the viewport`).toBeLessThanOrEqual(vp.width);
  expect(box.y + box.height, `details for ${title} are not below the viewport`).toBeLessThanOrEqual(vp.height);
  const beside = box.y + box.height <= bar.y + 0.5 || box.y >= bar.y + bar.height - 0.5;
  expect(beside, `details for ${title} do not cover its bar`).toBe(true);
}

async function barCenter(row: Locator) {
  const box = (await row.locator(".usage-bar-track").boundingBox())!;
  return { x: box.x + Math.min(box.width / 2, 40), y: box.y + box.height / 2 };
}

async function focusedRow(page: Page) {
  return page.evaluate(() => (document.activeElement as HTMLElement | null)?.dataset.row ?? null);
}

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

// Touch is on so a tap is a real touch; the mouse still hovers.
test.use({ hasTouch: true });

for (const width of [390, 768, 1280]) {
  for (const lang of ["en", "es", "pt"] as const) {
    test(`${width}px ${lang}: bars, legend and values fit, and hover, tap and keyboard show a bar's details`, async ({ page }) => {
      const w = WORDS[lang];
      await page.setViewportSize({ width, height: 900 });
      await mockUsage(page);
      await page.goto(`/analytics?tab=usage&lang=${lang}`);
      await expect(page.locator("html")).toHaveAttribute("lang", lang);
      await page.evaluate(() => document.fonts.ready);
      const bars = page.getByTestId("usage-bars");
      const rows = bars.getByTestId("usage-bar-row");
      await expect(rows).toHaveCount(12);

      // The legend names both tones in words, inside the viewport.
      const legend = page.getByTestId("usage-bars-legend");
      await expect(legend).toBeVisible();
      await expect(legend.locator(".usage-bars-legend-item")).toHaveText([w.tasks, w.chat]);
      const legendBox = (await legend.boundingBox())!;
      expect(legendBox.x + legendBox.width).toBeLessThanOrEqual(width);

      // Cost: alice's tasks and chat parts in two tones, the long-named
      // account all tasks, the large value and its share whole.
      let fit = await expectBarsFit(page, "cost");
      expect(fit[0].segs.map((s) => s.part)).toEqual(["task", "chat"]);
      expect(fit[0].segs[0].color).not.toBe(fit[0].segs[1].color);
      expect(fit[0].segs[0].width / fit[0].segs[1].width).toBeCloseTo(0.7 / 0.3, 0);
      expect(fit[1].segs.map((s) => s.part)).toEqual(["task"]);
      await expect(rows.nth(0).getByTestId("usage-bar-value")).toHaveText(/ · 6\d\s?%$/);
      await expect(rows.nth(11).locator(".usage-bar-name")).toHaveText(w.other);

      // Tokens and the cache hit rate lay out as well; the rate has no
      // legend and no share.
      await page.locator("#usageMeasure").selectOption("tokens");
      fit = await expectBarsFit(page, "tokens");
      expect(fit[0].segs.map((s) => s.part)).toEqual(["task", "chat"]);
      await page.locator("#usageMeasure").selectOption("cache");
      await expect(legend).toHaveCount(0);
      fit = await expectBarsFit(page, "cache", "percent");
      expect(fit.every((r) => !r.valueText.includes("·"))).toBe(true);
      await page.locator("#usageMeasure").selectOption("cost");
      await expect(legend).toBeVisible();

      // Hover: alice is up on the previous period, ranks first and has a cost
      // per work unit; bob is new.
      await bars.scrollIntoViewIfNeeded();
      let p = await barCenter(rows.nth(0));
      await page.mouse.move(p.x, p.y);
      await expectTip(page, rows.nth(0), "alice@example.com", w.change, "▲ 50", w.rank, w.perUnit);
      await expect(rows.nth(0)).toHaveAttribute("data-active", "");
      p = await barCenter(rows.nth(1));
      await page.mouse.move(p.x, p.y);
      await expectTip(page, rows.nth(1), LONG_NAME, "▼ 20");
      p = await barCenter(rows.nth(2));
      await page.mouse.move(p.x, p.y);
      await expectTip(page, rows.nth(2), "bob@example.com", w.isNew);
      // The mouse can go from the bar onto its details: along its row, then
      // straight onto them, crossing no other bar.
      const tipBox = (await page.getByTestId("chart-tip").boundingBox())!;
      const rowBox = (await rows.nth(2).boundingBox())!;
      const x = tipBox.x + 12;
      const above = tipBox.y + tipBox.height <= rowBox.y + 0.5;
      await page.mouse.move(x, p.y, { steps: 6 });
      await page.mouse.move(x, above ? tipBox.y + tipBox.height - 3 : tipBox.y + 3, { steps: 8 });
      await page.mouse.move(x, tipBox.y + tipBox.height / 2, { steps: 4 });
      await expectTip(page, rows.nth(2), "bob@example.com", w.isNew);
      await page.mouse.move(0, 0);
      await expect(page.getByTestId("chart-tip")).toBeHidden();

      // Tap: Other's details say how many rows it holds; another tap moves
      // them, a tap outside closes them.
      p = await barCenter(rows.nth(11));
      await page.touchscreen.tap(p.x, p.y);
      await expectTip(page, rows.nth(11), w.other, "3");
      p = await barCenter(rows.nth(3));
      await page.touchscreen.tap(p.x, p.y);
      await expectTip(page, rows.nth(3), "user1@example.com", w.fourth);
      const heading = (await page.locator("#usageHeading").boundingBox())!;
      await page.touchscreen.tap(heading.x + 4, heading.y + 4);
      await expect(page.getByTestId("chart-tip")).toBeHidden();
      // The legend is outside the bars too.
      p = await barCenter(rows.nth(8));
      await page.touchscreen.tap(p.x, p.y);
      await expectTip(page, rows.nth(8), "user6@example.com");
      const key = (await legend.boundingBox())!;
      await page.touchscreen.tap(key.x + 4, key.y + key.height / 2);
      await expect(page.getByTestId("chart-tip")).toBeHidden();

      // Keyboard: one tab stop, on the first bar; the up and down arrows,
      // Home and End move between bars; Escape hides the details.
      await page.getByTestId("usage-download-csv").focus();
      await page.keyboard.press("Tab");
      expect(await focusedRow(page)).toBe("b:alice@example.com");
      await expectTip(page, rows.nth(0), "alice@example.com", w.change);
      const ring = await page.evaluate(() => getComputedStyle(document.activeElement as Element).outlineStyle);
      expect(ring, "keyboard focus draws a ring").not.toBe("none");
      await page.keyboard.press("ArrowDown");
      expect(await focusedRow(page)).toBe(`b:${LONG_NAME}`);
      await expectTip(page, rows.nth(1), LONG_NAME, w.change);
      await page.keyboard.press("End");
      expect(await focusedRow(page)).toBe("other");
      await expectTip(page, rows.nth(11), w.other);
      await page.keyboard.press("ArrowUp");
      expect(await focusedRow(page)).toBe("b:user8@example.com");
      await page.keyboard.press("Escape");
      await expect(page.getByTestId("chart-tip")).toBeHidden();
      await page.keyboard.press("Home");
      await expectTip(page, rows.nth(0), "alice@example.com");
      await page.keyboard.press("Tab");
      expect(await focusedRow(page), "Tab leaves the chart").toBeNull();
      await expect(page.getByTestId("chart-tip")).toBeHidden();
    });
  }
}

test("a bar's accessible name carries its value, share and details", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await mockUsage(page);
  await page.goto("/analytics?tab=usage");
  const alice = page.getByRole("option", { name: /^alice@example\.com, 123,456\.78 credits, 6\d% of the total: / });
  await expect(alice).toHaveAttribute("aria-label", /Change up by 50% \(vs the previous \d+ days \(82,304\.52 credits\)\)/);
  await expect(alice).toHaveAttribute("aria-label", /Rank #1 of 14/);
  await expect(page.getByRole("listbox", { name: "Cost, largest first" })).toHaveAccessibleDescription("Each bar is split into tasks and chat");
});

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

    for (const width of [390, 1280]) {
      test(`${width}px: the bars, their legend and open details have no axe violations`, async ({ page }) => {
        await page.setViewportSize({ width, height: 900 });
        await mockUsage(page);
        await page.goto("/analytics?tab=usage");
        await expect(page.getByTestId("usage-bar-row")).toHaveCount(12);
        await page.getByTestId("usage-download-csv").focus();
        await page.keyboard.press("Tab");
        const tip = page.getByTestId("chart-tip");
        await expect(tip).toBeVisible();
        // Past its open animation (a fade and zoom), so the colours measured
        // are the ones that stay.
        await tip.evaluate((el) => Promise.all(el.getAnimations().map((a) => a.finished)));
        await expectNoViolations(page, ".usage-bars-chart", "[data-slot='tooltip-content']");
        await page.locator("#usageMeasure").selectOption("cache");
        await expect(page.getByTestId("usage-bars-legend")).toHaveCount(0);
        await expectNoViolations(page, ".usage-bars-chart");
      });
    }
  });
}

// The parts' tones are the deployment's bar hue at a fixed lightness
// (globals.css, an OKLCH relative colour): the browser paints what
// usageSplitContrast.test.ts measures, for fleet's palette and for a brand
// whose own colour (a light yellow) a mix toward white or black could not
// keep apart from the panel.
const TONES = {
  dark: { fleet: ["#e1e3f9", "#7677ac"], yellow: ["#ece4cf", "#8f7c42"] },
  light: { fleet: ["#2f2f4c", "#7e7eb4"], yellow: ["#3c3212", "#97834a"] },
};

async function paintedHex(part: Locator): Promise<string> {
  return part.evaluate((el) => {
    const ctx = document.createElement("canvas").getContext("2d")!;
    ctx.fillStyle = getComputedStyle(el).backgroundColor;
    ctx.fillRect(0, 0, 1, 1);
    const [r, g, b] = ctx.getImageData(0, 0, 1, 1).data;
    return `#${[r, g, b].map((c) => c.toString(16).padStart(2, "0")).join("")}`;
  });
}

function expectHexNear(actual: string, expected: string, what: string) {
  const channels = (h: string) => [1, 3, 5].map((i) => parseInt(h.slice(i, i + 2), 16));
  const off = Math.max(...channels(actual).map((c, i) => Math.abs(c - channels(expected)[i])));
  expect(off, `${what}: painted ${actual}, expected ${expected}`).toBeLessThanOrEqual(2);
}

for (const scheme of ["light", "dark"] as const) {
  test(`${scheme} theme: the tasks and chat tones are the bar's hue at a fixed lightness`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await page.setViewportSize({ width: 1280, height: 900 });
    await mockUsage(page);
    await page.goto("/analytics?tab=usage");
    const first = page.getByTestId("usage-bar-row").first();
    const task = first.locator(".usage-bar-seg.usage-split-task");
    const chat = first.locator(".usage-bar-seg.usage-split-chat");
    await expect(task).toBeVisible();
    expectHexNear(await paintedHex(task), TONES[scheme].fleet[0], "fleet's tasks tone");
    expectHexNear(await paintedHex(chat), TONES[scheme].fleet[1], "fleet's chat tone");
    // A bundle's palette arrives as the same two custom properties.
    await page.evaluate(() => {
      document.documentElement.style.setProperty("--color-primary", "#f5c518");
      document.documentElement.style.setProperty("--color-accent", "#ffd84d");
    });
    expectHexNear(await paintedHex(task), TONES[scheme].yellow[0], "a yellow brand's tasks tone");
    expectHexNear(await paintedHex(chat), TONES[scheme].yellow[1], "a yellow brand's chat tone");
  });
}

// The previous period's window: as long as the report's, ending where it
// starts, grouped the same way.
test("asks for the previous period of the same length, grouped the same way", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await mockUsage(page);
  const asked: URL[] = [];
  page.on("request", (r) => {
    const url = new URL(r.url());
    if (url.pathname.endsWith("/admin/usage") && url.searchParams.has("to")) asked.push(url);
  });
  await page.goto("/analytics?tab=usage");
  await expect(page.getByTestId("usage-bar-row")).toHaveCount(12);
  await page.locator("#usageGroupBy").selectOption("model");
  await expect.poll(() => asked.map((u) => u.searchParams.get("group_by"))).toEqual(["user", "model"]);
  for (const url of asked) {
    const from = Date.parse(url.searchParams.get("from")!);
    const to = Date.parse(url.searchParams.get("to")!);
    // "Last 30 days" runs from midnight 30 days ago until now.
    expect((to - from) / DAY_MS).toBeGreaterThanOrEqual(30);
    expect((to - from) / DAY_MS).toBeLessThan(31);
  }
  // By day or week there are no bars, and no second request.
  await page.locator("#usageGroupBy").selectOption("day");
  await expect(page.locator("svg.usage-columns")).toBeVisible();
  expect(asked).toHaveLength(2);
});
