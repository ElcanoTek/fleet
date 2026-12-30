import { afterEach, expect, it, vi } from "vitest";
import { render, screen, cleanup, within } from "@testing-library/react";
import type { AdoptionReport, AdoptionUser, BudgetStatus, UsageBucket, UsageReport } from "@/app/shared/lib/orchestratorApi";

// The Team Adoption and Spend & Budgets panels in Spanish and Portuguese
// (#2105 QA): the engagement tier, a budget's scope, window and status, the
// report's sources and its note reach the screen translated, never as the API's
// or the panel's English values. The language is read once per page load, so
// each case loads the panels afresh under ?lang=.

const adoption = vi.fn();
const usage = vi.fn();
const budgets = vi.fn();
vi.mock("@/app/shared/lib/orchestratorApi", () => ({
  orchestratorApi: {
    adoption: (...args: unknown[]) => adoption(...args),
    usage: (...args: unknown[]) => usage(...args),
    budgets: (...args: unknown[]) => budgets(...args),
  },
}));

afterEach(() => {
  cleanup();
  window.history.replaceState({}, "", "/");
  vi.resetModules();
});

// The notes as the server writes them (internal/sched/handlers usage.go and
// adoption.go).
const USAGE_NOTE =
  "Cost figures cover only runs with model pricing available; native-provider runs accrue no cost unless a pricing override is configured (#289). Token totals are complete regardless of pricing configuration.";
const ADOPTION_NOTE =
  USAGE_NOTE +
  " Token volume measures how much someone uses the agents, not the quality of what they produce with them — read this as an adoption signal, not a performance grade.";

const DAYS = Array.from({ length: 10 }, (_, i) => `2026-06-${String(i + 1).padStart(2, "0")}`);

function adoptionUser(user: string, activeDays: number): AdoptionUser {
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
    prev_cost_usd: 0,
    prev_tokens: 0,
    daily_tokens: DAYS.map((_, i) => (i < activeDays ? 1000 : 0)),
  };
}

const ADOPTION: AdoptionReport = {
  from: "2026-06-01T00:00:00Z",
  to: "2026-06-11T00:00:00Z",
  prev_from: "2026-05-22T00:00:00Z",
  days: DAYS,
  // 6 of 10 days → power, 3 → regular, 1 → light.
  users: [adoptionUser("ana@example.com", 6), adoptionUser("bea@example.com", 3), adoptionUser("cai@example.com", 1)],
  inactive_users: [],
  daily: DAYS.map((day) => ({ day, cost_usd: 0, tokens: 1000, actions: 1, active_users: 1 })),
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
  note: ADOPTION_NOTE,
};

function bucket(): UsageBucket {
  return {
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
}

const USAGE: UsageReport = {
  group_by: "user",
  from: "2026-06-01T00:00:00Z",
  to: "2026-07-01T00:00:00Z",
  buckets: [],
  totals: bucket(),
  sources: ["tasks", "chat"],
  note: USAGE_NOTE,
};

function budget(overrides: Partial<BudgetStatus>): BudgetStatus {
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

// Every scope, window and status once: ok, alerted (the soft alert fired) and
// exhausted (spend reached the hard bound).
const BUDGETS: BudgetStatus[] = [
  budget({ id: "b-user", scope: "user", window: "day" }),
  budget({ id: "b-key", scope: "key", principal_id: "key_1", window: "week", soft_usd: 1, soft_alerted: true }),
  budget({ id: "b-project", scope: "project", principal_id: "proj_1", window: "month", spend_usd: 50, exhausted: true }),
];

async function localized(language: "es" | "pt") {
  window.history.replaceState({}, "", `/?lang=${language}`);
  vi.resetModules();
  const { translate } = await import("@/app/lib/i18n");
  return (source: string) => translate(language, source);
}

for (const language of ["es", "pt"] as const) {
  it(`${language}: Team Adoption shows each engagement tier, the sources and the note translated`, async () => {
    const t = await localized(language);
    adoption.mockReset();
    adoption.mockResolvedValue(ADOPTION);
    const { AdoptionPanel } = await import("./AdoptionPanel");
    render(<AdoptionPanel />);

    const rows = await screen.findAllByTestId("adoption-row");
    const tiers = rows.map((row) => row.querySelector(".adoption-tier")?.textContent);
    expect(tiers).toEqual([t("power"), t("regular"), t("light\u0004user")]);
    for (const english of ["power", "regular", "light"]) expect(tiers).not.toContain(english);

    expect(screen.getByTestId("adoption-note").textContent).toBe(t(ADOPTION_NOTE));
    expect(screen.getByTestId("adoption-note").textContent).not.toBe(ADOPTION_NOTE);
    expect(document.querySelector(".refresh-note")?.textContent).toContain(
      [t("tasks"), t("chat"), t("accounts")].join(" + "),
    );
    // The "new" chip names what had no previous-period baseline in words of
    // this language.
    const totals = screen.getByTestId("adoption-totals");
    expect(within(totals).getAllByTitle(t("No {0} in the previous period").replace("{0}", t("active users")))).toHaveLength(1);
  });

  it(`${language}: Spend & Budgets shows each budget's scope, window and status, and the note, translated`, async () => {
    const t = await localized(language);
    usage.mockReset();
    usage.mockResolvedValue(USAGE);
    budgets.mockReset();
    budgets.mockResolvedValue({ budgets: BUDGETS });
    const { UsagePanel } = await import("./UsagePanel");
    render(<UsagePanel />);

    const rows = await screen.findAllByTestId("budget-row");
    expect(rows).toHaveLength(3);
    const shown = (testId: string) => screen.getAllByTestId(testId).map((td) => td.textContent ?? "");
    const [scopes, windows] = [shown("budget-scope"), shown("budget-window")];
    expect(scopes).toEqual([t("user"), t("key"), t("project")]);
    expect(windows).toEqual([t("day"), t("week"), t("month")]);
    // The exhausted row goes on to say until when (docs/BUDGETS.md).
    const status = rows.map((row) => row.querySelector('[data-testid="budget-status"]')?.firstChild?.textContent ?? "");
    expect(status).toEqual([t("ok\u0004budget"), t("alerted"), t("exhausted")]);
    for (const english of ["user", "key", "project", "day", "week", "month", "ok", "alerted", "exhausted"]) {
      expect([...scopes, ...windows, ...status]).not.toContain(english);
    }

    expect((await screen.findByTestId("usage-note")).textContent).toBe(t(USAGE_NOTE));
    expect(screen.getByTestId("usage-note").textContent).not.toBe(USAGE_NOTE);
  });
}
