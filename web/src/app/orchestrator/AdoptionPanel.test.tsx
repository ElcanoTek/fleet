import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, cleanup, fireEvent } from "@testing-library/react";
import { AdoptionPanel, adoptionDayDetails } from "./AdoptionPanel";
import type { AdoptionReport, AdoptionUser } from "@/app/shared/lib/orchestratorApi";

// AdoptionPanel renders the GET /admin/usage/adoption read model: KPI tiles
// with previous-window deltas, the two daily small multiples, the token-first
// leaderboard with sparklines + engagement tiers, and the inactive-seat
// roster. Honest-scope notes render verbatim.

const adoption = vi.fn();
vi.mock("@/app/shared/lib/orchestratorApi", () => ({
  orchestratorApi: {
    adoption: (...args: unknown[]) => adoption(...args),
  },
}));

afterEach(() => cleanup());

const DAYS = ["2026-06-01", "2026-06-02", "2026-06-03"];

function user(overrides: Partial<AdoptionUser>): AdoptionUser {
  return {
    user: "",
    cost_usd: 0,
    task_cost_usd: 0,
    chat_cost_usd: 0,
    prompt_tokens: 0,
    completion_tokens: 0,
    cached_tokens: 0,
    task_iterations: 0,
    chat_turns: 0,
    active_days: 0,
    prev_cost_usd: 0,
    prev_tokens: 0,
    daily_tokens: [0, 0, 0],
    ...overrides,
  };
}

function report(overrides: Partial<AdoptionReport>): AdoptionReport {
  return {
    from: "2026-06-01T00:00:00Z",
    to: "2026-06-04T00:00:00Z",
    prev_from: "2026-05-29T00:00:00Z",
    days: DAYS,
    users: [],
    inactive_users: [],
    daily: DAYS.map((day) => ({ day, cost_usd: 0, tokens: 0, actions: 0, active_users: 0 })),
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
    note: "Token volume measures how much someone uses the agents — an adoption signal, not a performance grade.",
    ...overrides,
  };
}

function mockReport(r: AdoptionReport) {
  adoption.mockReset();
  adoption.mockResolvedValue(r);
}

describe("AdoptionPanel", () => {
  it("renders the empty state when nothing was metered in the window", async () => {
    mockReport(report({}));
    render(<AdoptionPanel />);
    await waitFor(() => {
      expect(screen.getByText(/No recorded activity in this window/)).toBeTruthy();
    });
    // The honest-scope note renders even with no activity.
    expect(screen.getByTestId("adoption-note").textContent).toMatch(/adoption signal/);
  });

  it("renders KPI tiles with deltas, trends, leaderboard, and tiers", async () => {
    mockReport(
      report({
        users: [
          user({
            user: "alice@example.com",
            cost_usd: 3.5,
            prompt_tokens: 1200,
            completion_tokens: 300,
            chat_turns: 4,
            task_iterations: 2,
            active_days: 3,
            last_active: "2026-06-03",
            prev_tokens: 1000,
            daily_tokens: [500, 500, 500],
          }),
          user({
            user: "bob@example.com",
            cost_usd: 0.5,
            prompt_tokens: 100,
            completion_tokens: 20,
            chat_turns: 1,
            active_days: 1,
            last_active: "2026-06-01",
            daily_tokens: [120, 0, 0],
          }),
        ],
        daily: [
          { day: "2026-06-01", cost_usd: 1, tokens: 620, actions: 3, active_users: 2 },
          { day: "2026-06-02", cost_usd: 1.5, tokens: 500, actions: 2, active_users: 1 },
          { day: "2026-06-03", cost_usd: 1.5, tokens: 500, actions: 2, active_users: 1 },
        ],
        totals: {
          active_users: 2,
          prev_active_users: 1,
          new_active_users: 1,
          registered_users: 4,
          cost_usd: 4.0,
          prev_cost_usd: 2.0,
          tokens: 1620,
          prev_tokens: 1000,
          cached_tokens: 100,
          chat_turns: 5,
          task_iterations: 2,
        },
        inactive_users: [
          { email: "carol@example.com", created_at: "2026-03-01T00:00:00Z" },
          { email: "dave@example.com", created_at: "2026-05-01T00:00:00Z" },
        ],
      }),
    );
    render(<AdoptionPanel />);
    await screen.findByTestId("adoption-totals");

    // Headcount tile: active users with the seat denominator + adoption rate.
    expect(screen.getByText(/of 4 seats · 50% adoption/)).toBeTruthy();
    // Deltas: active users 2 vs 1 and spend $4 vs $2 are both ▲ 100%; the
    // tokens tile reads 1620 vs 1000 = ▲ 62%.
    expect(screen.getAllByText(/▲ 100%/)).toHaveLength(2);
    expect(screen.getAllByText(/▲ 62%/).length).toBeGreaterThan(0);

    // Two small multiples, never a dual-axis chart.
    expect(screen.getByRole("listbox", { name: /Tokens per day, 3 days/ })).toBeTruthy();
    expect(screen.getByRole("listbox", { name: /Active users per day, 3 days/ })).toBeTruthy();
    // #2105 QA: the gridline values sit in a gutter left of every column (at
    // the right edge they covered the newest days).
    const charts = screen.getAllByRole("listbox", { name: /per day, 3 days/ });
    // One gutter for both small multiples, so each day lines up across them.
    const firstColumns = charts.map((c) => c.querySelector("rect.usage-bar-fill")?.getAttribute("x"));
    expect(firstColumns[0]).toBe(firstColumns[1]);
    for (const chart of charts) {
      const labels = [...chart.querySelectorAll("[data-testid='usage-grid-label']")];
      expect(labels.length).toBeGreaterThan(0);
      const firstColumn = Math.min(
        ...[...chart.querySelectorAll("rect.usage-bar-fill")].map((r) => Number(r.getAttribute("x"))),
      );
      for (const l of labels) {
        expect(l.getAttribute("text-anchor")).toBe("end");
        expect(Number(l.getAttribute("x"))).toBeLessThan(firstColumn);
      }
    }

    // Leaderboard: token order, active-day ratio, engagement tiers.
    const rows = screen.getAllByTestId("adoption-row");
    expect(rows).toHaveLength(2);
    expect(rows[0].textContent).toContain("alice@example.com");
    expect(rows[0].textContent).toContain("3/3");
    expect(rows[0].textContent).toContain("power");
    // bob was active 1 of 3 days (33% ≥ 20%) → regular.
    expect(rows[1].textContent).toContain("regular");
    // bob has no previous-window baseline → the "new" chip.
    expect(rows[1].textContent).toContain("new");
    // Every row is a person, so no note explains an unattributed row.
    expect(screen.queryByTestId("adoption-unattributed-note")).toBeNull();

    // Inactive seats listed by email.
    expect(screen.getByTestId("adoption-inactive").textContent).toContain("carol@example.com");
    expect(screen.getByText("Not yet active (2)")).toBeTruthy();
  });

  // #2105 QA: a deleted account's task spend showed as a bare UUID and its
  // chat spend under its email, both like live accounts. The server flags
  // them (principal_deleted); the row says so, the id or email beside it.
  it("marks the rows of a deleted account", async () => {
    const goneID = "b663d474-d587-4cb2-8c16-5898aa0a3e26";
    mockReport(
      report({
        users: [
          user({ user: "alice@example.com", prompt_tokens: 300, daily_tokens: [300, 0, 0], active_days: 1 }),
          user({ user: goneID, label: "(deleted account)", principal_deleted: true, prompt_tokens: 200, daily_tokens: [200, 0, 0], active_days: 1 }),
          user({ user: "dave@example.com", label: "(deleted account)", principal_deleted: true, prompt_tokens: 100, daily_tokens: [100, 0, 0], active_days: 1 }),
          user({ user: "", prompt_tokens: 50, daily_tokens: [50, 0, 0], active_days: 1 }),
        ],
      }),
    );
    render(<AdoptionPanel />);
    const rows = await screen.findAllByTestId("adoption-row");
    const names = rows.map((r) => r.querySelectorAll("td")[1].textContent);
    expect(names).toEqual([
      "alice@example.com",
      `(deleted account) · ${goneID}`,
      "(deleted account) · dave@example.com",
      "(unattributed)",
    ]);
    // The sparkline's accessible name carries the same name.
    expect(screen.getByRole("img", { name: /Daily tokens for \(deleted account\) · dave@example\.com/ })).toBeTruthy();
  });

  // #2105 QA: the unattributed row is spend with no account, such as a task
  // created with an API key. It is not a person, so it gets no engagement
  // tier, while a person active on as many days does.
  it("gives the unattributed row no engagement tier", async () => {
    mockReport(
      report({
        users: [
          user({ user: "", prompt_tokens: 500, daily_tokens: [200, 300, 0], active_days: 2 }),
          user({ user: "alice@example.com", prompt_tokens: 100, daily_tokens: [50, 50, 0], active_days: 2 }),
        ],
      }),
    );
    render(<AdoptionPanel />);
    const rows = await screen.findAllByTestId("adoption-row");
    const engagement = rows.map((r) => r.querySelectorAll("td")[6]);
    expect(rows[0].querySelectorAll("td")[1].textContent).toBe("(unattributed)");
    expect(engagement[0].querySelector(".adoption-tier")).toBeNull();
    expect(engagement[0].querySelector("[aria-hidden='true']")?.textContent).toBe("—");
    // A screen reader reads words, not the dash; a pointer gets the reason.
    expect(engagement[0].querySelector(".sr-only")?.textContent).toBe("No engagement tier");
    expect(engagement[0].getAttribute("title")).toMatch(/not a person/);
    expect(engagement[1].textContent).toBe("power");
    expect(engagement[1].getAttribute("title")).toBeNull();
    // The reason is also written under the table, for keyboard and touch.
    expect(screen.getByTestId("adoption-unattributed-note").textContent).toMatch(/not a person and has no engagement tier/);
    expect(screen.queryByTestId("adoption-deleted-note")).toBeNull();
  });

  // #2105 QA: a window whose only activity is spend with no account has
  // tokens but no active user. The active-users chart says its peak is 0 and
  // draws no gridline, instead of a "1" line beside a 0 tile.
  it("draws no active-user gridline for a window with only unattributed spend", async () => {
    mockReport(
      report({
        users: [user({ user: "", prompt_tokens: 500, daily_tokens: [200, 300, 0], active_days: 2 })],
        daily: [
          { day: "2026-06-01", cost_usd: 0.2, tokens: 200, actions: 1, active_users: 0 },
          { day: "2026-06-02", cost_usd: 0.3, tokens: 300, actions: 1, active_users: 0 },
          { day: "2026-06-03", cost_usd: 0, tokens: 0, actions: 0, active_users: 0 },
        ],
      }),
    );
    render(<AdoptionPanel />);
    const users = await screen.findByRole("listbox", { name: "Active users per day, 3 days, peak 0" });
    expect(users.querySelectorAll("[data-testid='usage-grid-label']")).toHaveLength(0);
    expect([...users.querySelectorAll("rect.usage-bar-fill")].every((r) => r.getAttribute("height") === "0")).toBe(true);
    // The tokens chart still shows the day's spend.
    const tokens = screen.getByRole("listbox", { name: "Tokens per day, 3 days, peak 300" });
    expect(tokens.querySelectorAll("[data-testid='usage-grid-label']").length).toBeGreaterThan(0);
  });

  // #2105 QA: a deleted account's rows (its tasks under its account id, its
  // chats under its email) are no longer a person on the team. Their spend
  // stays listed, but they get no engagement tier: screen readers hear "No
  // engagement tier", and the reason is in the tooltip and a note under the
  // table.
  it("gives a deleted account's rows no engagement tier", async () => {
    const goneID = "b663d474-d587-4cb2-8c16-5898aa0a3e26";
    mockReport(
      report({
        users: [
          user({ user: goneID, label: "(deleted account)", principal_deleted: true, prompt_tokens: 300, daily_tokens: [100, 100, 100], active_days: 3 }),
          user({ user: "dave@example.com", label: "(deleted account)", principal_deleted: true, prompt_tokens: 200, daily_tokens: [100, 100, 0], active_days: 2 }),
          user({ user: "alice@example.com", prompt_tokens: 100, daily_tokens: [50, 50, 0], active_days: 2 }),
        ],
      }),
    );
    render(<AdoptionPanel />);
    const rows = await screen.findAllByTestId("adoption-row");
    const engagement = rows.map((r) => r.querySelectorAll("td")[6]);
    for (const cell of engagement.slice(0, 2)) {
      expect(cell.querySelector(".adoption-tier")).toBeNull();
      expect(cell.querySelector("[aria-hidden='true']")?.textContent).toBe("—");
      expect(cell.querySelector(".sr-only")?.textContent).toBe("No engagement tier");
      expect(cell.getAttribute("title")).toMatch(/deleted account is no longer a person/);
    }
    // alice, active as many days as dave's chat row, keeps her tier.
    expect(engagement[2].textContent).toBe("power");
    expect(engagement[2].getAttribute("title")).toBeNull();
    // One note for the deleted account's rows; none for unattributed spend.
    expect(screen.getByTestId("adoption-deleted-note").textContent).toMatch(/does not count as an active user/);
    expect(screen.queryByTestId("adoption-unattributed-note")).toBeNull();
  });

  // #2105 QA: an email that never had an account (a webhook can open chats
  // for any address) was marked "(deleted account)", though nothing was
  // deleted. The server now flags it principal_missing: the row says
  // "(no account)", gets no engagement tier like a deleted account, and its
  // own reason is the tooltip and a note under the table. The mark follows
  // the flag (the UI translates it), so it shows without the English label.
  it("marks an email with no account as such, not as a deleted account", async () => {
    mockReport(
      report({
        users: [
          user({ user: "hook@example.com", principal_missing: true, prompt_tokens: 300, daily_tokens: [100, 100, 100], active_days: 3 }),
          user({ user: "dave@example.com", label: "(deleted account)", principal_deleted: true, prompt_tokens: 200, daily_tokens: [100, 100, 0], active_days: 2 }),
          user({ user: "alice@example.com", prompt_tokens: 100, daily_tokens: [50, 50, 0], active_days: 2 }),
        ],
      }),
    );
    render(<AdoptionPanel />);
    const rows = await screen.findAllByTestId("adoption-row");
    expect(rows.map((r) => r.querySelectorAll("td")[1].textContent)).toEqual([
      "(no account) · hook@example.com",
      "(deleted account) · dave@example.com",
      "alice@example.com",
    ]);
    const engagement = rows.map((r) => r.querySelectorAll("td")[6]);
    expect(engagement[0].querySelector(".adoption-tier")).toBeNull();
    expect(engagement[0].querySelector(".sr-only")?.textContent).toBe("No engagement tier");
    expect(engagement[0].getAttribute("title")).toMatch(/email address with no account/);
    expect(engagement[0].getAttribute("title")).not.toMatch(/deleted/);
    expect(engagement[1].getAttribute("title")).toMatch(/deleted account is no longer a person/);
    expect(engagement[2].textContent).toBe("power");
    // One note per kind on screen, each with its own reason.
    expect(screen.getByTestId("adoption-missing-note").textContent).toMatch(/email address with no account.*does not count as an active user/);
    expect(screen.getByTestId("adoption-deleted-note")).toBeTruthy();
    expect(screen.queryByTestId("adoption-unattributed-note")).toBeNull();
  });

  it("hides the seat roster when the accounts source is not wired", async () => {
    mockReport(report({ sources: ["tasks", "chat"] }));
    render(<AdoptionPanel />);
    await screen.findByTestId("adoption-totals");
    expect(screen.queryByTestId("adoption-inactive")).toBeNull();
    expect(screen.getByText(/seat roster unavailable/)).toBeTruthy();
  });

  it("re-queries when the range changes", async () => {
    mockReport(report({}));
    render(<AdoptionPanel />);
    await waitFor(() => expect(adoption).toHaveBeenCalled());
    expect(adoption).toHaveBeenLastCalledWith(
      expect.objectContaining({ from: expect.any(String) }),
      expect.any(AbortSignal),
    );
    fireEvent.change(screen.getByLabelText("Adoption window in days"), {
      target: { value: "90" },
    });
    await waitFor(() => expect(adoption).toHaveBeenCalledTimes(2));
  });

  it("surfaces a fetch failure", async () => {
    adoption.mockReset();
    adoption.mockRejectedValue(new Error("forbidden"));
    render(<AdoptionPanel />);
    await waitFor(() => {
      expect(screen.getByText(/Failed to load adoption report/)).toBeTruthy();
    });
  });

  it("Download CSV fetches the CSV endpoint with the current window (no navigation)", async () => {
    mockReport(report({}));
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValue(new Response("user,cost\n", { status: 200, headers: { "Content-Type": "text/csv" } }));
    const before = window.location.href;
    // jsdom has no object URLs; the helper's save step needs both to exist.
    const createURL = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:fleet/report");
    const revokeURL = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    render(<AdoptionPanel />);
    fireEvent.click(await screen.findByTestId("adoption-download-csv"));
    await waitFor(() => expect(fetchSpy).toHaveBeenCalled());
    const url = String(fetchSpy.mock.calls[0][0]);
    expect(url).toContain("/api/orchestrator/admin/usage/adoption?");
    expect(url).toContain("format=csv");
    expect(url).toMatch(/from=\d{4}-\d{2}-\d{2}/);
    expect(window.location.href).toBe(before);
    fetchSpy.mockRestore();
    createURL.mockRestore();
    revokeURL.mockRestore();
  });

  it("shows a failed CSV download in place instead of navigating to the error page", async () => {
    mockReport(report({}));
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValue(new Response(JSON.stringify({ error: "forbidden" }), { status: 403 }));
    render(<AdoptionPanel />);
    fireEvent.click(await screen.findByTestId("adoption-download-csv"));
    await waitFor(() =>
      expect(screen.getByTestId("adoption-download-error")).toHaveTextContent("forbidden"),
    );
    fetchSpy.mockRestore();
  });
});

// #2105 QA: the daily trends had only native titles and their first and last
// dates. Each day's tooltip and accessible name give its date, tokens and
// active users, in both small multiples.
describe("adoptionDayDetails", () => {
  it("gives the day's date, tokens and active users", () => {
    expect(
      adoptionDayDetails("2026-11-30", { day: "2026-11-30", cost_usd: 1, tokens: 1_234_567, actions: 3, active_users: 2 }),
    ).toEqual({
      title: "Mon, Nov 30, 2026",
      figures: [
        { label: "Tokens", value: "1,234,567" },
        { label: "Active users", value: "2" },
      ],
    });
  });

  it("says a day with nothing recorded had no usage", () => {
    expect(adoptionDayDetails("2026-11-29", { day: "2026-11-29", cost_usd: 0, tokens: 0, actions: 0, active_users: 0 })).toEqual({
      title: "Sun, Nov 29, 2026",
      figures: null,
    });
    expect(adoptionDayDetails("2026-11-29", undefined).figures).toBeNull();
  });

  it("counts people only: a day of spend with no account has tokens and no active users", () => {
    // An API key's tasks: tokens and spend, but no person (#2344).
    expect(adoptionDayDetails("2026-11-28", { day: "2026-11-28", cost_usd: 0.2, tokens: 200, actions: 1, active_users: 0 })).toEqual({
      title: "Sat, Nov 28, 2026",
      figures: [
        { label: "Tokens", value: "200" },
        { label: "Active users", value: "0" },
      ],
    });
  });

  it("names each column of both trends with the day's figures", async () => {
    mockReport(
      report({
        users: [user({ user: "alice@example.com", prompt_tokens: 500, active_days: 1, daily_tokens: [0, 500, 0] })],
        daily: [
          { day: "2026-06-01", cost_usd: 0, tokens: 0, actions: 0, active_users: 0 },
          { day: "2026-06-02", cost_usd: 1, tokens: 500, actions: 2, active_users: 1 },
          { day: "2026-06-03", cost_usd: 0, tokens: 0, actions: 0, active_users: 0 },
        ],
      }),
    );
    render(<AdoptionPanel />);
    await screen.findByTestId("adoption-totals");
    for (const name of [/^Tokens per day/, /^Active users per day/]) {
      const chart = screen.getByRole("listbox", { name });
      const hits = [...chart.querySelectorAll("rect.chart-slot-hit")];
      expect(hits.map((h) => h.getAttribute("aria-label"))).toEqual([
        "Mon, Jun 1, 2026: No usage",
        "Tue, Jun 2, 2026: Tokens 500; Active users 1",
        "Wed, Jun 3, 2026: No usage",
      ]);
      expect(hits.map((h) => h.getAttribute("tabindex"))).toEqual(["-1", "0", "-1"]);
    }
  });
});
