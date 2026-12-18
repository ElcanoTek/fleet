import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { LogSession, Task, TaskStreamFrame } from "@/app/shared/lib/orchestratorApi";
import type { AdminPatrol } from "@/app/settings/admin/chats/api";

// The words a run's views put around its data, in Spanish and Portuguese
// (#2102 QA): a sleeping task's wake summary said "timer" in English between
// two translated halves, and its siblings did the same with a live run's
// last status, a compaction's trigger, a duration's minutes, a patrol's
// status and a step's exit code. Who stopped a run came through as the
// server's own word ("admin", "api-key:…") in every language. Each case
// loads the views afresh under ?lang=, because the language is read once per
// page load. English is pinned alongside.

const taskLogs = vi.fn();
const taskLogHistory = vi.fn();
const taskLogHistoryEntry = vi.fn();
const tasks = vi.fn();
const streamTaskActivity = vi.fn();
vi.mock("@/app/shared/lib/orchestratorApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/app/shared/lib/orchestratorApi")>();
  return {
    ...actual,
    orchestratorApi: {
      taskLogs: (...args: unknown[]) => taskLogs(...args),
      taskLogHistory: (...args: unknown[]) => taskLogHistory(...args),
      taskLogHistoryEntry: (...args: unknown[]) => taskLogHistoryEntry(...args),
      tasks: (...args: unknown[]) => tasks(...args),
      streamTaskActivity: (...args: unknown[]) => streamTaskActivity(...args),
    },
  };
});

afterEach(() => {
  cleanup();
  taskLogs.mockReset();
  taskLogHistory.mockReset();
  taskLogHistoryEntry.mockReset();
  tasks.mockReset();
  streamTaskActivity.mockReset();
  window.history.replaceState({}, "", "/");
  vi.resetModules();
});

type Lang = "en" | "es" | "pt";

async function inLanguage(lang: Lang) {
  window.history.replaceState({}, "", `/?lang=${lang}`);
  vi.resetModules();
  return {
    ...(await import("./LogViewer")),
    ...(await import("./SleepingTasks")),
    ...(await import("./logTimeline")),
    ...(await import("./taskDisplay")),
    ...(await import("@/app/shared/lib/format")),
    ...(await import("@/app/settings/admin/chats/PatrolPanel")),
  };
}

const WAKE_AT = "2026-08-15T12:00:00Z";
const SLEEPER: Task = {
  id: "22222222-2222-2222-2222-222222222222",
  prompt: "Check the deploy later",
  status: "paused_awaiting_wake",
};

const COPY: Record<Lang, {
  timer: string;
  timerBy: (when: string) => string;
  eventBy: (when: string) => string;
  timerWakes: (when: string) => string;
  eventWakes: (when: string) => string;
  sleeping: string;
  stopped: [string, string];
  triggers: [string, string];
  minutes: string;
  slaExpected: string;
  exit: string;
  superseded: (when: string) => string;
  patrol: [string, string];
  stoppers: [string, string, string];
  seconds: [string, string];
}> = {
  en: {
    timer: "timer",
    timerBy: (w) => `timer · by ${w}`,
    eventBy: (w) => `event “deploy-finished” · by ${w}`,
    timerWakes: (w) => `timer · wakes ${w}`,
    eventWakes: (w) => `waiting for “deploy-done” · wakes ${w}`,
    sleeping: "sleeping",
    stopped: ["stopped", "Stopped by"],
    triggers: ["resend budget", "context window"],
    minutes: "5m",
    slaExpected: "30m",
    exit: "exit 0",
    superseded: (w) => `Superseded ${w}`,
    patrol: ["active", "paused"],
    stoppers: ["Administrator key", "Operator", "API key nightly-sync"],
    seconds: ["42s", "<1s"],
  },
  es: {
    timer: "temporizador",
    timerBy: (w) => `temporizador · hasta ${w}`,
    eventBy: (w) => `evento «deploy-finished» · hasta ${w}`,
    timerWakes: (w) => `temporizador · se reactiva ${w}`,
    eventWakes: (w) => `esperando a «deploy-done» · se reactiva ${w}`,
    sleeping: "en espera",
    stopped: ["detenida", "Detenido por"],
    triggers: ["presupuesto de reenvío", "ventana de contexto"],
    minutes: "5 min",
    slaExpected: "30 min",
    exit: "salida 0",
    superseded: (w) => `Sustituido ${w}`,
    patrol: ["activa", "en pausa"],
    stoppers: ["Clave de administrador", "Operador", "Clave de API nightly-sync"],
    seconds: ["42 s", "<1 s"],
  },
  pt: {
    timer: "temporizador",
    timerBy: (w) => `temporizador · até ${w}`,
    eventBy: (w) => `evento «deploy-finished» · até ${w}`,
    timerWakes: (w) => `temporizador · retoma ${w}`,
    eventWakes: (w) => `à espera de «deploy-done» · retoma ${w}`,
    sleeping: "em espera",
    stopped: ["parada", "Parado por"],
    triggers: ["orçamento de reenvio", "janela de contexto"],
    minutes: "5 min",
    slaExpected: "30 min",
    exit: "saída 0",
    superseded: (w) => `Substituído ${w}`,
    patrol: ["ativa", "em pausa"],
    stoppers: ["Chave de administrador", "Operador", "Chave de API nightly-sync"],
    seconds: ["42 s", "<1 s"],
  },
};

function emptyLogs() {
  taskLogs.mockResolvedValue({ id: "s", messages: [] } as unknown as LogSession);
  taskLogHistory.mockResolvedValue({ entries: [] });
}

describe.each(["en", "es", "pt"] as const)("%s", (lang) => {
  const copy = COPY[lang];

  it("says what a sleeping task waits for in one message, never an English word between translated ones", async () => {
    const { LogViewer, formatTimeFirst } = await inLanguage(lang);
    const when = formatTimeFirst(WAKE_AT);
    const cases: Array<[Task, string]> = [
      [{ ...SLEEPER, wake_at: WAKE_AT }, copy.timerBy(when)],
      [{ ...SLEEPER, wake_event_key: "deploy-finished", wake_at: WAKE_AT }, copy.eventBy(when)],
      [SLEEPER, copy.timer],
    ];
    for (const [task, shown] of cases) {
      emptyLogs();
      render(<LogViewer task={task} onClose={() => {}} />);
      expect((await screen.findByTestId("wake-summary")).textContent).toBe(shown);
      cleanup();
    }
  });

  it("lists each sleeper with what it waits for and when it wakes, in one message", async () => {
    const { SleepingTasks, formatTimeFirst } = await inLanguage(lang);
    const when = formatTimeFirst(WAKE_AT);
    tasks.mockResolvedValue({
      data: [
        { ...SLEEPER, id: "a", wake_at: WAKE_AT },
        { ...SLEEPER, id: "b", wake_event_key: "deploy-done", wake_at: WAKE_AT },
      ],
      total: 2,
    });
    render(<SleepingTasks onOpen={() => {}} />);
    const rows = await screen.findAllByTestId("sleeping-task-row");
    expect(rows.map((r) => r.querySelector(".sleeping-task-meta")?.textContent)).toEqual([
      copy.timerWakes(when),
      copy.eventWakes(when),
    ]);
  });

  it("names a live run's last status, and who stopped it, in the page's language", async () => {
    const { LogViewer } = await inLanguage(lang);
    for (const [frame, shown] of [
      [{ type: "status", status: "sleeping" }, copy.sleeping],
      [{ type: "status", status: "stopped", stopped_by: "ana@example.com" }, copy.stopped[0]],
    ] as Array<[TaskStreamFrame, string]>) {
      streamTaskActivity.mockImplementation(async (_id: string, onFrame: (f: TaskStreamFrame) => void) => onFrame(frame));
      render(<LogViewer task={{ ...SLEEPER, status: "running" }} onClose={() => {}} />);
      await waitFor(() => expect(screen.getByTestId("live-run-status").textContent).toBe(shown));
      // The summary's Status row says the same, in the same words.
      expect(screen.getByTestId("summary-run-status").textContent).toBe(shown);
      if (frame.type === "status" && frame.stopped_by) {
        // The stopper is a summary row of its own, not part of the chip.
        const row = screen.getByTestId("stopped-by").closest(".task-summary-item");
        expect(row?.querySelector(".task-summary-label")?.textContent).toBe(copy.stopped[1]);
        expect(screen.getByTestId("stopped-by").textContent).toBe("ana@example.com");
      } else {
        expect(screen.queryByTestId("stopped-by")).toBeNull();
      }
      cleanup();
    }
  });

  it("names who stopped a run in words when the server names no person", async () => {
    const { LogViewer } = await inLanguage(lang);
    const stoppers: Array<[string, string]> = [
      ["admin", copy.stoppers[0]],
      ["operator", copy.stoppers[1]],
      ["api-key:nightly-sync", copy.stoppers[2]],
      ["ana@example.com", "ana@example.com"],
    ];
    for (const [sent, shown] of stoppers) {
      streamTaskActivity.mockImplementation(async (_id: string, onFrame: (f: TaskStreamFrame) => void) =>
        onFrame({ type: "status", status: "stopped", stopped_by: sent } as TaskStreamFrame));
      render(<LogViewer task={{ ...SLEEPER, status: "running" }} onClose={() => {}} />);
      await waitFor(() => expect(screen.getByTestId("stopped-by").textContent).toBe(shown));
      cleanup();
    }
  });

  it("names what fired a compaction and a step's exit code in the page's language", async () => {
    const { LogViewer } = await inLanguage(lang);
    taskLogs.mockResolvedValue({
      id: "s",
      messages: [
        { id: "p", role: "user", content: "Count the rows", created_at: 1752500000 },
        {
          id: "a1",
          role: "assistant",
          content: "",
          created_at: 1752500001,
          tool_calls: [
            { id: "c1", name: "bash", arguments: JSON.stringify({ command: "ls sources" }) },
          ],
        },
        { id: "t1", role: "tool", tool_call_id: "c1", content: JSON.stringify({ command: "ls sources", exit_code: 0, stdout: "a.csv\n", stderr: "" }), created_at: 1752500002 },
        { id: "e1", role: "user", content: "[context_compacted] trigger=resend_budget used=187766 budget=80000 removed_turns=30 — summarized", created_at: 1752500003 },
        { id: "e2", role: "user", content: "[context_elided] trigger=window used=1000 window=2000 elided_results=7 — trimmed", created_at: 1752500004 },
      ],
    } as unknown as LogSession);
    taskLogHistory.mockResolvedValue({ entries: [] });
    render(<LogViewer task={{ ...SLEEPER, status: "success" }} onClose={() => {}} />);
    const events = await screen.findAllByTestId("log-event");
    expect(events[0]).toHaveTextContent(copy.triggers[0]);
    expect(events[1]).toHaveTextContent(copy.triggers[1]);
    if (lang !== "en") {
      expect(events[0]).not.toHaveTextContent("resend budget");
      expect(events[1]).not.toHaveTextContent(/\bwindow\b/);
    }
    const steps = screen.getAllByTestId("log-tool-step");
    fireEvent.click(within(steps[0]).getAllByRole("button")[0]);
    await waitFor(() => expect(within(steps[0]).getByText(copy.exit)).toBeTruthy());
  });

  it("names a superseded attempt with its time in one message", async () => {
    const { LogViewer, formatTimeFirst } = await inLanguage(lang);
    emptyLogs();
    taskLogHistory.mockResolvedValue({ entries: [{ id: 7, superseded_at: WAKE_AT }] });
    render(<LogViewer task={{ ...SLEEPER, status: "success" }} onClose={() => {}} />);
    const picker = await screen.findByTestId("attempt-picker");
    expect(within(picker).getAllByRole("option")[1].textContent).toBe(copy.superseded(formatTimeFirst(WAKE_AT)));
  });

  it("writes minutes and seconds the way the language does", async () => {
    const { formatDuration, TaskSlaBadge } = await inLanguage(lang);
    expect(formatDuration(300)).toBe(copy.minutes);
    expect([formatDuration(42), formatDuration(0.4)]).toEqual(copy.seconds);
    render(<TaskSlaBadge task={{ ...SLEEPER, expected_duration_minutes: 30 }} />);
    expect(screen.getByText(copy.slaExpected)).toBeTruthy();
  });

  it("shows an administrator a patrol's status in the page's language", async () => {
    const { PatrolPanel } = await inLanguage(lang);
    const patrol: AdminPatrol = {
      id: "p1",
      title: "Morning sweep",
      prompt: "Check the inbox.",
      prompt_sha256: "abc",
      cron: "30 6 * * 1-5",
      timezone: "UTC",
      status: "active",
      next_run_at: 1_900_000_000,
      user_email: "owner@example.com",
      fire_in_flight: false,
      def_version: 1,
    };
    const { rerender } = render(<PatrolPanel patrol={patrol} onDone={() => {}} />);
    expect(screen.getByText(copy.patrol[0])).toBeTruthy();
    rerender(<PatrolPanel patrol={{ ...patrol, status: "paused" }} onDone={() => {}} />);
    expect(screen.getByText(copy.patrol[1])).toBeTruthy();
  });
});
