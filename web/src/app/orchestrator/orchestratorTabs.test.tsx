import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import type { TaskFilters } from "@/app/shared/hooks/useDashboardData";
import type { SLAReport, UpcomingRun } from "@/app/shared/lib/orchestratorApi";
import { expectKeptAcrossTabSwitch, openTab } from "@/test/tabSwitch";
import { OrchestratorClient } from "./orchestrator-client";

// #2105 QA, the Background tasks page: only the open tab's panel is mounted,
// so the SLA report's window and the Upcoming week board's paging went back
// to their defaults after a look at another tab. They live in the page's
// memory now (usePageMemory), until a reload or leaving the page. These tests
// drive the real panels; the task list's data hook is a small stand-in that
// keeps its filters the way useDashboardData does, above the tabs.

vi.mock("@/app/shared/hooks/useOrchestratorSession", () => ({
  useOrchestratorSession: () => ({
    ready: true,
    signedIn: true,
    username: "operator",
    role: "admin",
    noAccess: false,
    unreachable: false,
    logout: async () => {},
  }),
}));

const setFilters = vi.fn();
vi.mock("@/app/shared/hooks/useDashboardData", async () => {
  const { useCallback, useState } = await import("react");
  const EMPTY: TaskFilters = { status: "", query: "", completedToday: false, completedStatus: "", createdBy: "", tags: [] };
  return {
    useDashboardData: () => {
      const [filters, setState] = useState<TaskFilters>(EMPTY);
      const update = useCallback((next: Partial<TaskFilters>) => {
        setFilters(next);
        setState((cur) => ({ ...cur, ...next }));
      }, []);
      return {
        stats: null,
        tasks: [],
        total: 0,
        page: 1,
        pageSize: 20,
        filters,
        tagOptions: [],
        setFilters: update,
        clearFilters: () => setState(EMPTY),
        setPage: () => {},
        setPageSize: () => {},
        loading: false,
        error: null,
        statsError: null,
        reload: async () => {},
        refreshSeconds: 30,
        refreshNonce: 0,
      };
    },
  };
});

vi.mock("@/app/shared/hooks/useMcpServers", () => ({
  useMcpServers: () => ({ servers: [], loading: false }),
}));
vi.mock("@/app/lib/useClientConfig", () => ({
  useClientConfig: () => ({ branding: { app_name: "Fleet", logo_url: "" } }),
  refreshClientConfig: async () => true,
}));
vi.mock("@/app/shared/ui/NavRail", () => ({
  NavRail: ({ children }: { children: ReactNode }) => <nav>{children}</nav>,
  useRailCollapse: () => ({ collapsed: false, isNarrow: false, railReady: true, setCollapsed: () => {} }),
}));
vi.mock("./ServerClock", () => ({ ServerClock: () => null }));
vi.mock("./SleepingTasks", () => ({ SleepingTasks: () => null }));
vi.mock("./TaskCreateModal", () => ({ TaskCreateModal: () => null }));

const slaReport = vi.fn();
const upcomingRuns = vi.fn();
vi.mock("@/app/shared/lib/orchestratorApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/app/shared/lib/orchestratorApi")>();
  return {
    ...actual,
    orchestratorApi: {
      ...actual.orchestratorApi,
      slaReport: (...args: unknown[]) => slaReport(...args),
      upcomingRuns: (...args: unknown[]) => upcomingRuns(...args),
    },
  };
});

const REPORT: SLAReport = {
  period: "last_7_days",
  window_days: 7,
  tasks: [{ task_name: "daily-report", expected_minutes: 15, p50_actual_minutes: 12, p95_actual_minutes: 28, breach_rate_pct: 0, sample_count: 3 }],
};

// A run each day for the next two weeks, so every board has something on it.
function runs(): UpcomingRun[] {
  const now = new Date();
  return Array.from({ length: 13 }, (_, i) => ({
    task_id: `t${i}`,
    prompt: `Run on day ${i}`,
    next_run: new Date(now.getFullYear(), now.getMonth(), now.getDate() + i, 23, 0).toISOString(),
    recurring: false,
  }));
}

beforeEach(() => {
  window.history.replaceState(null, "", "/orchestrator");
  window.localStorage.clear();
  setFilters.mockReset();
  slaReport.mockReset();
  slaReport.mockResolvedValue(REPORT);
  upcomingRuns.mockReset();
  upcomingRuns.mockResolvedValue({ upcoming: runs() });
});

afterEach(() => {
  cleanup();
  window.localStorage.clear();
});

async function openSla() {
  openTab("SLA");
  await screen.findByTestId("sla-report-table");
}

async function openUpcoming() {
  openTab("Upcoming");
  await screen.findByTestId("upcoming-week");
}

async function openWeekBoard() {
  openTab("Upcoming");
  fireEvent.click(await screen.findByTestId("upcoming-view-week"));
  await screen.findByTestId("upcoming-week");
}

describe("Background tasks tabs keep their choices while the page is open", () => {
  it("SLA keeps its window, and asks for that window when it opens again", async () => {
    render(<OrchestratorClient magicLinkLoginEnabled={false} />);
    await openSla();
    expect(slaReport).toHaveBeenLastCalledWith(7, expect.anything());
    const before = slaReport.mock.calls.length;

    await expectKeptAcrossTabSwitch({
      tab: "SLA",
      away: ["Recent Tasks", "Upcoming"],
      controls: [{ label: "SLA report window in days", value: "30" }],
      opened: () => screen.findByTestId("sla-report-table"),
    });
    // Each of the two returns asked for 30 days (the change itself may not
    // have, as the tab was left at once), never the default.
    const asked = slaReport.mock.calls.slice(before).map((call) => call[0]);
    expect(asked.length).toBeGreaterThanOrEqual(2);
    expect(asked.every((days) => days === 30)).toBe(true);
  });

  it("the Upcoming week board stays on the week it was paged to", async () => {
    render(<OrchestratorClient magicLinkLoginEnabled={false} />);
    await openWeekBoard();
    expect(screen.getByTestId("week-label")).toHaveTextContent("This week");
    fireEvent.click(screen.getByTestId("week-next"));
    expect(screen.getByTestId("week-label")).toHaveTextContent("Next week");

    for (const away of ["Recent Tasks", "SLA"]) {
      openTab(away);
      await waitFor(() => expect(screen.queryByTestId("upcoming-week")).toBeNull());
      await openUpcoming();
      expect(screen.getByTestId("week-label")).toHaveTextContent("Next week");
    }

    // The list view, within the tab, unmounts the board too.
    fireEvent.click(screen.getByTestId("upcoming-view-list"));
    await screen.findByTestId("upcoming-timeline");
    fireEvent.click(screen.getByTestId("upcoming-view-week"));
    expect(screen.getByTestId("week-label")).toHaveTextContent("Next week");
  });

  it("keeps the Week view across tabs where the browser keeps no preference", async () => {
    const blocked = () => {
      throw new Error("SecurityError: storage is disabled");
    };
    const getItem = vi.spyOn(Storage.prototype, "getItem").mockImplementation(blocked);
    const setItem = vi.spyOn(Storage.prototype, "setItem").mockImplementation(blocked);
    try {
      render(<OrchestratorClient magicLinkLoginEnabled={false} />);
      await openWeekBoard();
      openTab("Recent Tasks");
      await waitFor(() => expect(screen.queryByTestId("upcoming-week")).toBeNull());
      await openUpcoming();
    } finally {
      getItem.mockRestore();
      setItem.mockRestore();
    }
  });

  it("applies a search typed just before a tab switch, and shows it when the tab opens again", async () => {
    render(<OrchestratorClient magicLinkLoginEnabled={false} />);
    const box = screen.getByLabelText("Search tasks") as HTMLInputElement;
    // Switched away within the search's debounce: the push was still pending.
    fireEvent.change(box, { target: { value: "nightly" } });
    openTab("Upcoming");
    await waitFor(() => expect(screen.queryByLabelText("Search tasks")).toBeNull());
    expect(setFilters).toHaveBeenCalledWith({ query: "nightly" });

    openTab("Recent Tasks");
    expect((screen.getByLabelText("Search tasks") as HTMLInputElement).value).toBe("nightly");
  });

  it("starts every tab from its defaults on a new visit to the page", async () => {
    const first = render(<OrchestratorClient magicLinkLoginEnabled={false} />);
    await openSla();
    fireEvent.change(screen.getByLabelText("SLA report window in days"), { target: { value: "14" } });
    await openWeekBoard();
    fireEvent.click(screen.getByTestId("week-next"));
    expect(screen.getByTestId("week-label")).toHaveTextContent("Next week");
    first.unmount();

    window.history.replaceState(null, "", "/orchestrator");
    slaReport.mockClear();
    render(<OrchestratorClient magicLinkLoginEnabled={false} />);
    await openSla();
    expect((screen.getByLabelText("SLA report window in days") as HTMLSelectElement).value).toBe("7");
    expect(slaReport).toHaveBeenCalledWith(7, expect.anything());
    // The list/week choice is a saved preference (it was before), the week
    // paged to is not.
    await openUpcoming();
    expect(screen.getByTestId("week-label")).toHaveTextContent("This week");
  });
});
