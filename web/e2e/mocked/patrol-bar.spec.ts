import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

// Mocked e2e for the Patrol bar and the Patrols & timers dialog.
//
// A Raptive user clicked the bar's old "×" to dismiss it and it cancelled
// the patrol (a DELETE, no confirm). These pin the redesign end to end:
//
//   1. Hide folds the bar into the composer's clock with an Undo note, and
//      never touches the schedule; the choice survives a reload.
//   2. The dialog's Show bar switch brings a hidden bar back.
//   3. Stopping lives only in the dialog, and the DELETE goes out on the
//      second, confirming click — not the first.
//   4. A pending approval brings a hidden bar back with Review.
//   5. Review reaches a waiting card far up a long (virtualised) chat.

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

const NOW = new Date("2026-11-04T12:00:00Z");
const nowSec = Math.floor(NOW.getTime() / 1000);

const PATROL = {
  id: "sched-np",
  conversation_id: "conv-patrol",
  kind: "patrol",
  title: "Northpeak Campaign Watch",
  prompt: "Check Northpeak delivery and pacing against plan.",
  cron: "0 8 * * 1-5",
  timezone: "America/New_York",
  status: "active",
  run_count: 7,
  next_run_at: nowSec + 3600,
  last_run_at: nowSec - 600,
};

async function mockPatrolChat(
  page: Page,
  opts: {
    pending?: boolean;
    padding?: number;
    failRunNow?: boolean;
    failDelayMs?: number;
    schedules?: (typeof PATROL & { max_runs?: number })[];
    lang?: string;
  } = {},
) {
  const calls: string[] = [];
  let schedules = opts.schedules ?? [PATROL];
  await page.clock.setFixedTime(NOW);
  await mockChatBoot(page, {
    conversations: [{ id: "conv-patrol", title: "Northpeak Campaign Watch" }],
  });
  await page.route("**/api/conversations/conv-patrol/schedules/**", (r: Route) => {
    calls.push(`${r.request().method()} ${new URL(r.request().url()).pathname}`);
    if (r.request().method() === "DELETE") schedules = [];
    if (opts.failRunNow && r.request().url().endsWith("/run-now")) {
      return new Promise<void>((done) =>
        setTimeout(
          () => void r.fulfill({ status: 500, json: { error: "Patrol runner is unavailable" } }).then(done),
          opts.failDelayMs ?? 0,
        ),
      );
    }
    return r.fulfill({
      json: { schedules, auto_approve: true, approval_mode: "auto" },
    });
  });
  await page.route(/\/api\/conversations\/conv-patrol(?:\?|$)/, (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: {
          id: "conv-patrol",
          title: "Northpeak Campaign Watch",
          persona: "default",
          auto_approve: true,
          approval_mode: "auto",
        },
        schedules,
        history: [
          { id: 1, type: "text", role: "user", content: { text: "Watch Northpeak pacing." } },
          {
            id: 2,
            type: "tool_call",
            role: "assistant",
            content: { id: "tc-1", name: "dealdesk__update_deal", input: "{}" },
          },
          { id: 3, type: "text", role: "assistant", content: { text: "One change is staged." } },
          // Later turns that push the approval's message out of the
          // virtualised window.
          ...Array.from({ length: opts.padding ?? 0 }, (_, i) => ({
            id: 4 + i,
            type: "text",
            role: i % 2 === 0 ? "user" : "assistant",
            content: { text: `Pacing check ${i + 1}: delivery is on plan.\n\n${"Detail line. ".repeat(40)}` },
          })),
        ],
        pending_approvals: opts.pending
          ? [
              {
                approval_id: "ap-1",
                tool: "dealdesk__update_deal",
                summary: "Lower floor on PMP-4790",
                expires_at: nowSec + 86_000,
                tool_call_id: "tc-1",
              },
            ]
          : [],
      },
    });
  });
  await page.goto(opts.lang ? `/chat?lang=${opts.lang}` : "/chat");
  await page.getByText("Northpeak Campaign Watch").first().click();
  return calls;
}

test("hiding the Patrol bar keeps the patrol and offers Undo", async ({ page }) => {
  const calls = await mockPatrolChat(page);
  const bar = page.getByTestId("patrol-banner");
  await expect(bar).toBeVisible({ timeout: 15_000 });
  await expect(bar.getByRole("button", { name: /cancel|stop|remove/i })).toHaveCount(0);

  await page.getByRole("button", { name: "Hide patrol bar. The patrol keeps running." }).click();
  await expect(bar).toBeHidden();
  await expect(page.getByTestId("patrol-hidden-hint")).toContainText("Patrol bar hidden");
  await expect(page.getByTestId("chat-patrol-button")).toHaveAttribute("data-patrol-bar-hidden", "true");

  await page.getByTestId("patrol-hidden-undo").click();
  await expect(bar).toBeVisible();

  // Hidden again, the choice outlives a reload.
  await page.getByTestId("patrol-bar-hide").click();
  await expect(bar).toBeHidden();
  await page.reload();
  await page.getByText("Northpeak Campaign Watch").first().click();
  await expect(page.getByText("One change is staged.")).toBeVisible({ timeout: 15_000 });
  await expect(page.getByTestId("patrol-banner")).toBeHidden();

  // The dialog's switch shows it again.
  await page.getByTestId("chat-patrol-button").click();
  const dialog = page.getByRole("dialog", { name: "Patrols & timers" });
  await expect(dialog).toBeVisible();
  await dialog.getByRole("switch", { name: "Show bar above composer" }).click();
  await dialog.getByRole("button", { name: "Close patrols" }).click();
  await expect(page.getByTestId("patrol-banner")).toBeVisible();

  expect(calls).toEqual([]);
});

test("removing a patrol takes a second, confirming click", async ({ page }) => {
  const calls = await mockPatrolChat(page);
  await expect(page.getByTestId("patrol-banner")).toBeVisible({ timeout: 15_000 });
  await page.getByTestId("chat-patrol-button").click();
  const dialog = page.getByRole("dialog", { name: "Patrols & timers" });
  await dialog.getByTestId("patrols-card").getByRole("button", { expanded: false }).click();

  const remove = dialog.getByTestId("patrols-remove");
  await remove.click();
  await expect(remove).toHaveText("Confirm remove");
  expect(calls).toEqual([]);

  await remove.click();
  await expect.poll(() => calls).toEqual(["DELETE /api/conversations/conv-patrol/schedules/sched-np"]);
  await expect(page.getByTestId("patrol-banner")).toBeHidden();
});

test("a waiting approval brings a hidden bar back with Review", async ({ page }) => {
  await page.addInitScript(() => {
    window.localStorage.setItem("fleet.patrolBarHidden.conv-patrol", "1");
  });
  await mockPatrolChat(page, { pending: true });
  const bar = page.getByTestId("patrol-banner");
  await expect(bar).toBeVisible({ timeout: 15_000 });
  await expect(page.getByTestId("patrol-bar-attention")).toContainText(
    "An action is waiting for your approval",
  );
  await expect(bar.getByRole("button", { name: "Review" })).toBeVisible();
});

test("Review reaches a waiting card that is far up a long chat", async ({ page }) => {
  await mockPatrolChat(page, { pending: true, padding: 80 });
  const bar = page.getByTestId("patrol-banner");
  await expect(bar).toBeVisible({ timeout: 15_000 });
  const card = page.locator('[data-approval-id="ap-1"]');
  // The chat opens at its end, so the card's message is not mounted.
  await expect(page.getByText(/Pacing check 80:/)).toBeVisible({ timeout: 15_000 });
  await expect(card).toHaveCount(0);
  // A loaded history is put at its end once more, 80 ms after the first
  // frame (chat-experience.tsx). A person can't click inside that window;
  // let it pass so the test doesn't either.
  await page.waitForTimeout(300);

  await bar.getByRole("button", { name: "Review" }).click();
  await expect(card).toBeInViewport({ timeout: 5_000 });
});

test("starting a patrol in an Autonomous chat asks once, then creates it", async ({ page }) => {
  // The owner already chose Autonomous; this viewer has not accepted the
  // risk. Accepting must create the patrol, not reopen the prompt.
  const creates: unknown[] = [];
  let accepts = 0;
  await page.clock.setFixedTime(NOW);
  await mockChatBoot(page, {
    conversations: [{ id: "conv-patrol", title: "Northpeak Campaign Watch" }],
  });
  await page.route("**/api/chat/autonomous-accept", (r: Route) => {
    accepts += 1;
    return r.fulfill({ json: { ok: true } });
  });
  await page.route("**/api/conversations/conv-patrol/schedules", (r: Route) => {
    if (r.request().method() !== "POST") return r.fulfill({ json: { schedules: [] } });
    creates.push(r.request().postDataJSON());
    return r.fulfill({
      json: {
        schedule: { ...PATROL, approval_mode: "autonomous" },
        schedules: [PATROL],
        auto_approve: true,
        approval_mode: "autonomous",
      },
    });
  });
  await page.route(/\/api\/conversations\/conv-patrol(?:\?|$)/, (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: {
          id: "conv-patrol",
          title: "Northpeak Campaign Watch",
          persona: "default",
          auto_approve: true,
          approval_mode: "autonomous",
        },
        autonomous_accepted: false,
        schedules: [],
        history: [{ id: 1, type: "text", role: "user", content: { text: "Watch Northpeak pacing." } }],
        pending_approvals: [],
      },
    });
  });
  await page.goto("/chat");
  await page.getByText("Northpeak Campaign Watch").first().click();
  await expect(page.getByText("Watch Northpeak pacing.")).toBeVisible({ timeout: 15_000 });

  // No patrols yet: the dialog opens from the composer's More menu.
  await page.getByTestId("composer-more-button").click();
  await page.getByTestId("composer-more-popover").getByTestId("chat-patrol-button").click();
  const dialog = page.getByRole("dialog", { name: "Patrols & timers" });
  await dialog.getByRole("button", { name: "Start patrol" }).click();
  const risk = page.getByTestId("autonomous-risk-modal");
  await expect(risk).toBeVisible();
  expect(creates).toHaveLength(0);

  await page.getByTestId("autonomous-risk-accept").click();
  await expect.poll(() => creates.length).toBe(1);
  await expect(risk).toBeHidden();
  expect(accepts).toBe(1);
  expect(creates[0]).toMatchObject({ approval_mode: "autonomous" });
});

test("a failed action is shown inside the Patrols dialog", async ({ page }) => {
  await mockPatrolChat(page, { failRunNow: true });
  await expect(page.getByTestId("patrol-banner")).toBeVisible({ timeout: 15_000 });
  await page.getByTestId("chat-patrol-button").click();
  const dialog = page.getByRole("dialog", { name: "Patrols & timers" });
  await dialog.getByRole("button", { name: "Run now" }).first().click();
  await expect(dialog.getByTestId("patrols-error")).toBeVisible();
  await dialog.getByRole("button", { name: "Dismiss error" }).click();
  await expect(dialog.getByTestId("patrols-error")).toBeHidden();
});

test("picking Autonomous in the edit form asks once, and Save applies it", async ({ page }) => {
  const modes: unknown[] = [];
  let accepts = 0;
  await page.route("**/api/chat/autonomous-accept", (r: Route) => {
    accepts += 1;
    return r.fulfill({ json: { ok: true } });
  });
  await page.route("**/api/conversations/conv-patrol/auto-approve", (r: Route) => {
    const body = r.request().postDataJSON() as { approval_mode?: string };
    modes.push(body.approval_mode);
    return r.fulfill({ json: { auto_approve: true, approval_mode: body.approval_mode } });
  });
  await mockPatrolChat(page);
  await expect(page.getByTestId("patrol-banner")).toBeVisible({ timeout: 15_000 });
  await page.getByTestId("chat-patrol-button").click();
  const dialog = page.getByRole("dialog", { name: "Patrols & timers" });
  await dialog.getByTestId("patrols-card").getByRole("button", { expanded: false }).click();
  await dialog.getByRole("button", { name: "Edit schedule & task" }).click();
  const form = dialog.getByTestId("patrol-form-edit");
  await form.getByRole("radio", { name: /Autonomous/ }).click();
  // The patrol is running: the inline confirm first, then the risk prompt.
  await form.getByTestId("patrols-autonomous-confirm").getByRole("button", { name: "Switch to Autonomous" }).click();
  const risk = page.getByTestId("autonomous-risk-modal");
  await expect(risk).toBeVisible();
  await page.getByTestId("autonomous-risk-accept").click();
  await expect(risk).toBeHidden();

  await form.getByRole("button", { name: "Save changes" }).click();
  await expect.poll(() => modes).toEqual(["autonomous"]);
  await expect(risk).toBeHidden();
  expect(accepts).toBe(1);
});

test("a failure that lands after the dialog closed shows on the page", async ({ page }) => {
  await mockPatrolChat(page, { failRunNow: true, failDelayMs: 1500 });
  await expect(page.getByTestId("patrol-banner")).toBeVisible({ timeout: 15_000 });
  await page.getByTestId("chat-patrol-button").click();
  const dialog = page.getByRole("dialog", { name: "Patrols & timers" });
  await dialog.getByRole("button", { name: "Run now" }).first().click();
  await dialog.getByRole("button", { name: "Close patrols" }).click();
  await expect(dialog).toBeHidden();
  await expect(page.getByRole("alert").filter({ hasText: /Patrol runner is unavailable|Couldn't/ })).toBeVisible({
    timeout: 5_000,
  });
});

test("Save keeps the edit form open when the server refuses the new mode", async ({ page }) => {
  await page.route("**/api/conversations/conv-patrol/auto-approve", (r: Route) =>
    r.fulfill({ status: 500, body: "boom" }),
  );
  await mockPatrolChat(page);
  await expect(page.getByTestId("patrol-banner")).toBeVisible({ timeout: 15_000 });
  await page.getByTestId("chat-patrol-button").click();
  const dialog = page.getByRole("dialog", { name: "Patrols & timers" });
  await dialog.getByTestId("patrols-card").getByRole("button", { expanded: false }).click();
  await dialog.getByRole("button", { name: "Edit schedule & task" }).click();
  const form = dialog.getByTestId("patrol-form-edit");
  await form.getByRole("radio", { name: /Manual/ }).click();
  await form.getByRole("button", { name: "Save changes" }).click();
  await expect(dialog.getByTestId("patrols-error")).toContainText("Couldn't change the approval mode");
  await expect(form).toBeVisible();
});

test("Review still jumps after the dashboard's approvals light was used", async ({ page }) => {
  await mockPatrolChat(page, { pending: true, padding: 80 });
  const bar = page.getByTestId("patrol-banner");
  await expect(bar).toBeVisible({ timeout: 15_000 });
  await expect(page.getByText(/Pacing check 80:/)).toBeVisible({ timeout: 15_000 });
  await page.waitForTimeout(300); // the loaded history's second scroll to the end
  const card = page.locator('[data-approval-id="ap-1"]');

  await page.getByTestId("dashboard-enter").click();
  await page.getByTestId("dashboard-status").click();
  await expect(card).toBeInViewport({ timeout: 5_000 });

  // Back to the end of the chat, then Review from the bar.
  await page.getByRole("region", { name: "Conversation" }).evaluate((el) => {
    el.scrollTop = el.scrollHeight;
  });
  await expect(card).toHaveCount(0);
  await bar.getByRole("button", { name: "Review" }).click();
  await expect(card).toBeInViewport({ timeout: 5_000 });
});

test("pausing two patrols at once leaves both paused", async ({ page }) => {
  // The server pauses each on arrival and replies with the whole list as it
  // stood then; the first reply is slow. Applied out of order, the first
  // (older) list would land last and show the second patrol still running.
  const second = { ...PATROL, id: "sched-b", title: "Margin Sweep", cron: "0 */4 * * *" };
  let schedules = [PATROL, second];
  const sent: string[] = [];
  let inFlight = 0;
  let overlapped = false;
  await page.clock.setFixedTime(NOW);
  await mockChatBoot(page, {
    conversations: [{ id: "conv-patrol", title: "Northpeak Campaign Watch" }],
  });
  await page.route("**/api/conversations/conv-patrol/schedules/**", async (r: Route) => {
    const id = new URL(r.request().url()).pathname.split("/").pop()!;
    sent.push(id);
    inFlight += 1;
    if (inFlight > 1) overlapped = true;
    schedules = schedules.map((s) => (s.id === id ? { ...s, status: "paused" } : s));
    const snapshot = schedules;
    if (id === PATROL.id) await new Promise((done) => setTimeout(done, 1200));
    inFlight -= 1;
    await r.fulfill({ json: { schedules: snapshot, auto_approve: true, approval_mode: "auto" } });
  });
  await page.route(/\/api\/conversations\/conv-patrol(?:\?|$)/, (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    return r.fulfill({
      json: {
        conversation: { id: "conv-patrol", title: "Northpeak Campaign Watch", persona: "default", auto_approve: true, approval_mode: "auto" },
        schedules,
        history: [{ id: 1, type: "text", role: "user", content: { text: "Watch Northpeak pacing." } }],
        pending_approvals: [],
      },
    });
  });
  await page.goto("/chat");
  await page.getByText("Northpeak Campaign Watch").first().click();
  await expect(page.getByTestId("patrol-banner")).toBeVisible({ timeout: 15_000 });

  await page.getByTestId("chat-patrol-button").click();
  const dialog = page.getByRole("dialog", { name: "Patrols & timers" });
  await dialog.getByRole("button", { name: `Pause ${PATROL.title}` }).click();
  await dialog.getByRole("button", { name: `Pause ${second.title}` }).click();
  await expect.poll(() => sent).toEqual([PATROL.id, second.id]);
  await expect(dialog.getByRole("button", { name: `Resume ${PATROL.title}` })).toBeVisible();
  await expect(dialog.getByRole("button", { name: `Resume ${second.title}` })).toBeVisible();
  expect(overlapped).toBe(false);
});

// A patrol's time is its own zone's: 10:00 in Europe/Prague is 04:00 for a
// reader in New York. The bar and the Patrols & timers list showed "Daily at
// 10:00" alone, which that reader takes for their own 10:00. They now name
// the zone, as the Patrols page does, and the longer line must still fit
// beside the bar's controls at every width and in every language: whole, not
// cut off, and never under a control or off the screen.
test.describe("a patrol in another time zone", () => {
  test.use({ timezoneId: "America/New_York" });

  // 2026-11-04 12:00Z: the next 10:00 in Prague (UTC+1) is tomorrow 09:00Z.
  const PRAGUE = {
    ...PATROL,
    cron: "0 10 * * *",
    timezone: "Europe/Prague",
    next_run_at: Date.UTC(2026, 10, 5, 9, 0) / 1000,
  };
  // The longest line a row can carry: a long zone and a run limit.
  const BUENOS_AIRES = {
    ...PATROL,
    id: "sched-ba",
    title: "Margin Sweep for every Southern Cone advertiser",
    cron: "30 7 * * 1-5",
    timezone: "America/Argentina/Buenos_Aires",
    run_count: 17,
    max_runs: 30,
    next_run_at: Date.UTC(2026, 10, 5, 10, 30) / 1000,
  };
  const WIDTHS = [320, 390, 768, 1024, 1280, 1440];
  const LANGS = [
    {
      code: "en",
      daily: "Daily at 10:00 · Europe/Prague",
      countdown: "in 21h",
      run: "Run #7",
      page: "Daily 10:00 · Europe/Prague · Run #7 · Auto-approve",
    },
    {
      code: "es",
      daily: "Cada día a las 10:00 · Europe/Prague",
      countdown: "en 21 h",
      run: "Ejecución n.º 7",
      page: "A diario, 10:00 · Europe/Prague · Ejecución n.º 7 · Aprobación automática",
    },
    {
      code: "pt",
      daily: "Todos os dias às 10:00 · Europe/Prague",
      countdown: "daqui a 21 h",
      run: "Execução n.º 7",
      page: "Diariamente, 10:00 · Europe/Prague · Execução n.º 7 · Aprovação automática",
    },
  ];

  // What is wrong with one status line at this width: cut off, under a
  // control of its own row, or past the window; and any of the row's
  // controls past the window.
  async function lineProblems(page: Page, meta: string, row: string): Promise<string[]> {
    return page.evaluate(
      ({ meta, row }) => {
        const out: string[] = [];
        const vw = document.documentElement.clientWidth;
        if (document.documentElement.scrollWidth > vw + 1) out.push("the page scrolls sideways");
        for (const line of Array.from(document.querySelectorAll<HTMLElement>(`[data-testid="${meta}"]`))) {
          const text = line.textContent ?? "";
          if (line.scrollWidth > line.clientWidth + 1) out.push(`"${text}" is cut off`);
          const box = line.getBoundingClientRect();
          if (box.right > vw + 1 || box.left < 0) out.push(`"${text}" is past the window`);
          const rowEl = line.closest<HTMLElement>(row);
          for (const b of Array.from(rowEl?.querySelectorAll<HTMLElement>("button") ?? [])) {
            if (b.contains(line) || !b.checkVisibility()) continue;
            const c = b.getBoundingClientRect();
            const name = b.textContent || b.getAttribute("aria-label");
            if (c.right > vw + 1 || c.left < 0) out.push(`"${name}" is past the window`);
            const overlaps = box.left < c.right && c.left < box.right && box.top < c.bottom && c.top < box.bottom;
            if (overlaps) out.push(`"${text}" runs under "${name}"`);
          }
        }
        return out;
      },
      { meta, row },
    );
  }

  for (const lang of LANGS) {
    test(`${lang.code}: the bar and the Patrols list name the zone and fit at every width`, async ({ page }) => {
      await mockPatrolChat(page, { schedules: [PRAGUE, BUENOS_AIRES], lang: lang.code });
      const bar = page.getByTestId("patrol-banner");
      await expect(bar).toBeVisible({ timeout: 15_000 });
      const lines = bar.getByTestId("patrol-bar-meta");
      await expect(lines.first()).toHaveText(`${lang.daily} · ${lang.countdown} · ${lang.run}`);
      await expect(lines.nth(1)).toContainText("07:30 · America/Argentina/Buenos_Aires");

      const problems: string[] = [];
      for (const width of WIDTHS) {
        // Opened at this width, as a phone opens it (no sidebar drawer over it).
        await page.setViewportSize({ width, height: 900 });
        await page.goto(`/chat?c=conv-patrol&lang=${lang.code}`);
        await expect(lines.nth(1)).toBeVisible({ timeout: 15_000 });
        for (const p of await lineProblems(page, "patrol-bar-meta", '[role="region"]')) problems.push(`bar ${width}px: ${p}`);

        // The composer's clock, or on a phone the same item under More.
        const clock = page.getByTestId("chat-patrol-button");
        if (await clock.isVisible()) {
          await clock.click();
        } else {
          await page.getByTestId("composer-more-button").click();
          await page.getByTestId("composer-more-popover").getByTestId("chat-patrol-button").click();
        }
        const list = page.getByRole("dialog").getByTestId("patrols-card-meta");
        await expect(list.first()).toContainText(lang.daily);
        for (const p of await lineProblems(page, "patrols-card-meta", '[data-testid="patrols-card"]')) problems.push(`list ${width}px: ${p}`);
      }
      expect(problems).toEqual([]);
    });

    test(`${lang.code}: the Patrols page names the zone and fits at every width`, async ({ page }) => {
      // As GET /api/patrols lists them: the same two patrols, each in its chat.
      const brief = (sc: typeof PRAGUE & { max_runs?: number }, mode: string) => ({
        id: sc.id,
        conversation_id: sc.conversation_id,
        title: sc.title,
        conversation_title: "Northpeak Campaign Watch",
        cron: sc.cron,
        timezone: sc.timezone,
        status: sc.status,
        next_run_at: sc.next_run_at,
        run_count: sc.run_count,
        approval_mode: mode,
        mine: true,
        owns_chat: true,
      });
      await page.clock.setFixedTime(NOW);
      await mockChatBoot(page, { conversations: [{ id: "conv-patrol", title: "Northpeak Campaign Watch" }] });
      await page.route("**/api/patrols", (r: Route) =>
        r.fulfill({ json: { patrols: [brief(PRAGUE, "auto"), brief(BUENOS_AIRES, "autonomous")] } }),
      );

      const problems: string[] = [];
      for (const width of WIDTHS) {
        await page.setViewportSize({ width, height: 900 });
        await page.goto(`/patrols?lang=${lang.code}`);
        const lines = page.getByTestId("patrol-meta");
        await expect(lines).toHaveCount(2, { timeout: 15_000 });
        await expect(page.locator(`[data-patrol-id="${PRAGUE.id}"]`).getByTestId("patrol-meta")).toHaveText(lang.page);
        await expect(page.locator(`[data-patrol-id="${BUENOS_AIRES.id}"]`).getByTestId("patrol-meta")).toContainText(
          "07:30 · America/Argentina/Buenos_Aires",
        );
        for (const p of await lineProblems(page, "patrol-meta", '[data-testid="patrol-card"]')) problems.push(`page ${width}px: ${p}`);
      }
      expect(problems).toEqual([]);
    });

    // A run's time is in the interface language, so it is as long as the
    // language makes it ("15 de set. 08:00"): it stays on one line, every
    // run's text starts at the same place, and the text keeps room to be
    // read on a phone (about 110px at 320px wide; the longest Portuguese
    // date takes 8px of it, so 96px is the floor).
    test(`${lang.code}: a patrol's recent runs keep each time on one line at every width`, async ({ page }) => {
      const runs = [
        { at: nowSec - 3600, trigger: "schedule", outcome: "queued", run_number: 7 },
        { at: nowSec - 3 * 86_400, trigger: "schedule", outcome: "queued", run_number: 6 },
        { at: nowSec - 50 * 86_400, trigger: "manual", outcome: "queued", run_number: 5 },
      ];
      await page.clock.setFixedTime(NOW);
      await mockChatBoot(page, { conversations: [{ id: "conv-patrol", title: "Northpeak Campaign Watch" }] });
      const brief = { ...PRAGUE, conversation_title: "Northpeak Campaign Watch", approval_mode: "auto", mine: true, owns_chat: true };
      await page.route("**/api/patrols", (r: Route) => r.fulfill({ json: { patrols: [brief] } }));
      await page.route(`**/api/patrols/${PRAGUE.id}`, (r: Route) => r.fulfill({ json: { patrol: brief, runs } }));

      const problems: string[] = [];
      for (const width of [320, 390, 768, 1280]) {
        await page.setViewportSize({ width, height: 900 });
        await page.goto(`/patrols?lang=${lang.code}`);
        const card = page.locator(`[data-patrol-id="${PRAGUE.id}"]`);
        await card.locator("button[aria-expanded]").first().click();
        const when = card.getByTestId("patrol-run-when");
        await expect(when).toHaveCount(3, { timeout: 15_000 });
        // Today, a weekday this week (capitalised: it starts the line), a date.
        const want = await page.evaluate(
          ([l, at]) => {
            const time = (s: number) => new Date(s * 1000).toLocaleTimeString(l, { hour: "2-digit", minute: "2-digit", hour12: false });
            const day = new Date(at[1] * 1000).toLocaleDateString(l, { weekday: "short" });
            return [
              `${{ en: "Today", es: "Hoy", pt: "Hoje" }[l as "en"]} ${time(at[0])}`,
              `${day.charAt(0).toLocaleUpperCase(l) + day.slice(1)} ${time(at[1])}`,
              `${new Date(at[2] * 1000).toLocaleDateString(l, { month: "short", day: "numeric" })} ${time(at[2])}`,
            ];
          },
          [lang.code, runs.map((r) => r.at)] as const,
        );
        await expect(when).toHaveText(want);
        const found = await card.getByTestId("patrol-runs").evaluate((list) => {
          const out: string[] = [];
          const vw = document.documentElement.clientWidth;
          if (document.documentElement.scrollWidth > vw + 1) out.push("the page scrolls sideways");
          const starts = new Set<number>();
          for (const li of Array.from(list.children) as HTMLElement[]) {
            const time = li.querySelector<HTMLElement>('[data-testid="patrol-run-when"]')!;
            const text = time.nextElementSibling as HTMLElement;
            const range = document.createRange();
            range.selectNodeContents(time);
            const lines = new Set(Array.from(range.getClientRects()).map((r) => Math.round(r.top))).size;
            if (lines !== 1) out.push(`"${time.textContent}" takes ${lines} lines`);
            if (time.getBoundingClientRect().right > text.getBoundingClientRect().left) out.push(`"${time.textContent}" runs into its text`);
            if (li.getBoundingClientRect().right > vw + 1) out.push(`"${li.textContent}" is past the window`);
            if (text.getBoundingClientRect().width < 96) out.push(`"${text.textContent}" is squeezed to ${Math.round(text.getBoundingClientRect().width)}px`);
            starts.add(Math.round(text.getBoundingClientRect().left));
          }
          if (starts.size !== 1) out.push(`the runs' text starts at ${[...starts].join(", ")}px`);
          return out;
        });
        for (const p of found) problems.push(`${width}px: ${p}`);
      }
      expect(problems).toEqual([]);
    });
  }
});
