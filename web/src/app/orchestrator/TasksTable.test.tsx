import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor, within, cleanup } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { TasksTable, type TasksTableProps } from "./TasksTable";
import type { TaskFilters } from "@/app/shared/hooks/useDashboardData";
import type { Task } from "@/app/shared/lib/orchestratorApi";
import { LANGUAGES, translate } from "@/app/lib/i18n";
import { keepUnits } from "./taskDisplay";

// #126: the search box is debounced (~300ms) so a keystroke storm does not fire
// a dashboard refetch per character; the status select must stay INSTANT.

const FILTERS: TaskFilters = {
  status: "",
  query: "",
  completedToday: false,
  completedStatus: "",
  createdBy: "",
  tags: [],
};

function renderTable(onFilters: TasksTableProps["onFilters"]) {
  return render(
    <TasksTable
      tasks={[]}
      total={0}
      page={1}
      pageSize={20}
      filters={FILTERS}
      onFilters={onFilters}
      onPage={() => {}}
      onPageSize={() => {}}
      onOpenLogs={() => {}}
    />,
  );
}

afterEach(() => cleanup());

describe("TasksTable search debounce", () => {
  it("does not call onFilters per keystroke, then fires once after the debounce", async () => {
    const onFilters = vi.fn();
    renderTable(onFilters);
    const input = screen.getByLabelText("Search tasks");

    fireEvent.change(input, { target: { value: "a" } });
    fireEvent.change(input, { target: { value: "ab" } });
    fireEvent.change(input, { target: { value: "abc" } });

    // No per-keystroke calls — the debounce timer hasn't elapsed yet.
    expect(onFilters).not.toHaveBeenCalled();

    // After the debounce settles, exactly one propagation with the final value.
    await waitFor(() => expect(onFilters).toHaveBeenCalledWith({ query: "abc" }));
    expect(onFilters).toHaveBeenCalledTimes(1);
  });

  it("keeps the status select instant (no debounce regression)", () => {
    const onFilters = vi.fn();
    renderTable(onFilters);
    fireEvent.change(screen.getByLabelText("Filter by status"), { target: { value: "running" } });
    // Synchronous — the select is not debounced.
    expect(onFilters).toHaveBeenCalledWith({ status: "running" });
  });
});

describe("TasksTable status filter", () => {
  it("offers every status a task can be in, each named as its badge names it", () => {
    renderTable(vi.fn());
    const options = Array.from(screen.getByLabelText<HTMLSelectElement>("Filter by status").options);
    expect(options.map((o) => o.value)).toEqual([
      "",
      "pending",
      "leased",
      "running",
      "success",
      "error",
      "dead_lettered",
      "cancelled",
      "scheduled",
      "paused_awaiting_input",
      "paused_awaiting_wake",
    ]);
    // English names a status by its identifier, as its badge does (the
    // underscores were spaces here only).
    expect(options.slice(1).map((o) => o.textContent)).toEqual(options.slice(1).map((o) => o.value));
  });
});

describe("TasksTable scheduled filter", () => {
  // The board had two controls for "scheduled": a Scheduled Only checkbox
  // (anything with a schedule or recurrence, past occurrences included) and
  // the Status dropdown's scheduled option (waiting for its run). One filter
  // now: the dropdown's, which is the jobs that will run next.
  it("offers scheduled in the Status dropdown and no separate checkbox", () => {
    const onFilters = vi.fn();
    renderTable(onFilters);
    expect(screen.queryByLabelText(/scheduled only/i)).toBeNull();
    expect(screen.queryByRole("checkbox")).toBeNull();
    fireEvent.change(screen.getByLabelText("Filter by status"), { target: { value: "scheduled" } });
    expect(onFilters).toHaveBeenCalledWith({ status: "scheduled" });
  });
});

describe("TasksTable SLA badge (#274)", () => {
  const baseTask: Task = {
    id: "11111111-2222-3333-4444-555555555555",
    prompt: "daily-report",
    status: "success",
  };

  function renderWithTasks(tasks: Task[]) {
    return render(
      <TasksTable
        tasks={tasks}
        total={tasks.length}
        page={1}
        pageSize={20}
        filters={FILTERS}
        onFilters={() => {}}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={() => {}}
      />,
    );
  }

  it("renders no SLA badge when the task has no expected_duration_minutes", () => {
    renderWithTasks([baseTask]);
    expect(screen.queryByText(/SLA breached/)).toBeNull();
  });

  it("renders an SLA breached badge and tags the row when sla_breached is true", () => {
    const breached: Task = { ...baseTask, expected_duration_minutes: 15, sla_breached: true, actual_duration_seconds: 1200 };
    renderWithTasks([breached]);
    // The badge renders in both the table row and the card
    // (CSS decides which is visible).
    const badges = screen.getAllByText("SLA breached");
    expect(badges.length).toBe(2);
    // The row carrying the breach should expose the data attribute for
    // operator-facing styling / E2E selection.
    const tr = badges.map((b) => b.closest("tr")).find(Boolean);
    expect(tr?.dataset.slaBreached).toBe("true");
  });

  it("renders the actual/expected ratio when an SLA is set but not breached", () => {
    const ok: Task = { ...baseTask, expected_duration_minutes: 20, actual_duration_seconds: 600 }; // 10m / 20m
    renderWithTasks([ok]);
    expect(screen.getAllByText("10m / 20m").length).toBe(2);
  });

  it("describes a recurrence in plain English instead of raw cron", () => {
    const recurring: Task = { ...baseTask, recurrence: "0 9 * * 6,0" };
    renderWithTasks([recurring]);
    // Rendered in both the table row and the card; raw cron only in title.
    // The table cell holds the label's two halves in separate spans (so a
    // narrow table can stack them), so it is read as the cell's whole text.
    expect(document.querySelector("#tasksTable")?.textContent).toMatch(/9:00 AM · Sat, Sun/);
    expect(screen.getAllByText(/9:00 AM · Sat, Sun/).length).toBe(1);
    expect(screen.queryByText(/0 9 \* \* 6,0/)).toBeNull();
  });

  // A repeat fires at its time in its own zone (or its cron's CRON_TZ=
  // prefix), so the board names that zone beside a time of day, as every
  // patrol surface does (cadenceZone.ts); an interval names none.
  it("names the zone a repeat at a set time of day fires in, and none for an interval", () => {
    const prague: Task = { ...baseTask, id: "p", recurrence: "0 10 * * *", timezone: "Europe/Prague" };
    const tokyo: Task = { ...baseTask, id: "t", recurrence: "CRON_TZ=Asia/Tokyo 30 7 * * 1-5", timezone: "UTC" };
    const every: Task = { ...baseTask, id: "e", recurrence: "*/15 * * * *", timezone: "Europe/Prague" };
    renderWithTasks([prague, tokyo, every]);
    // The table: the zone on its own line under the schedule, and the cell
    // read as one line; the exact cron stays in its title.
    expect(screen.getAllByTestId("task-schedule-zone").map((z) => z.textContent)).toEqual([
      " · Europe/Prague",
      " · Asia/Tokyo",
    ]);
    const cell = screen.getAllByTestId("task-schedule-zone")[1].closest("td");
    expect(cell?.textContent).toBe("🔄 7:30 AM · Mon–Fri · Asia/Tokyo");
    expect(cell?.getAttribute("title")).toBe("CRON_TZ=Asia/Tokyo 30 7 * * 1-5");
    // The card: the same label on one line.
    expect(screen.getAllByTestId("task-card-schedule").map((s) => s.textContent)).toEqual([
      "🔄 10:00 AM · Daily · Europe/Prague",
      "🔄 7:30 AM · Mon–Fri · Asia/Tokyo",
      "🔄 Every 15 minutes",
    ]);
  });

  // On a narrow window the table is wider than its card. jsdom performs no
  // layout, so the box's scroll metrics are stubbed.
  it("becomes a labelled, focusable scroll region and shades the edge with hidden columns", () => {
    renderWithTasks([baseTask]);
    const box = document.querySelector("#tasksTable")!.parentElement as HTMLElement;
    const frame = box.parentElement as HTMLElement;
    expect(box).not.toHaveAttribute("role");
    expect(box).not.toHaveAttribute("tabindex");
    expect(frame).toHaveClass("tasks-table-frame");
    expect(frame).not.toHaveClass("has-more-end");

    Object.defineProperty(box, "scrollWidth", { value: 863, configurable: true });
    Object.defineProperty(box, "clientWidth", { value: 648, configurable: true });
    fireEvent.scroll(box);
    expect(screen.getByRole("region", { name: "Recent tasks, scrolls sideways" })).toBe(box);
    expect(box).toHaveAttribute("tabindex", "0");
    // Columns are hidden to the right only; none to the left yet.
    expect(frame).toHaveClass("has-more-end");
    expect(frame).not.toHaveClass("has-more-start");

    box.scrollLeft = 215;
    fireEvent.scroll(box);
    expect(frame).toHaveClass("has-more-start");
    expect(frame).not.toHaveClass("has-more-end");
  });

  it("cards click through to the log viewer", () => {
    const onOpenLogs = vi.fn();
    render(
      <TasksTable
        tasks={[baseTask]}
        total={1}
        page={1}
        pageSize={20}
        filters={FILTERS}
        onFilters={() => {}}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={onOpenLogs}
      />,
    );
    const cards = screen.getByTestId("task-cards");
    fireEvent.click(within(cards).getByTestId("task-open"));
    expect(onOpenLogs).toHaveBeenCalledWith(baseTask);
  });
});

describe("TasksTable Run now action (#1019)", () => {
  const scheduled: Task = {
    id: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
    prompt: "Reklaim daily health scan",
    status: "scheduled",
    recurrence: "0 9 * * *",
  };

  function renderWithRunNow(tasks: Task[], onRunNow?: (t: Task) => void) {
    return render(
      <TasksTable
        tasks={tasks}
        total={tasks.length}
        page={1}
        pageSize={20}
        filters={FILTERS}
        onFilters={() => {}}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={() => {}}
        onRunNow={onRunNow}
      />,
    );
  }

  it("offers Run now on a scheduled task that has not run yet", () => {
    const onRunNow = vi.fn();
    renderWithRunNow([scheduled], onRunNow);
    fireEvent.click(screen.getByTestId("task-run-now-button"));
    expect(onRunNow).toHaveBeenCalledWith(scheduled);
  });

  it("does not open the log viewer when Run now is clicked (row click is suppressed)", () => {
    const onOpenLogs = vi.fn();
    render(
      <TasksTable
        tasks={[scheduled]}
        total={1}
        page={1}
        pageSize={20}
        filters={FILTERS}
        onFilters={() => {}}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={onOpenLogs}
        onRunNow={() => {}}
      />,
    );
    fireEvent.click(screen.getByTestId("task-run-now-button"));
    expect(onOpenLogs).not.toHaveBeenCalled();
  });

  it("hides Run now for an in-flight task", () => {
    renderWithRunNow([{ ...scheduled, status: "running" }], vi.fn());
    expect(screen.queryByTestId("task-run-now-button")).toBeNull();
    expect(screen.queryByTestId("task-run-now-button-card")).toBeNull();
  });

  it("omits the action entirely when the parent passes no handler", () => {
    renderWithRunNow([scheduled]);
    expect(screen.queryByTestId("task-run-now-button")).toBeNull();
  });

  it("fires from the card view too", () => {
    const onRunNow = vi.fn();
    renderWithRunNow([scheduled], onRunNow);
    const cards = screen.getByTestId("task-cards");
    fireEvent.click(within(cards).getByTestId("task-run-now-button-card"));
    expect(onRunNow).toHaveBeenCalledWith(scheduled);
  });
});

// Stopping was reachable only from inside the Live-activity modal, so a
// RECURRING job that had not fired yet could not be stopped from anywhere in
// this UI — even though DELETE /tasks/{id} has always supported it. "Also you
// can not delete a job in the operation center", 2026-08-13 (#1152).
describe("TasksTable Stop action (#1152)", () => {
  const scheduledJob: Task = {
    id: "aaaaaaaa-bbbb-cccc-dddd-ffffffffffff",
    prompt: "Comfluence daily refresh",
    status: "scheduled",
    recurrence: "0 12 * * *",
  };

  function renderWithStop(tasks: Task[], onStop?: (t: Task) => void, onOpenLogs = () => {}) {
    return render(
      <TasksTable
        tasks={tasks}
        total={tasks.length}
        page={1}
        pageSize={20}
        filters={FILTERS}
        onFilters={() => {}}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={onOpenLogs}
        onStop={onStop}
      />,
    );
  }

  it("offers Stop on a recurring job that has not run yet — the case with no other route", () => {
    const onStop = vi.fn();
    renderWithStop([scheduledJob], onStop);
    fireEvent.click(screen.getByTestId("task-stop-button"));
    expect(onStop).toHaveBeenCalledWith(scheduledJob);
  });

  it("offers Stop on a live run too, so the list is not a dead end", () => {
    const onStop = vi.fn();
    renderWithStop([{ ...scheduledJob, status: "running" }], onStop);
    fireEvent.click(screen.getByTestId("task-stop-button"));
    expect(onStop).toHaveBeenCalled();
  });

  it("hides Stop on a task that already finished — there is nothing to stop", () => {
    renderWithStop([{ ...scheduledJob, status: "success" }], vi.fn());
    expect(screen.queryByTestId("task-stop-button")).toBeNull();
    expect(screen.queryByTestId("task-stop-button-card")).toBeNull();
  });

  it("says a recurring job will not run again, so the consequence is on the button", () => {
    renderWithStop([scheduledJob], vi.fn());
    expect(screen.getByTestId("task-stop-button").getAttribute("title")).toMatch(/won't run again/i);
  });

  it("does not open the log viewer when Stop is clicked", () => {
    const onOpenLogs = vi.fn();
    renderWithStop([scheduledJob], () => {}, onOpenLogs);
    fireEvent.click(screen.getByTestId("task-stop-button"));
    expect(onOpenLogs).not.toHaveBeenCalled();
  });

  it("omits the action entirely when the parent passes no handler", () => {
    renderWithStop([scheduledJob]);
    expect(screen.queryByTestId("task-stop-button")).toBeNull();
  });

  it("fires from the card view too", () => {
    const onStop = vi.fn();
    renderWithStop([scheduledJob], onStop);
    const cards = screen.getByTestId("task-cards");
    fireEvent.click(within(cards).getByTestId("task-stop-button-card"));
    expect(onStop).toHaveBeenCalledWith(scheduledJob);
  });
});

// Cancelling keeps the row, and the row keeps its NAME — which is uniquely
// indexed — so a broken job blocked its own replacement, and could not even be
// renamed (editing is pending/scheduled only). Deleting was the only way out
// and fleet had it nowhere. "I can't make new ones if the old ones that don't
// work are still there."
describe("TasksTable Delete action", () => {
  const brokenJob: Task = {
    id: "aaaaaaaa-bbbb-cccc-dddd-111111111111",
    prompt: "Comfluence daily refresh",
    status: "error",
    recurrence: "0 12 * * *",
  };

  function renderWithDelete(tasks: Task[], onDelete?: (t: Task) => void, onOpenLogs = () => {}) {
    return render(
      <TasksTable
        tasks={tasks}
        total={tasks.length}
        page={1}
        pageSize={20}
        filters={FILTERS}
        onFilters={() => {}}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={onOpenLogs}
        onDelete={onDelete}
      />,
    );
  }

  it("offers Delete on the broken job someone is trying to clear", () => {
    const onDelete = vi.fn();
    renderWithDelete([brokenJob], onDelete);
    fireEvent.click(screen.getByTestId("task-delete-button"));
    expect(onDelete).toHaveBeenCalledWith(brokenJob);
  });

  it("says what deleting buys, not just that it deletes", () => {
    renderWithDelete([brokenJob], vi.fn());
    expect(screen.getByTestId("task-delete-button").getAttribute("title")).toMatch(/frees its name/i);
  });

  // The server refuses a live run (the worker still holds the lease), so the
  // affordance is hidden rather than offered and then rejected.
  it("hides Delete on a live run", () => {
    for (const status of ["running", "leased"] as const) {
      const { unmount } = renderWithDelete([{ ...brokenJob, status }], vi.fn());
      expect(screen.queryByTestId("task-delete-button")).toBeNull();
      expect(screen.queryByTestId("task-delete-button-card")).toBeNull();
      unmount();
    }
  });

  it("offers Delete on a scheduled job that has not run yet", () => {
    const onDelete = vi.fn();
    renderWithDelete([{ ...brokenJob, status: "scheduled" }], onDelete);
    fireEvent.click(screen.getByTestId("task-delete-button"));
    expect(onDelete).toHaveBeenCalled();
  });

  it("does not open the log viewer when Delete is clicked", () => {
    const onOpenLogs = vi.fn();
    renderWithDelete([brokenJob], () => {}, onOpenLogs);
    fireEvent.click(screen.getByTestId("task-delete-button"));
    expect(onOpenLogs).not.toHaveBeenCalled();
  });

  it("omits the action entirely when the parent passes no handler", () => {
    renderWithDelete([brokenJob]);
    expect(screen.queryByTestId("task-delete-button")).toBeNull();
  });

  it("fires from the card view too", () => {
    const onDelete = vi.fn();
    renderWithDelete([brokenJob], onDelete);
    const cards = screen.getByTestId("task-cards");
    fireEvent.click(within(cards).getByTestId("task-delete-button-card"));
    expect(onDelete).toHaveBeenCalledWith(brokenJob);
  });
});

describe("TasksTable titles", () => {
  const base: Task = {
    id: "dddddddd-eeee-ffff-0000-111111111111",
    prompt: "Pull yesterday's numbers and email the pacing summary",
    status: "success",
  };

  function renderTasks(tasks: Task[]) {
    return render(
      <TasksTable
        tasks={tasks}
        total={tasks.length}
        page={1}
        pageSize={20}
        filters={FILTERS}
        onFilters={() => {}}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={() => {}}
      />,
    );
  }

  it("leads with the title and keeps the prompt as the secondary line", () => {
    renderTasks([{ ...base, title: "Daily pacing summary" }]);
    // Rendered in both the table row and the card (CSS picks one).
    expect(screen.getAllByText("Daily pacing summary").length).toBe(2);
    expect(
      screen.getAllByText(/Pull yesterday's numbers/).length,
    ).toBeGreaterThan(0);
  });

  it("falls back to the prompt alone when the task is untitled", () => {
    renderTasks([base]);
    expect(screen.getAllByText(/Pull yesterday's numbers/).length).toBe(2);
    expect(document.querySelector(".task-title-line")).toBeNull();
    expect(document.querySelector(".task-card-title")).toBeNull();
  });

  it("treats a whitespace-only title as untitled", () => {
    renderTasks([{ ...base, title: "   " }]);
    expect(document.querySelector(".task-title-line")).toBeNull();
  });
});

describe("TasksTable zero-row states", () => {
  function renderEmpty(extra: Partial<TasksTableProps>) {
    return render(
      <TasksTable
        tasks={[]}
        total={0}
        page={1}
        pageSize={20}
        filters={FILTERS}
        onFilters={() => {}}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={() => {}}
        {...extra}
      />,
    );
  }

  it("shows a loading line during the first fetch, not the empty message", () => {
    renderEmpty({ loading: true });
    expect(screen.getAllByTestId("tasks-loading").length).toBeGreaterThan(0);
    expect(screen.queryByText("No tasks created yet")).toBeNull();
  });

  it("shows the load error with a working Retry instead of 'No tasks created yet'", () => {
    const onRetry = vi.fn();
    renderEmpty({ error: "HTTP 503", onRetry });
    const alerts = screen.getAllByTestId("tasks-load-error");
    expect(alerts[0]).toHaveTextContent("Couldn't load tasks: HTTP 503");
    expect(screen.queryByText("No tasks created yet")).toBeNull();
    fireEvent.click(within(alerts[0]).getByRole("button", { name: "Retry" }));
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it("keeps the genuine empty message when loaded with no error", () => {
    renderEmpty({});
    expect(screen.getAllByText("No tasks created yet").length).toBeGreaterThan(0);
  });

  it("says 'no match' instead of 'No tasks created yet' when a filter is set", () => {
    // The operator who just deleted the only task matching their search is
    // told the truth — the filters matched nothing — not that the account
    // holding hundreds of other tasks is empty.
    renderEmpty({ filters: { ...FILTERS, status: "running" } });
    expect(screen.getAllByTestId("tasks-no-match").length).toBeGreaterThan(0);
    expect(screen.queryByText("No tasks created yet")).toBeNull();
  });

  it("offers the wired Clear filters affordance from the no-match state", () => {
    const onClearFilters = vi.fn();
    renderEmpty({ filters: { ...FILTERS, query: "qa-smoke" }, onClearFilters });
    // One in the filter bar, one in the no-match line — same parent handler.
    fireEvent.click(screen.getAllByRole("button", { name: "Clear filters" })[0]);
    expect(onClearFilters).toHaveBeenCalledTimes(1);
  });

  it("still lets error and loading win over the no-match state", () => {
    renderEmpty({ filters: { ...FILTERS, status: "running" }, error: "HTTP 503" });
    expect(screen.getAllByTestId("tasks-load-error").length).toBeGreaterThan(0);
    expect(screen.queryByTestId("tasks-no-match")).toBeNull();
    cleanup();
    renderEmpty({ filters: { ...FILTERS, status: "running" }, loading: true });
    expect(screen.getAllByTestId("tasks-loading").length).toBeGreaterThan(0);
    expect(screen.queryByTestId("tasks-no-match")).toBeNull();
  });
});

describe("TasksTable Clear filters", () => {
  function renderFiltered(filters: TaskFilters, extra: Partial<TasksTableProps> = {}) {
    return render(
      <TasksTable
        tasks={[]}
        total={0}
        page={1}
        pageSize={20}
        filters={filters}
        onFilters={() => {}}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={() => {}}
        {...extra}
      />,
    );
  }

  it("is hidden while no filter is set", () => {
    renderFiltered(FILTERS, { onClearFilters: () => {} });
    expect(screen.queryByTestId("tasks-clear-filters")).toBeNull();
  });

  it("appears once a filter is set and resets everything through the parent", () => {
    const onClearFilters = vi.fn();
    renderFiltered({ ...FILTERS, status: "running" }, { onClearFilters });
    // The search draft typed inside the debounce window is dropped too.
    fireEvent.change(screen.getByLabelText("Search tasks"), { target: { value: "half-typ" } });
    fireEvent.click(screen.getByTestId("tasks-clear-filters"));
    expect(onClearFilters).toHaveBeenCalledTimes(1);
    expect(screen.getByLabelText("Search tasks")).toHaveValue("");
  });

  it("is omitted entirely when the parent does not wire it", () => {
    renderFiltered({ ...FILTERS, createdBy: "me" });
    expect(screen.queryByTestId("tasks-clear-filters")).toBeNull();
  });
});

// ── Tag filter and tag chips (#212) ──────────────────────────────────────
// Tags were write-only: the create form accepted them, the API stored them,
// and no surface on the board ever showed one again — so the thing a tag is
// for, finding the rest of its group, could not be done from the UI at all.
describe("TasksTable tags", () => {
  const tagged: Task = {
    id: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
    prompt: "nightly reconciliation",
    status: "success",
    tags: ["ops", "billing"],
  };

  function renderTags(
    overrides: Partial<TasksTableProps> & { filters?: TaskFilters } = {},
  ) {
    const onFilters = vi.fn();
    render(
      <TasksTable
        tasks={[tagged]}
        total={1}
        page={1}
        pageSize={20}
        filters={FILTERS}
        tagOptions={["ops", "billing", "urgent"]}
        onFilters={onFilters}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={() => {}}
        {...overrides}
      />,
    );
    return onFilters;
  }

  it("shows a task's tags on the board", () => {
    renderTags();
    // Table row and card both render them (CSS picks one).
    expect(screen.getAllByLabelText("Filter by tag ops").length).toBe(2);
    expect(screen.getAllByLabelText("Filter by tag billing").length).toBe(2);
  });

  it("filters by a tag when its chip is clicked", () => {
    const onFilters = renderTags();
    fireEvent.click(screen.getAllByLabelText("Filter by tag ops")[0]);
    expect(onFilters).toHaveBeenCalledWith({ tags: ["ops"] });
  });

  it("does not open the log viewer when a chip is clicked", () => {
    // A click on the row opens the task; a click on a chip must not also
    // throw the log modal open over the board you just narrowed.
    const onOpenLogs = vi.fn();
    renderTags({ onOpenLogs });
    fireEvent.click(screen.getAllByLabelText("Filter by tag ops")[0]);
    expect(onOpenLogs).not.toHaveBeenCalled();
  });

  it("does not open the log viewer when Enter or Space is pressed on a focused tag chip, and toggles the filter", async () => {
    // Enter or Space on a focused tag chip is the chip's: it must not reach
    // anything that opens the log viewer (the row once had an onKeyDown that
    // did, and its preventDefault blocked the chip's own activation click).
    const user = userEvent.setup();
    const onOpenLogs = vi.fn();
    const onFilters = renderTags({ onOpenLogs });

    const [chip] = screen.getAllByLabelText("Filter by tag ops");
    chip.focus();

    await user.keyboard("{Enter}");
    expect(onOpenLogs).not.toHaveBeenCalled();
    expect(onFilters).toHaveBeenCalledWith({ tags: ["ops"] });

    onFilters.mockClear();

    await user.keyboard(" ");
    expect(onOpenLogs).not.toHaveBeenCalled();
    expect(onFilters).toHaveBeenCalledWith({ tags: ["ops"] });

    // Pressing Enter on the row's name still opens logs.
    const [row] = screen.getAllByTestId("task-open");
    row.focus();
    await user.keyboard("{Enter}");
    expect(onOpenLogs).toHaveBeenCalledWith(tagged);
  });

  it("adds to the selection rather than replacing it — tags AND together", () => {
    const onFilters = renderTags({ filters: { ...FILTERS, tags: ["billing"] } });
    fireEvent.click(screen.getAllByLabelText("Filter by tag ops")[0]);
    expect(onFilters).toHaveBeenCalledWith({ tags: ["billing", "ops"] });
  });

  it("removes a tag when its selected chip is clicked again", () => {
    const onFilters = renderTags({ filters: { ...FILTERS, tags: ["ops", "billing"] } });
    fireEvent.click(screen.getAllByLabelText("Stop filtering by tag ops")[0]);
    expect(onFilters).toHaveBeenCalledWith({ tags: ["billing"] });
  });

  it("adds a tag chosen from the select", () => {
    const onFilters = renderTags();
    fireEvent.change(screen.getByLabelText("Filter by tag"), { target: { value: "urgent" } });
    expect(onFilters).toHaveBeenCalledWith({ tags: ["urgent"] });
  });

  it("keeps the select on its placeholder — it adds, it does not hold a value", () => {
    // Holding the last-added tag would claim the board is filtered by that one
    // tag when it is filtered by every chip beside it.
    renderTags({ filters: { ...FILTERS, tags: ["ops"] } });
    const select = screen.getByLabelText("Filter by tag") as HTMLSelectElement;
    expect(select.value).toBe("");
    // An already-selected tag is not offered twice.
    const offered = [...select.options].map((o) => o.value);
    expect(offered).not.toContain("ops");
    expect(offered).toContain("urgent");
  });

  it("hides the control entirely when nothing is tagged", () => {
    renderTags({ tasks: [], tagOptions: [] });
    expect(screen.queryByLabelText("Filter by tag")).toBeNull();
  });

  it("still shows the control when a tag is selected but the catalogue is empty", () => {
    // A failed catalogue fetch must not strand an applied filter with no way
    // to remove it.
    renderTags({ tasks: [], tagOptions: [], filters: { ...FILTERS, tags: ["ops"] } });
    expect(screen.getByLabelText("Filter by tag")).toBeTruthy();
    expect(screen.getByLabelText("Stop filtering by tag ops")).toBeTruthy();
  });

  it("counts a tag selection as an active filter, so Clear filters appears", () => {
    // Without this, the only way back to the full board was a page reload.
    renderTags({
      tasks: [],
      filters: { ...FILTERS, tags: ["ops"] },
      onClearFilters: () => {},
    });
    expect(screen.getByTestId("tasks-clear-filters")).toBeTruthy();
  });

  it("keeps the card's chips out of the card button", () => {
    // A control nested inside a <button> has invalid accessibility semantics
    // however it is marked up: assistive technology can expose only the outer
    // "View task" control, or make the tag action ambiguous. Dressing the chip
    // as a span with role="button" dodges the HTML rule and keeps the problem,
    // which is what this originally did. They are siblings now.
    renderTags();
    const cards = screen.getByTestId("task-cards");
    const chip = within(cards).getByLabelText("Filter by tag ops");
    // A real <button>, not a span wearing role="button" — which is what this
    // originally was, to dodge the nesting rule while keeping the problem.
    expect(chip.tagName).toBe("BUTTON");
    expect(chip.parentElement?.closest("button")).toBeNull();
    // The card's own control is still there and still a button.
    expect(within(cards).getByTestId("task-open").tagName).toBe("BUTTON");
  });

  it("renders no chip row for an untagged task", () => {
    renderTags({ tasks: [{ ...tagged, tags: undefined }] });
    expect(screen.queryByLabelText(/^Filter by tag /)).toBeNull();
  });
});

// ── Per-row control accessible names ─────────────────────────────────────
// A non-visual user heard "View task 8f3c8ab1" for every control on the row:
// the aria-labels were built from the raw id, and the title the row displays
// was visual-only. Destructive controls (Stop/Delete) are the worst case —
// confirming the right task requires knowing which task it is. Each control's
// name now carries the same title-or-prompt label a sighted operator reads,
// plus the short id to disambiguate same-titled jobs.
describe("TasksTable control accessible names", () => {
  const titled: Task = {
    id: "8f3c8ab1-2222-3333-4444-555555555555",
    title: "qa-smoke-2026-09-20",
    prompt: "check everything",
    status: "scheduled",
  };

  function renderControls(overrides: Partial<TasksTableProps> = {}) {
    return render(
      <TasksTable
        tasks={[titled]}
        total={1}
        page={1}
        pageSize={20}
        filters={FILTERS}
        onFilters={() => {}}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={() => {}}
        onRunNow={() => {}}
        onEdit={() => {}}
        onStop={() => {}}
        onDelete={() => {}}
        {...overrides}
      />,
    );
  }

  it("names every per-row control by the task's title plus the short id", () => {
    renderControls();
    const names = [
      /^qa-smoke-2026-09-20 \(8f3c8ab1\)$/,
      /^Run task qa-smoke-2026-09-20 \(8f3c8ab1\) now$/,
      /^Edit task qa-smoke-2026-09-20 \(8f3c8ab1\)$/,
      /^Stop task qa-smoke-2026-09-20 \(8f3c8ab1\)$/,
      /^Delete task qa-smoke-2026-09-20 \(8f3c8ab1\)$/,
    ];
    for (const name of names) {
      // Table row and card both render the control (CSS picks one).
      expect(screen.getAllByRole("button", { name }).length).toBe(2);
    }
  });

  it("falls back to the short id for an untitled task", () => {
    renderControls({ tasks: [{ ...titled, title: undefined, prompt: "" }] });
    // It shows the short id alone, and is named that.
    expect(screen.getAllByRole("button", { name: "8f3c8ab1" }).length).toBe(2);
  });

  it("bounds a very long title in the names of the icon controls", () => {
    renderControls({ tasks: [{ ...titled, title: "x".repeat(500) }] });
    const [del] = screen.getAllByRole("button", { name: /^Delete task / });
    // 12 ("Delete task ") + 61 (truncate at 60 + ellipsis) + 11 (" (8f3c8ab1)")
    // is the worst case; anything wildly larger means the bound was lost.
    expect(del.getAttribute("aria-label")!.length).toBeLessThan(120);
  });

  // The control that opens the task shows the task's name, and a speech-input
  // user says what they see: its name holds every word it shows (WCAG 2.5.3),
  // not the 60-character cut the icon controls use. The server caps a title
  // at 120 characters; a prompt shows up to 80 (row) or 120 (card).
  it("names the open control with every word it shows", () => {
    const long = Array.from({ length: 20 }, (_, i) => `word${i}`).join(" ");
    const cases: Task[] = [
      titled,
      { ...titled, title: long },
      { ...titled, title: undefined, prompt: "name: \"Weekly Health Scan\"\nsteps: …" },
      { ...titled, title: undefined, prompt: `${long} ${long}` },
      { ...titled, title: undefined, prompt: "" },
    ];
    for (const task of cases) {
      const { unmount } = renderControls({ tasks: [task] });
      const opens = screen.getAllByTestId("task-open");
      // Table row and card (CSS picks one).
      expect(opens.length).toBe(2);
      for (const open of opens) {
        const shown = (open.textContent ?? "").replace(/\s+/g, " ").trim();
        expect(shown).not.toBe("");
        // The words it shows come first (WCAG Understanding 2.5.3), then the
        // short id, which a task with neither title nor prompt shows alone.
        const name = open.getAttribute("aria-label") ?? "";
        expect(name.startsWith(shown), `${name} starts with ${shown}`).toBe(true);
        expect(name).toMatch(/ \(8f3c8ab1\)$|^8f3c8ab1$/);
      }
      unmount();
    }
  });
});

// ── The row and the card are not buttons ─────────────────────────────────
// Each table row was a <tr role="button"> and each card a <button>, with
// the row's tag chips and run, edit, stop and delete buttons inside: a control
// inside a button cannot be reached by assistive technology (axe
// nested-interactive), and the row's name could not hold every word the row
// shows (label-content-name-mismatch). Now the task's name is the one control
// that opens it, and a click anywhere else on the row or card is handed to it.
describe("TasksTable rows and cards open from the task's name", () => {
  const job: Task = {
    id: "8f3c8ab1-2222-3333-4444-555555555555",
    title: "Nightly reconciliation",
    prompt: "Reconcile yesterday's invoices",
    status: "scheduled",
    recurrence: "0 2 * * *",
    tags: ["ops"],
    agent_session_id: "sess-1",
  };

  function renderRows(overrides: Partial<TasksTableProps> = {}) {
    const onOpenLogs = vi.fn();
    const onDelete = vi.fn();
    const onFilters = vi.fn();
    render(
      <TasksTable
        tasks={[job]}
        total={1}
        page={1}
        pageSize={20}
        filters={FILTERS}
        onFilters={onFilters}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={onOpenLogs}
        onRunNow={() => {}}
        onEdit={() => {}}
        onStop={() => {}}
        onDelete={onDelete}
        {...overrides}
      />,
    );
    const row = document.querySelector<HTMLElement>("tr[data-task-id]")!;
    const card = within(screen.getByTestId("task-cards")).getByRole("listitem");
    return { onOpenLogs, onDelete, onFilters, row, card };
  }

  const FOCUSABLE = 'button, a[href], input, select, textarea, [tabindex]:not([tabindex="-1"]), [role="button"]';

  it("makes neither the row nor the card a control, and nests no control in another", () => {
    const { row, card } = renderRows();
    for (const box of [row, card]) {
      expect(box.getAttribute("role")).toBeNull();
      expect(box.hasAttribute("tabindex")).toBe(false);
      expect(box.hasAttribute("aria-label")).toBe(false);
      expect(box.tagName).not.toBe("BUTTON");
    }
    for (const control of document.querySelectorAll<HTMLElement>(FOCUSABLE)) {
      expect(control.querySelector(FOCUSABLE), control.outerHTML.slice(0, 120)).toBeNull();
    }
    // The card's actions are real buttons now, not spans wearing role="button".
    expect(document.querySelector('[role="button"]')).toBeNull();
    for (const id of ["task-run-now-button-card", "task-edit-button-card", "task-stop-button-card", "task-delete-button-card"]) {
      expect(screen.getByTestId(id).tagName).toBe("BUTTON");
    }
  });

  it("opens the task from its name, a real button, in the row and in the card", () => {
    const { onOpenLogs, row, card } = renderRows();
    for (const box of [row, card]) {
      const open = within(box).getByRole("button", { name: "Nightly reconciliation (8f3c8ab1)" });
      expect(open.tagName).toBe("BUTTON");
      expect(open).toHaveTextContent("Nightly reconciliation");
      fireEvent.click(open);
    }
    expect(onOpenLogs).toHaveBeenCalledTimes(2);
    expect(onOpenLogs).toHaveBeenCalledWith(job);
  });

  it("opens the task once when a click lands anywhere else on the row or the card", () => {
    const { onOpenLogs, row, card } = renderRows();
    // The prompt line, the short id, the status cell, the Logs chip.
    fireEvent.click(within(row).getByText("Reconcile yesterday's invoices"));
    fireEvent.click(within(row).getByText("scheduled"));
    fireEvent.click(within(row).getByText("View"));
    fireEvent.click(within(card).getByText("Reconcile yesterday's invoices"));
    fireEvent.click(within(card).getByText("View logs"));
    fireEvent.click(card);
    expect(onOpenLogs).toHaveBeenCalledTimes(6);
  });

  // .click() alone moves no focus: the log viewer, closing, gave the focus
  // back to whatever held it before, the tab panel around the list, and the
  // next Tab went to the Status filter. The name takes the focus first.
  it("puts the focus on the task's name when a click elsewhere on the row or card opens it", () => {
    const { onOpenLogs, row, card } = renderRows();
    for (const box of [row, card]) {
      (document.activeElement as HTMLElement | null)?.blur();
      fireEvent.click(within(box).getByText("Reconcile yesterday's invoices"));
      expect(document.activeElement).toBe(within(box).getByTestId("task-open"));
    }
    expect(onOpenLogs).toHaveBeenCalledTimes(2);
  });

  it("leaves a click on one of the row's own controls to that control", () => {
    const { onOpenLogs, onDelete, onFilters, row, card } = renderRows();
    fireEvent.click(within(row).getByTestId("task-delete-button"));
    fireEvent.click(within(card).getByTestId("task-delete-button-card"));
    fireEvent.click(within(row).getByLabelText("Filter by tag ops"));
    fireEvent.click(within(card).getByLabelText("Filter by tag ops"));
    expect(onDelete).toHaveBeenCalledTimes(2);
    expect(onFilters).toHaveBeenCalledTimes(2);
    expect(onOpenLogs).not.toHaveBeenCalled();
  });

  it("does not open the task when a drag selected some of the row's text", () => {
    const { onOpenLogs, row } = renderRows();
    const text = within(row).getByText("Reconcile yesterday's invoices");
    const range = document.createRange();
    range.selectNodeContents(text);
    const selection = window.getSelection()!;
    selection.removeAllRanges();
    selection.addRange(range);
    fireEvent.click(text);
    expect(onOpenLogs).not.toHaveBeenCalled();
    selection.removeAllRanges();
    fireEvent.click(text);
    expect(onOpenLogs).toHaveBeenCalledTimes(1);
  });

  it("keeps the keyboard path: Tab reaches the name, then the chips and actions; Enter and Space open", async () => {
    const user = userEvent.setup();
    const { onOpenLogs, row } = renderRows();
    const open = within(row).getByTestId("task-open");
    open.focus();
    await user.keyboard("{Enter}");
    await user.keyboard(" ");
    expect(onOpenLogs).toHaveBeenCalledTimes(2);
    // One stop for the row's name, then its own controls in order.
    await user.tab();
    expect(document.activeElement).toBe(within(row).getByLabelText("Filter by tag ops"));
    await user.tab();
    expect(document.activeElement).toBe(within(row).getByTestId("task-run-now-button"));
    // The row is no Tab stop of its own: back from the name leaves the row.
    open.focus();
    await user.tab({ shift: true });
    expect(row.contains(document.activeElement)).toBe(false);
  });
});

// ── Pagination ────────────────────────────────────────────────────────────
// "Prev" is not a word of its name, "Previous page": a speech-input user who
// said what the button shows was not understood (WCAG 2.5.3). Each page
// button's name holds the whole word it shows.
describe("TasksTable pagination names", () => {
  it("names Previous and Next with the words they show", () => {
    render(
      <TasksTable
        tasks={[]}
        total={45}
        page={2}
        pageSize={20}
        filters={FILTERS}
        onFilters={() => {}}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={() => {}}
      />,
    );
    const nav = screen.getByRole("navigation", { name: "Tasks pagination" });
    const prev = within(nav).getByRole("button", { name: "Previous page" });
    const next = within(nav).getByRole("button", { name: "Next page" });
    for (const button of [prev, next]) {
      const words = (button.getAttribute("aria-label") ?? "").toLowerCase().split(/\s+/);
      const shown = (button.textContent ?? "").toLowerCase().trim().split(/\s+/);
      expect(shown.every((word) => words.includes(word)), `${button.textContent} in ${button.getAttribute("aria-label")}`).toBe(true);
    }
  });

  // The buttons show the page's own words ("Next\u0004page"): a language
  // whose "Next" is a step's word does not say it of a page, and Portuguese
  // showed "Próximo" on a button named "Próxima página" (FU-86). A browser
  // checks en, es and pt (e2e/mocked/a11y.spec.ts); this checks every
  // language's words.
  it.each(LANGUAGES.map(({ value }) => value))("shows words of each page button's name in %s", (lang) => {
    for (const [shown, name] of [["Previous\u0004page", "Previous page"], ["Next\u0004page", "Next page"]]) {
      const words = translate(lang, name).toLocaleLowerCase(lang).split(/\s+/);
      const label = translate(lang, shown).toLocaleLowerCase(lang).trim().split(/\s+/);
      expect(label.every((word) => words.includes(word)), `${translate(lang, shown)} in ${translate(lang, name)}`).toBe(true);
    }
  });
});

// FU-21 (#2102 QA): the table was wider than its frame because a title, a
// creator, a status, a schedule and the row's buttons were each held on one
// line. jsdom lays nothing out (web/e2e/mocked/layout-task-list.spec.ts
// measures the table in a browser); these pin the markup the stylesheet's
// column budget relies on (globals.css, "Recent Tasks column budget").
describe("TasksTable column budget markup", () => {
  const roomy: Task = {
    id: "abcdef01-2222-3333-4444-555555555555",
    title: "Nightly sync",
    prompt: "sync",
    status: "paused_awaiting_input",
    created_at: "2026-12-09T19:40:00Z",
    created_by_username: "someone.with.a.long.address@subsidiary.example-corporation.com",
    recurrence: "*/15 * * * *",
    tags: ["a-very-long-tag-name-for-the-reporting-warehouse"],
  };

  function renderRoomy(task: Task, overrides: Partial<TasksTableProps> = {}) {
    return render(
      <TasksTable
        tasks={[task]}
        total={1}
        page={1}
        pageSize={20}
        filters={FILTERS}
        onFilters={() => {}}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={() => {}}
        {...overrides}
      />,
    );
  }

  const row = () => document.querySelector<HTMLElement>("#tasksTable tbody tr[data-task-id]")!;

  it("lets a status shown as its name break after each underscore, in one flex item, read as one word", () => {
    renderRoomy(roomy);
    const pill = row().querySelector<HTMLElement>(".status-badge")!;
    // One child: each break mark on its own would be a flex item of the pill.
    expect(pill.children).toHaveLength(1);
    expect(Array.from(pill.querySelectorAll(".break-mark"), (m) => m.previousSibling?.textContent)).toEqual([
      "paused_",
      "awaiting_",
    ]);
    expect(pill.textContent).toBe("paused_awaiting_input");
    // No inline-block pieces: Chromium reads those as "paused_ awaiting_ input".
    expect(pill.querySelector(".inline-block")).toBeNull();
    expect(screen.getAllByRole("cell", { name: "paused_awaiting_input" })).toHaveLength(1);
    // A status with no underscore has no marks.
    cleanup();
    renderRoomy({ ...roomy, status: "success" });
    const plain = row().querySelector<HTMLElement>(".status-badge")!;
    expect(plain.textContent).toBe("success");
    expect(plain.querySelector(".break-mark")).toBeNull();
  });

  it("keeps each number of an SLA ratio with its unit", () => {
    expect(keepUnits(translate("es", "{0}m / {1}m", [3, 10]))).toBe("3 min / 10 min");
    expect(keepUnits(translate("pt", "{0}m / {1}m", [125, 120]))).toBe("125 min / 120 min");
    expect(keepUnits(translate("en", "{0}m / {1}m", [3, 10]))).toBe("3m / 10m");
  });

  it("holds a time with its separator, and a symbol with the word after it", () => {
    renderRoomy(roomy);
    const [, , , schedule, created] = Array.from(row().children) as HTMLElement[];
    expect(created.querySelector(".task-when-time")?.textContent).toMatch(/\d:40/);
    expect(created.querySelector(".task-when-sep")?.textContent).toBe(" · ");
    expect(created.querySelector(".task-when-rest")?.textContent).toMatch(/2026/);
    expect(schedule.querySelector(".task-when-time")?.textContent).toBe("🔄 Every");
    expect(schedule.textContent).toBe("🔄 Every 15 minutes");
    // Both cells may wrap; the stylesheet keeps the pieces above whole.
    expect(schedule.className).toContain("whitespace-normal");
    expect(created.className).toContain("whitespace-normal");
  });

  it("keeps a row's and a card's buttons together after the logs badge", () => {
    renderRoomy({ ...roomy, status: "scheduled" }, { onRunNow: () => {}, onEdit: () => {}, onStop: () => {}, onDelete: () => {} });
    const actions = row().querySelector<HTMLElement>(".task-row-actions")!;
    expect(actions.children[0].classList.contains("logs-badge")).toBe(true);
    const buttons = actions.querySelector<HTMLElement>(":scope > .task-row-buttons")!;
    expect(Array.from(buttons.children).map((b) => (b as HTMLElement).dataset.testid)).toEqual([
      "task-run-now-button",
      "task-edit-button",
      "task-stop-button",
      "task-delete-button",
    ]);
    // The card's meta line wraps; its buttons move to the next line together.
    const meta = document.querySelector<HTMLElement>(".task-card .task-card-meta")!;
    const group = meta.querySelector<HTMLElement>(":scope > .task-row-buttons")!;
    expect(group.previousElementSibling?.classList.contains("logs-badge")).toBe(true);
    expect(Array.from(group.children).map((b) => (b as HTMLElement).dataset.testid)).toEqual([
      "task-run-now-button-card",
      "task-edit-button-card",
      "task-stop-button-card",
      "task-delete-button-card",
    ]);
    expect(meta.querySelectorAll(":scope > button")).toHaveLength(0);
  });

  it("shows a card's SLA with the table's badge", () => {
    renderRoomy({ ...roomy, status: "success", expected_duration_minutes: 10, actual_duration_seconds: 180 });
    const rowBadge = row().querySelector<HTMLElement>(".sla-badge")!;
    const cardBadge = document.querySelector<HTMLElement>(".task-card .sla-badge")!;
    expect(cardBadge.outerHTML).toBe(rowBadge.outerHTML);
    expect(cardBadge.title).toBe("Expected 10m");
    // A task with no SLA: a dash in the table, nothing on the card.
    cleanup();
    renderRoomy(roomy);
    expect(row().querySelector(".sla-badge-none")).not.toBeNull();
    expect(document.querySelector(".task-card .sla-badge")).toBeNull();
  });

  it("cuts a tag short in a span of a row's or card's chip and holds it in the chip's tooltip", () => {
    const tag = roomy.tags![0];
    renderRoomy(roomy, { filters: { ...FILTERS, tags: [tag] } });
    const chips = screen.getAllByRole("button", { name: new RegExp(tag) });
    // The row's chip, the card's chip and the filter bar's chip.
    expect(chips).toHaveLength(3);
    const filterChip = within(screen.getByTestId("tag-filter-chips")).getByRole("button");
    for (const chip of chips.filter((c) => c !== filterChip)) {
      expect(chip.title).toBe(tag);
      expect(chip.querySelector(".truncate")?.textContent).toBe(tag);
    }
  });

  // The filter bar's chip says what the board is filtered by: all of the tag,
  // wrapping, never cut short behind a tooltip a touch screen does not show
  // (#2102 QA, FU-38).
  it("shows the whole tag in the filter bar's chip", () => {
    const tag = roomy.tags![0];
    renderRoomy(roomy, { filters: { ...FILTERS, tags: [tag] } });
    const filterChip = within(screen.getByTestId("tag-filter-chips")).getByRole("button");
    expect(filterChip.textContent).toBe(tag);
    expect(filterChip.classList.contains("task-tag-chip-whole")).toBe(true);
    expect(filterChip.querySelector(".truncate")).toBeNull();
    expect(filterChip.getAttribute("title")).toBeNull();
    expect(filterChip.getAttribute("aria-label")).toBe(`Stop filtering by tag ${tag}`);
  });

  it("names a long creator in full in its tooltip", () => {
    renderRoomy(roomy);
    const owner = row().querySelector<HTMLElement>(".task-owner-inline")!;
    expect(owner.title).toBe(roomy.created_by_username);
    expect(owner.textContent).toBe(roomy.created_by_username);
  });
});
