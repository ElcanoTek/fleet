import { AxeBuilder } from "@axe-core/playwright";
import { expect, test, type Locator, type Page } from "@playwright/test";
import { mockChatBoot } from "./_mocks";
import { loginViaCookie } from "./_session";

// The running turn (docs/LIVE-TURN-BAR.md): its numbers show only with "Show
// details" on; "Answer now" is beside Stop either way.
const CONV = "c0ffee00-0000-4000-8000-000000000001";
type TurnWindow = Window & { pushFrames: (chunk: string) => void };

// startTurn sends a message whose reply stays open: page.route can only answer
// with a whole body, so fetch is wrapped to hand the page a stream the test
// writes to.
async function startTurn(page: Page) {
  await page.addInitScript(() => {
    const real = window.fetch.bind(window);
    window.fetch = (input, init) => {
      const url = new URL(input instanceof Request ? input.url : String(input), window.location.href);
      if (url.pathname !== "/api/chat") return real(input, init);
      const body = new ReadableStream<Uint8Array>({
        start(c) {
          (window as unknown as TurnWindow).pushFrames = (chunk) => c.enqueue(new TextEncoder().encode(chunk));
        },
      });
      return Promise.resolve(new Response(body, { headers: { "Content-Type": "text/event-stream" } }));
    };
  });
  await mockChatBoot(page);
  const finishes: unknown[] = [];
  await page.route(`**/api/conversations/${CONV}/finish`, (r) => {
    finishes.push(r.request().postDataJSON());
    return r.fulfill({ json: { finishing: true, turn_id: "turn-1" } });
  });
  await page.goto("/chat");
  const composer = page.getByRole("textbox").first();
  await composer.fill("Audit the deals");
  await composer.press("Enter");
  await page.waitForFunction(() => "pushFrames" in window);
  await push(page, [
    ["conversation", { id: CONV, title: "Audit the deals", persona: "default" }, 1],
  ]);
  // Nothing to name in the request until the server has named the turn, though
  // the button already explains itself.
  await expect(finishButton(page)).toBeDisabled({ timeout: 15_000 });
  await finishButton(page).hover({ timeout: 5_000 });
  await push(page, [
    ["turn.started", { turn_id: "turn-1", persona: "default" }, 2],
    ["tool.call", { id: "t1", name: "run_python", input: "{}" }, 3],
    ["turn.progress", PROGRESS],
  ]);
  await expect(finishButton(page)).toBeEnabled();
  return finishes;
}

const SEARCH = JSON.stringify({ name: "mcp_explorer_search_emails", arguments: { query: "Amazon" } });

const PROGRESS = {
  elapsed_ms: 84_000,
  tool_calls: 14,
  tool_errors: 1,
  retries: 0,
  current_activity: "run_python",
  context_tokens: 180_000,
  context_limit: 1_000_000,
  cumulative_input_tokens: 2_800_000,
  cumulative_output_tokens: 12_000,
  cached_tokens: 2_600_000,
  cost_usd: 1.83,
  budget_usd: 50,
};

function push(page: Page, frames: [event: string, data: unknown, id?: number][]) {
  const chunk = frames
    .map(([event, data, id]) => `event: ${event}\n${id ? `id: ${id}\n` : ""}data: ${JSON.stringify(data)}\n\n`)
    .join("");
  return page.evaluate((c) => (window as unknown as TurnWindow).pushFrames(c), chunk);
}

const finishButton = (page: Page) => page.getByRole("button", { name: "Answer now" });
const bar = (page: Page) => page.getByTestId("running-turn-bar");

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

test("details off: no numbers, and the turn can be asked to finish", async ({ page }) => {
  const finishes = await startTurn(page);
  await expect(page.getByRole("button", { name: "Stop generating" })).toBeVisible();
  await expect(bar(page)).toHaveCount(0);
  await expect(page.locator("main")).not.toContainText(/credits|Context \d|tool calls/);

  await finishButton(page).click();
  const finishing = page.getByRole("button", { name: "Answering now…" });
  await expect(finishing).toHaveAttribute("aria-disabled", "true");
  await finishing.click({ force: true });
  expect(finishes).toEqual([{ turn_id: "turn-1" }]);
  await expect(bar(page)).toHaveCount(0);

  await push(page, [
    ["text.replace", { text: "Here is what I found." }, 4],
    ["turn.completed", { cost_usd: 2 }, 5],
  ]);
  await expect(page.getByText("Here is what I found.")).toBeVisible();
  await expect(finishing).toHaveCount(0);
});

test("details on: the running turn's numbers, live, until it ends", async ({ page, context }) => {
  await context.addInitScript(() => window.localStorage.setItem("chat-show-stats", "1"));
  await startTurn(page);
  await expect(bar(page)).toContainText("Running Python");
  await expect(bar(page)).toContainText("14 tool calls · 1 error");
  await expect(bar(page)).toContainText("1.83 of 50.00 credits");
  await expect(page.getByTestId("running-turn-elapsed")).toHaveText(/^01:2[5-9]$/);

  await push(page, [
    ["tool.call", { id: "t2", name: "tool_call", input: SEARCH }, 4],
    ["tool.call", { id: "t3", name: "view_file", input: "{}" }, 5],
    ["tool.result", { id: "t1", name: "run_python", text: "ok", is_err: false }, 6],
  ]);
  await expect(page.getByTestId("running-turn-activity")).toHaveText("Searching inbox · Reading file");

  await page.getByRole("button", { name: "Context 18%" }).click();
  await expect(page.getByRole("dialog")).toContainText("180.0k of 1.00M tokens");
  await expect(page.getByRole("dialog")).toContainText("2.80M tokens");
  await page.keyboard.press("Escape");

  const { violations } = await new AxeBuilder({ page }).include('[data-testid="running-turn-bar"]').analyze();
  expect(violations).toEqual([]);

  await push(page, [["turn.progress", { ...PROGRESS, tool_calls: 15, cost_usd: 2.5, current_activity: "", finishing: true }]]);
  await expect(bar(page)).toContainText("Answering now…");
  await expect(bar(page)).toContainText("2.50 of 50.00 credits");

  await push(page, [["text.replace", { text: "Done." }, 7], ["turn.completed", { cost_usd: 2.6 }, 8]]);
  await expect(bar(page)).toHaveCount(0);
});

test("the button says what it does on hover and on focus, whole and above it", async ({ page }) => {
  await startTurn(page);
  const tip = page.locator('[data-slot="tooltip-content"]');
  const shown = async (text: string) => {
    await expect(tip).toContainText(text);
    // It slides into place, so its position is read until it settles.
    await expect(async () => {
      const [t, b] = [await tip.boundingBox(), await page.getByTestId("finish-turn").boundingBox()];
      expect(t!.y).toBeGreaterThanOrEqual(0);
      expect(t!.y + t!.height).toBeLessThanOrEqual(b!.y);
      expect(t!.x).toBeGreaterThanOrEqual(0);
      expect(t!.x + t!.width).toBeLessThanOrEqual(page.viewportSize()!.width);
    }).toPass({ timeout: 5_000 });
  };
  await finishButton(page).hover();
  await shown("Stop using tools and answer now with what's already gathered.");
  // In steps, as a hand moves: the tooltip waits to see the pointer is not on its way to it.
  await page.mouse.move(0, 0, { steps: 8 });
  await expect(tip).toHaveCount(0);

  await page.getByRole("button", { name: "Stop generating" }).focus();
  await page.keyboard.press("Shift+Tab");
  await expect(finishButton(page)).toBeFocused();
  await shown("Stop using tools and answer now with what's already gathered.");
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("finish-turn")).toBeFocused();
  // Pressing closes it. Radix drops a reopening during that fade, so wait it out.
  await expect(tip).toHaveCount(0);
  await page.getByTestId("finish-turn").hover();
  await shown("Wrapping up now without running any more tools.");
});

test("the status line says what the tools are on, then that it is answering", async ({ page }) => {
  await startTurn(page);
  const status = page.getByTestId("assistant-working-status");
  await expect(status).toHaveText("Running Python");
  await push(page, [["tool.call", { id: "t2", name: "tool_call", input: SEARCH }, 4]]);
  await expect(status).toHaveText("Running Python · Searching inbox");
  await push(page, [["tool.result", { id: "t1", name: "run_python", text: "ok", is_err: false }, 5]]);
  await expect(status).toHaveText("Searching inbox for “Amazon”· 1 step");
  const steps = page.getByTestId("assistant-recent-steps");
  await expect(steps.getByRole("listitem")).toHaveText(["Running Python"]);
  const { violations } = await new AxeBuilder({ page }).include('[data-testid="assistant-recent-steps"]').include('[data-testid="assistant-working-status"]').analyze();
  expect(violations).toEqual([]);
  await finishButton(page).click();
  await expect(status).toHaveText("Answering now…");
  await push(page, [["text.replace", { text: "Done." }, 6], ["turn.completed", { cost_usd: 1 }, 7]]);
  await expect(page.getByText("Done.", { exact: true })).toBeVisible();
  await expect(steps).toHaveCount(0);
});

test("a phone keeps the finish control beside Stop, inside the screen", async ({ page, context }) => {
  await context.addInitScript(() => window.localStorage.setItem("chat-show-stats", "1"));
  await page.setViewportSize({ width: 360, height: 740 });
  await startTurn(page);
  // The label is written out, not only the icon, and neither state pushes Stop off.
  await expect(page.getByText("Answer now", { exact: true })).toBeVisible();
  const inside = async (box: Locator) => {
    const r = await box.boundingBox();
    expect(r!.x).toBeGreaterThanOrEqual(0);
    expect(r!.x + r!.width).toBeLessThanOrEqual(360);
    return r!;
  };
  for (const box of [finishButton(page), page.getByRole("button", { name: "Stop generating" }), bar(page)]) await inside(box);
  await finishButton(page).click();
  await expect(page.getByTestId("finish-turn")).toHaveText("Answering now…");
  const pressed = await inside(page.getByTestId("finish-turn"));
  const stop = await inside(page.getByRole("button", { name: "Stop generating" }));
  expect(pressed.x + pressed.width).toBeLessThanOrEqual(stop.x);
  expect(Math.abs(pressed.y + pressed.height / 2 - (stop.y + stop.height / 2))).toBeLessThan(2);
});
