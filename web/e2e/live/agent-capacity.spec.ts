import { test, expect } from "./fixtures";

// LIVE agent-capacity indicator: GET /api/agent-capacity answered by the real
// admission limiter (internal/admission, wired in cmd/fleet) through the
// browser tier's passthrough row, and drawn in the sidebar. The mocked spec
// covers the indicator's states; this proves the wiring end to end.

test.describe("live agent capacity", () => {
  test("the sidebar shows the box's real agent pool", async ({ page, login }) => {
    await login();

    const res = await page.request.get("/api/agent-capacity");
    expect(res.status()).toBe(200);
    expect(res.headers()["cache-control"]).toContain("no-store");
    const body = (await res.json()) as {
      total: number;
      in_use: number;
      available: number;
      scheduled: number;
      interactive: number;
      scheduled_max: number;
    };
    expect(body.total).toBeGreaterThan(0);
    expect(body.in_use + body.available).toBe(body.total);
    expect(body.scheduled + body.interactive).toBe(body.in_use);
    expect(body.scheduled_max).toBeLessThanOrEqual(body.total);

    // "All N agents free", "M of N agents busy" or "All N agents busy",
    // whichever the pool is at when the sidebar reads it; a pool of one is
    // "The agent is busy" or "The agent is free".
    await expect(page.getByTestId("agent-capacity")).toContainText(
      body.total === 1 ? /\bThe agent is (busy|free)/ : new RegExp(`\\b${body.total} agents (busy|free)`),
      { timeout: 15_000 },
    );
  });
});
