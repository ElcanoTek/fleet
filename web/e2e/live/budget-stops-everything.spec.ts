import { randomUUID } from "node:crypto";
import type { Page } from "@playwright/test";
import { creds, expect, test } from "./fixtures";
import { startFakeSmtp } from "./fakeSmtp";
import { dbRows } from "./liveDb";

// LIVE: a budget whose hard limit stops everything (docs/BUDGETS.md). The
// spend is what the fake model's replies were really metered at; the limit is
// in tokens, because the fake has no price. Slots are brought forward by
// setting their due time in the database, as in patrol-alerts.spec.ts.

const REPLY = "fake-llm reply (no scenario marker matched).";
const OTHER = { email: "budget-other@example.com", password: "budget-other-password" };

const origin = (page: Page) => ({ Origin: new URL(page.url()).origin });
const conversation = (page: Page) => page.getByRole("region", { name: "Conversation" });
const composer = (page: Page) => page.getByPlaceholder(/message .* ai/i);

async function send(page: Page, text: string) {
  await composer(page).fill(text);
  await composer(page).press("Enter");
}

/** The id of the person's one chat. The page shows the turn as running as soon
 *  as a message is sent, a moment before the server has made its chat. */
async function onlyChat(page: Page): Promise<string> {
  let ids: string[] = [];
  await expect
    .poll(async () => {
      const list = (await (await page.request.get("/api/conversations")).json()) as { conversations: { id: string }[] | null };
      ids = (list.conversations ?? []).map((c) => c.id);
      return ids.length;
    })
    .toBe(1);
  return ids[0];
}

/** Puts a message in the chat's queue behind its running turn. Typed text
 *  would be read by that turn if it comes before the model is asked. */
async function queueBehind(page: Page, conv: string, message: string) {
  const id = randomUUID();
  const res = await page.request.post("/api/chat", {
    headers: origin(page),
    data: { message, conversation_id: conv, input_id: id, submission_id: id, mode: "queue" },
  });
  expect(res.status(), await res.text()).toBe(202);
}

/** Saves the person's daily budget; leaves out `stops` when not given. */
async function saveBudget(page: Page, hardTokens: number, stops?: string) {
  const res = await page.request.post("/api/orchestrator/admin/budgets", {
    headers: origin(page),
    data: { scope: "user", principal_id: creds.email, window: "day", hard_tokens: hardTokens, ...(stops ? { stops } : {}) },
  });
  expect(res.ok(), await res.text()).toBe(true);
}

async function dropBudgets(page: Page) {
  const list = (await (await page.request.get("/api/orchestrator/admin/budgets")).json()) as { budgets: { id: string }[] | null };
  for (const b of list.budgets ?? []) {
    await page.request.delete(`/api/orchestrator/admin/budgets/${b.id}`, { headers: origin(page) });
  }
}

const metered = (email: string) =>
  Number(
    dbRows(`SELECT COALESCE(SUM(prompt_tokens + completion_tokens), 0) FROM chat.turn_metrics WHERE user_email = :'e';`, { e: email })[0][0],
  );
const userTurns = (conv: string) =>
  Number(dbRows(`SELECT count(*) FROM chat.turn_metrics WHERE conversation_id = :'c';`, { c: conv })[0][0]);

test.describe("live budget that stops everything", () => {
  test("at the limit nothing new starts and nothing is lost; raising it lets all of it go on", async ({ page, login, browser }) => {
    test.setTimeout(300_000);
    await login();
    await dropBudgets(page);
    const smtp = await startFakeSmtp();
    let task = "";
    try {
      const mail = await page.request.put("/api/admin/notify-settings", {
        headers: origin(page),
        data: { notify_on: "failure", smtp_host: "127.0.0.1", smtp_port: String(smtp.port), smtp_from: "fleet@example.com" },
      });
      expect(mail.ok(), await mail.text()).toBe(true);

      // Work that starts by itself: a patrol in a chat, and a recurring task.
      await send(page, "hello");
      await expect(conversation(page)).toContainText(REPLY, { timeout: 60_000 });
      const conv = await onlyChat(page);
      const made = await page.request.post(`/api/conversations/${conv}/schedules`, {
        headers: origin(page),
        data: { title: "Deal pacing", prompt: "Check the deals", cron: "0 9 1 1 *", timezone: "UTC" },
      });
      expect(made.ok(), await made.text()).toBe(true);
      const patrol = ((await made.json()) as { schedule: { id: string } }).schedule.id;
      const recurring = await page.request.post("/api/orchestrator/tasks", {
        headers: origin(page),
        data: { prompt: "weekly report [[scenario:sched-task]]", recurrence: "0 9 1 1 *" },
      });
      expect(recurring.ok(), await recurring.text()).toBe(true);
      task = ((await recurring.json()) as { id?: string; task_id?: string }).id ?? "";
      expect(task).not.toBe("");

      const patrolDue = () =>
        dbRows(`UPDATE sched.chat_schedules SET next_run_at = extract(epoch FROM now())::bigint - 1 WHERE id = :'id';`, { id: patrol });
      const taskDue = () =>
        dbRows(`UPDATE sched.tasks SET scheduled_for = now() - interval '1 minute' WHERE id = :'id' AND status = 'scheduled';`, { id: task });
      const patrolRuns = () =>
        dbRows(`SELECT outcome, reason FROM sched.chat_schedule_runs WHERE schedule_id = :'id' ORDER BY id;`, { id: patrol });

      // The administrator sets a budget below what is spent already. The form
      // says it stops everything before it is saved.
      await expect.poll(() => metered(creds.email)).toBeGreaterThan(0);
      await page.goto("/analytics");
      await page.getByRole("tab", { name: "Spend & Budgets" }).click();
      await expect(page.getByTestId("budget-stops-hint")).toContainText("new chat messages, patrols, scheduled runs");
      await page.getByLabel("Budget window").selectOption("day");
      await page.getByLabel("Budget principal").fill(creds.email);
      await page.getByLabel("Hard token bound").fill("1");
      await page.getByRole("button", { name: "Save budget" }).click();
      const stops = page.getByTestId("budget-stops");
      await expect(stops).toHaveText("Everything");

      // A message is refused, with the reason, and stays in the composer.
      await page.goto(`/chat?c=${conv}`);
      await expect(conversation(page)).toContainText(REPLY);
      await send(page, "please keep this text");
      const notice = page.getByTestId("composer-budget-notice");
      await expect(notice).toContainText(`The budget of ${creds.email} has reached its limit`);
      await expect(composer(page)).toHaveValue("please keep this text");
      await expect(conversation(page)).not.toContainText("please keep this text");
      expect(userTurns(conv)).toBe(1);

      // The patrol's slot and the task's run are skipped, each with the reason.
      patrolDue();
      taskDue();
      await expect.poll(patrolRuns, { timeout: 45_000 }).toEqual([["busy", "budget"]]);
      await expect
        .poll(() => dbRows(`SELECT status, skip_count, scheduled_for > now() FROM sched.tasks WHERE id = :'id';`, { id: task })[0], { timeout: 45_000 })
        .toEqual(["scheduled", "1", "t"]);
      expect(dbRows(`SELECT last_skip_reason FROM sched.tasks WHERE id = :'id';`, { id: task })[0][0]).toContain(
        `the budget of ${creds.email} has reached its limit`,
      );
      // Skipped is not failed: no run result, no streak.
      expect(dbRows(`SELECT failure_streak FROM sched.chat_schedules WHERE id = :'id';`, { id: patrol })[0][0]).toBe("0");
      expect(dbRows(`SELECT count(*) FROM sched.chat_schedule_run_results WHERE schedule_id = :'id';`, { id: patrol })[0][0]).toBe("0");

      // A second slot adds no second email.
      patrolDue();
      await expect.poll(() => patrolRuns().length, { timeout: 45_000 }).toBe(2);
      await expect.poll(() => smtp.mails.length).toBe(1);
      expect(smtp.mails[0].to).toEqual([creds.email]);
      expect(smtp.mails[0].data).toContain("Budget limit reached");
      expect(smtp.mails[0].data).not.toContain("Check the deals");

      // What the person and the administrator see of it. Both are due once
      // more before the day's window ends, and so miss a run.
      const inWindow = `(date_trunc('day', now() AT TIME ZONE 'utc') + interval '1 day' - interval '1 second') AT TIME ZONE 'utc'`;
      dbRows(`UPDATE sched.chat_schedules SET next_run_at = extract(epoch FROM ${inWindow})::bigint WHERE id = :'id';`, { id: patrol });
      dbRows(`UPDATE sched.tasks SET scheduled_for = ${inWindow} WHERE id = :'id';`, { id: task });
      // In a tab of their own, so that the chat keeps its unsent text.
      const desk = await page.context().newPage();
      await desk.goto("/patrols");
      const card = desk.getByTestId("patrol-card");
      await card.getByRole("button", { expanded: false }).first().click();
      await expect(card.getByTestId("patrol-runs")).toContainText("Skipped: the budget had reached its limit");
      await desk.goto("/analytics");
      await desk.getByRole("tab", { name: "Spend & Budgets" }).click();
      const held = desk.getByTestId("budget-held");
      await expect(held).toContainText("No new work starts until");
      await expect(held).toContainText("1 patrol or timer skipping its runs");
      await expect(held).toContainText("scheduled task");
      await desk.close();

      // Someone else is not affected.
      const other = await browser.newContext({ baseURL: new URL(page.url()).origin });
      try {
        const added = await page.request.post("/api/admin/users", { headers: origin(page), data: { ...OTHER, role: "member" } });
        expect(added.ok() || added.status() === 409, await added.text()).toBe(true);
        const theirs = await other.newPage();
        await theirs.goto("/login");
        await theirs.getByLabel(/email/i).fill(OTHER.email);
        await theirs.getByLabel(/password/i).fill(OTHER.password);
        await theirs.getByRole("button", { name: /sign in|log in|continue/i }).click();
        await theirs.waitForURL((url) => !url.pathname.startsWith("/login"));
        await send(theirs, "hello from someone else");
        await expect(conversation(theirs)).toContainText(REPLY, { timeout: 60_000 });
      } finally {
        await other.close();
      }

      // Raising the limit: the kept text goes out, and both schedules run.
      await saveBudget(page, 100_000_000);
      await expect(composer(page)).toHaveValue("please keep this text");
      await composer(page).press("Enter");
      await expect(conversation(page).getByText(REPLY)).toHaveCount(2, { timeout: 60_000 });
      patrolDue();
      taskDue();
      await expect.poll(() => patrolRuns().at(-1)?.[0], { timeout: 45_000 }).toBe("queued");
      await expect.poll(() => userTurns(conv), { timeout: 60_000 }).toBe(3);
      await expect
        .poll(() => dbRows(`SELECT status FROM sched.tasks WHERE id = :'id';`, { id: task })[0][0], { timeout: 45_000 })
        .not.toBe("scheduled");
    } finally {
      await dropBudgets(page);
      if (task) await page.request.post(`/api/orchestrator/tasks/${task}/cancel`, { headers: origin(page) });
      await page.request.delete("/api/admin/notify-settings", { headers: origin(page) });
      await smtp.close();
    }
  });

  test("a queued message waits, marked, and goes on by itself; a budget for new tasks only leaves chat alone", async ({ page, login }) => {
    test.setTimeout(180_000);
    await login();
    await dropBudgets(page);
    try {
      await send(page, "take your time [[scenario:slow-reply]]");
      await expect(page.getByRole("button", { name: "Stop generating" })).toBeVisible({ timeout: 30_000 });
      await queueBehind(page, await onlyChat(page), "and then this [[echo:HELD_ANSWERED]]");
      await page.reload();
      const answers = (text: string) => conversation(page).getByText(text, { exact: true });
      const row = page.getByTestId("queued-input");
      await expect(row).toHaveCount(1);
      // The first test's turns are spent already, so this is over at once;
      // the running turn is not cut off by it.
      await expect.poll(() => metered(creds.email)).toBeGreaterThan(0);
      await saveBudget(page, 1);
      await expect(conversation(page)).toContainText("FAKELLM_SLOW_REPLY_DONE", { timeout: 60_000 });
      await expect(row).toContainText("Budget limit reached: waits until", { timeout: 30_000 });
      const held = () =>
        dbRows(`SELECT state, budget_held_until > 0 FROM chat.chat_input_queue WHERE message LIKE 'and then this%' ORDER BY accepted_seq DESC LIMIT 1;`)[0];
      expect(held()).toEqual(["queued", "t"]);

      // It survives a reload, and goes on without anyone pressing anything.
      await page.reload();
      await expect(row).toContainText("Budget limit reached: waits until");
      await saveBudget(page, 100_000_000);
      // A new message goes behind it, however soon it is sent.
      await send(page, "and this last [[echo:LAST_ANSWERED]]");
      await expect.poll(() => held()[0], { timeout: 45_000 }).toBe("completed");
      await expect(answers("HELD_ANSWERED")).toHaveCount(1, { timeout: 60_000 });
      await expect(answers("LAST_ANSWERED")).toHaveCount(1, { timeout: 60_000 });
      await expect(row).toHaveCount(0);
      const said = await conversation(page).innerText();
      expect(said.indexOf("and then this")).toBeGreaterThan(-1);
      expect(said.indexOf("and this last")).toBeGreaterThan(said.indexOf("and then this"));

      // New tasks only: over the same limit, chat goes on and a task does not.
      await saveBudget(page, 1, "new_tasks");
      await send(page, "still talking [[echo:STILL_ANSWERED]]");
      await expect(answers("STILL_ANSWERED")).toHaveCount(1, { timeout: 60_000 });
      const refused = await page.request.post("/api/orchestrator/tasks", { headers: origin(page), data: { prompt: "one more" } });
      expect(refused.status()).toBe(402);
      // Saving the limit again without saying what it stops keeps that.
      await saveBudget(page, 2);
      const list = (await (await page.request.get("/api/orchestrator/admin/budgets")).json()) as { budgets: { stops: string }[] };
      expect(list.budgets.map((b) => b.stops)).toEqual(["new_tasks"]);

      // A limit above the server's per-run ceiling (50 credits by default)
      // says so before it is saved, and widening such a budget asks first.
      await dropBudgets(page);
      const capped = await page.request.post("/api/orchestrator/admin/budgets", {
        headers: origin(page),
        data: { scope: "user", principal_id: creds.email, window: "month", hard_usd: 500, stops: "new_tasks" },
      });
      expect(capped.ok(), await capped.text()).toBe(true);
      const saved = () => dbRows(`SELECT hard_usd::float8, stops FROM sched.budgets WHERE principal_id = :'e';`, { e: creds.email });
      await page.goto("/analytics");
      await page.getByRole("tab", { name: "Spend & Budgets" }).click();
      await page.getByLabel("Hard credit bound").fill("500");
      await expect(page.getByTestId("budget-cap-credits")).toContainText("stop the person's chats, patrols and runs at 50.00 credits in each window");
      await page.getByTestId("budget-stop-everything").click();
      const confirm = page.getByRole("dialog", { name: "Stop everything" });
      await expect(confirm).toContainText("at 50.00 credits in each window");
      expect(saved()).toEqual([["500", "new_tasks"]]);
      await confirm.getByRole("button", { name: "Stop everything" }).click();
      await expect(page.getByTestId("budget-stops")).toHaveText("Everything");
      expect(saved()).toEqual([["500", "everything"]]);
    } finally {
      await dropBudgets(page);
    }
  });
});
