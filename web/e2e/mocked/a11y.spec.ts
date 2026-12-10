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
// What this does and does not prove: axe catches the mechanical failures
// (missing names and labels, broken ARIA, contrast, landmark and heading
// structure). It cannot judge reading order, focus management or whether a
// label is meaningful; the keyboard and focus specs beside this one cover
// those paths by hand. A dialog's landmarks are also pinned in the source,
// for every dialog, by src/app/landmarks.test.ts.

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

async function expectNoViolations(page: Page) {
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
  const summary = results.violations.map(
    (v) => `${v.id} (${v.impact}): ${v.help} — ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`,
  );
  expect(summary, summary.join("\n")).toEqual([]);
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
  await page.route("**/api/memories", (r: Route) => r.fulfill({ json: { memories: [] } }));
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
