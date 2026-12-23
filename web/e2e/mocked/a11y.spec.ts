import { test, expect, type Page, type Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

// Automated accessibility checks (the Elcano frontend standard asks for
// Playwright + axe wherever a browser suite exists). axe runs the WCAG 2.x A
// and AA rule sets against the rendered page — the real SPA served by the Go
// gateway — in both colour schemes, because contrast is a per-theme property.
//
// It also runs axe's rules for the page's structure, which axe files under
// "best-practice" rather than WCAG: one main and at most one banner and one
// contentinfo; the banner, contentinfo, main and complementary landmarks not
// inside another landmark; each landmark told apart by its name; nothing
// outside a landmark; an h1; and no heading level skipped. A dialog is part
// of the page it opens over, so the dialogs here are checked over a page: the
// Patrol Launchpad's title row used to be a second banner over the Patrols
// page, and the Prompt library a second main over Chat. The rest of
// best-practice is not run here; web/e2e/README.md says why.
//
// One rule is held to more than its violations. axe's aria-prohibited-attr
// is a violation only when the element has no text; an aria-label on a role-
// less <div>, <span>, <label> or <p> that has text, where ARIA prohibits it
// and screen readers skip it or read it inconsistently, is "needs review",
// which a check of violations lets through. expectNoViolations fails on that
// rule's needs-review too. src/app/ariaLabelNeedsRole.test.ts pins it in the
// source for every page.
//
// What this does and does not prove: axe catches the mechanical failures
// (missing names and labels, broken ARIA, contrast, landmark and heading
// structure). It cannot judge reading order, focus management or whether a
// label is meaningful; the keyboard and focus specs beside this one cover
// those paths by hand. A dialog's landmarks are also pinned in the source,
// for every dialog, by src/app/landmarks.test.ts.

type AxeResults = Awaited<ReturnType<AxeBuilder["analyze"]>>;

const WCAG = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"];
const STRUCTURE = [
  "landmark-one-main",
  "landmark-no-duplicate-banner",
  "landmark-no-duplicate-contentinfo",
  "landmark-no-duplicate-main",
  "landmark-banner-is-top-level",
  "landmark-contentinfo-is-top-level",
  "landmark-main-is-top-level",
  // Deprecated in axe 4.x, so a tag never selects it; named here, it runs.
  "landmark-complementary-is-top-level",
  "landmark-unique",
  "region",
  "page-has-heading-one",
  "heading-order",
];

async function expectNoViolations(page: Page): Promise<AxeResults> {
  // A dialog's entrance animation fades its text in: judge contrast once it
  // has finished (a looping animation, a spinner, never does), waiting at
  // most two seconds.
  await page.evaluate(() =>
    Promise.race([
      Promise.all(
        document
          .getAnimations()
          .filter((a) => a.effect?.getTiming().iterations !== Infinity)
          .map((a) => a.finished.catch(() => null)),
      ),
      new Promise((done) => setTimeout(done, 2_000)),
    ]),
  );
  const results = await new AxeBuilder({ page })
    .options({
      runOnly: { type: "tag", values: WCAG },
      rules: Object.fromEntries(STRUCTURE.map((id) => [id, { enabled: true }])),
    })
    .analyze();
  const summary = [
    ...results.violations,
    ...results.incomplete.filter((r) => r.id === "aria-prohibited-attr"),
  ].map((v) => `${v.id} (${v.impact}): ${v.help} — ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`);
  expect(summary, summary.join("\n")).toEqual([]);
  return results;
}

// passedNodes is the markup of every element a rule checked and passed: how a
// spec shows that a rule reached the controls it is about, rather than passing
// because it found nothing to judge.
function passedNodes(results: AxeResults, rule: string): string[] {
  return results.passes.filter((r) => r.id === rule).flatMap((r) => r.nodes.map((n) => n.html));
}

// Background tasks with a list of tasks: a titled repeating task with tags
// and every row action, an untitled finished one with a log, a failed one
// with an expected duration, and a sleeping task. 45 in all, so the list has
// a page after this one.
const NOW = new Date().toISOString();
const TASKS = [
  {
    id: "11111111-1111-4111-8111-111111111111",
    prompt: "Run the optimization protocol",
    status: "success",
    created_at: NOW,
    agent_session_id: "sess-1",
  },
  {
    id: "22222222-2222-4222-8222-222222222222",
    title: "Daily pacing summary",
    prompt: "Pull yesterday's numbers and email the pacing summary",
    status: "scheduled",
    recurrence: "0 9 * * *",
    timezone: "America/New_York",
    created_at: NOW,
    created_by_username: "e2e",
    tags: ["ops", "billing"],
  },
  {
    id: "33333333-3333-4333-8333-333333333333",
    prompt: "Reconcile the invoices",
    status: "error",
    created_at: NOW,
    agent_session_id: "sess-3",
    expected_duration_minutes: 10,
  },
];
const SLEEPING = [
  {
    id: "44444444-4444-4444-8444-444444444444",
    title: "Wait for the month-end close",
    prompt: "Wait for the month-end close",
    status: "paused_awaiting_wake",
    created_at: NOW,
    wake_event_key: "month-end-close",
  },
];

// The first task's run: two tool calls, so its log draws the overview strip.
const RUN_LOG = {
  id: "sess-1",
  title: "Optimization run",
  messages: [
    { id: "u1", role: "user", content: "Run the optimization protocol", created_at: 1752500000 },
    {
      id: "a1",
      role: "assistant",
      content: "",
      created_at: 1752500001,
      tool_calls: [
        { id: "c1", name: "run_python", arguments: JSON.stringify({ code: "print(len(rows))" }) },
        { id: "c2", name: "bash", arguments: JSON.stringify({ command: "ls sources" }) },
      ],
    },
    {
      id: "t1",
      role: "tool",
      tool_call_id: "c1",
      content: JSON.stringify({ status: "success", output: "1293", stdout: "1293\n", stderr: "", error: "" }),
      created_at: 1752500002,
    },
    {
      id: "t2",
      role: "tool",
      tool_call_id: "c2",
      content: JSON.stringify({ command: "ls sources", exit_code: 0, stdout: "magnite.csv\n", stderr: "" }),
      created_at: 1752500003,
    },
    { id: "a2", role: "assistant", content: "Counted 1293 rows.", created_at: 1752500004 },
  ],
};

async function mockTasksPage(page: Page) {
  await mockChatBoot(page);
  await page.route("**/api/orchestrator/**", (r: Route) => {
    const url = new URL(r.request().url());
    const path = url.pathname.replace("/api/orchestrator", "");
    if (path === "/me") return r.fulfill({ json: { authenticated: true, username: "e2e" } });
    // With the agent pool, so the stat row leads with its two cards.
    if (path === "/stats")
      return r.fulfill({
        json: { pending_tasks: 3, running_tasks: 0, completed_tasks_today: 4, failed_tasks_today: 1, agent_slots: 4, active_agents: 1 },
      });
    if (path.startsWith("/logs/")) return r.fulfill({ json: RUN_LOG });
    if (path === "/config") return r.fulfill({ json: { timezone: "UTC" } });
    if (path === "/tasks/tags")
      return r.fulfill({ json: [{ tag: "ops", task_count: 1 }, { tag: "billing", task_count: 1 }] });
    if (path === "/tasks") {
      const data = url.searchParams.get("status") === "paused_awaiting_wake" ? SLEEPING : TASKS;
      return r.fulfill({ json: { data, total: data === SLEEPING ? 1 : 45, limit: 20, offset: 0 } });
    }
    return r.fulfill({ json: {} });
  });
}

// The Patrols page with one patrol of the person's own, and what the Patrol
// Launchpad reads when it opens there.
async function mockPatrolsPage(page: Page) {
  await mockChatBoot(page);
  await page.route("**/api/personas", (r: Route) =>
    r.fulfill({ json: { personas: ["assistant"], default: "assistant", user_personas: [] } }),
  );
  await page.route("**/api/me", (r: Route) => r.fulfill({ json: { email: "e2e@example.com", role: "member" } }));
  await page.route("**/api/projects", (r: Route) => r.fulfill({ json: { projects: [] } }));
  await page.route("**/api/conversations/order", (r: Route) => r.fulfill({ json: { orders: {} } }));
  await page.route("**/api/sidebar", (r: Route) => r.fulfill({ json: { layout: null, workspace_default: null } }));
  await page.route("**/api/memories*", (r: Route) => r.fulfill({ json: { memories: [] } }));
  await page.route("**/api/mcp-servers", (r: Route) =>
    r.fulfill({
      json: {
        servers: [{ name: "gmail", display_name: "Gmail", description: "Read and search mail", enabled: true, tools: [], tool_count: 3 }],
      },
    }),
  );
  await page.route("**/api/patrols", (r: Route) =>
    r.fulfill({
      json: {
        patrols: [
          { id: "s1", conversation_id: "c1", title: "Deal sweep", conversation_title: "Deals chat", cron: "0 8 * * 1-5", timezone: "UTC", status: "active", mine: true },
        ],
      },
    }),
  );
}

for (const scheme of ["light", "dark"] as const) {
  test.describe(`${scheme} theme`, () => {
    test.use({ colorScheme: scheme });

    test("/login has no axe violations", async ({ page }) => {
      await page.goto("/login");
      await expect(page.getByRole("button", { name: /sign in/i })).toBeVisible();
      await expectNoViolations(page);
    });

    test("/settings/memories for a team member has no axe violations", async ({ page, context }) => {
      await loginViaCookie(context);
      await mockPatrolsPage(page);
      const memory = { source: "manual", kind: "fact", created_at: 1, updated_at: 1 };
      await page.route("**/api/memories*", (r: Route) =>
        r.fulfill({
          json: {
            injection_cap: 50,
            team: "Quant",
            memories: [
              { ...memory, id: "s", content: "prefers CSV", source: "proposed", team_chats: true },
              { ...memory, id: "a", content: "works in Pacific time", team_chats: true, pinned: true },
              { ...memory, id: "b", content: "deal names may contain typos" },
              { ...memory, id: "c", content: "reports go out on Mondays" },
            ],
          },
        }),
      );
      await page.goto("/settings/memories");
      await expect(page.getByTestId("memory-suggestions").getByRole("checkbox", { name: "Use in team chats" })).toBeChecked();
      await page.getByRole("button", { name: "Use 2 memories in team chats" }).click();
      await expect(page.getByText("may repeat these memories")).toBeVisible();
      await expectNoViolations(page);
    });

    test("/chat (empty state) has no axe violations", async ({ page, context }) => {
      await loginViaCookie(context);
      await mockChatBoot(page);
      await page.goto("/chat");
      await expect(page.getByTestId("nav-to-patrols")).toBeVisible({ timeout: 15_000 });
      await expectNoViolations(page);
    });

    test("/help has no axe violations", async ({ page, context }) => {
      await loginViaCookie(context);
      await mockChatBoot(page);
      await page.goto("/help");
      await expect(page.getByTestId("guide-card-chat")).toBeVisible({ timeout: 15_000 });
      await expectNoViolations(page);
    });

    // A guide opened at a section, its heading focused (useSectionFromHash).
    test("/help/chat#<section> has no axe violations", async ({ page, context }) => {
      await loginViaCookie(context);
      await mockChatBoot(page);
      await page.goto("/help/chat#in-chat-patrols-and-timers");
      await expect(page.getByRole("heading", { name: "In-chat patrols and timers" })).toBeFocused({ timeout: 15_000 });
      await expectNoViolations(page);
    });

    test("/patrols with its New patrol form open has no axe violations", async ({ page, context }) => {
      await loginViaCookie(context);
      await mockPatrolsPage(page);
      await page.goto("/patrols");
      await expect(page.getByTestId("patrol-card")).toHaveCount(1, { timeout: 15_000 });
      await page.getByTestId("patrols-new").click();
      await expect(page.getByTestId("patrol-form-new")).toBeVisible();
      await expectNoViolations(page);
    });

    test("the Patrol Launchpad over /patrols has no axe violations", async ({ page, context }) => {
      await loginViaCookie(context);
      await mockPatrolsPage(page);
      await page.goto("/patrols?launchpad=1");
      const launchpad = page.getByRole("dialog", { name: "Patrol Launchpad" });
      await expect(launchpad.getByTestId("launchpad-mind")).toBeVisible({ timeout: 15_000 });
      await expectNoViolations(page);
    });

    test("the Prompt library over /chat has no axe violations", async ({ page, context }) => {
      await loginViaCookie(context);
      await mockChatBoot(page);
      await page.route("**/api/orchestrator/prompts", (r: Route) =>
        r.fulfill({
          json: [
            {
              id: "git:weekly.yaml",
              name: "Weekly brief",
              description: "Summarize the week",
              content: "Summarize the week.",
              source: "git",
              visibility: "workspace",
              read_only: true,
              owned_by_caller: false,
              path: "prompts/weekly.yaml",
            },
          ],
        }),
      );
      await page.goto("/chat");
      await expect(page.getByRole("heading", { name: /what can i help with/i })).toBeVisible({ timeout: 15_000 });
      await page.getByRole("button", { name: "More options" }).click();
      await page.getByRole("menuitem", { name: "Open prompt library" }).click();
      await expect(page.getByRole("dialog", { name: "Prompt library" }).getByText("Weekly brief").first()).toBeVisible();
      await expectNoViolations(page);
    });

    // Background tasks' task list, on a desktop (the table) and on a phone
    // (the cards), in each language. Each row and card used to be a button
    // holding its own tag chips and row actions (nested-interactive), named
    // "View task …" whatever else it showed, and "Prev" was not a word of
    // its button's name, "Previous page" (label-content-name-mismatch, WCAG
    // 2.5.3). axe judges a name against the words shown only where they are
    // on screen, so the window is tall enough to hold the whole list, and the
    // spec checks that both rules reached every task's open button and both
    // page buttons.
    for (const [view, width] of [["desktop", 1280], ["phone", 390]] as const) {
      test(`/orchestrator's task list (${view}) has no axe violations in en, es and pt`, async ({ page, context }) => {
        await loginViaCookie(context);
        await mockTasksPage(page);
        await page.setViewportSize({ width, height: 2400 });
        for (const lang of ["en", "es", "pt"]) {
          await page.goto(`/orchestrator?lang=${lang}`);
          // A row on a desktop, a card on a phone (CSS shows one of them).
          const tasks = page.locator("[data-task-id]").filter({ visible: true });
          await expect(tasks).toHaveCount(TASKS.length, { timeout: 15_000 });
          await expect(page.getByTestId("sleeping-task-row")).toHaveCount(SLEEPING.length);
          await expect(page.locator(".tasks-pagination")).toBeInViewport();
          // The agent-pool cards, which once carried an aria-label on a
          // plain <div> (the Card), are on the page axe checks.
          await expect(page.getByTestId("stat-slots")).toBeVisible();
          await expect(page.getByTestId("stat-agents")).toBeVisible();
          const results = await expectNoViolations(page);
          for (const rule of ["nested-interactive", "label-content-name-mismatch"]) {
            const checked = passedNodes(results, rule);
            expect(checked.filter((html) => html.includes('data-testid="task-open"')), `${rule}, ${lang}`).toHaveLength(TASKS.length);
          }
          const named = passedNodes(results, "label-content-name-mismatch");
          for (const id of ["tasks-page-prev", "tasks-page-next"]) {
            expect(named.filter((html) => html.includes(`data-testid="${id}"`)), `${id}, ${lang}`).toHaveLength(1);
          }
        }
      });
    }

    // A run's log over Background tasks. Its overview strip, a row of step
    // buttons, was a <div> named by an aria-label, which ARIA does not allow
    // on an element with no role (axe: aria-prohibited-attr, needs review);
    // it is a group now. In English and Spanish, as the name is translated.
    test("a task's log over /orchestrator has no axe violations in en and es", async ({ page, context }) => {
      await loginViaCookie(context);
      await mockTasksPage(page);
      for (const [lang, overview] of [["en", "Run overview"], ["es", "Resumen de la ejecución"]] as const) {
        await page.goto(`/orchestrator?lang=${lang}`);
        await page.locator("#tasksTable").getByText("Run the optimization protocol").click();
        const strip = page.getByRole("group", { name: overview });
        await expect(strip).toBeVisible({ timeout: 15_000 });
        await expect(strip).toHaveAttribute("data-testid", "log-step-strip");
        const results = await expectNoViolations(page);
        const checked = passedNodes(results, "aria-prohibited-attr");
        expect(checked.filter((html) => html.includes('data-testid="log-step-strip"')), lang).toHaveLength(1);
      }
    });
  });
}

// The keyboard shortcuts overlay ("?") over /chat. Two things went wrong
// there that only a rendered page shows: each shortcut's key chips carried an
// aria-label on a plain <kbd>, an element with no role, where ARIA prohibits
// the attribute and most screen readers ignore it (axe aria-prohibited-attr);
// and the list scrolled with nothing in it a keyboard could reach, so a
// keyboard user could not scroll it (axe scrollable-region-focusable). Both
// rules are in the WCAG A set this file runs. The list overflows on a desktop
// window and on a phone, so both widths are checked, in each colour scheme
// and each interface language (the spoken key names are translated).
test.describe("keyboard shortcuts overlay", () => {
  const widths = [
    { name: "desktop", viewport: { width: 1280, height: 720 } },
    { name: "phone", viewport: { width: 390, height: 844 } },
  ];
  for (const scheme of ["light", "dark"] as const) {
    for (const width of widths) {
      test.describe(`${scheme} theme, ${width.name}`, () => {
        test.use({ colorScheme: scheme, viewport: width.viewport });

        for (const lang of ["en", "es", "pt"]) {
          test(`${lang}: the overlay over /chat has no axe violations`, async ({ page, context }) => {
            await loginViaCookie(context);
            await mockChatBoot(page);
            await page.goto(`/chat?lang=${lang}`);
            await expect(page.locator("html")).toHaveAttribute("lang", lang);
            await expect(page.getByTestId("nav-to-patrols")).toBeAttached({ timeout: 15_000 });
            await page.keyboard.press("?");
            const list = page.getByTestId("shortcuts-list");
            await expect(list).toBeVisible();
            // The case this guards: a list taller than its box.
            expect(await list.evaluate((el) => el.scrollHeight > el.clientHeight)).toBe(true);
            await expectNoViolations(page);
          });
        }
      });
    }
  }
});
