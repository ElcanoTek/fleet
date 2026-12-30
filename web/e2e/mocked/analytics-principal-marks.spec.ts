import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";

// Mocked e2e for /analytics (#2105 QA): a row whose principal nothing has now
// says which of two things is known, in the page's language. "Deleted" is
// only for a key or account the server knows existed (principal_deleted); an
// email no account has and none is recorded as deleted under (a webhook can
// open chats for any address), or a budget's key_id with no sign it ever
// existed, is marked missing (principal_missing) — never "deleted". Checked
// on Team Adoption (the row name, the engagement cell's reason and the note
// under the table), on Spend & Budgets (the usage table grouped by user and
// the budgets table) and on Problem Chats & Friction (a task whose owner's
// account was deleted, owner_deleted, against one with no account at all),
// in English, Spanish and Portuguese.

const DAYS = Array.from({ length: 10 }, (_, i) => `2026-06-${String(i + 1).padStart(2, "0")}`);
const GONE_ID = "b663d474-d587-4cb2-8c16-5898aa0a3e26";

const ALICE = "alice@example.com";
const DAVE = "dave@example.com";
const HOOK = "hook@example.com";

function adoptionUser(user: string, activeDays: number, mark: Record<string, unknown> = {}) {
  return {
    user,
    cost_usd: 1,
    task_cost_usd: 0,
    chat_cost_usd: 1,
    prompt_tokens: 1000 * activeDays,
    completion_tokens: 0,
    cached_tokens: 0,
    task_iterations: 0,
    chat_turns: activeDays,
    active_days: activeDays,
    last_active: DAYS[activeDays - 1],
    prev_cost_usd: 0,
    prev_tokens: 0,
    daily_tokens: DAYS.map((_, i) => (i < activeDays ? 1000 : 0)),
    ...mark,
  };
}

const DELETED_ACCOUNT = { label: "(deleted account)", principal_deleted: true };
const NO_ACCOUNT = { label: "(no account)", principal_missing: true };

const USAGE_NOTE =
  "Cost figures cover only runs with model pricing available; native-provider runs accrue no cost unless a pricing override is configured (#289). Token totals are complete regardless of pricing configuration.";

const ADOPTION_REPORT = {
  from: "2026-06-01T00:00:00Z",
  to: "2026-06-11T00:00:00Z",
  prev_from: "2026-05-22T00:00:00Z",
  days: DAYS,
  // Token order: hook, the deleted id, dave's email, alice.
  users: [
    adoptionUser(HOOK, 9, NO_ACCOUNT),
    adoptionUser(GONE_ID, 8, DELETED_ACCOUNT),
    adoptionUser(DAVE, 7, DELETED_ACCOUNT),
    adoptionUser(ALICE, 6),
  ],
  inactive_users: [],
  daily: DAYS.map((day) => ({ day, cost_usd: 0.4, tokens: 4000, actions: 4, active_users: 1 })),
  totals: {
    active_users: 1,
    prev_active_users: 0,
    new_active_users: 1,
    registered_users: 1,
    cost_usd: 4,
    prev_cost_usd: 0,
    tokens: 30_000,
    prev_tokens: 0,
    cached_tokens: 0,
    chat_turns: 30,
    task_iterations: 0,
  },
  sources: ["tasks", "chat", "accounts"],
  note:
    USAGE_NOTE +
    " Token volume measures how much someone uses the agents, not the quality of what they produce with them — read this as an adoption signal, not a performance grade.",
};

function bucket(key: string, costUSD: number, mark: Record<string, unknown> = {}) {
  return {
    key,
    cost_usd: costUSD,
    prompt_tokens: 100,
    completion_tokens: 0,
    cached_tokens: 0,
    uncached_tokens: 0,
    cache_hit_rate_pct: 0,
    task_cost_usd: 0,
    chat_cost_usd: costUSD,
    task_iterations: 0,
    chat_turns: 1,
    ...mark,
  };
}

// Cost order: hook, the deleted id, dave's email, alice.
const USAGE_REPORT = {
  group_by: "user",
  from: "2026-06-01T00:00:00Z",
  to: "2026-07-01T00:00:00Z",
  buckets: [
    bucket(HOOK, 4, NO_ACCOUNT),
    bucket(GONE_ID, 3, DELETED_ACCOUNT),
    bucket(DAVE, 2, DELETED_ACCOUNT),
    bucket(ALICE, 1),
  ],
  totals: bucket("", 10),
  sources: ["tasks", "chat"],
  note: USAGE_NOTE,
};

function budget(id: string, scope: string, principalID: string, mark: Record<string, unknown> = {}) {
  return {
    id,
    scope,
    principal_id: principalID,
    window: "month",
    hard_usd: 50,
    window_start: "2026-06-01T00:00:00Z",
    window_end: "2026-07-01T00:00:00Z",
    spend_usd: 1,
    spend_tokens: 10,
    soft_alerted: false,
    stops: "new_tasks",
    exhausted: false,
    created_at: "2026-06-01T00:00:00Z",
    updated_at: "2026-06-01T00:00:00Z",
    ...mark,
  };
}

const BUDGETS = [
  budget("b-gone-key", "key", "key_gone", { principal_label: "(deleted key)", principal_deleted: true }),
  budget("b-never-key", "key", "key_never", { principal_label: "(no such key)", principal_missing: true }),
  budget("b-gone-user", "user", DAVE, { principal_label: "(deleted account)", principal_deleted: true }),
  budget("b-never-user", "user", "never@example.com", { principal_label: "(no account)", principal_missing: true }),
];

// Problem Chats & Friction: a task whose owner's account was deleted has no
// owner email but owner_deleted; a task created with an API key has neither.
const ADMIN_STATS = {
  users: [],
  top_conversations: [],
  top_tasks: [
    { task_id: "t0000000-0000-4000-8000-000000000001", title: "Left behind", owner_email: "", owner_deleted: true, status: "success", model: "m", iterations: 2, prompt_tokens: 2000, completion_tokens: 0, cost_usd: 2 },
    { task_id: "t0000000-0000-4000-8000-000000000002", title: "Keyed intake", owner_email: "", status: "success", model: "m", iterations: 1, prompt_tokens: 1000, completion_tokens: 0, cost_usd: 1 },
  ],
};

async function mockAnalytics(page: Page) {
  await page.route("**/api/admin/stats", (route: Route) => route.fulfill({ json: ADMIN_STATS }));
  await page.route("**/api/orchestrator/**", async (route: Route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/orchestrator", "");
    if (path === "/me") return route.fulfill({ json: { authenticated: true, username: "e2e", role: "admin" } });
    if (path === "/admin/usage") return route.fulfill({ json: USAGE_REPORT });
    if (path === "/admin/usage/adoption") return route.fulfill({ json: ADOPTION_REPORT });
    if (path === "/admin/budgets") return route.fulfill({ json: { budgets: BUDGETS } });
    return route.fulfill({ json: {} });
  });
}

const EXPECTED = {
  en: {
    deletedAccount: "(deleted account)",
    noAccount: "(no account)",
    deletedKey: "(deleted key)",
    noKey: "(no such key)",
    missingReason: "An email address with no account",
    deletedReason: "A deleted account is no longer a person",
    unattributed: "(unattributed)",
  },
  es: {
    deletedAccount: "(cuenta eliminada)",
    noAccount: "(sin cuenta)",
    deletedKey: "(clave eliminada)",
    noKey: "(clave inexistente)",
    missingReason: "Una dirección de correo sin cuenta",
    deletedReason: "Una cuenta eliminada ya no es una persona",
    unattributed: "(sin atribuir)",
  },
  pt: {
    deletedAccount: "(conta excluída)",
    noAccount: "(sem conta)",
    deletedKey: "(chave excluída)",
    noKey: "(chave inexistente)",
    missingReason: "Um endereço de e-mail sem conta",
    deletedReason: "Uma conta excluída já não é uma pessoa",
    unattributed: "(sem atribuição)",
  },
} as const;

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

for (const lang of ["en", "es", "pt"] as const) {
  test(`${lang}: an email with no account is marked as such, never as a deleted account`, async ({ page }) => {
    const want = EXPECTED[lang];
    await mockAnalytics(page);

    await page.goto(`/analytics?tab=adoption&lang=${lang}`);
    await expect(page.locator("html")).toHaveAttribute("lang", lang);
    const rows = page.getByTestId("adoption-row");
    await expect(rows).toHaveCount(4);
    const names = await rows.evaluateAll((trs) => trs.map((tr) => (tr.querySelectorAll("td")[1]?.textContent ?? "").trim()));
    expect(names).toEqual([
      `${want.noAccount} · ${HOOK}`,
      `${want.deletedAccount} · ${GONE_ID}`,
      `${want.deletedAccount} · ${DAVE}`,
      ALICE,
    ]);
    // The no-account row has no engagement tier, and its own reason: the
    // tooltip on its "—" and a note under the table.
    const hookEngagement = rows.nth(0).locator("td").nth(6);
    await expect(hookEngagement.locator(".adoption-tier")).toHaveCount(0);
    await expect(hookEngagement).toHaveAttribute("title", new RegExp(`^${want.missingReason}`));
    await expect(rows.nth(2).locator("td").nth(6)).toHaveAttribute("title", new RegExp(`^${want.deletedReason}`));
    await expect(rows.nth(3).locator(".adoption-tier")).toHaveCount(1);
    await expect(page.getByTestId("adoption-missing-note")).toContainText(want.missingReason);
    await expect(page.getByTestId("adoption-deleted-note")).toContainText(want.deletedReason);

    await page.goto(`/analytics?tab=usage&lang=${lang}`);
    const usageRows = page.getByTestId("usage-row");
    await expect(usageRows).toHaveCount(4);
    const usageNames = await usageRows.evaluateAll((trs) => trs.map((tr) => (tr.querySelector("td")?.textContent ?? "").trim()));
    expect(usageNames).toEqual([
      `${want.noAccount} · ${HOOK}`,
      `${want.deletedAccount} · ${GONE_ID}`,
      `${want.deletedAccount} · ${DAVE}`,
      ALICE,
    ]);
    const budgetRows = page.getByTestId("budget-row");
    await expect(budgetRows).toHaveCount(4);
    const principals = await budgetRows.evaluateAll((trs) => trs.map((tr) => (tr.querySelectorAll("td")[1]?.textContent ?? "").trim()));
    expect(principals).toEqual([
      `${want.deletedKey} · key_gone`,
      `${want.noKey} · key_never`,
      `${want.deletedAccount} · ${DAVE}`,
      `${want.noAccount} · never@example.com`,
    ]);

    await page.goto(`/analytics?tab=outliers&lang=${lang}`);
    const taskRows = page.getByTestId("outliers-task-row");
    await expect(taskRows).toHaveCount(2);
    const owners = await taskRows.evaluateAll((trs) => trs.map((tr) => (tr.querySelectorAll("td")[1]?.textContent ?? "").trim()));
    expect(owners).toEqual([want.deletedAccount, want.unattributed]);
  });
}
