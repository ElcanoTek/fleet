import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { mockChatBoot } from "./_mocks";
import { loginViaCookie } from "./_session";

// Every page's top bar (PageTopBar) at six widths, in English, Spanish and
// Portuguese, with the sidebar at its default width and at its widest, and
// with and without an operator's support button. The Spanish "Nueva
// patrulla" once ran past the edge of the window at 1024px: the bar let the
// side holding the buttons shrink below them, so a longer translation, a
// wider sidebar or a support button pushed them out. The buttons now keep
// their width, and when the title would not fit beside them on one line the
// bar shows them as icons alone, each named and with a tooltip.
//
// In each bar:
// - every control ends inside the bar's padding, and on screen;
// - the subtitle (Patrols) takes two lines at most, or is kept for screen
//   readers only;
// - no word of ours is cut off or split across two lines, and no button's
//   word wraps: the title and the subtitle wrap between words, and a
//   button's word is shown whole or not at all. The support button's label
//   is the operator's (a value), so it may be cut short in its box, and the
//   button's title carries it whole;
// - a control's accessible name holds the words it shows, and one whose
//   word gave way to its icon has a tooltip;
// - with room to spare (1440px, the default sidebar, English, no support
//   button), every button shows its word.

const WIDTHS = [1440, 1280, 1024, 768, 390, 320];
const LANGUAGES = ["en", "es", "pt"] as const;
const SUPPORT_LABEL = "Direct line to engineering";

type TopBarPage = { name: string; path: string; ready: (page: Page) => Promise<void> };

const PAGES: TopBarPage[] = [
  { name: "Patrols", path: "/patrols", ready: (page) => expect(page.getByTestId("patrols-new")).toBeVisible({ timeout: 15_000 }) },
  {
    name: "Background tasks",
    path: "/orchestrator",
    ready: (page) => expect(page.getByTestId("new-task-btn")).toBeVisible({ timeout: 15_000 }),
  },
  { name: "Chat", path: "/chat", ready: (page) => expect(page.getByTestId("shortcuts-button")).toBeVisible({ timeout: 15_000 }) },
  { name: "Settings", path: "/settings", ready: (page) => expect(page.getByTestId("page-top-bar")).toBeVisible({ timeout: 15_000 }) },
];

async function mockPages(page: Page, support: { on: boolean }) {
  await page.route("**/api/**", (route: Route) => route.fulfill({ json: {} }));
  await mockChatBoot(page);
  await page.route("**/api/client-config", (r: Route) =>
    r.fulfill({
      json: support.on ? { branding: { support: { label: SUPPORT_LABEL, email: "support@example.com" } } } : {},
    }),
  );
  await page.route("**/api/me", (r: Route) => r.fulfill({ json: { email: "e2e@example.com", role: "member" } }));
  await page.route("**/api/orchestrator/me", (r: Route) =>
    r.fulfill({ json: { authenticated: true, username: "e2e", role: "member" } }),
  );
  await page.route("**/api/orchestrator/tasks*", (r: Route) =>
    r.fulfill({ json: { data: [], total: 0, limit: 20, offset: 0 } }),
  );
  await page.route("**/api/projects", (r: Route) => r.fulfill({ json: { projects: [] } }));
  await page.route("**/api/conversations/order", (r: Route) => r.fulfill({ json: { orders: {} } }));
  await page.route("**/api/sidebar", (r: Route) => r.fulfill({ json: { layout: null, workspace_default: null } }));
  await page.route("**/api/memories", (r: Route) => r.fulfill({ json: { memories: [] } }));
  await page.route("**/api/patrols", (r: Route) => r.fulfill({ json: { patrols: [] } }));
}

// Everything wrong with the top bar on screen, each said once.
async function topBarProblems(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const out: string[] = [];
    const bar = document.querySelector<HTMLElement>('[data-testid="page-top-bar"]');
    if (!bar) return ["the top bar is not on the page"];
    const vw = document.documentElement.clientWidth;
    const style = getComputedStyle(bar);
    const barBox = bar.getBoundingClientRect();
    const inner = {
      left: barBox.left + parseFloat(style.borderLeftWidth) + parseFloat(style.paddingLeft),
      right: barBox.right - parseFloat(style.borderRightWidth) - parseFloat(style.paddingRight),
    };
    const shown = (el: Element) => {
      if (!el.checkVisibility({ checkVisibilityCSS: true })) return false;
      const box = el.getBoundingClientRect();
      return box.width > 0 && box.height > 0;
    };
    const describe = (el: Element) => {
      const id = el.getAttribute("data-testid");
      const text = ((el as HTMLElement).innerText ?? "").trim().replace(/\s+/g, " ").slice(0, 40);
      return `${el.tagName.toLowerCase()}${id ? `[${id}]` : ""} "${text || el.getAttribute("aria-label") || ""}"`;
    };
    const norm = (s: string | null | undefined) => (s ?? "").replace(/\s+/g, " ").trim().toLowerCase();
    // Text kept for screen readers only (a 1px box) is not on screen.
    const offScreen = (el: Element) => {
      for (let up: Element | null = el; up && bar.contains(up); up = up.parentElement) {
        const box = up.getBoundingClientRect();
        if (box.width <= 1 && box.height <= 1) return true;
      }
      return false;
    };
    const support = bar.querySelector<HTMLElement>('[data-testid="support-contact-button"]');

    for (const control of Array.from(bar.querySelectorAll<HTMLElement>("button, a[href]")).filter(shown)) {
      const box = control.getBoundingClientRect();
      if (box.left < inner.left - 1 || box.right > inner.right + 1) {
        out.push(`${describe(control)} spans ${Math.round(box.left)}–${Math.round(box.right)}, past the bar's ${Math.round(inner.left)}–${Math.round(inner.right)}`);
      } else if (box.right > vw + 1) {
        out.push(`${describe(control)} ends at ${Math.round(box.right)}, past the ${vw}px window`);
      }
      const visible = norm(control.innerText);
      const name = norm(control.getAttribute("aria-label")) || visible;
      if (!name) out.push(`${describe(control)} has no accessible name`);
      if (visible && !name.includes(visible) && control !== support) {
        out.push(`${describe(control)} shows "${visible}" but is named "${name}"`);
      }
      if (control === support && visible && !name.includes(visible) && norm(control.title) !== visible) {
        out.push(`the support button shows "${visible}" but is named "${name}"`);
      }
      // A button whose word gave way (it has one, out of sight) is named by
      // a tooltip too. An icon that never has a word (the menu) is not asked.
      const tip = control.getAttribute("data-tip-bottom") ?? control.getAttribute("title");
      if (!visible && norm(control.textContent) && !norm(tip)) {
        out.push(`${describe(control)} shows its icon alone with no tooltip`);
      }
    }

    // The subtitle, where it shows, in two lines at most.
    for (const line of Array.from(bar.querySelectorAll<HTMLElement>("h1 + p")).filter((p) => shown(p) && !offScreen(p))) {
      const height = parseFloat(getComputedStyle(line).lineHeight);
      const lines = Math.round(line.getBoundingClientRect().height / height);
      if (lines > 2) out.push(`the subtitle takes ${lines} lines`);
    }

    // Words of ours: whole, on one line, and inside every box that clips them.
    const walker = document.createTreeWalker(bar, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const parent = node.parentElement;
      if (!parent || !shown(parent) || offScreen(parent)) continue;
      const text = node.textContent ?? "";
      if (!text.trim()) continue;
      const inButton = parent.closest("button, a[href]");
      const value = !!support && support.contains(parent) && norm(text) === norm(support.title);
      let clip: HTMLElement | null = null;
      // Only a box inside the bar: the window's edge is the bar's padding check.
      for (let up: HTMLElement | null = parent; up && bar.contains(up); up = up.parentElement) {
        const overflow = getComputedStyle(up).overflowX;
        if (overflow === "hidden" || overflow === "clip") {
          clip = up;
          break;
        }
      }
      if (clip && clip.scrollWidth > clip.clientWidth + 1 && !value) {
        out.push(`"${text.trim().slice(0, 40)}" is cut short in ${describe(clip)}`);
      }
      const range = document.createRange();
      range.selectNodeContents(node);
      const lines = new Set(Array.from(range.getClientRects()).filter((r) => r.width > 0).map((r) => Math.round(r.top)));
      if (inButton && lines.size > 1) out.push(`the words "${text.trim()}" in ${describe(inButton)} wrap onto ${lines.size} lines`);
      for (const match of text.matchAll(/[^\s\-‐–—/]+/g)) {
        range.setStart(node, match.index);
        range.setEnd(node, match.index + match[0].length);
        const rects = Array.from(range.getClientRects()).filter((r) => r.width > 0);
        if (new Set(rects.map((r) => Math.round(r.top))).size > 1) {
          out.push(`the word "${match[0]}" in ${describe(parent)} is split across lines`);
        }
        if (value) continue;
        if (rects.some((r) => r.left < inner.left - 1 || r.right > inner.right + 1)) {
          out.push(`the word "${match[0]}" in ${describe(parent)} runs past the bar's padding`);
        } else if (clip) {
          const edge = clip.getBoundingClientRect();
          const left = edge.left + clip.clientLeft;
          if (rects.some((r) => r.left < left - 1 || r.right > left + clip.clientWidth + 1)) {
            out.push(`the word "${match[0]}" in ${describe(parent)} is cut off by ${describe(clip)}`);
          }
        }
      }
    }
    return out;
  });
}

// One width after another, widest first: once the window is 900px or narrower
// the sidebar collapses to its icon strip and stays so until it is opened.
// A problem is measured again after a short wait, so a sidebar still sliding
// shut is not counted.
async function measure(page: Page, label: string, problems: string[]) {
  for (const width of WIDTHS) {
    await page.setViewportSize({ width, height: width < 640 ? 844 : 900 });
    let found = await topBarProblems(page);
    if (found.length > 0) {
      await page.waitForTimeout(400);
      found = await topBarProblems(page);
    }
    problems.push(...found.map((p) => `${label} at ${width}px: ${p}`));
  }
}

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

for (const target of PAGES) {
  for (const lang of LANGUAGES) {
    test(`${target.name}, ${lang}: the top bar fits at every width`, async ({ page }) => {
      const support = { on: false };
      await mockPages(page, support);
      const problems: string[] = [];
      // The bar measures itself as it resizes; that must never leave the
      // browser a resize it could not deliver.
      const loops: string[] = [];
      page.on("pageerror", (e) => {
        if (/ResizeObserver/.test(e.message)) loops.push(e.message);
      });
      page.on("console", (m) => {
        if (m.type() === "error" && /ResizeObserver/.test(m.text())) loops.push(m.text());
      });

      await page.setViewportSize({ width: WIDTHS[0], height: 900 });
      await page.goto(`${target.path}?lang=${lang}`);
      await target.ready(page);
      await page.evaluate(() => document.fonts.ready);
      if (lang === "en") {
        // Room to spare: no button gives up its word.
        await expect(page.getByTestId("page-top-bar")).not.toHaveAttribute("data-compact");
      }
      await measure(page, "default sidebar", problems);

      // The widest sidebar (45% of the window at 1024px) and a support button.
      support.on = true;
      await page.evaluate(() => window.localStorage.setItem("rail-width", "480"));
      await page.setViewportSize({ width: WIDTHS[0], height: 900 });
      await page.goto(`${target.path}?lang=${lang}`);
      await target.ready(page);
      await expect(page.getByTestId("support-contact-button")).toBeVisible();
      await page.evaluate(() => document.fonts.ready);
      await measure(page, "widest sidebar with a support button", problems);

      expect(problems).toEqual([]);
      expect(loops).toEqual([]);
    });
  }
}
