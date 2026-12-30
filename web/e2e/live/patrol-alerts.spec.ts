import type { APIRequestContext, Page } from "@playwright/test";
import { creds, expect, test } from "./fixtures";
import { startFakeSmtp } from "./fakeSmtp";
import { dbRows } from "./liveDb";

// LIVE: a patrol that keeps failing (docs/PATROL-ALERTS.md). The real
// scheduler fires it, the real agent loop asks a model that refuses, and the
// spec reads what that left: the run's result and its alerts in Postgres, the
// emails a real SMTP conversation delivered, and what the person sees.
//
// The clock seam: the patrol is due at 1 January, and each run is brought
// forward by setting its due time in the database, which the scheduler's
// own tick then finds. Run now would not do: its failures do not count.

const FAKE_LLM = `http://${process.env.FAKE_LLM_ADDR ?? "127.0.0.1:18090"}`;

const origin = (page: Page) => ({ Origin: new URL(page.url()).origin });

async function provider(request: APIRequestContext, up: boolean) {
  const res = await request.put(`${FAKE_LLM}/_fake/provider-switch?up=${up}`);
  expect(res.status()).toBe(204);
}

/** The chat's runs, oldest first: result, cause, alert. */
const results = (id: string) =>
  dbRows(
    `SELECT result, cause, alert FROM sched.chat_schedule_run_results WHERE schedule_id = :'id' ORDER BY started_at, finished_at;`,
    { id },
  );

const schedule = (id: string) =>
  dbRows(`SELECT status, pause_reason, failure_streak FROM sched.chat_schedules WHERE id = :'id';`, { id })[0];

test.describe("live patrol alerts", () => {
  test("a failing patrol shows red and alerts once, the third failure pauses it, Resume and a good run turn it green", async ({
    page,
    login,
  }) => {
    test.setTimeout(240_000);
    await login();
    await provider(page.request, false);
    const smtp = await startFakeSmtp();
    try {
      const saved = await page.request.put("/api/admin/notify-settings", {
        headers: origin(page),
        data: { notify_on: "failure", smtp_host: "127.0.0.1", smtp_port: String(smtp.port), smtp_from: "fleet@example.com" },
      });
      expect(saved.ok(), await saved.text()).toBe(true);

      // A chat with a patrol in it.
      const composer = page.getByPlaceholder(/message .* ai/i);
      await composer.fill("hello");
      await composer.press("Enter");
      await expect(page.getByRole("region", { name: "Conversation" })).toContainText("fake-llm reply", { timeout: 60_000 });
      const listed = (await (await page.request.get("/api/conversations")).json()) as { conversations: { id: string }[] };
      const conv = listed.conversations[0].id;
      const created = await page.request.post(`/api/conversations/${conv}/schedules`, {
        headers: origin(page),
        data: { title: "Deal pacing", prompt: "Check the deals [[scenario:provider-switch]]", cron: "0 9 1 1 *", timezone: "UTC" },
      });
      expect(created.ok(), await created.text()).toBe(true);
      const id = ((await created.json()) as { schedule: { id: string } }).schedule.id;

      // Before its first run it is neither green nor red.
      await page.goto("/patrols");
      const card = page.getByTestId("patrol-card");
      const dot = card.getByTestId("patrol-dot");
      await expect(dot).toHaveAttribute("data-tone", "none");

      const runOnSchedule = async (n: number) => {
        dbRows(`UPDATE sched.chat_schedules SET next_run_at = extract(epoch FROM now())::bigint - 1 WHERE id = :'id';`, { id });
        await expect
          .poll(() => results(id).filter(([result]) => result !== "running").length, { timeout: 45_000 })
          .toBe(n);
      };

      // The first failure: one alert, by email too.
      await runOnSchedule(1);
      expect(results(id)).toEqual([["failed", "model_error", "failure"]]);
      await expect.poll(() => smtp.mails.length).toBe(1);
      expect(smtp.mails[0].to).toEqual([creds.email]);
      expect(smtp.mails[0].data).toContain("Patrol failed: Deal pacing");
      expect(smtp.mails[0].data).toContain("The AI model refused the request.");
      expect(smtp.mails[0].data).not.toContain("FAKELLM");
      expect(smtp.mails[0].data).not.toContain("Check the deals");

      // Marked in the sidebar until the Patrols page is looked at, which
      // shows it red with the reason.
      await page.goto("/settings");
      const count = page.getByTestId("patrols-alert-count");
      await expect(count).toContainText("1");
      await page.goto("/patrols");
      await expect(dot).toHaveAttribute("data-tone", "bad");
      await expect(card.getByTestId("patrol-health")).toHaveText("The last run failed. The AI model refused the request.");
      await expect
        .poll(() => dbRows(`SELECT alert_unseen FROM sched.chat_schedules WHERE id = :'id';`, { id })[0][0])
        .toBe("f");
      await page.goto("/settings");
      await expect(page.getByTestId("nav-to-patrols")).toBeVisible();
      await expect(count).toHaveCount(0);

      // The second says nothing new.
      await runOnSchedule(2);
      expect(schedule(id)).toEqual(["active", "", "2"]);

      // The third pauses it and says so.
      await runOnSchedule(3);
      expect(results(id).map(([, , alert]) => alert)).toEqual(["failure", "", "paused"]);
      expect(schedule(id)).toEqual(["paused", "failures", "3"]);
      await expect.poll(() => smtp.mails.length).toBe(2);
      expect(smtp.mails[1].data).toContain("Patrol paused after repeated failures: Deal pacing");

      // The run history names each failure.
      await page.goto("/patrols");
      await card.getByRole("button", { expanded: false }).first().click();
      await expect(card.getByTestId("patrol-runs")).toContainText("Failed: The AI model refused the request.");

      // The chat's Patrol bar has the note, and Resume.
      await page.goto(`/chat?c=${conv}`);
      const bar = page.getByTestId("patrol-banner");
      await expect(bar.getByTestId("patrol-bar-health")).toContainText(
        "Paused because its runs kept failing. The AI model refused the request.",
      );
      await provider(page.request, true);
      await bar.getByRole("button", { name: "Resume" }).click();
      await expect(bar.getByRole("button", { name: "Pause" })).toBeVisible();
      expect(schedule(id)).toEqual(["active", "", "0"]);

      // A good run turns it green.
      await runOnSchedule(4);
      expect(results(id)[3]).toEqual(["succeeded", "", ""]);
      await expect(page.getByRole("region", { name: "Conversation" })).toContainText("FAKELLM_PROVIDER_BACK", { timeout: 45_000 });
      await expect(bar.getByTestId("patrol-bar-health")).toHaveCount(0, { timeout: 45_000 });
      await page.goto("/patrols");
      await expect(dot).toHaveAttribute("data-tone", "ok");
      await expect(card.getByTestId("patrol-health")).toHaveCount(0);
      expect(smtp.mails).toHaveLength(2);

      // Muted beside the other alerts, the next failure still shows in the
      // app, and sends nothing.
      await page.goto("/settings");
      const toggle = page.getByTestId("patrol-alerts-toggle");
      await expect(toggle).toHaveAttribute("aria-checked", "true");
      await toggle.click();
      await expect(toggle).toHaveAttribute("aria-checked", "false");
      await provider(page.request, false);
      await runOnSchedule(5);
      expect(results(id)[4]).toEqual(["failed", "model_error", "failure"]);
      await page.goto("/settings");
      await expect(count).toContainText("1");
      expect(smtp.mails).toHaveLength(2);
      await toggle.click();
      await expect(toggle).toHaveAttribute("aria-checked", "true");
    } finally {
      await page.request.delete("/api/admin/notify-settings", { headers: origin(page) });
      await provider(page.request, false);
      await smtp.close();
    }
  });
});
