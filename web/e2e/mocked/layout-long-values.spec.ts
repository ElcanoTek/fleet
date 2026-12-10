import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { mockChatBoot, mockShellBasics } from "./_mocks";
import { loginViaCookie } from "./_session";

// A name nobody trimmed must not widen the screen. Each of these screens once
// did exactly that, one at a time, when a single value had no space to break
// at: the row's grid grew to fit the word and took the page with it. The fix is
// the four stylesheet defaults in globals.css (the @layer base block that
// starts with `:where(.grid)`); this spec is the check that they still hold on
// a phone and on a desktop. When you add a screen that shows a value that
// comes from data, add it here.

const TOKEN =
  "AVeryLongUnbrokenIdentifierWithoutAnySpacesThatKeepsGoingAndGoingAndGoingUntilItIsWiderThanAnyCardOrColumn";

const WIDTHS = [
  { name: "small phone", width: 320, height: 640 },
  { name: "phone", width: 390, height: 844 },
  { name: "tablet", width: 768, height: 900 },
  { name: "desktop", width: 1280, height: 800 },
];

// Everything on screen must end inside the window, unless it sits in a region
// that scrolls sideways on purpose (a table, a code block) or is clipped by
// one. Returns a description of each element that does not.
async function sidewaysOverflow(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const out: string[] = [];
    const vw = document.documentElement.clientWidth;
    if (document.documentElement.scrollWidth > vw + 1) {
      out.push(`the page scrolls sideways (${document.documentElement.scrollWidth} > ${vw})`);
    }
    for (const el of Array.from(document.body.querySelectorAll<HTMLElement>("*"))) {
      const box = el.getBoundingClientRect();
      if (box.width === 0 || box.height === 0 || box.right <= vw + 1) continue;
      let contained = false;
      for (let up = el.parentElement; up && up !== document.body; up = up.parentElement) {
        const style = getComputedStyle(up);
        if (style.overflowX !== "visible" || style.position === "fixed") {
          contained = up.getBoundingClientRect().right <= vw + 1;
          break;
        }
      }
      if (contained) continue;
      out.push(`${el.tagName.toLowerCase()}.${String(el.className).slice(0, 60)} ends at ${Math.round(box.right)} of ${vw}`);
      if (out.length >= 8) break;
    }
    return out;
  });
}

// A container that was not meant to scroll sideways but now does, because one
// of its rows grew wider than it.
async function pannedContainers(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const out: string[] = [];
    for (const el of Array.from(document.querySelectorAll<HTMLElement>("main, main *, aside, aside *, [role='dialog'] *"))) {
      if (el.scrollWidth <= el.clientWidth + 1 || el.clientWidth === 0) continue;
      const style = getComputedStyle(el);
      if (style.overflowX !== "auto" && style.overflowX !== "scroll") continue;
      // The box that wraps a table, and a code block itself, scroll sideways
      // by design. A page that merely contains one somewhere does not.
      if (el.matches("pre") || el.closest("pre, table") || el.querySelector(":scope > table, :scope > pre")) continue;
      out.push(`${el.tagName.toLowerCase()}.${String(el.className).slice(0, 60)} scrolls sideways by ${el.scrollWidth - el.clientWidth}px`);
    }
    return out;
  });
}

// A button, link or field pushed out of a box that clips its overflow: the
// page still "fits", but the control cannot be seen or pressed.
async function clippedControls(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const out: string[] = [];
    const controls = document.querySelectorAll<HTMLElement>(
      "main button, main a[href], main input, main select, main textarea, [role='dialog'] button",
    );
    for (const el of Array.from(controls)) {
      if (!el.checkVisibility({ checkVisibilityCSS: true })) continue;
      const box = el.getBoundingClientRect();
      if (box.width === 0) continue;
      for (let up = el.parentElement; up && up !== document.body; up = up.parentElement) {
        const overflow = getComputedStyle(up).overflowX;
        if (overflow === "visible") continue;
        // A box that scrolls sideways shows the control when scrolled.
        if (overflow !== "hidden" && overflow !== "clip") break;
        const edge = up.getBoundingClientRect().right;
        if (box.right > edge + 1) {
          out.push(`${el.tagName.toLowerCase()} "${(el.innerText || el.getAttribute("aria-label") || "").slice(0, 30)}" is cut off by ${Math.round(box.right - edge)}px`);
        }
        break;
      }
    }
    return out;
  });
}

// Polled, because a drawer or a rail that is still sliding open is briefly
// wider than its box. A layout that really does not fit never settles, and
// still fails when the time runs out.
async function expectFits(page: Page) {
  await expect
    .poll(
      async () => [
        ...(await sidewaysOverflow(page)),
        ...(await pannedContainers(page)),
        ...(await clippedControls(page)),
      ],
      { timeout: 5_000 },
    )
    .toEqual([]);
}

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

for (const vp of WIDTHS) {
  test.describe(`long values at ${vp.name} width`, () => {
    test.use({ viewport: { width: vp.width, height: vp.height } });

    test("System checks: a long check name and a long fix command", async ({ page }) => {
      await mockShellBasics(page, { admin: true });
      await page.route("**/api/admin/doctor**", (r: Route) =>
        r.fulfill({
          json: {
            generated_at: "2026-07-22T12:00:00Z",
            duration_ms: 850,
            deep: false,
            healthy: false,
            summary: { ok: 1, warn: 0, fail: 1, skip: 0 },
            checks: [
              { name: `unit ${TOKEN}`, status: "ok", detail: `reachable via ${TOKEN}` },
              { name: `disk: ${TOKEN}`, status: "fail", detail: TOKEN, fix: `sudo fleet cleanup --path=/var/lib/${TOKEN}` },
            ],
          },
        }),
      );
      await page.goto("/settings/admin/doctor");
      await expect(page.getByText(`unit ${TOKEN}`)).toBeVisible();
      await expectFits(page);
    });

    test("Prompt library: a long prompt name, owner and description", async ({ page }) => {
      await page.route("**/api/**", (route: Route) => route.fulfill({ json: {} }));
      await mockShellBasics(page);
      await page.route("**/api/orchestrator/prompts", (r: Route) =>
        r.fulfill({
          json: [
            {
              id: "p1",
              name: `Weekly_${TOKEN}`,
              description: TOKEN,
              content: `Summarise ${TOKEN}`,
              source: "workspace",
              visibility: "workspace",
              read_only: false,
              owned_by_caller: true,
              owner_username: `owner.${TOKEN}@example.com`,
            },
            {
              id: "p2",
              name: `Deploy_${TOKEN}`,
              description: TOKEN,
              content: TOKEN,
              source: "git",
              visibility: "workspace",
              read_only: true,
              owned_by_caller: false,
              path: `prompts/${TOKEN}.yaml`,
            },
          ],
        }),
      );
      await page.goto("/settings/prompts");
      await expect(page.getByText(`Weekly_${TOKEN}`).first()).toBeVisible();
      await expectFits(page);
    });

    test("Personas: a long persona name, with a proposed edit to another", async ({ page }) => {
      await page.route("**/api/**", (route: Route) => route.fulfill({ json: {} }));
      await mockShellBasics(page);
      const persona = {
        id: "p1",
        name: `twin-${TOKEN}`,
        ref: `user:twin-${TOKEN}`,
        display_name: `Twin_${TOKEN}`,
        description: TOKEN,
        instructions: `Lead with ${TOKEN}`,
        base_persona: "",
        kind: "twin",
        autonomy: "advise",
        status: "active",
        patrols: [{ title: `Briefing_${TOKEN}`, cron: "0 8 * * 1-5", timezone: "UTC", prompt: TOKEN }],
      };
      await page.route("**/api/user-personas", (r: Route) =>
        r.fulfill({
          json: {
            personas: [
              persona,
              { ...persona, id: "p2", name: "deal-watch", display_name: "Deal Watch", status: "proposed", replaces_name: `twin-${TOKEN}` },
            ],
            workspace_personas: ["assistant"],
            default: "assistant",
          },
        }),
      );
      await page.goto("/settings/personas");
      await expect(page.getByText(`Twin_${TOKEN}`).first()).toBeVisible();
      await expectFits(page);
    });

    test("Chat: a long chat title in the sidebar", async ({ page }) => {
      await mockChatBoot(page, {
        conversations: [
          { id: "c1", title: `Report_${TOKEN}` },
          { id: "c2", title: `Second ${TOKEN}`, labels: [`label-${TOKEN}`] },
        ],
      });
      await page.goto("/chat");
      await expect(page.getByRole("textbox").first()).toBeVisible({ timeout: 20_000 });
      const title = page.getByText(`Report_${TOKEN}`).first();
      // The list arrives after the composer; wait for the row before asking
      // whether it is on screen.
      await expect(title).toBeAttached({ timeout: 15_000 });
      if (!(await title.isVisible())) {
        // Below lg the chat list is a drawer; open it so its rows are laid out.
        await page.getByRole("button", { name: /open sidebar|expand sidebar/i }).first().click();
      }
      await expect(page.getByText(`Report_${TOKEN}`).first()).toBeVisible();
      await expectFits(page);
    });
  });
}

/* ── The Patrol Launchpad ─────────────────────────────────────────────── */

// The Launchpad is a dialog, so the checks above see only part of it: its body
// scrolls on its own, and its launch screens clip whatever does not fit, so a
// name too long for its line widens a card or is cut off on both sides without
// the page ever scrolling. Every step and every launch screen is measured here
// in the three languages, with ordinary values and with the longest a person
// can type or a server can send: every box ends inside each box that holds it
// and on screen, no text runs out of a box that shows it, and no word of ours
// is cut off or broken across two lines (a value may be cut short where its
// box truncates it, or broken to fit). Five widths: three phones, 640px (the
// sm breakpoint, where the step names show) and 768px, where the dialog
// reaches its widest (46rem), so a wider screen lays it out the same. The
// light scheme only: the dark one changes colours, not sizes.

const LAUNCHPAD_WIDTHS = [320, 360, 390, 640, 768];
const LAUNCHPAD_LANGUAGES = ["en", "es", "pt"] as const;
type LaunchpadLanguage = (typeof LAUNCHPAD_LANGUAGES)[number];
// The name field takes 80 characters, and a snake_case name has no place to
// break. Capitals, so it is wider than the dialog at every width.
const PATROL_NAME = "WEEKLY_MEDIA_WATCH_".repeat(5).slice(0, 80);
const LONG_ZONE = "America/Argentina/ComodRivadavia";
const LONG_PERSONA = "Jordan's digital twin for programmatic deal desk escalations, weekend pacing and renewals";
const LAUNCHPAD_EMAIL = "e2e@example.com";
const PROGRESS_ITEM = `fleet.launchpad.v1:${LAUNCHPAD_EMAIL}`;

// Progress as the wizard saves it, with every field at its longest.
function longProgress(over: Record<string, unknown> = {}) {
  return {
    step: "why",
    selected: null,
    persona: "user:twin",
    goals: ["deals", "spend", "reports", "inbox"],
    notes: `Pay extra attention to ${TOKEN} and tell me when a client email waits a day.`,
    mode: "suggest",
    cron: "15 7 * * 1-5",
    timezone: LONG_ZONE,
    title: PATROL_NAME,
    prompt: `Each run, open ${TOKEN} and check every deal.\n\n${"Report what changed, what it means and what to do next. ".repeat(12)}`,
    titleEdited: true,
    promptEdited: true,
    // Not the template the plan makes now, so the "you changed the plan"
    // notice shows too.
    promptBasis: "an older plan",
    summary: `Watches ${TOKEN} every weekday morning and reports what needs you.`,
    memoriesAdded: 3,
    ...over,
  };
}

type LaunchpadServer = {
  long: boolean;
  // How many schedule requests are refused before one is accepted.
  scheduleRefusals?: number;
  // The rollback finds messages in the chat, so the chat is kept.
  chatUsed?: boolean;
  // The first check is refused once the patrol is armed.
  runNowRefused?: boolean;
  // The tools and memories cannot be read.
  readsFail?: boolean;
  // The account is read-only: the wizard stops on its first step.
  viewer?: boolean;
};

async function mockLaunchpad(page: Page, server: LaunchpadServer) {
  const long = server.long;
  let refusals = server.scheduleRefusals ?? 0;
  await page.route("**/api/**", (route: Route) => route.fulfill({ json: {} }));
  await mockShellBasics(page, { email: LAUNCHPAD_EMAIL });
  await page.route("**/api/me", (r: Route) =>
    r.fulfill({ json: { email: LAUNCHPAD_EMAIL, role: server.viewer ? "viewer" : "member" } }),
  );
  await page.route("**/api/patrols", (r: Route) => r.fulfill({ json: { patrols: [] } }));
  await page.route("**/api/sidebar", (r: Route) => r.fulfill({ json: { layout: null, workspace_default: null } }));
  await page.route("**/api/conversations/order", (r: Route) => r.fulfill({ json: { orders: {} } }));
  await page.route("**/api/projects", (r: Route) => r.fulfill({ json: { projects: [] } }));
  const servers = long
    ? [
        { name: "gmail", display_name: `Gmail_${TOKEN}`, description: `Read and search ${TOKEN}`, enabled: true, tools: [], tool_count: 3 },
        { name: "dealdesk", display_name: `Deal Desk ${TOKEN}`, description: TOKEN, enabled: false, tools: [], tool_count: 5 },
        { name: "always", display_name: `Reporting_${TOKEN}`, description: TOKEN, always_on: true, tools: [], tool_count: 2 },
        { name: "trade", display_name: `Trade_Desk_${TOKEN}`, description: TOKEN, status: "needs_setup", tools: [], tool_count: 0 },
      ]
    : [
        { name: "gmail", display_name: "Gmail", description: "Read and search mail", enabled: true, tools: [], tool_count: 3 },
        { name: "dealdesk", display_name: "Deal Desk", description: "PMP deal management", enabled: false, tools: [], tool_count: 5 },
        { name: "trade", display_name: "Trade Desk", description: "DSP campaigns", status: "needs_setup", tools: [], tool_count: 0 },
      ];
  const memories = long
    ? [
        { id: "m0", content: `Report money in EUR, never ${TOKEN}.`, pinned: true },
        { id: "m1", content: TOKEN, pinned: true },
      ]
    : [{ id: "m0", content: "Report money in EUR." }];
  const failedRead = (r: Route) =>
    r.fulfill({ status: 503, contentType: "text/plain", body: `the connector registry ${TOKEN} is not answering` });
  await page.route("**/api/mcp-servers", (r: Route) => (server.readsFail ? failedRead(r) : r.fulfill({ json: { servers } })));
  await page.route("**/api/memories", (r: Route) => (server.readsFail ? failedRead(r) : r.fulfill({ json: { memories } })));
  await page.route("**/api/personas", (r: Route) =>
    r.fulfill({
      json: {
        personas: ["assistant", "trader"],
        default: "assistant",
        user_personas: long ? [{ ref: "user:twin", display_name: LONG_PERSONA }] : [],
      },
    }),
  );
  await page.route(
    (url) => url.pathname === "/api/conversations",
    (r: Route) =>
      r.request().method() === "POST" ? r.fulfill({ json: { id: "conv-9" } }) : r.fulfill({ json: { conversations: [] } }),
  );
  await page.route(
    (url) => url.pathname.startsWith("/api/conversations/conv-9"),
    (r: Route) => {
      const path = new URL(r.request().url()).pathname;
      const method = r.request().method();
      const schedules = server.chatUsed ? [{ id: "s-1", kind: "patrol", status: "active" }] : [];
      if (method === "GET" && path === "/api/conversations/conv-9") {
        return r.fulfill({
          json: {
            conversation: { id: "conv-9", title: long ? PATROL_NAME : "Inbox patrol" },
            history: server.chatUsed ? [{ role: "user", content: "hello" }] : [],
            schedules,
          },
        });
      }
      // A rollback reads the chat's live patrols and timers from their own
      // route; an answer without the list counts as unread, and keeps the chat.
      if (method === "GET" && path === "/api/conversations/conv-9/schedules") return r.fulfill({ json: { schedules } });
      if (method === "POST" && path.endsWith("/schedules")) {
        if (refusals > 0) {
          refusals--;
          return r.fulfill({
            status: 400,
            contentType: "text/plain",
            body: `invalid chat schedule: ${LONG_ZONE} could not be loaded on this server (${TOKEN})`,
          });
        }
        return r.fulfill({ json: { schedule: { id: "s-1" } } });
      }
      if (method === "POST" && path.endsWith("/run-now") && server.runNowRefused) {
        return r.fulfill({ status: 409, contentType: "text/plain", body: `the patrol queue is full (${TOKEN})` });
      }
      return r.fulfill({ json: {} });
    },
  );
}

async function openLaunchpad(page: Page, lang: LaunchpadLanguage, storage: Record<string, unknown> = {}) {
  await page.addInitScript((items) => {
    for (const [key, value] of Object.entries(items)) window.sessionStorage.setItem(key, JSON.stringify(value));
  }, storage);
  await page.goto(`/help?launchpad=1&lang=${lang}`);
  const dialog = page.getByTestId("patrol-launchpad");
  await expect(dialog).toBeVisible({ timeout: 15_000 });
  await expect.poll(() => dialog.evaluate((el) => getComputedStyle(el).opacity)).toBe("1");
  return dialog;
}

// Four kinds of problem, each reported where it starts. A box that sticks
// out: one that does not end inside each box holding it (up to the dialog), or
// not on screen; it is reported once, not again for everything inside it. A
// word of ours broken across two lines, or cut off by a box that clips its
// content (truncate, overflow-hidden), with or without an ellipsis (below).
// And a box whose content runs out of it, or that scrolls sideways, where
// nothing inside it is already reported: text runs out of a box without being
// a box of its own. A box that clips is not counted there, since a value it
// cuts short is cut on purpose, and neither is a field (its text scrolls
// inside it).
async function launchpadOverflow(page: Page): Promise<string[]> {
  return page.evaluate((values) => {
    const panel = document.querySelector<HTMLElement>('[data-testid="patrol-launchpad"]');
    if (!panel) return ["the Launchpad is not open"];
    const out: string[] = [];
    const vw = document.documentElement.clientWidth;
    if (document.documentElement.scrollWidth > vw + 1) {
      out.push(`the page scrolls sideways (${document.documentElement.scrollWidth} > ${vw})`);
    }
    const describe = (el: Element) => {
      const id = el.getAttribute("data-testid");
      const text = (el.textContent ?? "").trim().replace(/\s+/g, " ").slice(0, 40);
      return `${el.tagName.toLowerCase()}${id ? `[${id}]` : ""} "${text}"`;
    };
    const all = [panel, ...Array.from(panel.querySelectorAll("*"))].filter((el) => {
      if (!el.checkVisibility({ checkVisibilityCSS: true })) return false;
      const box = el.getBoundingClientRect();
      return box.width > 0 && box.height > 0;
    });
    const reported: Element[] = [];
    for (const el of all) {
      if (reported.some((r) => r.contains(el))) continue;
      const box = el.getBoundingClientRect();
      if (box.left < -1 || box.right > vw + 1) {
        out.push(`${describe(el)} spans ${Math.round(box.left)}–${Math.round(box.right)} of a ${vw}px screen`);
        reported.push(el);
        continue;
      }
      for (let outer = el.parentElement; outer && el !== panel; outer = outer.parentElement) {
        const display = getComputedStyle(outer).display;
        if (display !== "inline" && display !== "contents") {
          const edge = outer.getBoundingClientRect();
          const past = Math.max(edge.left - box.left, box.right - edge.right);
          if (past > 1) {
            out.push(`${describe(el)} sticks out of ${describe(outer)} by ${Math.round(past)}px`);
            reported.push(el);
            break;
          }
        }
        if (outer === panel) break;
      }
    }
    // A word of ours split across two lines, or cut off: a label too narrow
    // for its word breaks inside it rather than run out of its box, and in a
    // box that clips (truncate) it is cut short, with no ellipsis when the box
    // is a flex row. A line may still break after a hyphen, dash or slash, and
    // a value (a name, a zone, a token, or any word over 30 characters) may
    // break or be cut anywhere. Text for screen readers only is left out.
    const walker = document.createTreeWalker(panel, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const parent = node.parentElement;
      if (!parent || !parent.checkVisibility({ checkVisibilityCSS: true }) || parent.closest("textarea, select, option, .sr-only")) continue;
      let clip: HTMLElement | null = null;
      for (let outer: HTMLElement | null = parent; outer; outer = outer.parentElement) {
        const overflow = getComputedStyle(outer).overflowX;
        if (overflow === "hidden" || overflow === "clip") {
          clip = outer;
          break;
        }
        if (outer === panel) break;
      }
      const edge = clip?.getBoundingClientRect();
      const left = clip && edge ? edge.left + clip.clientLeft : 0;
      const right = clip ? left + clip.clientWidth : 0;
      for (const match of (node.textContent ?? "").matchAll(/[^\s\-‐–—/]+/g)) {
        if (match[0].length > 30 || values.some((v) => v.includes(match[0]))) continue;
        const range = document.createRange();
        range.setStart(node, match.index);
        range.setEnd(node, match.index + match[0].length);
        const rects = Array.from(range.getClientRects());
        const tops = new Set(rects.map((r) => Math.round(r.top)));
        if (tops.size > 1) out.push(`the word "${match[0]}" in ${describe(parent)} is split across lines`);
        if (clip && rects.some((r) => r.left < left - 1 || r.right > right + 1)) {
          out.push(`the word "${match[0]}" in ${describe(parent)} is cut off by ${describe(clip)}`);
        }
      }
    }
    for (const el of all.reverse()) {
      if (!(el instanceof HTMLElement) || el.matches("input, textarea, select")) continue;
      if (el.scrollWidth <= el.clientWidth + 1) continue;
      const overflow = getComputedStyle(el).overflowX;
      if (overflow !== "visible" && overflow !== "auto" && overflow !== "scroll") continue;
      if (reported.some((r) => el.contains(r))) continue;
      out.push(`${describe(el)} holds ${el.scrollWidth - el.clientWidth}px more than its ${el.clientWidth}px`);
      reported.push(el);
    }
    return out;
  }, [TOKEN, PATROL_NAME, LONG_ZONE, LONG_PERSONA]);
}

// Measures the screen on show at every width, once the fonts have loaded (a
// fallback font has other widths). A problem is re-measured once after a
// short wait, so a box still settling after the resize is not counted.
async function measureLaunchpad(page: Page, screen: string, lang: LaunchpadLanguage, problems: string[]) {
  await page.evaluate(() => document.fonts.ready);
  for (const width of LAUNCHPAD_WIDTHS) {
    await page.setViewportSize({ width, height: width < 640 ? 844 : 900 });
    let found = await launchpadOverflow(page);
    if (found.length > 0) {
      await page.waitForTimeout(300);
      found = await launchpadOverflow(page);
    }
    problems.push(...found.map((p) => `${screen} at ${width}px, ${lang}: ${p}`));
  }
}

const WIZARD_STEPS = ["why", "welcome", "tools", "rules", "watch", "schedule", "launch"];

test.describe("Patrol Launchpad", () => {
  test.use({ reducedMotion: "reduce", colorScheme: "light" });

  for (const lang of LAUNCHPAD_LANGUAGES) {
    test(`${lang}: ordinary values fit every step and the launched patrol`, async ({ page }) => {
      await mockLaunchpad(page, { long: false });
      const dialog = await openLaunchpad(page, lang);
      const problems: string[] = [];
      for (const step of WIZARD_STEPS) {
        await expect(dialog.getByTestId(`launchpad-step-${step}`)).toBeVisible();
        if (step === "watch") await dialog.getByTestId("launchpad-goal-inbox").click();
        await measureLaunchpad(page, step, lang, problems);
        if (step !== "launch") await dialog.getByTestId("launchpad-next").click();
      }
      await dialog.getByTestId("launchpad-launch").click();
      await expect(dialog.getByTestId("launchpad-done")).toBeVisible();
      await measureLaunchpad(page, "launched", lang, problems);
      expect(problems).toEqual([]);
    });

    test(`${lang}: the read-only notice fits`, async ({ page }) => {
      await mockLaunchpad(page, { long: false, viewer: true });
      const dialog = await openLaunchpad(page, lang);
      const problems: string[] = [];
      await expect(dialog.getByTestId("launchpad-readonly")).toBeVisible();
      await measureLaunchpad(page, "read-only", lang, problems);
      expect(problems).toEqual([]);
    });

    test(`${lang}: long values fit every step, a refused launch, the refused schedule and the launched patrol`, async ({ page }) => {
      await mockLaunchpad(page, { long: true, scheduleRefusals: 1, runNowRefused: true });
      const dialog = await openLaunchpad(page, lang, { [PROGRESS_ITEM]: longProgress() });
      const problems: string[] = [];
      for (const step of WIZARD_STEPS) {
        await expect(dialog.getByTestId(`launchpad-step-${step}`)).toBeVisible();
        await measureLaunchpad(page, step, lang, problems);
        if (step !== "launch") await dialog.getByTestId("launchpad-next").click();
      }
      await expect(dialog.getByTestId("launchpad-prompt-stale")).toBeVisible();
      await expect(dialog.getByTestId("launchpad-ai-summary")).toBeVisible();

      // The server refuses the schedule: the error screen, then Back to the
      // plan, which lands on Rhythm with the server's reason.
      await dialog.getByTestId("launchpad-launch").click();
      const backToPlan = dialog.getByTestId("launchpad-back-to-plan");
      await expect(backToPlan).toBeVisible();
      await measureLaunchpad(page, "refused launch", lang, problems);
      await backToPlan.click();
      await expect(dialog.getByTestId("launchpad-schedule-refusal")).toBeVisible();
      await measureLaunchpad(page, "refused schedule", lang, problems);

      // Launched, with a first check the server could not start.
      await dialog.getByTestId("launchpad-next").click();
      await dialog.getByTestId("launchpad-launch").click();
      await expect(dialog.getByTestId("launchpad-first-run-refused")).toBeVisible();
      await measureLaunchpad(page, "launched", lang, problems);
      expect(problems).toEqual([]);
    });

    test(`${lang}: long values fit every step when the tools and memories could not be read`, async ({ page }) => {
      await mockLaunchpad(page, { long: true, readsFail: true });
      const dialog = await openLaunchpad(page, lang, { [PROGRESS_ITEM]: longProgress({ step: "welcome" }) });
      const problems: string[] = [];
      for (const step of WIZARD_STEPS.slice(1)) {
        await expect(dialog.getByTestId(`launchpad-step-${step}`)).toBeVisible();
        await measureLaunchpad(page, `${step} (reads failed)`, lang, problems);
        if (step !== "launch") await dialog.getByTestId("launchpad-next").click();
      }
      await expect(dialog.getByTestId("launchpad-memories-failed")).toBeVisible();
      await expect(dialog.getByTestId("launchpad-draft-tools-failed")).toBeVisible();
      expect(problems).toEqual([]);
    });

    test(`${lang}: long values fit a launch left unfinished and a chat that was kept`, async ({ page }) => {
      await mockLaunchpad(page, { long: true, chatUsed: true });
      const dialog = await openLaunchpad(page, lang, {
        [PROGRESS_ITEM]: longProgress({ step: "launch" }),
        [`${PROGRESS_ITEM}:recovery`]: { conversationId: "conv-9", scheduleId: "s-1" },
      });
      const problems: string[] = [];
      const backToPlan = dialog.getByTestId("launchpad-back-to-plan");
      await expect(backToPlan).toBeVisible();
      await measureLaunchpad(page, "unfinished launch", lang, problems);
      await backToPlan.click();
      await expect(dialog.getByRole("alert")).toContainText(PATROL_NAME);
      await measureLaunchpad(page, "kept chat", lang, problems);
      expect(problems).toEqual([]);
    });

    test(`${lang}: long values fit a saved schedule the server would refuse`, async ({ page }) => {
      await mockLaunchpad(page, { long: true });
      const zone = `Mars/${TOKEN}`;
      const dialog = await openLaunchpad(page, lang, { [PROGRESS_ITEM]: longProgress({ step: "launch", timezone: zone }) });
      const problems: string[] = [];
      await expect(dialog.getByRole("alert").filter({ hasText: zone })).toBeVisible();
      await measureLaunchpad(page, "schedule problem on Launch", lang, problems);
      await dialog.getByTestId("launchpad-back").click();
      await expect(dialog.getByTestId("launchpad-step-schedule")).toBeVisible();
      await measureLaunchpad(page, "schedule problem on Rhythm", lang, problems);
      expect(problems).toEqual([]);
    });
  }
});
