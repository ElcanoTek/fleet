import { describe, expect, it } from "vitest";

import type { Task, TaskStatus } from "@/app/shared/lib/orchestratorApi";

import {
  isDeletable,
  isLive,
  isRunnable,
  isStoppable,
  isTerminal,
  TERMINAL_TASK_STATUSES,
  blockedReason,
  promptName,
  scheduleLabel,
  scheduleParts,
  scheduleStoppedReason,
  scheduleTitle,
  taskRunLabel,
} from "./taskDisplay";

const recurring: Task = { id: "t1", recurrence: "0 9 * * 6,0" };

describe("schedule display of a stopped schedule (ADR-0073)", () => {
  it("labels a parked recurring occurrence as stopped, with the reason on hover", () => {
    const parked: Task = {
      ...recurring,
      status: "dead_lettered",
      recurrence_parked_at: "2026-09-22T18:00:05Z",
      recurrence_parked_reason: "2 consecutive occurrences were dead-lettered. Replay this occurrence to resume the schedule.",
    };
    expect(scheduleLabel(parked)).toBe("⏹ Schedule stopped");
    expect(scheduleTitle(parked)).toBe(
      "Schedule stopped: 2 consecutive occurrences were dead-lettered. Replay this occurrence to resume the schedule.",
    );
  });

  it("falls back to a generic reason for an older parked row", () => {
    const parked: Task = { ...recurring, recurrence_parked_at: "2026-09-01T00:00:00Z", recurrence_parked_reason: null };
    expect(scheduleStoppedReason(parked)).toMatch(/Replay this run to resume it/);
    expect(scheduleStoppedReason(parked)).toMatch(/corrected prompt/);
  });

  it("leaves a running schedule and a one-off task alone", () => {
    expect(scheduleStoppedReason(recurring)).toBeNull();
    expect(scheduleTitle(recurring)).toBe("0 9 * * 6,0");
    expect(scheduleLabel(recurring)).toMatch(/^🔄 /);
    expect(scheduleStoppedReason({ id: "t2", recurrence_parked_at: "2026-09-01T00:00:00Z" })).toBeNull();
  });
});

describe("the zone a repeat names", () => {
  it.each([
    // A time of day names the zone it fires in: the task's own...
    [{ recurrence: "0 10 * * *", timezone: "Europe/Prague" }, "🔄 10:00 AM · Daily · Europe/Prague"],
    [{ recurrence: "0 9 * * 1-5", timezone: "UTC" }, "🔄 9:00 AM · Mon–Fri · UTC"],
    // ...or the one its cron's CRON_TZ=/TZ= prefix names, which the scheduler
    // fires it in whatever the task's own zone is.
    [{ recurrence: "CRON_TZ=Asia/Tokyo 30 7 * * 1-5", timezone: "UTC" }, "🔄 7:30 AM · Mon–Fri · Asia/Tokyo"],
    [{ recurrence: "TZ=America/Argentina/Buenos_Aires 0 8 1 * *", timezone: "UTC" }, "🔄 At 08:00, on the 1st of the month · America/Argentina/Buenos_Aires"],
    // A descriptor the describer cannot word shows as written, zone and all.
    [{ recurrence: "@daily", timezone: "Europe/Prague" }, "🔄 @daily · Europe/Prague"],
    // An interval reads the same everywhere and names none.
    [{ recurrence: "*/15 * * * *", timezone: "Europe/Prague" }, "🔄 Every 15 minutes"],
    [{ recurrence: "CRON_TZ=Asia/Tokyo @hourly", timezone: "UTC" }, "🔄 @hourly"],
    // A server that sent no zone: no zone is claimed.
    [{ recurrence: "0 10 * * *" }, "🔄 10:00 AM · Daily"],
  ])("%j reads %j", (fields, want) => {
    expect(scheduleLabel({ id: "z", ...fields })).toBe(want);
  });

  it("names none for a one-off, which is a moment in the viewer's own zone, or a stopped schedule", () => {
    expect(scheduleParts({ id: "o", scheduled_for: "2026-12-01T16:00:00Z", timezone: "Europe/Prague" }).zone).toBe("");
    expect(
      scheduleParts({ id: "s", recurrence: "0 10 * * *", timezone: "Europe/Prague", recurrence_parked_at: "2026-12-01T00:00:00Z" }),
    ).toEqual({ label: "⏹ Schedule stopped", zone: "" });
  });
});

describe("blocked runs (completion.blocked_when)", () => {
  it("reads a success with the blocked outcome as Blocked, with its detail", () => {
    const task: Task = {
      id: "t3",
      status: "success",
      run_outcome: "blocked",
      run_outcome_detail: "outcome=failed: the export had zero rows",
    };
    expect(blockedReason(task)).toBe("outcome=failed: the export had zero rows");
  });

  it("falls back to a generic reason when no detail was recorded", () => {
    expect(blockedReason({ id: "t4", status: "success", run_outcome: "blocked" })).toMatch(/without publishing/);
  });

  it("leaves ordinary successes and other outcomes alone", () => {
    expect(blockedReason({ id: "t5", status: "success" })).toBeNull();
    expect(blockedReason({ id: "t6", status: "dead_lettered", run_outcome: "connector_unavailable" })).toBeNull();
    expect(blockedReason({ id: "t7", status: "error", run_outcome: "blocked" })).toBeNull();
  });
});

describe("task labels from a workflow's own name", () => {
  // Scheduled prompts often open with a shared preamble heading, so the first
  // line names every one of them the same; the YAML name: tells them apart.
  const prompt = '## Unattended run contract (read first)\n\nNo human is present.\n\n---\nname: "TWC Campaign Health Scan"\nversion: "4.3"\n';

  it("reads a top-level name: line, quoted or not", () => {
    expect(promptName(prompt)).toBe("TWC Campaign Health Scan");
    expect(promptName("name: Weekly scan\nsteps: []")).toBe("Weekly scan");
    expect(promptName("agent:\n  name: Victoria\n")).toBe("");
    expect(promptName("Pull yesterday's deal report")).toBe("");
  });

  it("labels an untitled task by it, after an explicit title", () => {
    expect(taskRunLabel({ id: "b50b6d78-0000", prompt } as Task)).toBe("TWC Campaign Health Scan");
    expect(taskRunLabel({ id: "b50b6d78-0000", prompt, title: "TWC weekly" } as Task)).toBe("TWC weekly");
    expect(taskRunLabel({ id: "b50b6d78-0000", prompt: "Run the optimization protocol" } as Task)).toBe("Run the optimization protocol");
  });
});

// The classification each call site used before #2031 consolidated them, row
// by row over every Go status (internal/sched/models.TaskStatus) plus an
// unknown/absent one. A change here changes which controls a task offers.
describe("task status predicates", () => {
  type Row = [TaskStatus | "" | undefined, { terminal: boolean; runnable: boolean; stoppable: boolean; live: boolean; deletable: boolean }];
  const rows: Row[] = [
    ["pending", { terminal: false, runnable: true, stoppable: true, live: false, deletable: true }],
    ["scheduled", { terminal: false, runnable: true, stoppable: true, live: false, deletable: true }],
    ["leased", { terminal: false, runnable: false, stoppable: true, live: true, deletable: false }],
    ["running", { terminal: false, runnable: false, stoppable: true, live: true, deletable: false }],
    ["success", { terminal: true, runnable: true, stoppable: false, live: false, deletable: true }],
    ["error", { terminal: true, runnable: true, stoppable: false, live: false, deletable: true }],
    ["cancelled", { terminal: true, runnable: true, stoppable: false, live: false, deletable: true }],
    ["dead_lettered", { terminal: true, runnable: true, stoppable: false, live: false, deletable: true }],
    ["paused_awaiting_input", { terminal: false, runnable: false, stoppable: true, live: false, deletable: true }],
    ["paused_awaiting_wake", { terminal: false, runnable: false, stoppable: true, live: false, deletable: true }],
    ["", { terminal: false, runnable: false, stoppable: false, live: false, deletable: true }],
    [undefined, { terminal: false, runnable: false, stoppable: false, live: false, deletable: true }],
  ];

  it.each(rows)("classifies %j", (status, want) => {
    expect({
      terminal: isTerminal(status),
      runnable: isRunnable(status),
      stoppable: isStoppable(status),
      live: isLive(status),
      deletable: isDeletable(status),
    }).toEqual(want);
  });

  it("lists exactly the Go terminal statuses", () => {
    expect([...TERMINAL_TASK_STATUSES].sort()).toEqual(["cancelled", "dead_lettered", "error", "success"]);
  });
});
