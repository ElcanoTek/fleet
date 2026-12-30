import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import type { AdoptionReport, BudgetStatus, UsageBucket, UsageReport } from "@/app/shared/lib/orchestratorApi";
import { expectKeptAcrossTabSwitch } from "@/test/tabSwitch";
import { AnalyticsPage } from "./page";

// #2105 QA: "If we change tab from spend & budgets to any other, and then
// return, all our filters are reset". Only the open tab's panel is mounted,
// so each tab's choices live in the page's memory (usePageMemory): they come
// back with the tab, and a new visit to Analytics starts from the defaults.
// These tests drive the real panels (analytics.test.tsx stubs two of them).

vi.mock("@/app/shared/hooks/useOrchestratorSession", () => ({
  useOrchestratorSession: () => ({
    ready: true,
    signedIn: true,
    username: "admin@example.com",
    role: "admin",
    noAccess: false,
    unreachable: false,
    logout: async () => {},
  }),
}));

vi.mock("@/app/lib/useClientConfig", () => ({
  useClientConfig: () => ({
    branding: { app_name: "Fleet", logo_url: "" },
    models: { pinned: [] },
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

const usageMock = vi.fn();
const splitMock = vi.fn();
const adoptionMock = vi.fn();
const budgetsMock = vi.fn();
const createBudgetMock = vi.fn();
const deleteBudgetMock = vi.fn();

vi.mock("@/app/shared/lib/orchestratorApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/app/shared/lib/orchestratorApi")>();
  return {
    ...actual,
    orchestratorApi: {
      ...actual.orchestratorApi,
      // The model mix's split=model calls have their own mock.
      usage: (...args: unknown[]) =>
        (args[0] as { split?: string } | undefined)?.split ? splitMock(...args) : usageMock(...args),
      adoption: (...args: unknown[]) => adoptionMock(...args),
      budgets: (...args: unknown[]) => budgetsMock(...args),
      createBudget: (...args: unknown[]) => createBudgetMock(...args),
      deleteBudget: (...args: unknown[]) => deleteBudgetMock(...args),
    },
  };
});

// The clock is pinned so each range's `from` day is known.
const NOW = new Date("2026-12-09T12:00:00Z");
const MONTH_START = "2026-12-01";
const FROM: Record<number, string> = { 7: "2026-12-02", 30: "2026-11-09", 90: "2026-09-10" };

function bucket(overrides: Partial<UsageBucket>): UsageBucket {
  return {
    key: "",
    label: "",
    cost_usd: 0,
    task_cost_usd: 0,
    chat_cost_usd: 0,
    prompt_tokens: 0,
    completion_tokens: 0,
    cached_tokens: 0,
    uncached_tokens: 0,
    cache_hit_rate_pct: 0,
    task_iterations: 0,
    chat_turns: 0,
    ...overrides,
  };
}

function usageReport(groupBy: UsageReport["group_by"]): UsageReport {
  return {
    group_by: groupBy,
    from: "2026-11-09T00:00:00Z",
    to: "2026-12-10T00:00:00Z",
    sources: ["tasks", "chat"],
    note: "Cost figures cover only runs with model pricing available.",
    buckets: [bucket({ key: "anthropic/claude-opus-4-6", cost_usd: 2, chat_cost_usd: 2, prompt_tokens: 100, completion_tokens: 50, chat_turns: 1 })],
    totals: bucket({ key: "TOTAL", cost_usd: 2, chat_cost_usd: 2, prompt_tokens: 100, completion_tokens: 50, chat_turns: 1 }),
  };
}

// The model mix's report: one day of one billed model.
function modelMixReport(groupBy: UsageReport["group_by"]): UsageReport {
  const model = { key: "anthropic/claude-opus-4-6", cost_usd: 2, prompt_tokens: 100, completion_tokens: 50 };
  const day = bucket({ key: "2026-12-08", cost_usd: 2, chat_cost_usd: 2, prompt_tokens: 100, completion_tokens: 50, chat_turns: 1 });
  return { ...usageReport(groupBy), split: "model", buckets: [{ ...day, models: [model] }], totals: { ...day, models: [model] } };
}

const ADOPTION_DAYS = ["2026-12-07", "2026-12-08", "2026-12-09"];
const ADOPTION_REPORT: AdoptionReport = {
  from: "2026-12-07T00:00:00Z",
  to: "2026-12-10T00:00:00Z",
  prev_from: "2026-12-04T00:00:00Z",
  days: ADOPTION_DAYS,
  users: [],
  inactive_users: [],
  daily: ADOPTION_DAYS.map((day) => ({ day, cost_usd: 0, tokens: 0, actions: 0, active_users: 0 })),
  totals: {
    active_users: 0,
    prev_active_users: 0,
    new_active_users: 0,
    registered_users: 0,
    cost_usd: 0,
    prev_cost_usd: 0,
    tokens: 0,
    prev_tokens: 0,
    cached_tokens: 0,
    chat_turns: 0,
    task_iterations: 0,
  },
  sources: ["tasks", "chat", "accounts"],
  note: "Token volume measures activity.",
};

const BUDGET: BudgetStatus = {
  id: "budget-1",
  scope: "user",
  principal_id: "alice@example.com",
  window: "month",
  hard_usd: 50,
  spend_usd: 1,
  spend_tokens: 100,
  soft_alerted: false,
  stops: "new_tasks",
  exhausted: false,
} as BudgetStatus;

// Two chats and two tasks that rank differently by cost and by the other
// measure, so the row order shows which sort is applied.
const conversation = (id: string, title: string, cost: number, tokens: number, turns: number) => ({
  conversation_id: id,
  title,
  user_email: "alice@example.com",
  model: "anthropic/claude-opus-4-6",
  turns,
  prompt_tokens: tokens,
  completion_tokens: 0,
  cached_tokens: 0,
  cost_usd: cost,
  frustrated_messages: 0,
  struggle_signals: 0,
  advanced_switches: 0,
  updated_at: 1700000000,
});
const task = (id: string, title: string, cost: number, iterations: number) => ({
  task_id: id,
  title,
  owner_email: "alice@example.com",
  status: "success",
  model: "anthropic/claude-opus-4-6",
  iterations,
  prompt_tokens: 100,
  completion_tokens: 0,
  cost_usd: cost,
});
const ADMIN_STATS = {
  users: [],
  top_conversations: [
    conversation("c-costly", "Costly chat", 9, 100, 2),
    conversation("c-wordy", "Wordy chat", 1, 900_000, 3),
  ],
  top_tasks: [task("t-costly", "Costly task", 9, 2), task("t-busy", "Busy task", 1, 40)],
};

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(NOW);
  window.history.replaceState(null, "", "/analytics");
  usageMock.mockReset();
  usageMock.mockImplementation(async (q: { groupBy: UsageReport["group_by"] }) => usageReport(q.groupBy));
  splitMock.mockReset();
  splitMock.mockImplementation(async (q: { groupBy: UsageReport["group_by"] }) => modelMixReport(q.groupBy));
  adoptionMock.mockReset();
  adoptionMock.mockResolvedValue(ADOPTION_REPORT);
  budgetsMock.mockReset();
  budgetsMock.mockResolvedValue({ budgets: [BUDGET] });
  createBudgetMock.mockReset();
  createBudgetMock.mockResolvedValue({ id: "budget-2" });
  deleteBudgetMock.mockReset();
  deleteBudgetMock.mockResolvedValue({ status: "deleted" });
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = typeof input === "string" ? input : (input as Request).url;
    if (url.endsWith("/api/admin/settings")) return json({ settings: [] });
    if (url.endsWith("/api/admin/stats")) return json(ADMIN_STATS);
    if (url.includes("/api/orchestrator/admin/usage") && url.includes("format=csv")) {
      return new Response("report store offline", { status: 500 });
    }
    return json({});
  });
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const openTab = (name: string) => fireEvent.click(screen.getByRole("tab", { name }));
const select = (label: string) => screen.getByLabelText(label) as HTMLSelectElement | HTMLInputElement;
const change = (label: string, value: string) => fireEvent.change(select(label), { target: { value } });

// The report calls each tab made since the mock was last cleared, without the
// month banner's (always from the 1st).
const modelRangeCalls = () =>
  usageMock.mock.calls
    .map(([q]) => q as { groupBy: string; from: string })
    .filter((q) => q.groupBy === "model" && q.from !== MONTH_START);

async function openModels() {
  openTab("Models & Cost");
  await screen.findByTestId("model-breakdown-table");
}

async function openOutliers() {
  openTab("Problem Chats & Friction");
  await screen.findByTestId("outliers-conversations-table");
}

async function openUsage() {
  openTab("Spend & Budgets");
  await screen.findByTestId("usage-totals");
  await screen.findByTestId("budgets-table");
}

async function openAdoption() {
  openTab("Team Adoption");
  await screen.findByTestId("adoption-note");
}

const rowTitles = (testId: string, rowTestId: string) =>
  within(screen.getByTestId(testId))
    .getAllByTestId(rowTestId)
    .map((r) => r.querySelector("a")?.textContent);

describe("Analytics tabs keep their choices while the page is open", () => {
  it("Models & Cost keeps its range and fetches that range when it opens again", async () => {
    render(<AnalyticsPage />);
    await screen.findByTestId("model-breakdown-table");
    change("Model usage window in days", "7");
    await waitFor(() => expect(modelRangeCalls().at(-1)?.from).toBe(FROM[7]));

    await openOutliers();
    usageMock.mockClear();
    await openModels();

    expect(select("Model usage window in days").value).toBe("7");
    await waitFor(() => expect(modelRangeCalls()).toHaveLength(1));
    expect(modelRangeCalls()[0].from).toBe(FROM[7]);
  });

  it("Models & Cost keeps the attribution note open where the browser keeps no preference", async () => {
    const blocked = () => {
      throw new Error("SecurityError: storage is disabled");
    };
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(blocked);
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(blocked);
    render(<AnalyticsPage />);
    await screen.findByTestId("model-breakdown-table");
    const note = () => screen.getByTestId("model-attribution-note") as HTMLDetailsElement;
    expect(note().open).toBe(false);
    note().open = true;
    fireEvent(note(), new Event("toggle"));

    await openOutliers();
    await openModels();
    expect(note().open).toBe(true);
  });

  it("Problem Chats & Friction keeps both rankings", async () => {
    render(<AnalyticsPage />);
    await openOutliers();
    expect(rowTitles("outliers-conversations-table", "outliers-conversation-row")).toEqual(["Costly chat", "Wordy chat"]);
    change("Rank outlier conversations by", "tokens");
    change("Rank background tasks by", "iterations");

    await openModels();
    await openOutliers();

    expect(select("Rank outlier conversations by").value).toBe("tokens");
    expect(select("Rank background tasks by").value).toBe("iterations");
    expect(rowTitles("outliers-conversations-table", "outliers-conversation-row")).toEqual(["Wordy chat", "Costly chat"]);
    expect(rowTitles("outliers-tasks-table", "outliers-task-row")).toEqual(["Busy task", "Costly task"]);
  });

  it("Spend & Budgets keeps its range, grouping, measure and the unsaved budget", async () => {
    render(<AnalyticsPage />);
    await openUsage();
    change("Usage window in days", "90");
    change("Usage grouping dimension", "model");
    change("Chart measure", "tokens");
    change("Budget scope", "key");
    change("Budget principal", "key-123");
    change("Budget window", "week");
    change("Soft credit bound", "5");
    change("Hard credit bound", "10");
    change("Soft token bound", "1000");
    change("Hard token bound", "2000");

    for (const away of ["Models & Cost", "Problem Chats & Friction", "Team Adoption", "Server & Live Agents"]) {
      openTab(away);
      await waitFor(() => expect(screen.queryByTestId("budget-create-form")).toBeNull());
      usageMock.mockClear();
      await openUsage();

      expect(select("Usage window in days").value).toBe("90");
      expect(select("Usage grouping dimension").value).toBe("model");
      expect(select("Chart measure").value).toBe("tokens");
      expect(select("Budget scope").value).toBe("key");
      expect(select("Budget principal").value).toBe("key-123");
      expect(select("Budget window").value).toBe("week");
      expect(select("Soft credit bound").value).toBe("5");
      expect(select("Hard credit bound").value).toBe("10");
      expect(select("Soft token bound").value).toBe("1000");
      expect(select("Hard token bound").value).toBe("2000");
      // The report on screen is the one for the kept filters.
      expect(usageMock).toHaveBeenCalledWith({ groupBy: "model", from: FROM[90] }, expect.anything());
      expect(usageMock).not.toHaveBeenCalledWith({ groupBy: "user", from: FROM[30] }, expect.anything());
    }

    // A save sends the kept draft, then clears it for good.
    fireEvent.click(screen.getByRole("button", { name: "Save budget" }));
    await waitFor(() => expect(createBudgetMock).toHaveBeenCalledTimes(1));
    expect(createBudgetMock).toHaveBeenCalledWith({
      scope: "key",
      principal_id: "key-123",
      window: "week",
      soft_usd: 5,
      hard_usd: 10,
      soft_tokens: 1000,
      hard_tokens: 2000,
      stops: "everything",
    });
    await waitFor(() => expect(select("Budget principal").value).toBe(""));
    await openAdoption();
    await openUsage();
    expect(select("Budget principal").value).toBe("");
    expect(select("Soft credit bound").value).toBe("");
    expect(select("Usage grouping dimension").value).toBe("model");
  });

  it("Team Adoption keeps its range and fetches that range when it opens again", async () => {
    render(<AnalyticsPage />);
    await openAdoption();
    change("Adoption window in days", "7");
    await waitFor(() => expect(adoptionMock).toHaveBeenLastCalledWith({ from: FROM[7] }, expect.anything()));

    await openUsage();
    adoptionMock.mockClear();
    await openAdoption();

    expect(select("Adoption window in days").value).toBe("7");
    expect(adoptionMock).toHaveBeenCalledTimes(1);
    expect(adoptionMock).toHaveBeenCalledWith({ from: FROM[7] }, expect.anything());
  });

  it("does not bring back an error; a save or delete still in flight comes back busy until it lands", async () => {
    let finishSave: (v: { id: string }) => void = () => {};
    let finishDelete: (v: { status: string }) => void = () => {};
    createBudgetMock.mockImplementation(() => new Promise((resolve) => (finishSave = resolve)));
    deleteBudgetMock.mockImplementation(() => new Promise((resolve) => (finishDelete = resolve)));
    // The budgets as the server holds them.
    let listed: BudgetStatus[] = [BUDGET];
    budgetsMock.mockImplementation(async () => ({ budgets: listed }));
    const bob = { ...BUDGET, id: "budget-2", principal_id: "bob@example.com" } as BudgetStatus;

    render(<AnalyticsPage />);
    await openUsage();
    // A failed CSV download and a form error, each shown in place.
    fireEvent.click(screen.getByTestId("usage-download-csv"));
    await screen.findByTestId("usage-download-error");
    change("Soft credit bound", "5");
    fireEvent.click(screen.getByRole("button", { name: "Save budget" }));
    await screen.findByTestId("budget-form-error");

    await openAdoption();
    await openUsage();
    expect(screen.queryByTestId("usage-download-error")).toBeNull();
    expect(screen.queryByTestId("budget-form-error")).toBeNull();
    expect(select("Soft credit bound").value).toBe("5");

    // A delete and a save in flight when the tab closes.
    fireEvent.click(screen.getByTestId("budget-delete"));
    expect(screen.getByTestId("budget-delete").textContent).toBe("Deleting…");
    change("Budget principal", "bob@example.com");
    fireEvent.click(screen.getByRole("button", { name: "Save budget" }));
    expect(screen.getByRole("button", { name: "Saving…" })).toBeTruthy();

    // Both are still on their way: the panel that opens again says so, and
    // does not offer to send the same budget, or the same delete, twice.
    await openAdoption();
    await openUsage();
    expect(screen.getByTestId("budget-delete").textContent).toBe("Deleting…");
    expect((screen.getByRole("button", { name: "Saving…" }) as HTMLButtonElement).disabled).toBe(true);
    expect(select("Budget principal").value).toBe("bob@example.com");

    // The save lands after its panel closed: the open form is cleared, as it
    // would have been had the tab stayed open, and is ready again. The panel
    // open now read the list before the save, and reads it again.
    listed = [BUDGET, bob];
    finishSave({ id: "budget-2" });
    await waitFor(() => expect(select("Budget principal").value).toBe(""));
    expect(select("Soft credit bound").value).toBe("");
    expect(screen.getByRole("button", { name: "Save budget" })).toBeTruthy();
    await waitFor(() => expect(screen.getAllByTestId("budget-row")).toHaveLength(2));
    // The delete lands too: its row goes.
    listed = [bob];
    finishDelete({ status: "deleted" });
    await waitFor(() => expect(screen.getAllByTestId("budget-row")).toHaveLength(1));
    expect(screen.getByTitle("bob@example.com")).toBeInTheDocument();
    expect(screen.getByTestId("budget-delete").textContent).toBe("Delete");
    expect(createBudgetMock).toHaveBeenCalledTimes(1);
    expect(deleteBudgetMock).toHaveBeenCalledTimes(1);
  });

  // Codex on #2343: a save that lands after the panel was closed and opened
  // again must not wipe a new budget typed in the meantime. It clears only
  // the fields that still hold what it sent.
  it("keeps what was typed while a save was in flight when that save lands", async () => {
    let finishSave: (v: { id: string }) => void = () => {};
    createBudgetMock.mockImplementation(() => new Promise((resolve) => (finishSave = resolve)));

    render(<AnalyticsPage />);
    await openUsage();
    change("Budget principal", "bob@example.com");
    change("Soft credit bound", "5");
    change("Hard token bound", "2000");
    fireEvent.click(screen.getByRole("button", { name: "Save budget" }));
    await waitFor(() => expect(createBudgetMock).toHaveBeenCalledTimes(1));

    await openAdoption();
    await openUsage();
    change("Budget principal", "carol@example.com");
    change("Hard token bound", "3000");

    finishSave({ id: "budget-2" });
    // The untouched field the save sent is cleared; the edited ones stay.
    await waitFor(() => expect(select("Soft credit bound").value).toBe(""));
    expect(select("Budget principal").value).toBe("carol@example.com");
    expect(select("Hard token bound").value).toBe("3000");

    await openModels();
    await openUsage();
    expect(select("Budget principal").value).toBe("carol@example.com");
    expect(select("Soft credit bound").value).toBe("");
    expect(select("Hard token bound").value).toBe("3000");
  });

  it("starts every tab from its defaults on a new visit to Analytics", async () => {
    const first = render(<AnalyticsPage />);
    await screen.findByTestId("model-breakdown-table");
    change("Model usage window in days", "7");
    await openOutliers();
    change("Rank outlier conversations by", "turns");
    change("Rank background tasks by", "failures");
    await openUsage();
    change("Usage window in days", "7");
    change("Usage grouping dimension", "week");
    change("Chart measure", "cache");
    change("Budget principal", "carol@example.com");
    change("Hard token bound", "3000");
    await openAdoption();
    change("Adoption window in days", "90");
    first.unmount();

    window.history.replaceState(null, "", "/analytics");
    usageMock.mockClear();
    adoptionMock.mockClear();
    render(<AnalyticsPage />);
    await screen.findByTestId("model-breakdown-table");
    expect(select("Model usage window in days").value).toBe("30");
    await waitFor(() => expect(modelRangeCalls().at(-1)?.from).toBe(FROM[30]));

    await openOutliers();
    expect(select("Rank outlier conversations by").value).toBe("cost");
    expect(select("Rank background tasks by").value).toBe("cost");

    await openUsage();
    expect(select("Usage window in days").value).toBe("30");
    expect(select("Usage grouping dimension").value).toBe("user");
    expect(select("Chart measure").value).toBe("cost");
    expect(select("Budget principal").value).toBe("");
    expect(select("Hard token bound").value).toBe("");
    expect(usageMock).toHaveBeenCalledWith({ groupBy: "user", from: FROM[30] }, expect.anything());

    await openAdoption();
    expect(select("Adoption window in days").value).toBe("30");
    expect(adoptionMock).toHaveBeenCalledWith({ from: FROM[30] }, expect.anything());
  });
});

// The check every page with unmounting tabs runs (src/app/tabPanels.test.ts):
// each tab's controls survive a visit to every other tab.
describe("the tab-switch check", () => {
  it("every Analytics tab keeps its controls through a visit to each other tab", async () => {
    render(<AnalyticsPage />);
    const tabs = [
      {
        tab: "Models & Cost",
        open: openModels,
        controls: [
          { label: "Model usage window in days", value: "7" },
          { label: "Model mix measure", value: "cost" },
        ],
      },
      {
        tab: "Problem Chats & Friction",
        open: openOutliers,
        controls: [
          { label: "Rank outlier conversations by", value: "tokens" },
          { label: "Rank background tasks by", value: "iterations" },
        ],
      },
      {
        tab: "Spend & Budgets",
        open: openUsage,
        controls: [
          { label: "Usage window in days", value: "90" },
          { label: "Usage grouping dimension", value: "model" },
          { label: "Chart measure", value: "tokens" },
          { label: "Budget principal", value: "key-123" },
          { label: "Soft credit bound", value: "5" },
        ],
      },
      { tab: "Team Adoption", open: openAdoption, controls: [{ label: "Adoption window in days", value: "7" }] },
    ];
    const names = [...tabs.map((t) => t.tab), "Server & Live Agents"];
    for (const { tab, open, controls } of tabs) {
      await open();
      await expectKeptAcrossTabSwitch({ tab, away: names.filter((n) => n !== tab), controls });
    }
  });
});
