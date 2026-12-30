import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, cleanup, fireEvent, within } from "@testing-library/react";
import { UsagePanel, usageSlotDetails } from "./UsagePanel";
import { usageTimeAxis } from "./usageTimeAxis";
import type { BudgetStatus, UsageBucket, UsageReport } from "@/app/shared/lib/orchestratorApi";

// UsagePanel renders the GET /admin/usage read model (#601 part 1): KPI tiles,
// a single-hue bar/column chart, the full table twin, and the honest-scope
// pricing note (#289). Budgets (#601 part 2) sit under the report.

const usage = vi.fn();
const budgets = vi.fn();
const createBudget = vi.fn();
const deleteBudget = vi.fn();
vi.mock("@/app/shared/lib/orchestratorApi", () => ({
  orchestratorApi: {
    usage: (...args: unknown[]) => usage(...args),
    budgets: (...args: unknown[]) => budgets(...args),
    createBudget: (...args: unknown[]) => createBudget(...args),
    deleteBudget: (...args: unknown[]) => deleteBudget(...args),
  },
}));

afterEach(() => cleanup());

function bucket(overrides: Partial<UsageBucket>): UsageBucket {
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
    ...overrides,
  };
}

function report(overrides: Partial<UsageReport>): UsageReport {
  return {
    group_by: "user",
    from: "2026-06-01T00:00:00Z",
    to: "2026-07-01T00:00:00Z",
    buckets: [],
    totals: bucket({}),
    sources: ["tasks", "chat"],
    note: "Cost figures cover only runs with model pricing available (#289).",
    ...overrides,
  };
}

// barHeads is each bar's accessible name up to its details: the row, then
// its value (and share).
function barHeads(bars: HTMLElement): string[] {
  return within(bars)
    .getAllByRole("option")
    .map((o) => (o.getAttribute("aria-label") ?? "").split(": ")[0]);
}

function mockReport(r: UsageReport) {
  usage.mockReset();
  usage.mockResolvedValue(r);
  budgets.mockReset();
  budgets.mockResolvedValue({ budgets: [] });
  createBudget.mockReset();
  createBudget.mockResolvedValue({ id: "new-budget" });
  deleteBudget.mockReset();
  deleteBudget.mockResolvedValue({ status: "deleted" });
}

describe("UsagePanel (#601)", () => {
  it("renders the empty state when nothing was metered in the window", async () => {
    mockReport(report({}));
    render(<UsagePanel />);
    await waitFor(() => {
      expect(screen.getByText(/No recorded usage in this window/)).toBeTruthy();
    });
    // The honest-scope note renders even with no buckets.
    expect(screen.getByTestId("usage-note").textContent).toMatch(/pricing/);
    // Nothing ran, so there is no hit rate and no reason to give.
    const tile = screen.getByTestId("usage-cache-tile");
    expect(tile.textContent).toBe("Cache efficiency—Not recorded");
    expect(tile.querySelector("[title]")).toBeNull();
    expect(screen.queryByTestId("usage-cache-note")).toBeNull();
  });

  it("renders totals tiles, per-bucket bars, and the table twin", async () => {
    mockReport(
      report({
        buckets: [
          bucket({
            key: "alice@example.com",
            cost_usd: 3.5,
            task_cost_usd: 2.5,
            chat_cost_usd: 1.0,
            prompt_tokens: 1200,
            completion_tokens: 300,
            cached_tokens: 100,
            task_iterations: 4,
            chat_turns: 2,
          }),
          bucket({ key: "", cost_usd: 1.25, task_cost_usd: 1.25, prompt_tokens: 500, task_iterations: 1 }),
        ],
        totals: bucket({
          cost_usd: 4.75,
          task_cost_usd: 3.75,
          chat_cost_usd: 1.0,
          prompt_tokens: 1700,
          completion_tokens: 300,
          cached_tokens: 100,
          task_iterations: 5,
          chat_turns: 2,
        }),
      }),
    );
    render(<UsagePanel />);
    await screen.findByTestId("usage-totals");
    expect(screen.getByTestId("usage-totals").textContent).toContain("4.75 credits");
    // Token totals sit beside credits (the #289 honest-scope requirement).
    expect(screen.getByText("1.7K")).toBeTruthy();
    // The empty key is labeled honestly, not hidden.
    expect(screen.getAllByText("(unattributed)").length).toBeGreaterThan(0);
    // Bars + table rows for both buckets.
    expect(screen.getByTestId("usage-bars")).toBeTruthy();
    expect(screen.getAllByTestId("usage-row")).toHaveLength(2);
    // Sources footer says where the numbers came from.
    expect(screen.getByText(/sources: tasks \+ chat/)).toBeTruthy();
  });

  it("re-queries with the selected grouping dimension", async () => {
    mockReport(report({}));
    render(<UsagePanel />);
    await waitFor(() => expect(usage).toHaveBeenCalled());
    expect(usage).toHaveBeenLastCalledWith(
      expect.objectContaining({ groupBy: "user", from: expect.any(String) }),
      expect.any(AbortSignal),
    );

    fireEvent.change(screen.getByLabelText("Usage grouping dimension"), {
      target: { value: "model" },
    });
    await waitFor(() =>
      expect(usage).toHaveBeenLastCalledWith(
        expect.objectContaining({ groupBy: "model" }),
        expect.any(AbortSignal),
      ),
    );
  });

  // #2105 QA: key buckets showed bare key_ids, a deleted key looked like a
  // live one, and a deleted account's task spend showed as a bare UUID. The
  // server names them (label) and flags the gone ones (principal_deleted);
  // the id stays beside the name.
  it("names API keys and deleted principals beside their ids", async () => {
    mockReport(
      report({
        group_by: "key",
        buckets: [
          bucket({ key: "", cost_usd: 1 }),
          bucket({ key: "key_live", label: "ci", cost_usd: 0.5 }),
          bucket({ key: "key_gone", label: "(deleted key)", principal_deleted: true, cost_usd: 0.25 }),
        ],
      }),
    );
    render(<UsagePanel />);
    const table = await screen.findByTestId("usage-table");
    expect(table.textContent).toContain("(no API key)");
    expect(table.textContent).toContain("ci · key_live");
    expect(table.textContent).toContain("(deleted key) · key_gone");
    // The chart labels its bars the same way.
    expect(screen.getByTestId("usage-bars").textContent).toContain("ci · key_live");

    cleanup();
    const goneID = "b663d474-d587-4cb2-8c16-5898aa0a3e26";
    mockReport(
      report({
        group_by: "user",
        buckets: [
          bucket({
            key: "alice@example.com",
            cost_usd: 1,
            prompt_tokens: 100,
            chat_prompt_tokens: 100,
            cached_tokens: 40,
            uncached_tokens: 60,
            cache_hit_rate_pct: 40,
            chat_turns: 1,
          }),
          bucket({ key: goneID, label: "(deleted account)", principal_deleted: true, cost_usd: 0.5, task_iterations: 1 }),
          bucket({ key: "dave@example.com", label: "(deleted account)", principal_deleted: true, cost_usd: 0.25, task_iterations: 1 }),
          // An address that never had an account (a webhook's chats) is not
          // a deleted one. The mark comes from the flag (the UI translates
          // it), not from the server's English label, so it shows without one.
          bucket({ key: "hook@example.com", principal_missing: true, cost_usd: 0.125, chat_turns: 1 }),
        ],
      }),
    );
    render(<UsagePanel />);
    const userTable = await screen.findByTestId("usage-table");
    const names = Array.from(userTable.querySelectorAll("[data-testid=usage-row] td:first-child")).map((c) => c.textContent);
    expect(names).toEqual([
      "alice@example.com",
      `(deleted account) · ${goneID}`,
      "(deleted account) · dave@example.com",
      "(no account) · hook@example.com",
    ]);
    // The cache measure names its bars the same way, including the rows whose
    // cache was not recorded (task-only spend).
    fireEvent.change(screen.getByLabelText("Chart measure"), { target: { value: "cache" } });
    const bars = await screen.findByTestId("usage-bars");
    expect(barHeads(bars)).toEqual([
      "alice@example.com, 40.0%",
      `(deleted account) · ${goneID}, cache not recorded`,
      "(deleted account) · dave@example.com, cache not recorded",
      "(no account) · hook@example.com, cache not recorded",
    ]);
  });

  // #2105 QA: the usage report counts cached tokens for chat turns only (task
  // iterations keep no cached-token count), so a row with no chat prompt
  // tokens showed "0" cached, "0" miss and "0.0%" hit, and a 0.0% bar: a
  // measured miss that was never measured.
  it("shows the cache figures of a row with no chat prompt tokens as not recorded", async () => {
    mockReport(
      report({
        group_by: "user",
        buckets: [
          // Tasks only.
          bucket({ key: "ci@example.com", cost_usd: 3, prompt_tokens: 300, task_iterations: 3 }),
          // Tasks and chat: the chat part is measured.
          bucket({
            key: "alice@example.com",
            cost_usd: 2,
            prompt_tokens: 400,
            chat_prompt_tokens: 100,
            cached_tokens: 40,
            uncached_tokens: 60,
            cache_hit_rate_pct: 40,
            task_iterations: 2,
            chat_turns: 2,
          }),
          // Tasks and a chat turn stopped before its first completion: the
          // server omits chat_prompt_tokens (zero), the row has chat turns.
          bucket({ key: "bob@example.com", cost_usd: 1, prompt_tokens: 200, task_iterations: 2, chat_turns: 1 }),
        ],
        totals: bucket({
          prompt_tokens: 900,
          chat_prompt_tokens: 100,
          cached_tokens: 40,
          uncached_tokens: 60,
          cache_hit_rate_pct: 40,
          task_iterations: 7,
          chat_turns: 3,
        }),
      }),
    );
    render(<UsagePanel />);
    const rows = await screen.findAllByTestId("usage-row");
    const row = (name: string) => {
      const found = rows.find((r) => r.textContent?.includes(name));
      if (!found) throw new Error(`no row for ${name}`);
      return found;
    };
    // Columns: name, cost, task cost, chat cost, prompt, completion, cached, miss, hit %, iterations, turns.
    const cacheCells = (r: HTMLElement) => [...r.querySelectorAll("td")].slice(6, 9);
    for (const name of ["ci@example.com", "bob@example.com"]) {
      for (const td of cacheCells(row(name))) {
        expect(td.textContent).toBe("—Not recorded");
        expect(td.getAttribute("title")).toMatch(/counts cached tokens for chat turns only/);
      }
    }
    expect(cacheCells(row("alice@example.com")).map((td) => td.textContent)).toEqual(["40", "60", "40.0%"]);
    // The reason is also visible under the table, for readers who cannot hover.
    expect(screen.getByTestId("usage-cache-note").textContent).toMatch(/counts cached tokens for chat turns only/);
    expect(screen.getByTestId("usage-cache-tile").textContent).toContain("40.0%");

    fireEvent.change(screen.getByLabelText("Chart measure"), { target: { value: "cache" } });
    const bars = await screen.findByTestId("usage-bars");
    // The measured row comes first; the others are not 0.0% bars.
    expect(barHeads(bars)).toEqual([
      "alice@example.com, 40.0%",
      "ci@example.com, cache not recorded",
      "bob@example.com, cache not recorded",
    ]);
    const values = [...bars.querySelectorAll(".usage-bar-value")].map((v) => v.textContent);
    expect(values).toEqual(["40.0%", "—Not recorded", "—Not recorded"]);
  });

  it("folds rows with no cache data into a not-recorded Other (N) bar", async () => {
    const chatRows = Array.from({ length: 11 }, (_, i) =>
      bucket({
        key: `user${i + 1}@example.com`,
        cost_usd: 1,
        prompt_tokens: 1_000,
        chat_prompt_tokens: 1_000,
        cached_tokens: 500,
        uncached_tokens: 500,
        cache_hit_rate_pct: 50,
        chat_turns: 2,
      }),
    );
    const taskRows = Array.from({ length: 3 }, (_, i) =>
      bucket({ key: `bot${i + 1}@example.com`, cost_usd: 5, prompt_tokens: 50_000, task_iterations: 4 }),
    );
    mockReport(report({ buckets: [...taskRows, ...chatRows] }));
    render(<UsagePanel />);
    await screen.findByTestId("usage-bars");
    fireEvent.change(screen.getByLabelText("Chart measure"), { target: { value: "cache" } });
    expect(await screen.findByRole("option", { name: /^Other \(3\), cache not recorded/ })).toBeTruthy();
    expect(screen.getAllByRole("option", { name: /^user\d+@example\.com, 50\.0%/ })).toHaveLength(11);
  });

  it("shows cache efficiency as not recorded when the window has no chat", async () => {
    mockReport(
      report({
        group_by: "day",
        buckets: [bucket({ key: "2026-06-01", cost_usd: 1, prompt_tokens: 100, task_iterations: 1 })],
        totals: bucket({ cost_usd: 1, prompt_tokens: 100, task_iterations: 1 }),
      }),
    );
    render(<UsagePanel />);
    const tile = await screen.findByTestId("usage-cache-tile");
    // No "0 hit · 0 miss" under the dash: a short visible reason instead.
    expect(tile.textContent).toBe("Cache efficiency—Not recordedCounted for chat turns only");
    expect(tile.querySelector("[title]")?.getAttribute("title")).toMatch(/counts cached tokens for chat turns only/);
    const [day] = screen.getAllByTestId("usage-row");
    expect([...day.querySelectorAll("td")].slice(6, 9).map((td) => td.textContent)).toEqual([
      "—Not recorded",
      "—Not recorded",
      "—Not recorded",
    ]);
  });

  it("renders day buckets as a time-series column chart", async () => {
    mockReport(
      report({
        group_by: "day",
        buckets: [
          bucket({ key: "2026-06-01", cost_usd: 1, prompt_tokens: 100 }),
          bucket({ key: "2026-06-02", cost_usd: 2, prompt_tokens: 200 }),
        ],
        totals: bucket({ cost_usd: 3, prompt_tokens: 300 }),
      }),
    );
    render(<UsagePanel />);
    await screen.findByTestId("usage-table");
    expect(screen.queryByTestId("usage-bars")).toBeNull();
    // The axis spans the report window [2026-06-01, 2026-07-01): 30 days.
    const chart = screen.getByRole("listbox", {
      name: "Cost per day from 2026-06-01 to 2026-06-30; days with usage: 2 of 30",
    });
    // The x axis names days, starting with the first (#2105 QA: it had only
    // the window's first and last dates).
    const ticks = [...chart.querySelectorAll("[data-testid='chart-x-tick']")].map((t) => t.textContent);
    expect(ticks.length).toBeGreaterThan(2);
    expect(ticks[0]).toBe("Jun 1");
  });

  // #2105 QA: the server returns only the days with usage, and the chart drew
  // them side by side, so three days spread over a month looked consecutive.
  it("places sparse days at their real position on the time axis", async () => {
    mockReport(
      report({
        group_by: "day",
        buckets: [
          bucket({ key: "2026-06-01", cost_usd: 1 }),
          bucket({ key: "2026-06-02", cost_usd: 1 }),
          bucket({ key: "2026-06-30", cost_usd: 1 }),
        ],
      }),
    );
    const { container } = render(<UsagePanel />);
    await screen.findByTestId("usage-table");
    const xs = [...container.querySelectorAll("svg.usage-columns rect.usage-bar-fill")].map((r) =>
      Number(r.getAttribute("x")),
    );
    expect(xs).toHaveLength(3);
    // Day 1 and day 2 are one slot apart; day 30 is 28 slots after day 2.
    const slot = xs[1] - xs[0];
    expect(xs[2] - xs[1]).toBeCloseTo(28 * slot, 5);
    // 30 slots fill the plot right of the gridline-value gutter.
    const gutter = Number(container.querySelector("svg.usage-columns line.usage-grid")?.getAttribute("x1"));
    expect(slot).toBeCloseTo((720 - gutter) / 30, 5);
  });

  it("draws the weekly chart with an empty slot for a week without usage", async () => {
    mockReport(
      report({
        group_by: "week",
        from: "2026-10-28T00:00:00Z",
        to: "2026-11-11T13:00:00Z",
        buckets: [bucket({ key: "2026-10-26", cost_usd: 2 }), bucket({ key: "2026-11-09", cost_usd: 1 })],
      }),
    );
    const { container } = render(<UsagePanel />);
    await screen.findByTestId("usage-table");
    expect(
      screen.getByRole("listbox", { name: "Cost per week from 2026-10-26 to 2026-11-09; weeks with usage: 2 of 3" }),
    ).toBeTruthy();
    const xs = [...container.querySelectorAll("svg.usage-columns rect.usage-bar-fill")].map((r) =>
      Number(r.getAttribute("x")),
    );
    const gutter = Number(container.querySelector("svg.usage-columns line.usage-grid")?.getAttribute("x1"));
    expect(xs[1] - xs[0]).toBeCloseTo((2 * (720 - gutter)) / 3, 5);
  });

  // #2105 QA: the gridline values sat on the newest columns at the right edge,
  // and the top one was clipped by the chart's top edge.
  it("keeps the gridline values in a gutter left of every column, inside the chart", async () => {
    mockReport(
      report({
        group_by: "day",
        buckets: [
          bucket({ key: "2026-06-01", cost_usd: 1234.5 }),
          bucket({ key: "2026-06-30", cost_usd: 1234.5 }),
        ],
      }),
    );
    const { container } = render(<UsagePanel />);
    await screen.findByTestId("usage-table");
    const labels = [...container.querySelectorAll("svg.usage-columns [data-testid='usage-grid-label']")];
    expect(labels.map((l) => l.textContent)).toEqual(["1,234.50 credits", "617.25 credits"]);
    const firstColumn = Math.min(
      ...[...container.querySelectorAll("svg.usage-columns rect.usage-bar-fill")].map((r) => Number(r.getAttribute("x"))),
    );
    for (const l of labels) {
      expect(l.getAttribute("text-anchor")).toBe("end");
      expect(l.getAttribute("dominant-baseline")).toBe("middle");
      // Right-aligned before the first column, with room for its text.
      expect(Number(l.getAttribute("x"))).toBeLessThan(firstColumn);
      expect(Number(l.getAttribute("x"))).toBeGreaterThanOrEqual((l.textContent ?? "").length * 5.5);
      // Centered on its gridline, at least 10px (the label's height) below the top.
      expect(Number(l.getAttribute("y"))).toBeGreaterThanOrEqual(10);
    }
  });

  it("surfaces a fetch failure", async () => {
    usage.mockReset();
    usage.mockRejectedValue(new Error("forbidden"));
    render(<UsagePanel />);
    await waitFor(() => {
      expect(screen.getByText(/Failed to load usage report/)).toBeTruthy();
    });
  });

  it("Download CSV fetches the CSV endpoint with the current filters (no navigation)", async () => {
    usage.mockResolvedValue(report({ buckets: [] }));
    budgets.mockResolvedValue({ budgets: [] });
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValue(new Response("key,cost\n", { status: 200, headers: { "Content-Type": "text/csv" } }));
    const before = window.location.href;
    // jsdom has no object URLs; the helper's save step needs both to exist.
    const createURL = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:fleet/report");
    const revokeURL = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    render(<UsagePanel />);
    fireEvent.click(await screen.findByTestId("usage-download-csv"));
    await waitFor(() => expect(fetchSpy).toHaveBeenCalled());
    const url = String(fetchSpy.mock.calls[0][0]);
    expect(url).toContain("/api/orchestrator/admin/usage?");
    expect(url).toContain("format=csv");
    expect(url).toContain("group_by=user");
    expect(url).toMatch(/from=\d{4}-\d{2}-\d{2}/);
    // Fetch-then-save: the dashboard itself never navigates away.
    expect(window.location.href).toBe(before);
    fetchSpy.mockRestore();
    createURL.mockRestore();
    revokeURL.mockRestore();
  });

  it("renders the budget create form when none are configured", async () => {
    mockReport(report({}));
    render(<UsagePanel />);
    await screen.findByTestId("budgets-empty");
    expect(screen.getByTestId("budget-create-form")).toBeTruthy();
  });

  it("creates a budget from the form", async () => {
    mockReport(report({}));
    render(<UsagePanel />);
    await screen.findByTestId("budget-create-form");
    fireEvent.change(screen.getByLabelText("Budget principal"), {
      target: { value: "alice@example.com" },
    });
    fireEvent.change(screen.getByLabelText("Hard credit bound"), {
      target: { value: "50" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save budget" }));
    await waitFor(() =>
      expect(createBudget).toHaveBeenCalledWith(
        expect.objectContaining({
          scope: "user",
          principal_id: "alice@example.com",
          window: "month",
          hard_usd: 50,
        }),
      ),
    );
  });

  // docs/BUDGETS.md: a new budget stops everything unless the person narrows
  // it, and the form says which in words.
  it("a new budget stops everything by default, and can be narrowed", async () => {
    mockReport(report({}));
    render(<UsagePanel />);
    await screen.findByTestId("budget-create-form");
    const choice = screen.getByLabelText("Hard limit stops") as HTMLSelectElement;
    expect(choice.value).toBe("everything");
    expect(screen.getByTestId("budget-stops-hint").textContent).toMatch(/new chat messages, patrols, scheduled runs/);
    fireEvent.change(screen.getByLabelText("Budget principal"), { target: { value: "alice@example.com" } });
    fireEvent.change(screen.getByLabelText("Hard credit bound"), { target: { value: "5" } });
    fireEvent.click(screen.getByRole("button", { name: "Save budget" }));
    await waitFor(() => expect(createBudget).toHaveBeenLastCalledWith(expect.objectContaining({ stops: "everything" })));
    await waitFor(() => expect((screen.getByLabelText("Budget principal") as HTMLInputElement).value).toBe(""));

    fireEvent.change(screen.getByLabelText("Hard limit stops"), { target: { value: "new_tasks" } });
    expect(screen.getByTestId("budget-stops-hint").textContent).toMatch(/only the creation of new tasks/);
    fireEvent.change(screen.getByLabelText("Budget principal"), { target: { value: "bob@example.com" } });
    fireEvent.change(screen.getByLabelText("Hard credit bound"), { target: { value: "5" } });
    fireEvent.click(screen.getByRole("button", { name: "Save budget" }));
    await waitFor(() => expect(createBudget).toHaveBeenLastCalledWith(expect.objectContaining({ stops: "new_tasks" })));
  });

  // A key's budget never stops chat or patrols: they run on a person's
  // account and carry no key, so neither the form nor the button says so.
  it("describes a key's budget by the key's own work", async () => {
    mockReport(report({}));
    const key: BudgetStatus = { id: "b1", scope: "key", principal_id: "key_1", window: "day", hard_usd: 5, stops: "new_tasks", exhausted: false, spend_usd: 0, spend_tokens: 0, soft_alerted: false, window_start: "2026-08-01T00:00:00Z", window_end: "2026-08-02T00:00:00Z", created_at: "2026-08-01T00:00:00Z", updated_at: "2026-08-01T00:00:00Z" };
    budgets.mockResolvedValue({ budgets: [key, { ...key, id: "b2", scope: "user", principal_id: "alice@example.com" }] });
    render(<UsagePanel />);
    const [forKey, forPerson] = await screen.findAllByTestId("budget-stop-everything");
    expect(forKey.getAttribute("title")).toBe("Also stop the key's scheduled runs and triggers at this limit");
    expect(forPerson.getAttribute("title")).toBe("Also stop chat messages, patrols and scheduled runs at this limit");
    const hint = screen.getByTestId("budget-stops-hint");
    fireEvent.change(screen.getByLabelText("Budget scope"), { target: { value: "key" } });
    expect(hint.textContent).toMatch(/the key's new tasks, scheduled runs and triggers do not start/);
    expect(hint.textContent).not.toMatch(/chat|patrol/i);
    fireEvent.change(screen.getByLabelText("Hard limit stops"), { target: { value: "new_tasks" } });
    expect(hint.textContent).toMatch(/The key's scheduled runs and triggers go on/);
    expect(hint.textContent).not.toMatch(/chat|patrol/i);
  });

  // A budget from before the choice keeps what it stopped, says so in the
  // list, and one click changes only that. At its limit the row says what is
  // stopped now and until when.
  it("shows what each budget stops, widens one in a click, and lists what is held", async () => {
    mockReport(report({}));
    const narrow: BudgetStatus = {
      id: "b1",
      scope: "user",
      principal_id: "alice@example.com",
      window: "month",
      soft_usd: 2,
      hard_usd: 5,
      stops: "new_tasks",
      window_start: "2026-08-01T00:00:00Z",
      window_end: "2026-09-01T00:00:00Z",
      spend_usd: 6,
      spend_tokens: 10,
      soft_alerted: true,
      exhausted: true,
      created_at: "2026-08-01T00:00:00Z",
      updated_at: "2026-08-01T00:00:00Z",
    };
    const wide: BudgetStatus = {
      ...narrow,
      id: "b2",
      principal_id: "bob@example.com",
      stops: "everything",
      holding: { queued_messages: 1, patrols: 2, scheduled_tasks: 0 },
    };
    budgets.mockResolvedValue({ budgets: [narrow, wide] });
    render(<UsagePanel />);
    const table = await screen.findByTestId("budgets-table");
    // What is stopped comes before the amounts: the table is wider than the
    // page, and its end is out of sight until it is scrolled.
    const heads = [...table.querySelectorAll("th")].map((th) => th.textContent);
    expect(heads.slice(2, 6)).toEqual(["Window", "Status", "Hard limit stops", "Spend"]);
    const [first, second] = screen.getAllByTestId("budget-stops");
    expect(first.textContent).toContain("New tasks only");
    expect(second.textContent).toBe("Everything");
    const [heldFirst, heldSecond] = screen.getAllByTestId("budget-held");
    expect(heldFirst.textContent).toMatch(/^New tasks are refused until/);
    expect(heldSecond.textContent).toMatch(/^No new work starts until/);
    expect(heldSecond.textContent).toContain("1 chat message waiting");
    expect(heldSecond.textContent).toContain("2 patrols and timers skipping their runs");
    expect(heldSecond.textContent).not.toContain("scheduled task");

    fireEvent.click(screen.getByTestId("budget-stop-everything"));
    await waitFor(() =>
      expect(createBudget).toHaveBeenCalledWith({
        scope: "user",
        principal_id: "alice@example.com",
        window: "month",
        soft_usd: 2,
        hard_usd: 5,
        soft_tokens: undefined,
        hard_tokens: undefined,
        stops: "everything",
      }),
    );
  });

  // The per-run ceilings cap every budget. Whoever sets a limit above one is
  // told before saving, at the number that will apply and with the place to
  // raise it, in words that follow what the budget stops.
  it("warns beside a hard limit above the server's ceiling, before saving", async () => {
    mockReport(report({}));
    budgets.mockResolvedValue({ budgets: [], ceilings: { max_cost_usd: 50, max_total_tokens: 10_000_000 } });
    render(<UsagePanel />);
    await screen.findByTestId("budget-create-form");
    await screen.findByTestId("budgets-empty");
    const credits = screen.getByLabelText("Hard credit bound");
    const warning = screen.getByTestId("budget-cap-credits");
    fireEvent.change(credits, { target: { value: "50" } });
    expect(warning.textContent).toBe("");
    fireEvent.change(credits, { target: { value: "500" } });
    expect(warning.textContent).toBe(
      "This server caps every budget at 50.00 credits, so this one would stop the person's chats, patrols and runs at 50.00 credits in each window. An administrator can raise the cap: Settings → Admin → Features → Per-run cost ceiling.",
    );
    expect(credits.getAttribute("aria-describedby")).toBe(warning.id);
    expect(createBudget).not.toHaveBeenCalled();
    fireEvent.change(screen.getByLabelText("Budget scope"), { target: { value: "key" } });
    expect(warning.textContent).toContain("stop the key's new tasks and runs at 50.00 credits");
    fireEvent.change(screen.getByLabelText("Hard limit stops"), { target: { value: "new_tasks" } });
    expect(warning.textContent).toContain("refuse new tasks at 50.00 credits");

    const tokens = screen.getByTestId("budget-cap-tokens");
    expect(tokens.textContent).toBe("");
    fireEvent.change(screen.getByLabelText("Hard token bound"), { target: { value: "20000000" } });
    expect(tokens.textContent).toMatch(/refuse new tasks at 10,000,000 tokens .*Per-run token ceiling\.$/);
  });

  it("does not warn when the server has no ceiling", async () => {
    mockReport(report({}));
    budgets.mockResolvedValue({ budgets: [], ceilings: {} });
    render(<UsagePanel />);
    await screen.findByTestId("budgets-empty");
    fireEvent.change(screen.getByLabelText("Hard credit bound"), { target: { value: "500" } });
    expect(screen.getByTestId("budget-cap-credits").textContent).toBe("");
  });

  // Widening a budget that a ceiling caps would stop someone's work at a
  // number nobody typed, so that one asks first and names it.
  it("Stop everything on a capped budget asks first, with the number that applies", async () => {
    mockReport(report({}));
    const capped: BudgetStatus = { id: "b1", scope: "user", principal_id: "alice@example.com", window: "month", hard_usd: 500, effective_hard_usd: 50, stops: "new_tasks", exhausted: false, spend_usd: 0, spend_tokens: 0, soft_alerted: false, window_start: "2026-08-01T00:00:00Z", window_end: "2026-09-01T00:00:00Z", created_at: "2026-08-01T00:00:00Z", updated_at: "2026-08-01T00:00:00Z" };
    budgets.mockResolvedValue({ budgets: [capped], ceilings: { max_cost_usd: 50 } });
    render(<UsagePanel />);
    fireEvent.click(await screen.findByTestId("budget-stop-everything"));
    const dialog = screen.getByRole("dialog", { name: "Stop everything" });
    expect(dialog.textContent).toContain("stop the person's chats, patrols and runs at 50.00 credits in each window");
    expect(createBudget).not.toHaveBeenCalled();
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(createBudget).not.toHaveBeenCalled();

    fireEvent.click(screen.getByTestId("budget-stop-everything"));
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Stop everything" }));
    await waitFor(() => expect(createBudget).toHaveBeenCalledWith(expect.objectContaining({ hard_usd: 500, stops: "everything" })));
  });

  // Saving a limit over a budget that exists must not widen it unasked.
  it("the form starts from what an existing budget stops", async () => {
    mockReport(report({}));
    budgets.mockResolvedValue({
      budgets: [{ id: "b1", scope: "user", principal_id: "alice@example.com", window: "day", hard_usd: 5, stops: "new_tasks", exhausted: false, spend_usd: 0, spend_tokens: 0, soft_alerted: false, window_start: "2026-08-01T00:00:00Z", window_end: "2026-08-02T00:00:00Z", created_at: "2026-08-01T00:00:00Z", updated_at: "2026-08-01T00:00:00Z" } satisfies BudgetStatus],
    });
    render(<UsagePanel />);
    await screen.findByTestId("budgets-table");
    fireEvent.change(screen.getByLabelText("Budget principal"), { target: { value: "Alice@example.com" } });
    fireEvent.change(screen.getByLabelText("Budget window"), { target: { value: "day" } });
    expect((screen.getByLabelText("Hard limit stops") as HTMLSelectElement).value).toBe("new_tasks");
  });

  it("lists configured budgets and deletes one", async () => {
    mockReport(report({}));
    const row: BudgetStatus = {
      id: "budget-1",
      scope: "user",
      principal_id: "alice@example.com",
      window: "month",
      hard_usd: 50,
      window_start: "2026-08-01T00:00:00Z",
      window_end: "2026-09-01T00:00:00Z",
      spend_usd: 10,
      spend_tokens: 1000,
      soft_alerted: false,
      stops: "new_tasks",
      exhausted: false,
      created_at: "2026-08-01T00:00:00Z",
      updated_at: "2026-08-01T00:00:00Z",
    };
    // A key budget names its key, and a budget whose key or account was
    // deleted says so, the id beside it (#2105 QA).
    const keyRow: BudgetStatus = { ...row, id: "budget-2", scope: "key", principal_id: "key_live", principal_label: "ci" };
    const goneKeyRow: BudgetStatus = {
      ...row,
      id: "budget-3",
      scope: "key",
      principal_id: "key_gone",
      principal_label: "(deleted key)",
      principal_deleted: true,
    };
    const goneUserRow: BudgetStatus = {
      ...row,
      id: "budget-4",
      principal_id: "dave@example.com",
      principal_label: "(deleted account)",
      principal_deleted: true,
    };
    // A budget naming a key_id or address nothing says ever existed (saved
    // before principals were checked) is marked as such, not as deleted. The
    // mark follows the flag, so it shows without the server's English label.
    const neverKeyRow: BudgetStatus = {
      ...row,
      id: "budget-5",
      scope: "key",
      principal_id: "key_never",
      principal_missing: true,
    };
    const neverUserRow: BudgetStatus = {
      ...row,
      id: "budget-6",
      principal_id: "never@example.com",
      principal_missing: true,
    };
    budgets.mockResolvedValue({ budgets: [row, keyRow, goneKeyRow, goneUserRow, neverKeyRow, neverUserRow] });
    render(<UsagePanel />);
    await screen.findByTestId("budgets-table");
    expect(screen.getByText("alice@example.com")).toBeTruthy();
    expect(screen.getByText("ci · key_live")).toBeTruthy();
    expect(screen.getByText("(deleted key) · key_gone")).toBeTruthy();
    expect(screen.getByText("(deleted account) · dave@example.com")).toBeTruthy();
    expect(screen.getByText("(no such key) · key_never")).toBeTruthy();
    expect(screen.getByText("(no account) · never@example.com")).toBeTruthy();
    fireEvent.click(screen.getAllByTestId("budget-delete")[0]);
    await waitFor(() => expect(deleteBudget).toHaveBeenCalledWith("budget-1"));
  });

  it("computes token-weighted cache hit % for the Other (N) bar when >11 buckets exist", async () => {
    const top11 = Array.from({ length: 11 }, (_, i) =>
      bucket({
        key: `user${i + 1}@example.com`,
        cost_usd: 1,
        prompt_tokens: 10_000,
        cached_tokens: 9_500,
        chat_turns: 2,
      }),
    );
    // Tail buckets have lower cache hit % than the top 11 (95%):
    // - Tail bucket 1: 100 chat tokens, 80 cached (80.0% hit rate, tiny volume)
    // - Tail bucket 2: 9,900 chat tokens, 0 cached (0.0% hit rate, huge volume)
    // - Tail bucket 3: task-only bucket (50,000 task prompt tokens, 0 chat turns,
    //   chat_prompt_tokens: 0) — must NOT inflate the chat cache-hit denominator.
    // Token-weighted hit rate = 80 / 10,000 = 0.8% (NOT unweighted mean 26.7%
    // and NOT task-diluted 80 / 60,000 = 0.1%).
    const tailBuckets = [
      bucket({
        key: "tail-small@example.com",
        cost_usd: 0.1,
        prompt_tokens: 100,
        chat_prompt_tokens: 100,
        cached_tokens: 80,
        chat_turns: 1,
      }),
      bucket({
        key: "tail-large@example.com",
        cost_usd: 0.9,
        prompt_tokens: 9_900,
        chat_prompt_tokens: 9_900,
        cached_tokens: 0,
        chat_turns: 5,
      }),
      bucket({
        key: "tail-tasks-only@example.com",
        cost_usd: 2.0,
        prompt_tokens: 50_000,
        chat_prompt_tokens: 0,
        cached_tokens: 0,
        chat_turns: 0,
        task_iterations: 4,
      }),
    ];
    mockReport(
      report({
        group_by: "user",
        buckets: [...top11, ...tailBuckets],
        totals: bucket({
          cost_usd: 14,
          prompt_tokens: 170_000,
          chat_prompt_tokens: 120_000,
          cached_tokens: 104_580,
          chat_turns: 28,
          task_iterations: 4,
        }),
      }),
    );
    render(<UsagePanel />);
    await screen.findByTestId("usage-bars");
    fireEvent.change(screen.getByLabelText("Chart measure"), {
      target: { value: "cache" },
    });
    expect(screen.getByRole("option", { name: /^Other \(3\), 0\.8%/ })).toBeTruthy();
  });
});

// #2105 QA: a bar's details compare it with the previous period of the same
// length. The panel asks for that period's report, grouped the same way,
// once the report is in, and matches its rows on the bucket key.
describe("UsagePanel previous period", () => {
  const now = report({
    group_by: "user",
    from: "2026-06-01T00:00:00Z",
    to: "2026-07-01T12:00:00Z",
    buckets: [bucket({ key: "alice@example.com", cost_usd: 3, task_cost_usd: 3, task_iterations: 3 })],
  });
  const then = report({
    group_by: "user",
    from: "2026-05-01T12:00:00Z",
    to: "2026-06-01T00:00:00Z",
    buckets: [bucket({ key: "alice@example.com", cost_usd: 2, task_cost_usd: 2, task_iterations: 1 })],
  });

  it("asks for the window just before the report's, of the same length, and compares the bars with it", async () => {
    mockReport(now);
    usage.mockImplementation((params: { to?: string }) => Promise.resolve(params.to ? then : now));
    render(<UsagePanel />);
    await waitFor(() =>
      expect(usage).toHaveBeenCalledWith(
        { groupBy: "user", from: "2026-05-01T12:00:00.000Z", to: "2026-06-01T00:00:00.000Z" },
        expect.any(AbortSignal),
      ),
    );
    await waitFor(() =>
      expect(screen.getByRole("option", { name: /^alice@example\.com, 3\.00 credits, 100% of the total: / }).getAttribute("aria-label")).toContain(
        "Change up by 50% (vs the previous 30 days (2.00 credits))",
      ),
    );
    // By day or week there are no bars to compare, and no second request.
    const calls = usage.mock.calls.length;
    usage.mockImplementation(() => Promise.resolve(report({ group_by: "day", buckets: [bucket({ key: "2026-06-03", cost_usd: 1 })] })));
    fireEvent.change(screen.getByLabelText("Usage grouping dimension"), { target: { value: "day" } });
    await waitFor(() => expect(document.querySelector("svg.usage-columns")).not.toBeNull());
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(usage.mock.calls.slice(calls)).toEqual([[expect.objectContaining({ groupBy: "day" }), expect.any(AbortSignal)]]);
    expect(usage.mock.calls.slice(calls)[0][0]).not.toHaveProperty("to");
  });

  it("says the comparison could not be loaded when that request fails", async () => {
    mockReport(now);
    usage.mockImplementation((params: { to?: string }) => (params.to ? Promise.reject(new Error("boom")) : Promise.resolve(now)));
    render(<UsagePanel />);
    await waitFor(() =>
      expect(screen.getByRole("option", { name: /^alice/ }).getAttribute("aria-label")).toContain(
        "Change Not available (The previous 30 days could not be loaded)",
      ),
    );
  });

  it("does not compare with a report for another window than the one it asked for", async () => {
    mockReport(now);
    usage.mockImplementation((params: { to?: string }) =>
      Promise.resolve(params.to ? { ...then, from: "2026-04-01T00:00:00Z", to: "2026-05-01T00:00:00Z" } : now),
    );
    render(<UsagePanel />);
    await waitFor(() =>
      expect(screen.getByRole("option", { name: /^alice/ }).getAttribute("aria-label")).toContain(
        "Change Not available (The previous 30 days could not be loaded)",
      ),
    );
  });

  it("shows a failure only for the window it belongs to", async () => {
    mockReport(now);
    usage.mockImplementation((params: { to?: string }) => (params.to ? Promise.reject(new Error("boom")) : Promise.resolve(now)));
    render(<UsagePanel />);
    await waitFor(() =>
      expect(screen.getByRole("option", { name: /^alice/ }).getAttribute("aria-label")).toContain("could not be loaded"),
    );
    // Another range: its own previous period is still on its way.
    const later = { ...now, from: "2026-06-24T00:00:00Z" };
    usage.mockImplementation((params: { to?: string }) => (params.to ? new Promise(() => {}) : Promise.resolve(later)));
    fireEvent.change(screen.getByLabelText("Usage window in days"), { target: { value: "7" } });
    const labels: string[] = [];
    await waitFor(() => {
      const label = screen.getByRole("option", { name: /^alice/ }).getAttribute("aria-label") ?? "";
      labels.push(label);
      expect(label).toContain("Comparing with the previous 7 days");
    });
    expect(labels.filter((l) => l.includes("previous 7 days") && l.includes("could not be loaded"))).toEqual([]);
  });
});

describe("UsagePanel CSV download", () => {
  it("shows the failure in place instead of navigating to the error page", async () => {
    usage.mockResolvedValue(report({ buckets: [] }));
    budgets.mockResolvedValue({ budgets: [] });
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValue(new Response(JSON.stringify({ error: "session expired" }), { status: 401 }));
    const before = window.location.href;
    render(<UsagePanel />);
    fireEvent.click(await screen.findByTestId("usage-download-csv"));
    await waitFor(() =>
      expect(screen.getByTestId("usage-download-error")).toHaveTextContent("session expired"),
    );
    expect(window.location.href).toBe(before);
    expect(fetchSpy).toHaveBeenCalledWith(
      expect.stringContaining("/api/orchestrator/admin/usage?format=csv"),
      expect.anything(),
    );
    fetchSpy.mockRestore();
  });
});

describe("usageTimeAxis", () => {
  const keys = (r: UsageReport) => usageTimeAxis(r).map((slot) => `${slot.key}${slot.bucket ? "*" : ""}`);

  it("fills every UTC day from the one holding from to the one before the exclusive to", () => {
    expect(
      keys(
        report({
          group_by: "day",
          from: "2026-11-08T21:14:00Z",
          to: "2026-11-11T00:00:00Z",
          buckets: [bucket({ key: "2026-11-10" })],
        }),
      ),
    ).toEqual(["2026-11-08", "2026-11-09", "2026-11-10*"]);
    // The panel's own request: from= a date (midnight UTC), to= now, which the
    // server returns with nanoseconds. Today is the last slot.
    expect(
      keys(
        report({
          group_by: "day",
          from: "2026-11-30T00:00:00Z",
          to: "2026-12-03T14:22:01.123456789Z",
          buckets: [bucket({ key: "2026-12-03" })],
        }),
      ),
    ).toEqual(["2026-11-30", "2026-12-01", "2026-12-02", "2026-12-03*"]);
  });

  it("aligns weeks to Monday 00:00 UTC, like the server's date_trunc('week')", () => {
    expect(
      keys(
        report({
          group_by: "week",
          // A Wednesday to a Tuesday: three Monday-started weeks.
          from: "2026-10-28T12:00:00Z",
          to: "2026-11-10T21:00:00Z",
          buckets: [bucket({ key: "2026-10-26" }), bucket({ key: "2026-11-09" })],
        }),
      ),
    ).toEqual(["2026-10-26*", "2026-11-02", "2026-11-09*"]);
    // A Sunday belongs to the week that began the Monday before; a to of
    // Monday 00:00 ends the axis on the week before it.
    expect(
      keys(report({ group_by: "week", from: "2026-11-08T23:59:59Z", to: "2026-11-16T00:00:00Z", buckets: [] })),
    ).toEqual(["2026-11-02", "2026-11-09"]);
  });

  it("spans the server's longest window, 366 days back from a mid-day to", () => {
    const axis = usageTimeAxis(
      report({ group_by: "day", from: "2025-12-02T14:00:00Z", to: "2026-12-03T14:00:00Z", buckets: [] }),
    );
    expect(axis).toHaveLength(367);
    expect(axis[0].key).toBe("2025-12-02");
    expect(axis[366].key).toBe("2026-12-03");
  });

  it("widens the axis for a bucket outside the window instead of dropping it", () => {
    expect(
      keys(
        report({
          group_by: "day",
          from: "2026-06-02T00:00:00Z",
          to: "2026-06-03T00:00:00Z",
          buckets: [bucket({ key: "2026-06-01" })],
        }),
      ),
    ).toEqual(["2026-06-01*", "2026-06-02"]);
  });

  it("keeps the buckets side by side when a key is not a slot start", () => {
    // A Tuesday week key, or a key that is no date, has no slot to go in.
    for (const key of ["2026-11-03", "not-a-date"]) {
      expect(
        keys(
          report({
            group_by: "week",
            from: "2026-10-26T00:00:00Z",
            to: "2026-11-16T00:00:00Z",
            buckets: [bucket({ key: "2026-10-26" }), bucket({ key })],
          }),
        ),
      ).toEqual(["2026-10-26*", `${key}*`]);
    }
  });
});

// #2105 QA: a day/week column's figures were only in a native title with the
// charted measure. Its tooltip and accessible name now give the slot's date
// and every figure the table has.
describe("usageSlotDetails", () => {
  const dayReport = report({ group_by: "day", from: "2026-11-08T14:00:00Z", to: "2026-12-08T14:00:00Z" });

  it("gives a day's date, cost split, token split, cache hit rate, iterations and turns", () => {
    const b = bucket({
      key: "2026-11-30",
      cost_usd: 1.2,
      task_cost_usd: 0.84,
      chat_cost_usd: 0.36,
      prompt_tokens: 96_000,
      completion_tokens: 24_000,
      chat_prompt_tokens: 50_000,
      cached_tokens: 20_000,
      cache_hit_rate_pct: 40,
      task_iterations: 3,
      chat_turns: 4,
    });
    const d = usageSlotDetails({ key: b.key, bucket: b }, dayReport);
    expect(d.title).toBe("Mon, Nov 30, 2026");
    expect(d.figures).toEqual([
      { label: "Cost", value: "1.20 credits", sub: "tasks 0.84 credits · chat 0.36 credits" },
      { label: "Tokens", value: "120,000", sub: "96,000 prompt · 24,000 completion" },
      { label: "Cache hit %", value: "40.0%" },
      { label: "Task iterations", value: "3" },
      { label: "Chat turns", value: "4" },
    ]);
  });

  it("shows the cache hit rate of a slot with no chat prompt tokens as not recorded", () => {
    const b = bucket({ key: "2026-12-01", cost_usd: 3.5, task_cost_usd: 3.5, prompt_tokens: 320_000, task_iterations: 3 });
    const cache = usageSlotDetails({ key: b.key, bucket: b }, dayReport).figures?.find((f) => f.label === "Cache hit %");
    expect(cache).toEqual({
      label: "Cache hit %",
      value: "—",
      spoken: "Not recorded",
      sub: "Counted for chat turns only",
    });
  });

  it("says a slot the server returned no bucket for had no usage", () => {
    expect(usageSlotDetails({ key: "2026-11-29" }, dayReport)).toEqual({ title: "Sun, Nov 29, 2026", figures: null });
  });

  it("names a week by its days inside the window", () => {
    const weekReport = report({ group_by: "week", from: "2026-11-11T13:00:00Z", to: "2026-12-09T13:00:00Z" });
    const title = usageSlotDetails({ key: "2026-11-09" }, weekReport).title.replace(/[  ]/g, " ");
    expect(title).toBe("Nov 11 – 15, 2026");
  });

  it("shows a column's details in the chart on keyboard focus", async () => {
    mockReport(
      report({
        group_by: "day",
        buckets: [
          bucket({ key: "2026-06-03", cost_usd: 2, task_cost_usd: 2, prompt_tokens: 1000, task_iterations: 5 }),
          bucket({ key: "2026-06-20", cost_usd: 1, chat_cost_usd: 1, prompt_tokens: 10, chat_prompt_tokens: 10, chat_turns: 1 }),
        ],
      }),
    );
    const { container } = render(<UsagePanel />);
    await screen.findByTestId("usage-table");
    const chart = screen.getByRole("listbox", { name: /^Cost per day from 2026-06-01 to 2026-06-30/ });
    const hits = [...chart.querySelectorAll<SVGRectElement>("rect.chart-slot-hit")];
    expect(hits).toHaveLength(30);
    // One tab stop: the first day with usage.
    expect(hits.filter((h) => h.getAttribute("tabindex") === "0").map((h) => h.dataset.slot)).toEqual(["2026-06-03"]);
    expect(hits[0].getAttribute("aria-label")).toBe("Mon, Jun 1, 2026: No usage");
    hits[2].focus();
    const body = await screen.findByTestId("chart-tip-body");
    expect(body.textContent).toContain("Wed, Jun 3, 2026");
    expect(body.textContent).toContain("2.00 credits");
    expect(body.textContent).toContain("Task iterations5");
    expect(container.querySelector("svg.usage-columns title")).toBeNull();
  });
});
