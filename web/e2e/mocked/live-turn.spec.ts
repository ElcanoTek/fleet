import { AxeBuilder } from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { mockChatBoot } from "./_mocks";
import { loginViaCookie } from "./_session";

// The running turn (docs/LIVE-TURN-BAR.md): its numbers show only with "Show
// details" on; "Finish with what you have" is beside Stop either way.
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
  // Nothing to name in the request until the server has named the turn.
  await expect(finishButton(page)).toBeDisabled({ timeout: 15_000 });
  await push(page, [
    ["turn.started", { turn_id: "turn-1", persona: "default" }, 2],
    ["tool.call", { id: "t1", name: "run_python", input: "{}" }, 3],
    ["turn.progress", PROGRESS],
  ]);
  await expect(finishButton(page)).toBeEnabled();
  return finishes;
}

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

const finishButton = (page: Page) => page.getByRole("button", { name: "Finish with what you have" });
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
  const finishing = page.getByRole("button", { name: "Finishing with gathered results…" });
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

  await page.getByRole("button", { name: "Context 18%" }).click();
  await expect(page.getByRole("dialog")).toContainText("180.0k of 1.00M tokens");
  await expect(page.getByRole("dialog")).toContainText("2.80M tokens");
  await page.keyboard.press("Escape");

  const { violations } = await new AxeBuilder({ page }).include('[data-testid="running-turn-bar"]').analyze();
  expect(violations).toEqual([]);

  await push(page, [["turn.progress", { ...PROGRESS, tool_calls: 15, cost_usd: 2.5, current_activity: "", finishing: true }]]);
  await expect(bar(page)).toContainText("Finishing with gathered results…");
  await expect(bar(page)).toContainText("2.50 of 50.00 credits");

  await push(page, [["text.replace", { text: "Done." }, 4], ["turn.completed", { cost_usd: 2.6 }, 5]]);
  await expect(bar(page)).toHaveCount(0);
});

test("a phone says the turn is finishing, which the icon alone does not", async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 740 });
  await startTurn(page);
  await finishButton(page).click();
  await expect(page.locator("p", { hasText: "Finishing with gathered results…" })).toBeVisible();
});

test("a phone keeps the finish control beside Stop, inside the screen", async ({ page, context }) => {
  await context.addInitScript(() => window.localStorage.setItem("chat-show-stats", "1"));
  await page.setViewportSize({ width: 360, height: 740 });
  await startTurn(page);
  for (const box of [finishButton(page), page.getByRole("button", { name: "Stop generating" }), bar(page)]) {
    const r = await box.boundingBox();
    expect(r!.x).toBeGreaterThanOrEqual(0);
    expect(r!.x + r!.width).toBeLessThanOrEqual(360);
  }
});
