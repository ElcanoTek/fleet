import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";

// Mocked e2e for /analytics in Spanish and Portuguese (#2105 QA): the Team
// Adoption leaderboard's engagement tier and the Budgets table's scope, window
// and status show in the page's language, never as the English values the
// API sends or the panel works out ("power", "user", "month", "exhausted", …).

const DAYS = Array.from({ length: 10 }, (_, i) => `2026-06-${String(i + 1).padStart(2, "0")}`);

// Active 6, 3 and 1 of 10 days: one user per engagement tier.
function adoptionUser(user: string, activeDays: number) {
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
  };
}

const USAGE_NOTE =
  "Cost figures cover only runs with model pricing available; native-provider runs accrue no cost unless a pricing override is configured (#289). Token totals are complete regardless of pricing configuration.";

const ADOPTION_REPORT = {
  from: "2026-06-01T00:00:00Z",
  to: "2026-06-11T00:00:00Z",
  prev_from: "2026-05-22T00:00:00Z",
  days: DAYS,
  users: [adoptionUser("ana@example.com", 6), adoptionUser("bea@example.com", 3), adoptionUser("cai@example.com", 1)],
  inactive_users: [],
  daily: DAYS.map((day) => ({ day, cost_usd: 0.3, tokens: 1000, actions: 1, active_users: 1 })),
  totals: {
    active_users: 3,
    prev_active_users: 0,
    new_active_users: 3,
    registered_users: 3,
    cost_usd: 3,
    prev_cost_usd: 0,
    tokens: 10_000,
    prev_tokens: 0,
    cached_tokens: 0,
    chat_turns: 10,
    task_iterations: 0,
  },
  sources: ["tasks", "chat", "accounts"],
  note:
    USAGE_NOTE +
    " Token volume measures how much someone uses the agents, not the quality of what they produce with them — read this as an adoption signal, not a performance grade.",
};

const EMPTY_BUCKET = {
  key: "",
  cost_usd: 0,
  prompt_tokens: 0,
  completion_tokens: 0,
  cached_tokens: 0,
  uncached_tokens: 0,
  cache_hit_rate_pct: 0,
  task_cost_usd: 0,
  chat_cost_usd: 0,
  task_iterations: 0,
  chat_turns: 0,
};

const USAGE_REPORT = {
  group_by: "user",
  from: "2026-06-01T00:00:00Z",
  to: "2026-07-01T00:00:00Z",
  buckets: [],
  totals: EMPTY_BUCKET,
  sources: ["tasks", "chat"],
  note: USAGE_NOTE,
};

function budget(overrides: Record<string, unknown>) {
  return {
    id: "b",
    scope: "user",
    principal_id: "ana@example.com",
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
    ...overrides,
  };
}

// Every scope, window and status once: ok, alerted (the soft alert fired)
// and exhausted (spend reached the hard bound).
const BUDGETS = [
  budget({ id: "b-user", scope: "user", window: "day" }),
  budget({ id: "b-key", scope: "key", principal_id: "key_1", window: "week", soft_usd: 1, soft_alerted: true }),
  budget({ id: "b-project", scope: "project", principal_id: "proj_1", window: "month", spend_usd: 50, exhausted: true }),
];

async function mockAnalytics(page: Page) {
  await page.route("**/api/orchestrator/**", async (route: Route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/orchestrator", "");
    if (path === "/me") return route.fulfill({ json: { authenticated: true, username: "e2e", role: "admin" } });
    if (path === "/admin/usage") return route.fulfill({ json: USAGE_REPORT });
    if (path === "/admin/usage/adoption") return route.fulfill({ json: ADOPTION_REPORT });
    if (path === "/admin/budgets") return route.fulfill({ json: { budgets: BUDGETS } });
    return route.fulfill({ json: {} });
  });
}

const ENGLISH = {
  tier: ["power", "regular", "light"],
  scope: ["user", "key", "project"],
  window: ["day", "week", "month"],
  status: ["ok", "alerted", "exhausted"],
};

const EXPECTED = {
  es: {
    tier: ["intensivo", "habitual", "ocasional"],
    scope: ["usuario", "clave", "proyecto"],
    window: ["día", "semana", "mes"],
    status: ["correcto", "alerta enviada", "agotado"],
  },
  pt: {
    tier: ["intensivo", "habitual", "ocasional"],
    scope: ["usuário", "chave", "projeto"],
    window: ["dia", "semana", "mês"],
    status: ["correto", "alerta enviado", "esgotado"],
  },
} as const;

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

for (const lang of ["es", "pt"] as const) {
  test(`${lang}: the adoption leaderboard and the budgets table show no English tier, scope, window or status`, async ({ page }) => {
    await mockAnalytics(page);

    await page.goto(`/analytics?tab=adoption&lang=${lang}`);
    await expect(page.locator("html")).toHaveAttribute("lang", lang);
    const rows = page.getByTestId("adoption-row");
    await expect(rows).toHaveCount(3);
    const tiers = await page.getByTestId("adoption-table").locator(".adoption-tier").allTextContents();
    expect(tiers).toEqual([...EXPECTED[lang].tier]);
    for (const word of ENGLISH.tier) expect(tiers).not.toContain(word);
    // The server's note above the leaderboard is in the page's language too.
    await expect(page.getByTestId("adoption-note")).not.toContainText("adoption signal");

    await page.goto(`/analytics?tab=usage&lang=${lang}`);
    const budgetRows = page.getByTestId("budget-row");
    await expect(budgetRows).toHaveCount(3);
    const cells = await budgetRows.evaluateAll((trs) =>
      trs.map((tr) =>
        // The status alone: an exhausted row goes on to say until when.
        [...tr.querySelectorAll("td")].map((td) =>
          ((td.dataset.testid === "budget-status" ? td.firstChild?.textContent : td.textContent) ?? "").trim(),
        ),
      ),
    );
    const column = (index: number) => cells.map((row) => row[index]);
    expect(column(0)).toEqual([...EXPECTED[lang].scope]);
    expect(column(2)).toEqual([...EXPECTED[lang].window]);
    expect(column(7)).toEqual([...EXPECTED[lang].status]);
    for (const [index, words] of [[0, ENGLISH.scope], [2, ENGLISH.window], [7, ENGLISH.status]] as const) {
      for (const word of words) expect(column(index)).not.toContain(word);
    }
    await expect(page.getByTestId("usage-note")).not.toContainText("Cost figures cover");
  });
}
