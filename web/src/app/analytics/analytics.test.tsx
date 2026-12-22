import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { AnalyticsPage } from "./page";

let mockRole: string | undefined = "admin";
let mockSignedIn = true;
let mockUnreachable = false;

vi.mock("@/app/shared/hooks/useOrchestratorSession", () => ({
  useOrchestratorSession: () => ({
    ready: true,
    signedIn: mockSignedIn,
    username: "admin@example.com",
    role: mockRole,
    noAccess: false,
    unreachable: mockUnreachable,
    logout: async () => {},
  }),
}));

let mockPinnedModels: Array<{
  slug: string;
  label?: string;
  free?: boolean;
  inputPricePerMtok?: number;
  outputPricePerMtok?: number;
}> = [];

vi.mock("@/app/lib/useClientConfig", () => ({
  useClientConfig: () => ({
    branding: { app_name: "Fleet", logo_url: "" },
    models: { pinned: mockPinnedModels },
  }),
}));

vi.mock("@/app/shared/ui/NavRail", () => ({
  NavRail: ({ children }: { children?: ReactNode }) => <nav data-testid="nav-rail">{children}</nav>,
  useRailCollapse: () => ({
    collapsed: false,
    isNarrow: false,
    railReady: true,
    setCollapsed: () => {},
  }),
}));

vi.mock("@/app/orchestrator/UsagePanel", () => ({
  UsagePanel: () => <div data-testid="usage-panel-stub">Usage Panel</div>,
}));

vi.mock("@/app/orchestrator/AdoptionPanel", () => ({
  AdoptionPanel: () => <div data-testid="adoption-panel-stub">Adoption Panel</div>,
}));

const usageMock = vi.fn();
const splitMock = vi.fn();
const tasksMock = vi.fn();

vi.mock("@/app/shared/lib/orchestratorApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/app/shared/lib/orchestratorApi")>();
  return {
    ...actual,
    orchestratorApi: {
      ...actual.orchestratorApi,
      // The model mix's split=model calls have their own mock.
      usage: (...args: unknown[]) =>
        (args[0] as { split?: string } | undefined)?.split ? splitMock(...args) : usageMock(...args),
      tasks: (...args: unknown[]) => tasksMock(...args),
    },
  };
});

const SAMPLE_MODEL_REPORT = {
  group_by: "model" as const,
  from: "2026-11-01T00:00:00Z",
  to: "2026-11-10T00:00:00Z",
  sources: ["tasks", "chat"],
  note: "Cost figures cover only runs with model pricing available.",
  buckets: [
    {
      key: "openrouter/z-ai/glm-5.1",
      label: "",
      cost_usd: 0,
      task_cost_usd: 0,
      chat_cost_usd: 0,
      prompt_tokens: 8_000_000,
      completion_tokens: 2_000_000,
      cached_tokens: 6_000_000,
      uncached_tokens: 2_000_000,
      cache_hit_rate_pct: 75.0,
      task_iterations: 120,
      chat_turns: 340,
    },
    {
      key: "anthropic/claude-opus-4-6",
      label: "",
      cost_usd: 42.5,
      task_cost_usd: 30.0,
      chat_cost_usd: 12.5,
      prompt_tokens: 1_500_000,
      completion_tokens: 500_000,
      cached_tokens: 1_200_000,
      uncached_tokens: 300_000,
      cache_hit_rate_pct: 80.0,
      task_iterations: 45,
      chat_turns: 25,
    },
  ],
  totals: {
    key: "TOTAL",
    cost_usd: 42.5,
    task_cost_usd: 30.0,
    chat_cost_usd: 12.5,
    prompt_tokens: 9_500_000,
    completion_tokens: 2_500_000,
    cached_tokens: 7_200_000,
    uncached_tokens: 2_300_000,
    cache_hit_rate_pct: 75.8,
    task_iterations: 165,
    chat_turns: 365,
  },
};

const SAMPLE_ADMIN_STATS = {
  users: [
    {
      email: "alice@example.com",
      conversation_count: 14,
      pinned_count: 2,
      last_activity: 1700000000,
      total_cost_usd: 18.25,
      total_turns: 90,
      total_prompt_tokens: 1_200_000,
      total_cached_tokens: 900_000,
      uncached_prompt_tokens: 300_000,
      cache_hit_rate_pct: 75.0,
      frustrated_messages: 3,
      struggle_signals: 2,
      advanced_switches: 1,
    },
  ],
  top_conversations: [
    {
      conversation_id: "11111111-2222-3333-4444-555555555555",
      title: "Patrol: Tech HQ & Fleet Production Watch",
      user_email: "brad@example.com",
      model: "openrouter/z-ai/glm-5.1",
      turns: 240,
      prompt_tokens: 5_000_000,
      completion_tokens: 500_000,
      cached_tokens: 4_000_000,
      cost_usd: 0,
      frustrated_messages: 0,
      struggle_signals: 1,
      advanced_switches: 0,
      updated_at: 1700000500,
    },
  ],
  top_tasks: [
    {
      task_id: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
      title: "Morning Executive Brief",
      owner_email: "jeanne@example.com",
      status: "success",
      model: "anthropic/claude-opus-4-6",
      recurrence: "0 7 * * 1-5",
      timezone: "America/Argentina/Buenos_Aires",
      iterations: 18,
      prompt_tokens: 450_000,
      completion_tokens: 50_000,
      cost_usd: 4.2,
    },
    // Its owner's account was deleted: no email, but an owner.
    {
      task_id: "bbbbbbbb-bbbb-cccc-dddd-eeeeeeeeeeee",
      title: "Left behind",
      owner_email: "",
      owner_deleted: true,
      status: "success",
      model: "anthropic/claude-opus-4-6",
      recurrence: "*/30 * * * *",
      timezone: "Europe/Prague",
      iterations: 3,
      prompt_tokens: 30_000,
      completion_tokens: 3_000,
      cost_usd: 0.3,
    },
    // Created with an API key: no account at all.
    {
      task_id: "cccccccc-bbbb-cccc-dddd-eeeeeeeeeeee",
      title: "Keyed intake",
      owner_email: "",
      status: "success",
      model: "anthropic/claude-opus-4-6",
      iterations: 2,
      prompt_tokens: 20_000,
      completion_tokens: 2_000,
      cost_usd: 0.2,
    },
  ],
};

beforeEach(() => {
  mockRole = "admin";
  mockSignedIn = true;
  mockPinnedModels = [];
  window.history.replaceState(null, "", "/analytics");
  usageMock.mockReset();
  usageMock.mockResolvedValue(SAMPLE_MODEL_REPORT);
  // No model mix unless a test gives one: nothing recorded draws no chart.
  splitMock.mockReset();
  splitMock.mockResolvedValue({ ...SAMPLE_MODEL_REPORT, group_by: "day", split: "model", buckets: [] });
  tasksMock.mockReset();

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    const url = typeof input === "string" ? input : (input as Request).url;
    if (url.endsWith("/api/admin/settings") && (!init?.method || init.method === "GET")) {
      return new Response(
        JSON.stringify({
          settings: [
            {
              key: "monthly_soft_spend_limit_usd",
              value: "100",
              default_value: "0",
              source: "admin",
            },
          ],
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      );
    }
    if (url.endsWith("/api/admin/settings/monthly_soft_spend_limit_usd") && init?.method === "PUT") {
      return new Response(JSON.stringify({ ok: true }), { status: 200 });
    }
    if (url.endsWith("/api/admin/stats")) {
      return new Response(JSON.stringify(SAMPLE_ADMIN_STATS), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }
    if (url.endsWith("/api/admin/server-stats")) {
      return new Response(
        JSON.stringify({
          available: true,
          sampled_at: "2026-11-10T00:00:00Z",
          hostname: "fleet-box",
          platform: "linux/amd64",
          uptime_seconds: 86400,
          cpu: { available: true, cores: 8, usage_percent: 25.0, load_1: 0.4, load_5: 0.3, load_15: 0.2 },
          memory: { available: true, total_bytes: 8 * 1024 ** 3, used_bytes: 2 * 1024 ** 3, available_bytes: 6 * 1024 ** 3, swap_total_bytes: 0, swap_used_bytes: 0 },
          disk: { available: true, path: "/", total_bytes: 100 * 1024 ** 3, used_bytes: 20 * 1024 ** 3, available_bytes: 80 * 1024 ** 3, usage_percent: 20 },
          network: { available: true, interfaces: 1, received_bytes: 1024, transmitted_bytes: 1024, receive_bytes_per_second: 100, transmit_bytes_per_second: 100 },
          agents: {
            active_agents_total: 4,
            active_chat_turns: 1,
            running_tasks: 1,
            queued_tasks: 2,
            completed_tasks_today: 12,
            failed_tasks_today: 0,
            tool_calls_24h: 300,
            tool_calls_total: 2000,
            active_conversations_24h: 15,
            llm_calls_today: 60,
            llm_cost_today_usd: 9.5,
            sandbox_pool_size: 4,
            sandbox_pool_available: 4,
            db_pool_in_use: 1,
            db_pool_idle: 4,
            db_pool_size: 5,
            mcp_servers_enabled: 10,
            mcp_servers_total: 12,
            goroutines: 48,
            process_memory_mb: 96.0,
            fleet_version: "v2026.11.10.6",
          },
          warnings: [],
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      );
    }
    return new Response("{}", { status: 200 });
  });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("AnalyticsPage", () => {
  it("renders monthly allowance banner and splits Included (0 credits) vs Billed models", async () => {
    render(<AnalyticsPage />);

    const banner = await screen.findByTestId("analytics-monthly-banner");
    await waitFor(() => {
      expect(within(banner).getByTestId("monthly-total-tokens").textContent).toBe("12M");
    });
    expect(within(banner).getByTestId("monthly-included-share").textContent).toBe("83.3%");
    expect(within(banner).getByTestId("monthly-billed-spend").textContent).toBe("42.50 credits");
    expect(within(banner).getByText(/^42\.5% of the 100\.00 credits soft spend limit/)).toBeTruthy();
    // Every bucket is included or billed here, so no third tier is named;
    // the title has the exact counts behind the rounded figures.
    const split = within(banner).getByTestId("monthly-tier-split");
    expect(split.textContent).toBe("10M included · 2M billed");
    expect(split.getAttribute("title")).toBe("10,000,000 included · 2,000,000 billed");

    const table = await screen.findByTestId("model-breakdown-table");
    const rows = within(table).getAllByTestId("model-breakdown-row");
    expect(rows).toHaveLength(2);
    expect(rows[0].textContent).toContain("openrouter/z-ai/glm-5.1");
    expect(rows[0].textContent).toContain("Included (0 credits)");
    expect(rows[1].textContent).toContain("anthropic/claude-opus-4-6");
    expect(rows[1].textContent).toContain("Billed");
    expect(screen.queryByTestId("tier-unpriced-note")).toBeNull();
    expect(screen.getByTestId("model-attribution-note").textContent).toContain(
      "(deleted chats & default-model turns)",
    );
  });

  // F-81: an included model's runs record 0 credits, so a cost on its bucket
  // was charged (before it was rated free); billed spend, the soft limit and
  // the table count it, as the budgets and Spend & Budgets do.
  it("keeps a pinned free:true model Included but counts its recorded cost_usd as billed, and labels empty key clearly", async () => {
    mockPinnedModels = [
      { slug: "qwen/qwen3.6-plus", label: "Custom Zero Model", free: true },
    ];
    usageMock.mockResolvedValue({
      ...SAMPLE_MODEL_REPORT,
      buckets: [
        {
          key: "openrouter/qwen/qwen3.6-plus",
          label: "",
          cost_usd: 15.0,
          task_cost_usd: 5.0,
          chat_cost_usd: 10.0,
          prompt_tokens: 6_000_000,
          completion_tokens: 2_000_000,
          cached_tokens: 4_000_000,
          uncached_tokens: 2_000_000,
          cache_hit_rate_pct: 66.7,
          task_iterations: 20,
          chat_turns: 80,
        },
        {
          key: "",
          label: "",
          cost_usd: 0,
          task_cost_usd: 0,
          chat_cost_usd: 0,
          prompt_tokens: 1_500_000,
          completion_tokens: 500_000,
          cached_tokens: 500_000,
          uncached_tokens: 1_000_000,
          cache_hit_rate_pct: 33.3,
          task_iterations: 0,
          chat_turns: 40,
        },
      ],
      totals: {
        ...SAMPLE_MODEL_REPORT.totals,
        cost_usd: 15.0,
        task_cost_usd: 5.0,
        chat_cost_usd: 10.0,
        prompt_tokens: 7_500_000,
        completion_tokens: 2_500_000,
      },
    });

    render(<AnalyticsPage />);

    const banner = await screen.findByTestId("analytics-monthly-banner");
    await waitFor(() => {
      expect(within(banner).getByTestId("monthly-billed-spend").textContent).toBe("15.00 credits");
    });
    expect(within(banner).getByTestId("monthly-included-share").textContent).toBe("80.0%");
    expect(within(banner).getByText(/^15\.0% of the 100\.00 credits soft spend limit/)).toBeTruthy();
    // The default-model bucket has no price data: named, so the parts add up
    // to the 10M total.
    expect(within(banner).getByTestId("monthly-tier-split").textContent).toBe(
      "8M included · 0 billed · 2M no price data",
    );
    expect((await screen.findByTestId("tier-unpriced-note")).textContent).toBe(
      "2M tokens (20.0% of workspace volume) ran on models marked No price data in the table below, so neither card counts them.",
    );

    const table = await screen.findByTestId("model-breakdown-table");
    const rows = within(table).getAllByTestId("model-breakdown-row");
    expect(rows[0].textContent).toContain("Custom Zero Model (openrouter/qwen/qwen3.6-plus)");
    expect(rows[0].textContent).toContain("Included (0 credits)");
    expect(rows[0].textContent).toContain("15.00 credits");
    expect(within(screen.getByTestId("tier-card-included")).getByText("15.00 credits billed")).toBeTruthy();
    expect(rows[1].textContent).toContain("(deleted chats & default-model turns)");
    expect(rows[1].textContent).toContain("No price data");
  });

  // #2105 QA: the month summary read "0 included · 390 billed" under a
  // 405-token total. Tokens on a model with no price data are neither
  // included nor billed; the summary names them, and so does a note under
  // the Models & Cost cards, so the parts add up.
  it("names the tokens with no price data so the included and billed split adds up to the total", async () => {
    const bucket = {
      label: "",
      task_cost_usd: 0,
      cached_tokens: 0,
      uncached_tokens: 0,
      cache_hit_rate_pct: 0,
      task_iterations: 0,
    };
    usageMock.mockResolvedValue({
      ...SAMPLE_MODEL_REPORT,
      buckets: [
        { ...bucket, key: "anthropic/claude-opus-4-6", cost_usd: 0.01, chat_cost_usd: 0.01, prompt_tokens: 300, completion_tokens: 90, chat_turns: 1 },
        { ...bucket, key: "acme/unlisted-model", cost_usd: 0, chat_cost_usd: 0, prompt_tokens: 10, completion_tokens: 5, chat_turns: 1 },
      ],
      totals: {
        ...SAMPLE_MODEL_REPORT.totals,
        cost_usd: 0.01,
        task_cost_usd: 0,
        chat_cost_usd: 0.01,
        prompt_tokens: 310,
        completion_tokens: 95,
      },
    });

    render(<AnalyticsPage />);

    const banner = await screen.findByTestId("analytics-monthly-banner");
    await waitFor(() => {
      expect(within(banner).getByTestId("monthly-total-tokens").textContent).toBe("405");
    });
    const split = within(banner).getByTestId("monthly-tier-split");
    expect(split.textContent).toBe("0 included · 390 billed · 15 no price data");
    expect(split.getAttribute("title")).toBe("0 included · 390 billed · 15 no price data");

    const note = await screen.findByTestId("tier-unpriced-note");
    expect(note.textContent).toBe(
      "15 tokens (3.7% of workspace volume) ran on models marked No price data in the table below, so neither card counts them.",
    );
    // The two cards and the note cover the whole volume: 0% + 96.3% + 3.7%.
    const includedCard = screen.getByTestId("tier-card-included");
    expect(within(includedCard).getByText("0 tokens")).toBeTruthy();
    expect(includedCard.textContent).toContain("(0.0% of workspace volume)");
    const billedCard = screen.getByTestId("tier-card-billed");
    expect(within(billedCard).getByText("390 tokens")).toBeTruthy();
    expect(billedCard.textContent).toContain("(96.3% of workspace volume)");
    const rows = within(await screen.findByTestId("model-breakdown-table")).getAllByTestId("model-breakdown-row");
    expect(rows[1].textContent).toContain("acme/unlisted-model");
    expect(rows[1].textContent).toContain("No price data");
  });

  // #2105 QA: the usage report counts cached tokens for chat turns only (task
  // iterations keep no cached-token count), so a model only tasks used showed
  // a 0.0% cache hit rate it never measured.
  const TASK_ONLY_MODEL = {
    key: "anthropic/claude-opus-4-6",
    label: "",
    cost_usd: 5,
    task_cost_usd: 5,
    chat_cost_usd: 0,
    prompt_tokens: 5_000,
    completion_tokens: 1_000,
    cached_tokens: 0,
    uncached_tokens: 0,
    cache_hit_rate_pct: 0,
    task_iterations: 5,
    chat_turns: 0,
  };

  it("shows the cache hit rate of a model only background tasks used as not recorded", async () => {
    usageMock.mockResolvedValue({
      ...SAMPLE_MODEL_REPORT,
      buckets: [
        {
          key: "openrouter/z-ai/glm-5.1",
          label: "",
          cost_usd: 0,
          task_cost_usd: 0,
          chat_cost_usd: 0,
          prompt_tokens: 1_000,
          chat_prompt_tokens: 1_000,
          completion_tokens: 200,
          cached_tokens: 750,
          uncached_tokens: 250,
          cache_hit_rate_pct: 75,
          task_iterations: 0,
          chat_turns: 10,
        },
        TASK_ONLY_MODEL,
      ],
    });

    render(<AnalyticsPage />);

    const table = await screen.findByTestId("model-breakdown-table");
    const rows = within(table).getAllByTestId("model-breakdown-row");
    // Columns: model, tier, token share, total tokens, cache hit %, …
    const cacheCell = (model: string) => {
      const row = rows.find((r) => r.textContent?.includes(model));
      return row?.querySelectorAll("td")[4];
    };
    expect(cacheCell("openrouter/z-ai/glm-5.1")?.textContent).toBe("75.0%");
    expect(cacheCell("anthropic/claude-opus-4-6")?.textContent).toBe("—Not recorded");
    expect(cacheCell("anthropic/claude-opus-4-6")?.getAttribute("title")).toMatch(
      /counts cached tokens for chat turns only/,
    );
    expect(screen.getByTestId("usage-cache-note").textContent).toMatch(/counts cached tokens for chat turns only/);
  });

  it("shows the month's prompt cache hit rate as not recorded when it had no chat", async () => {
    usageMock.mockResolvedValue({
      ...SAMPLE_MODEL_REPORT,
      buckets: [TASK_ONLY_MODEL],
      totals: { ...TASK_ONLY_MODEL, key: "TOTAL" },
    });

    render(<AnalyticsPage />);

    const banner = await screen.findByTestId("analytics-monthly-banner");
    await waitFor(() => {
      expect(within(banner).getByTestId("monthly-cache-hit-rate").textContent).toBe("—Not recorded");
    });
    // No "0 cached · 0 uncached" under the dash: a short visible reason instead.
    expect(banner.textContent).not.toMatch(/cached ·/);
    expect(banner.textContent).toContain("Counted for chat turns only");
  });

  it("allows editing the monthly soft spend limit inline", async () => {
    render(<AnalyticsPage />);
    const editBtn = await screen.findByTestId("edit-monthly-soft-limit");
    fireEvent.click(editBtn);

    const input = await screen.findByTestId("monthly-soft-limit-input");
    fireEvent.change(input, { target: { value: "$500" } });
    fireEvent.click(screen.getByTestId("save-monthly-soft-limit"));

    await waitFor(() => {
      expect(globalThis.fetch).toHaveBeenCalledWith(
        "/api/admin/settings/monthly_soft_spend_limit_usd",
        expect.objectContaining({
          method: "PUT",
          body: JSON.stringify({ value: "500" }),
        }),
      );
    });
  });

  it("renders Problem Chats & Friction tab with top chats, heavy tasks, and user struggle signals", async () => {
    render(<AnalyticsPage />);

    fireEvent.click(await screen.findByRole("tab", { name: /Problem Chats & Friction/i }));

    const convTable = await screen.findByTestId("outliers-conversations-table");
    expect(screen.getByTestId("friction-signals-explainer").textContent).toContain(
      "How Friction & Escalation Signals Work",
    );
    const convLink = within(convTable).getByText("Patrol: Tech HQ & Fleet Production Watch");
    expect(convLink).toBeTruthy();
    expect(convLink.closest("a")?.getAttribute("href")).toBe("/chat?c=11111111-2222-3333-4444-555555555555");
    expect(within(convTable).getByText("Patrol")).toBeTruthy();
    expect(within(convTable).getByText("0 frustrated · 1 struggle · 0 upgrades")).toBeTruthy();

    const taskTable = await screen.findByTestId("outliers-tasks-table");
    expect(within(taskTable).getByText("Morning Executive Brief")).toBeTruthy();
    expect(within(taskTable).getByText("jeanne@example.com")).toBeTruthy();
    // #2105 QA: a task whose owner's account was deleted read
    // "(unattributed)", the label for a task created with an API key.
    const owners = Object.fromEntries(
      within(taskTable)
        .getAllByTestId("outliers-task-row")
        .map((row) => [row.querySelector("td a")?.textContent, row.querySelectorAll("td")[1].textContent]),
    );
    expect(owners["Left behind"]).toBe("(deleted account)");
    expect(owners["Keyed intake"]).toBe("(unattributed)");
    // A repeat names the zone it fires in beside a time of day, and none
    // beside an interval (cadenceZone.ts).
    // Its text is the zone as it is, for a person to copy: nothing invisible
    // between the pieces it may break at.
    const badges = within(taskTable).getAllByTestId("outlier-task-recurrence");
    expect(badges.map((b) => b.textContent)).toEqual([
      "0 7 * * 1-5\u00a0· America/Argentina/Buenos_Aires",
      "*/30 * * * *",
    ]);

    const userTable = await screen.findByTestId("outliers-user-signals-table");
    const userRow = within(userTable).getByTestId("outliers-user-signal-row");
    expect(userRow.textContent).toContain("alice@example.com");
    expect(userRow.textContent).toContain("18.25 credits");
  });

  it("honors ?tab=adoption, ?tab=usage, and ?tab=server deep links", async () => {
    window.history.replaceState(null, "", "/analytics?tab=adoption");
    render(<AnalyticsPage />);

    expect(await screen.findByTestId("adoption-panel-stub")).toBeTruthy();
    fireEvent.click(screen.getByRole("tab", { name: "Spend & Budgets" }));
    expect(await screen.findByTestId("usage-panel-stub")).toBeTruthy();
    fireEvent.click(screen.getByRole("tab", { name: "Server & Live Agents" }));
    expect(await screen.findByTestId("analytics-server-tab")).toBeTruthy();
  });

  it("blocks non-admins with an Admin access required view", async () => {
    mockRole = "client";
    render(<AnalyticsPage />);

    expect(await screen.findByTestId("analytics-admin-required")).toBeTruthy();
  });

  // The session probe failed without an auth verdict: the role is unknown,
  // which is not the same as "not an admin". An administrator used to be
  // told they lacked access while the server was only restarting.
  it("says the server is unreachable, not that admin access is required, when the session cannot load", async () => {
    mockRole = undefined;
    mockSignedIn = false;
    mockUnreachable = true;
    try {
      render(<AnalyticsPage />);
      const card = await screen.findByTestId("analytics-unreachable");
      expect(within(card).getByRole("heading", { name: "Can't reach the server" })).toBeTruthy();
      expect(within(card).getByRole("button", { name: "Retry" })).toBeTruthy();
      expect(screen.queryByTestId("analytics-admin-required")).toBeNull();
    } finally {
      mockUnreachable = false;
    }
  });
});

// The model mix over time (#2105 QA): one stacked column per day of the
// tab's range, per week over 90 days, above the table.
describe("Models & Cost: the model mix over time", () => {
  const split = (key: string, tokens: number, cost: number) => ({ key, cost_usd: cost, prompt_tokens: tokens, completion_tokens: 0 });
  const day = (key: string, models: ReturnType<typeof split>[]) => ({
    ...SAMPLE_MODEL_REPORT.totals,
    key,
    cost_usd: models.reduce((sum, m) => sum + m.cost_usd, 0),
    prompt_tokens: models.reduce((sum, m) => sum + m.prompt_tokens, 0),
    completion_tokens: 0,
    models,
  });
  const MIX = {
    ...SAMPLE_MODEL_REPORT,
    group_by: "day" as const,
    split: "model",
    from: "2026-11-08T00:00:00Z",
    to: "2026-11-11T00:00:00Z",
    buckets: [
      day("2026-11-08", [split("openrouter/z-ai/glm-5.1", 900, 0), split("anthropic/claude-opus-4-6", 100, 2)]),
      day("2026-11-10", [split("anthropic/claude-opus-4-6", 300, 6)]),
    ],
    totals: day("TOTAL", [split("openrouter/z-ai/glm-5.1", 900, 0), split("anthropic/claude-opus-4-6", 400, 8)]),
  };

  it("fetches the tab's window by model, draws a column per day with a legend, and switches to cost", async () => {
    splitMock.mockResolvedValue(MIX);
    render(<AnalyticsPage />);
    const chart = await screen.findByTestId("model-mix");
    await waitFor(() => expect(within(chart).getAllByTestId("chart-stack")).toHaveLength(2));
    const [query] = splitMock.mock.calls.at(-1) as [{ groupBy: string; from: string; split: string }];
    expect(query.groupBy).toBe("day");
    expect(query.split).toBe("model");
    // The same window as the table's report.
    const tableQueries = usageMock.mock.calls.map(([q]) => q as { groupBy: string; from: string });
    expect(tableQueries.some((q) => q.groupBy === "model" && q.from === query.from)).toBe(true);
    // Three days on the axis, one without usage; the chart is described.
    const listbox = within(chart).getByRole("listbox");
    expect(listbox.getAttribute("aria-label")).toBe("Tokens per day by model from 2026-11-08 to 2026-11-10; days with usage: 2 of 3");
    expect(document.getElementById(listbox.getAttribute("aria-describedby") ?? "")?.textContent).toContain("up to five included or billed models");
    expect(within(listbox).getAllByRole("option")).toHaveLength(3);
    const legend = within(chart).getByRole("list", { name: "Legend" });
    expect(within(legend).getAllByRole("listitem").map((li) => li.textContent)).toEqual([
      "openrouter/z-ai/glm-5.1",
      "anthropic/claude-opus-4-6",
    ]);
    expect(screen.queryByTestId("model-mix-cost-note")).toBeNull();
    // The table and cards are still there.
    expect(await screen.findByTestId("model-breakdown-table")).toBeTruthy();

    fireEvent.change(within(chart).getByLabelText("Model mix measure"), { target: { value: "cost" } });
    const costLegend = within(chart).getByRole("list", { name: "Legend" });
    expect(within(costLegend).getAllByRole("listitem").map((li) => li.textContent)).toEqual(["anthropic/claude-opus-4-6"]);
    expect(within(chart).getByRole("listbox").getAttribute("aria-label")).toBe("Cost per day by model from 2026-11-08 to 2026-11-10; days with usage: 2 of 3");
    expect(screen.getByTestId("model-mix-cost-note").textContent).toBe(SAMPLE_MODEL_REPORT.note);
    // An included model costs nothing, so it is not stacked on Cost.
    const series = within(chart).getAllByTestId("chart-segment").map((p) => p.getAttribute("data-series"));
    expect(series).toEqual(["anthropic/claude-opus-4-6", "anthropic/claude-opus-4-6"]);
  });

  it("draws a column per week over 90 days, and the days on screen until the weeks arrive", async () => {
    const WEEKS = {
      ...MIX,
      group_by: "week" as const,
      from: "2026-10-12T00:00:00Z",
      to: "2026-11-11T00:00:00Z",
      buckets: [day("2026-11-02", MIX.totals.models)],
    };
    let arrive: (r: typeof WEEKS) => void = () => {};
    splitMock.mockImplementation(async (q: { groupBy: string }) =>
      q.groupBy === "week" ? new Promise((resolve) => (arrive = resolve)) : MIX,
    );
    render(<AnalyticsPage />);
    const chart = await screen.findByTestId("model-mix");
    await waitFor(() => expect(within(chart).getAllByTestId("chart-stack")).toHaveLength(2));
    fireEvent.change(screen.getByLabelText("Model usage window in days"), { target: { value: "90" } });
    await waitFor(() => expect((splitMock.mock.calls.at(-1) as [{ groupBy: string }])[0].groupBy).toBe("week"));
    // The day report is still the one on screen, and still drawn by day.
    const listbox = () => within(screen.getByTestId("model-mix")).getByRole("listbox");
    expect(listbox().getAttribute("aria-label")).toBe("Tokens per day by model from 2026-11-08 to 2026-11-10; days with usage: 2 of 3");
    act(() => arrive(WEEKS));
    await waitFor(() =>
      expect(listbox().getAttribute("aria-label")).toBe(
        "Tokens per week by model from 2026-10-12 to 2026-11-09; weeks with usage: 1 of 5",
      ),
    );
    expect(within(listbox()).getAllByRole("option")).toHaveLength(5);
  });

  it("draws nothing, and keeps the tab, when the report has no buckets to chart", async () => {
    splitMock.mockResolvedValue({});
    render(<AnalyticsPage />);
    await screen.findByTestId("model-breakdown-table");
    await waitFor(() => expect(splitMock).toHaveBeenCalled());
    expect(screen.queryByTestId("model-mix")).toBeNull();
    expect(screen.getByTestId("model-breakdown-table")).toBeTruthy();
  });

  it("says the report is not split by model, not that no tokens were recorded, when its days have usage but no split", async () => {
    // What the page got while the browser gateway dropped split=model: the
    // plain day report, its buckets and totals with no models.
    splitMock.mockResolvedValue({
      ...MIX,
      split: undefined,
      buckets: MIX.buckets.map((b) => ({ ...b, models: undefined })),
      totals: { ...MIX.totals, models: undefined },
    });
    render(<AnalyticsPage />);
    const chart = await screen.findByTestId("model-mix");
    expect((await within(chart).findByRole("alert")).textContent).toBe(
      "Could not load model usage: the report is not split by model.",
    );
    expect(within(chart).queryByTestId("model-mix-nothing")).toBeNull();
    expect(within(chart).queryByRole("listbox")).toBeNull();
    expect(screen.getByTestId("model-breakdown-table")).toBeTruthy();
  });

  it("draws nothing when the range recorded no usage, and says so when it cannot load", async () => {
    render(<AnalyticsPage />);
    await screen.findByTestId("model-breakdown-table");
    await waitFor(() => expect(splitMock).toHaveBeenCalled());
    expect(screen.queryByTestId("model-mix")).toBeNull();
    cleanup();
    splitMock.mockRejectedValue(new Error("report store offline"));
    render(<AnalyticsPage />);
    const chart = await screen.findByTestId("model-mix");
    expect((await within(chart).findByRole("alert")).textContent).toContain("report store offline");
  });
});

// In Spanish and Portuguese the attribution note quotes the deleted-chats row
// by the name the table gives it, not in English (#2105 QA).
for (const language of ["es", "pt"] as const) {
  it(`${language}: the attribution note names the deleted-chats row as the table does`, async () => {
    window.history.replaceState(null, "", `/analytics?lang=${language}`);
    vi.resetModules();
    try {
      const { translate } = await import("@/app/lib/i18n");
      const { AnalyticsPage: Localized } = await import("./page");
      render(<Localized />);
      const note = await screen.findByTestId("model-attribution-note");
      const row = translate(language, "(deleted chats & default-model turns)");
      expect(row).not.toBe("(deleted chats & default-model turns)");
      expect(within(note).getByText(row).tagName).toBe("CODE");
      expect(note.textContent).not.toContain("(deleted chats & default-model turns)");
    } finally {
      cleanup();
      window.history.replaceState(null, "", "/analytics");
      vi.resetModules();
    }
  });
}

// FU-70 (QA #2102): "{0} included · {1} billed" was one message for both
// counts, so Spanish and Portuguese wrote "1 incluidos · 1 facturados". Each
// tier is its own label, agreeing with its own count of tokens.
for (const [language, one, many] of [
  ["es", "1 incluido · 1 facturado", "2 incluidos · 3 facturados"],
  ["pt", "1 incluído · 1 faturado", "2 incluídos · 3 faturados"],
] as const) {
  it(`${language}: the month's token split agrees with each tier's count, at 1 and above`, async () => {
    window.history.replaceState(null, "", `/analytics?lang=${language}`);
    vi.resetModules();
    const bucket = { label: "", task_cost_usd: 0, cached_tokens: 0, uncached_tokens: 0, cache_hit_rate_pct: 0, task_iterations: 0, chat_turns: 1 };
    const report = (included: number, billed: number) => ({
      ...SAMPLE_MODEL_REPORT,
      buckets: [
        { ...bucket, key: "acme/small:free", cost_usd: 0, chat_cost_usd: 0, prompt_tokens: included, completion_tokens: 0 },
        { ...bucket, key: "anthropic/claude-opus-4-6", cost_usd: 0.01, chat_cost_usd: 0.01, prompt_tokens: billed, completion_tokens: 0 },
      ],
      totals: { ...SAMPLE_MODEL_REPORT.totals, cost_usd: 0.01, task_cost_usd: 0, chat_cost_usd: 0.01, prompt_tokens: included + billed, completion_tokens: 0 },
    });
    try {
      const { AnalyticsPage: Localized } = await import("./page");
      for (const [included, billed, text] of [[1, 1, one], [2, 3, many]] as const) {
        usageMock.mockResolvedValue(report(included, billed));
        render(<Localized />);
        const banner = await screen.findByTestId("analytics-monthly-banner");
        await waitFor(() => expect(within(banner).getByTestId("monthly-tier-split").textContent).toBe(text));
        expect(within(banner).getByTestId("monthly-tier-split").getAttribute("title")).toBe(text);
        cleanup();
      }
    } finally {
      cleanup();
      window.history.replaceState(null, "", "/analytics");
      vi.resetModules();
    }
  });
}
