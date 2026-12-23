import { test, expect } from "@playwright/test";
import type { Locator, Page, Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { loginViaCookie } from "./_session";
import { mockChatBoot, mockShellBasics } from "./_mocks";

// The shared schedule picker (shared/ui/PatrolSchedulePicker.tsx) in each
// place it is used: the Launchpad's Rhythm step, the composer's Patrols &
// timers dialog, the Patrols page's New patrol form and Settings → Personas.
// The picker sits in an inset well that darkens its host's card, so it is
// measured in each host, not alone, in both colour schemes. One host per
// scheme is walked through every mode (every Repeat choice, the cron
// expression and a custom zone, with and without a problem); the others
// through the modes whose look differs by host: the day buttons, and the
// cron and zone fields with a problem. The Patrols page's is also checked
// in es and pt, where the day buttons say "lun" and "seg".
//
// axe's WCAG 2.1 A rules include label in name (2.5.3: a button's name
// holds the text on it). axe does not notice a label that names the wrong
// control at all, so the names, the label clicks and the keyboard path are
// asserted by hand at the end.

const AXE_TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];

async function waitForTransitions(page: Page) {
  // A Save or Next that a problem held fades back in; axe measured mid-fade
  // reads a contrast failure no one sees at rest.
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
}

async function axePicker(page: Page, picker: Locator, mode: string): Promise<string[]> {
  await picker.scrollIntoViewIfNeeded();
  await waitForTransitions(page);
  const selector = `[data-testid="${await picker.getAttribute("data-testid")}"]`;
  const results = await new AxeBuilder({ page }).include(selector).withTags(AXE_TAGS).analyze();
  return results.violations.map(
    (v) => `${mode}: ${v.id} (${v.impact}): ${v.help} — ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`,
  );
}

// Walks the picker through its modes and returns what axe found in each:
// all of them, or (every = false) the day buttons and the two fields with a
// problem.
async function axeModes(page: Page, picker: Locator, every: boolean): Promise<string[]> {
  const found: string[] = [];
  const frequency = picker.locator('[data-testid$="-frequency"]');
  for (const mode of every ? ["daily", "weekdays", "hours", "minutes", "weekly"] : ["weekly"]) {
    await frequency.selectOption(mode);
    found.push(...(await axePicker(page, picker, mode)));
  }
  await frequency.selectOption("custom_cron");
  const cron = picker.locator('[data-testid$="-raw-cron"]');
  await cron.fill("0 9 * * 1-5");
  if (every) found.push(...(await axePicker(page, picker, "cron")));
  await cron.fill("61 * * * *");
  // Fix #4's problem line stays wired to the field it is about.
  await expect(cron).toHaveAttribute("aria-invalid", "true");
  await expect(cron).toHaveAccessibleDescription(/61/);
  found.push(...(await axePicker(page, picker, "cron with a problem")));
  await cron.fill("0 9 * * 1-5");
  await picker.locator('[data-testid$="-zone-mode"]').click();
  const zone = picker.locator('[data-testid$="-timezone-custom"]');
  await expect(zone).toBeVisible();
  if (every) found.push(...(await axePicker(page, picker, "custom zone")));
  await zone.fill("Mars/Olympus");
  await expect(zone).toHaveAttribute("aria-invalid", "true");
  found.push(...(await axePicker(page, picker, "custom zone with a problem")));
  return found;
}

// ── Hosts ────────────────────────────────────────────────────────────────

async function mockPatrolShell(page: Page) {
  await mockShellBasics(page);
  await page.route("**/api/mcp-servers", (r: Route) =>
    r.fulfill({
      json: {
        servers: [{ name: "gmail", display_name: "Gmail", description: "Read and search mail", enabled: true, tools: [], tool_count: 3 }],
      },
    }),
  );
  await page.route("**/api/memories*", (r: Route) => r.fulfill({ json: { memories: [] } }));
  await page.route("**/api/patrols", (r: Route) =>
    r.fulfill({
      json: {
        patrols: [
          { id: "s1", conversation_id: "c1", title: "Deal sweep", conversation_title: "Deals chat", cron: "0 8 * * 1-5", timezone: "UTC", status: "active" },
        ],
      },
    }),
  );
  await page.route("**/api/me", (r: Route) => r.fulfill({ json: { email: "e2e@example.com", role: "member" } }));
  await page.route("**/api/personas", (r: Route) =>
    r.fulfill({ json: { personas: ["assistant"], default: "assistant", user_personas: [] } }),
  );
  await page.route("**/api/conversations", (r: Route) => r.fulfill({ json: { conversations: [] } }));
  await page.route("**/api/conversations?*", (r: Route) => r.fulfill({ json: { conversations: [] } }));
  await page.route("**/api/conversations/order", (r: Route) => r.fulfill({ json: { orders: {} } }));
  await page.route("**/api/projects", (r: Route) => r.fulfill({ json: { projects: [] } }));
  await page.route("**/api/server-config", (r: Route) =>
    r.fulfill({ json: { lockdown_available: false, lockdown_only: false, lockdown_allowed_models: [] } }),
  );
  await page.route("**/api/sidebar", (r: Route) => r.fulfill({ json: { layout: null, workspace_default: null } }));
}

// The Repeats chips of the New patrol form, whatever the language: the
// first group in its Schedule fieldset; Custom is its last chip (a radio).
async function pickCustomRepeat(form: Locator) {
  await form.locator('fieldset [role="group"]').first().getByRole("radio").last().click();
}

const HOSTS: Record<string, (page: Page) => Promise<Locator>> = {
  async launchpad(page) {
    await mockPatrolShell(page);
    await page.goto("/help?launchpad=1");
    const wizard = page.getByTestId("patrol-launchpad");
    for (const step of ["why", "welcome", "tools", "rules", "watch"]) {
      await expect(wizard.getByTestId(`launchpad-step-${step}`)).toBeVisible({ timeout: 15_000 });
      if (step === "watch") await wizard.getByTestId("launchpad-goal-inbox").click();
      await wizard.getByTestId("launchpad-next").click();
    }
    await expect(wizard.getByTestId("launchpad-step-schedule")).toBeVisible();
    await wizard.getByTestId("launchpad-cadence-custom").click();
    return wizard.getByTestId("launchpad-schedule");
  },

  async composer(page) {
    await mockChatBoot(page, { conversations: [{ id: "conv-p", title: "Pacing chat" }] });
    await page.route("**/api/conversations/conv-p/schedules**", (r: Route) => r.fulfill({ json: { schedules: [] } }));
    await page.route(/\/api\/conversations\/conv-p(?:\?|$)/, (r: Route) => {
      if (r.request().method() !== "GET") return r.fulfill({ json: {} });
      return r.fulfill({
        json: {
          conversation: { id: "conv-p", title: "Pacing chat", persona: "default", auto_approve: true, approval_mode: "auto" },
          schedules: [],
          history: [{ id: 1, type: "text", role: "user", content: { text: "Watch pacing." } }],
          pending_approvals: [],
        },
      });
    });
    await page.goto("/chat");
    await page.getByText("Pacing chat").first().click();
    await expect(page.getByText("Watch pacing.")).toBeVisible({ timeout: 15_000 });
    await page.getByTestId("composer-more-button").click();
    await page.getByTestId("composer-more-popover").getByTestId("chat-patrol-button").click();
    const form = page.getByRole("dialog").getByTestId("patrol-form-new");
    await pickCustomRepeat(form);
    return form.getByTestId("patrol-popover-schedule");
  },

  async "patrols page"(page) {
    await mockPatrolShell(page);
    await page.goto("/patrols");
    await expect(page.getByTestId("patrol-card")).toHaveCount(1, { timeout: 15_000 });
    await page.getByTestId("patrols-new").click();
    const form = page.getByTestId("patrol-form-new");
    await pickCustomRepeat(form);
    return form.getByTestId("patrol-popover-schedule");
  },

  async personas(page) {
    await mockShellBasics(page);
    await page.route("**/api/user-personas", (r: Route) =>
      r.fulfill({
        json: {
          personas: [
            {
              id: "p1",
              name: "my-twin",
              ref: "user:my-twin",
              display_name: "My Twin",
              description: "Thinks the way I do.",
              instructions: "Lead with the number.",
              base_persona: "",
              kind: "twin",
              autonomy: "advise",
              status: "active",
              patrols: [{ title: "Morning briefing", cron: "0 8 * * 1-5", timezone: "UTC", prompt: "Brief me." }],
            },
          ],
          workspace_personas: ["assistant"],
          default: "assistant",
        },
      }),
    );
    await page.goto("/settings/personas");
    const row = page.getByTestId("persona-row-my-twin");
    await expect(row).toBeVisible({ timeout: 15_000 });
    await row.getByRole("button", { name: "Edit", exact: true }).click();
    return page.getByTestId("persona-editor").getByTestId("persona-patrol-schedule-0");
  },
};

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

// The host walked through every mode, per scheme: the composer's compact
// form on the darker light card, and the Personas editor in dark.
const EVERY_MODE: Record<"light" | "dark", string> = { light: "composer", dark: "personas" };

for (const scheme of ["light", "dark"] as const) {
  test.describe(`${scheme} theme`, () => {
    test.use({ colorScheme: scheme });
    for (const [host, open] of Object.entries(HOSTS)) {
      const every = EVERY_MODE[scheme] === host;
      test(`the schedule picker in the ${host} has no axe violations${every ? " in any mode" : ""}`, async ({ page }) => {
        const picker = await open(page);
        await expect(picker).toBeVisible();
        const found = await axeModes(page, picker, every);
        expect(found, found.join("\n")).toEqual([]);
      });
    }
  });
}

// The day buttons' names are the abbreviations on them in every language
// ("lun", "seg"), and every label still fits its field.
for (const lang of ["es", "pt"] as const) {
  test(`${lang}: the schedule picker has no axe violations`, async ({ page, context }) => {
    await context.addCookies([{ name: "elcano_language", value: lang, domain: "127.0.0.1", path: "/" }]);
    const picker = await HOSTS["patrols page"](page);
    await expect(page.locator("html")).toHaveAttribute("lang", lang);
    const found = await axeModes(page, picker, false);
    expect(found, found.join("\n")).toEqual([]);
  });
}

test("each word labels its own field, and the day buttons work from the keyboard", async ({ page }) => {
  const picker = await HOSTS["patrols page"](page);
  const repeat = picker.getByRole("combobox", { name: "Repeat", exact: true });
  const zone = picker.getByRole("combobox", { name: "Time zone", exact: true });
  await expect(picker.getByRole("button", { name: "Advanced cron", exact: true })).toBeVisible();
  await expect(picker.getByRole("button", { name: "Custom zone", exact: true })).toBeVisible();

  // A click on a word focuses its field and changes no mode (it used to
  // press the mode button beside it).
  await picker.getByText("Repeat", { exact: true }).click();
  await expect(repeat).toBeFocused();
  await expect(picker.locator('[data-testid$="-raw-cron"]')).toHaveCount(0);
  await picker.getByText("Time zone", { exact: true }).click();
  await expect(zone).toBeFocused();
  await expect(picker.locator('[data-testid$="-timezone-custom"]')).toHaveCount(0);

  // Tab order follows the layout: the mode button on the Repeat row, then
  // the select under it, each with a visible focus ring.
  await picker.getByRole("button", { name: "Advanced cron", exact: true }).focus();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Tab");
  const ring = (el: Element) => getComputedStyle(el).boxShadow;
  await expect(picker.getByRole("button", { name: "Advanced cron", exact: true })).toBeFocused();
  expect(await picker.getByRole("button", { name: "Advanced cron", exact: true }).evaluate(ring)).not.toBe("none");
  await page.keyboard.press("Tab");
  await expect(repeat).toBeFocused();
  expect(await repeat.evaluate(ring)).not.toBe("none");

  // The days, a group named by its caption: each is a tab stop (they are
  // independent on/off buttons, like checkboxes), named by its
  // abbreviation, with its state announced, and Space or Enter toggles it.
  await repeat.selectOption("weekly");
  const days = picker.getByRole("group", { name: "On days", exact: true });
  const mon = days.getByRole("button", { name: "Mon", exact: true });
  const tue = days.getByRole("button", { name: "Tue", exact: true });
  const sun = days.getByRole("button", { name: "Sun", exact: true });
  await expect(days.getByRole("button")).toHaveCount(7);
  await expect(mon).toHaveAccessibleDescription("Monday");
  await expect(mon).toHaveAttribute("aria-pressed", "true");
  await expect(sun).toHaveAttribute("aria-pressed", "false");
  await picker.locator('[data-testid$="-zone-mode"]').focus();
  await page.keyboard.press("Shift+Tab");
  await expect(sun).toBeFocused();
  expect(await sun.evaluate(ring)).not.toBe("none");
  await page.keyboard.press("Space");
  await expect(sun).toHaveAttribute("aria-pressed", "true");
  await page.keyboard.press("Enter");
  await expect(sun).toHaveAttribute("aria-pressed", "false");
  await mon.focus();
  await page.keyboard.press("Tab");
  await expect(tue).toBeFocused();

  // The only day on cannot be turned off: it says so, and it stays in the
  // tab order (native disabled would skip it).
  for (const name of ["Tue", "Wed", "Thu", "Fri"]) await days.getByRole("button", { name, exact: true }).click();
  await expect(mon).toHaveAttribute("aria-disabled", "true");
  await expect(mon).toHaveAccessibleDescription("Monday. At least one day is needed.");
  await tue.focus();
  await page.keyboard.press("Shift+Tab");
  await expect(mon).toBeFocused();
  await page.keyboard.press("Space");
  await expect(mon).toBeFocused();
  await expect(mon).toHaveAttribute("aria-pressed", "true");
});
