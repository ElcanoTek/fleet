import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within, cleanup, fireEvent } from "@testing-library/react";
import { LogViewer } from "./LogViewer";
import { TaskStatusBadge } from "./taskDisplay";
import { ToastProvider } from "@/app/shared/ui/Toast";
import { OrchestratorError } from "@/app/shared/lib/orchestratorApi";
import type { LogSession, Task, TaskStreamFrame } from "@/app/shared/lib/orchestratorApi";

// LogViewer renders a scheduled task's stored log. #271 adds inline rendering of
// agent-generated images: a relative workspace path in the log markdown is
// rewritten to the task workspace file proxy and shown as an <img>; an absolute
// remote URL is left untouched (no SSRF / remote-fetch); a workspace image that
// fails to load degrades to a download link.

const taskLogs = vi.fn();
const taskLogHistory = vi.fn();
const taskLogHistoryEntry = vi.fn();
const rerunTask = vi.fn();
const wakeTask = vi.fn();
const tasks = vi.fn();
const streamTaskActivity = vi.fn();
vi.mock("@/app/shared/lib/orchestratorApi", async (importOriginal) => {
  // Spread the real module so value exports the component imports (notably
  // OrchestratorError, used for the 404-vs-error branch) stay real; only the
  // API surface is stubbed.
  const actual = await importOriginal<typeof import("@/app/shared/lib/orchestratorApi")>();
  return {
    ...actual,
    orchestratorApi: {
      taskLogs: (...args: unknown[]) => taskLogs(...args),
      taskLogHistory: (...args: unknown[]) => taskLogHistory(...args),
      taskLogHistoryEntry: (...args: unknown[]) => taskLogHistoryEntry(...args),
      rerunTask: (...args: unknown[]) => rerunTask(...args),
      wakeTask: (...args: unknown[]) => wakeTask(...args),
      tasks: (...args: unknown[]) => tasks(...args),
      streamTaskActivity: (...args: unknown[]) => streamTaskActivity(...args),
    },
  };
});

const TASK_ID = "11111111-1111-1111-1111-111111111111";
const TASK: Task = { id: TASK_ID, prompt: "Generate a weekly infographic" };

function mockSession(session: LogSession) {
  taskLogs.mockReset();
  taskLogs.mockResolvedValue(session);
  taskLogHistory.mockReset();
  taskLogHistory.mockResolvedValue({ entries: [] });
  taskLogHistoryEntry.mockReset();
}

afterEach(() => cleanup());

// The task window is where someone lands when a job has gone wrong, so it is
// where the way out belongs. Deleting is the only operation that frees a task's
// NAME — cancelling keeps the row, and the name is uniquely indexed, so a
// broken job blocked its own replacement.
describe("LogViewer delete", () => {
  it("offers Delete and hands the task to the parent", async () => {
    mockSession({ id: "sess-del", messages: [] } as unknown as LogSession);
    const onDelete = vi.fn();
    render(<LogViewer task={TASK} onClose={() => {}} onDelete={onDelete} />);

    const button = await screen.findByTestId("delete-task-button");
    expect(button.getAttribute("title")).toMatch(/permanently delete/i);
    fireEvent.click(button);
    expect(onDelete).toHaveBeenCalledWith(TASK);
  });

  it("omits Delete when the parent passes no handler", async () => {
    mockSession({ id: "sess-del-2", messages: [] } as unknown as LogSession);
    render(<LogViewer task={TASK} onClose={() => {}} />);
    await waitFor(() => expect(taskLogs).toHaveBeenCalled());
    expect(screen.queryByTestId("delete-task-button")).toBeNull();
  });

  // A live run renders the streaming view, which has its own controls and no
  // delete — the server refuses one anyway while the worker holds the lease.
  it("does not offer Delete on a live run", () => {
    const onDelete = vi.fn();
    render(
      <LogViewer task={{ ...TASK, status: "running" }} onClose={() => {}} onDelete={onDelete} />,
    );
    expect(screen.queryByTestId("delete-task-button")).toBeNull();
  });
});

// The live view reattaches its fetch stream after a failure, but a refusal
// that a retry cannot change (the run is gone, or the session lapsed) ends
// the watch with a final message instead of reconnecting forever (#2029).
describe("LogViewer live stream reconnect", () => {
  const LIVE: Task = { ...TASK, status: "running" };

  afterEach(() => {
    vi.useRealTimers();
    streamTaskActivity.mockReset();
  });

  it.each([
    [403, "This run is no longer available."],
    [401, "Sign in again to keep watching this run."],
  ])("does not retry a %i and says why", async (status, message) => {
    vi.useFakeTimers();
    streamTaskActivity.mockRejectedValue(new OrchestratorError("stream failed", status));
    const onRunEnded = vi.fn();
    render(<LogViewer task={LIVE} onClose={() => {}} onRunEnded={onRunEnded} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(streamTaskActivity).toHaveBeenCalledTimes(1);
    expect(screen.getByText(`Live stream error: ${message}`)).toBeTruthy();
    // Fetching the task again would meet the same refusal.
    expect(onRunEnded).not.toHaveBeenCalled();
  });

  it("rides out a brief 404 while the run registers its stream, then gives up", async () => {
    vi.useFakeTimers();
    // Two 404s (the leased → running handoff), then the stream attaches.
    streamTaskActivity
      .mockRejectedValueOnce(new OrchestratorError("not found", 404))
      .mockRejectedValueOnce(new OrchestratorError("not found", 404))
      .mockImplementation(() => new Promise(() => {}));
    render(<LogViewer task={LIVE} onClose={() => {}} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(streamTaskActivity).toHaveBeenCalledTimes(3);
    expect(screen.queryByText(/no longer available/)).toBeNull();
  });

  // The server answers 404 for a task with no run in flight that has not
  // ended, too (a retry waiting out its backoff, a woken task): the task as
  // the window opened it says "running", so the parent fetches it again.
  it("ends the watch after a run of 404s and has the task fetched again", async () => {
    vi.useFakeTimers();
    streamTaskActivity.mockRejectedValue(new OrchestratorError("not found", 404));
    const onRunEnded = vi.fn();
    render(<LogViewer task={LIVE} onClose={() => {}} onRunEnded={onRunEnded} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000);
    });
    expect(streamTaskActivity).toHaveBeenCalledTimes(5);
    expect(screen.getByText("Live stream error: This run is no longer available.")).toBeTruthy();
    expect(onRunEnded).toHaveBeenCalledTimes(1);
    expect(onRunEnded).toHaveBeenCalledWith(TASK_ID);
  });

  it.each([503, 429, 408])("keeps retrying a %i with backoff", async (status) => {
    vi.useFakeTimers();
    streamTaskActivity.mockRejectedValue(new OrchestratorError(`stream failed (${status})`, status));
    render(<LogViewer task={LIVE} onClose={() => {}} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(streamTaskActivity).toHaveBeenCalledTimes(1);
    expect(screen.getByText(/reconnecting…/)).toBeTruthy();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_000);
    });
    expect(streamTaskActivity).toHaveBeenCalledTimes(2);
  });

  it("keeps retrying a network error", async () => {
    vi.useFakeTimers();
    streamTaskActivity.mockRejectedValue(new TypeError("Failed to fetch"));
    render(<LogViewer task={LIVE} onClose={() => {}} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(streamTaskActivity.mock.calls.length).toBeGreaterThan(2);
  });
});

// The live view names the run's state twice, in its header chip and in the
// summary's Status row. The task it opened with still reads "running" after
// the run ends, so both follow the stream, through the one run-state mapping:
// succeeded, stopped, sleeping and paused take the colour of the task status
// they end in, so a sleeping run is calm rather than the red of a failure, and
// failed is the error colour whatever the task becomes (#2102 QA follow-ups).
describe("LogViewer live run status", () => {
  const LIVE: Task = { ...TASK, status: "running" };
  let sendFrame: (frame: TaskStreamFrame) => void = () => {};

  beforeEach(() => {
    sendFrame = () => {};
    streamTaskActivity.mockReset();
    streamTaskActivity.mockImplementation((_id: string, onFrame: (f: TaskStreamFrame) => void) => {
      sendFrame = onFrame;
      return new Promise<void>(() => {}); // a live stream stays open
    });
  });

  afterEach(() => streamTaskActivity.mockReset());

  // The live view opens its stream in an effect, which can run after the
  // dialog is already on screen; a frame sent before then is lost, so wait
  // for the subscription first.
  async function send(frame: TaskStreamFrame) {
    await waitFor(() => expect(streamTaskActivity).toHaveBeenCalled());
    act(() => sendFrame(frame));
  }

  // tone is the colour family a chip draws with: the status token its classes
  // name.
  function tone(el: HTMLElement): string | undefined {
    return /--color-status-([a-z]+)-border/.exec(el.className)?.[1];
  }

  it.each([
    ["succeeded", "success", "success"],
    ["stopped", "cancelled", "cancelled"],
    ["sleeping", "paused_awaiting_wake", "leased"],
    ["paused", "paused_awaiting_input", "warning"],
  ])(
    "shows a run that ended %s in the header and the summary, coloured like a %s task",
    async (word, taskStatus, colour) => {
      render(<LogViewer task={LIVE} onClose={() => {}} />);
      expect(screen.getByTestId("live-run-status").textContent).toBe("running");
      expect(screen.getByTestId("summary-run-status").textContent).toBe("running");

      await send({ type: "status", status: word });

      await waitFor(() => expect(screen.getByTestId("live-run-status").textContent).toBe(word));
      const chip = screen.getByTestId("live-run-status");
      const summary = screen.getByTestId("summary-run-status");
      expect(summary.textContent).toBe(word);
      expect(within(screen.getByTestId("task-summary")).queryByText("running")).toBeNull();
      expect(tone(chip)).toBe(colour);
      expect(tone(summary)).toBe(colour);
      // The same colour as the task's own badge once the board shows the end.
      const { container } = render(<TaskStatusBadge task={{ ...TASK, status: taskStatus as Task["status"] }} />);
      expect(tone(container.firstElementChild as HTMLElement)).toBe(colour);
    },
  );

  // The live view named its task's prompt only in its title's tooltip,
  // which a touch screen never shows (#2102 QA, FU-38): the prompt is a card
  // now, as in the stored transcript. The summary and the prompt are in the
  // body, above the steps, and scroll away with them: above the body, a long
  // tag or creator left a phone one step in view. What the stream says
  // (waiting, an error) comes before the prompt, where it is seen.
  it("shows the summary, the stream's state and the prompt in the live view's body, in that order", () => {
    render(<LogViewer task={LIVE} onClose={() => {}} />);
    const body = screen.getByTestId("live-activity-body");
    const summary = within(body).getByTestId("task-summary");
    const waiting = within(body).getByText("Waiting for activity…");
    const prompt = within(body).getByTestId("log-task-prompt");
    expect(prompt).toHaveTextContent(TASK.prompt!);
    expect(body.firstElementChild).toBe(summary);
    expect(summary.compareDocumentPosition(waiting) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(waiting.compareDocumentPosition(prompt) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    const title = screen.getByRole("heading", { level: 3 });
    expect(title.getAttribute("title")).toBeNull();
    expect(title.className).toBe("live-activity-title");
  });

  // The body follows the newest step while the reader is at its end, and
  // leaves one who scrolled up (to the summary, or a prompt they opened)
  // where they are. jsdom lays nothing out, so the body's sizes are set here.
  it("follows the newest step only while the reader is at the end", async () => {
    render(<LogViewer task={LIVE} onClose={() => {}} />);
    const body = screen.getByTestId("live-activity-body");
    let scrollHeight = 1000;
    let scrollTop = 0;
    Object.defineProperty(body, "clientHeight", { configurable: true, get: () => 300 });
    Object.defineProperty(body, "scrollHeight", { configurable: true, get: () => scrollHeight });
    Object.defineProperty(body, "scrollTop", {
      configurable: true,
      get: () => scrollTop,
      set: (v: number) => {
        scrollTop = Math.max(0, Math.min(v, scrollHeight - 300));
      },
    });
    const scrollTo = (top: number) => {
      body.scrollTop = top;
      fireEvent.scroll(body);
    };

    await send({ type: "tool_call", call_id: "c1", name: "bash", input: '{"command":"ls"}' });
    await waitFor(() => expect(scrollTop).toBe(700));
    fireEvent.scroll(body);

    // The reader scrolls up to the top: a new step leaves them there.
    scrollTo(0);
    scrollHeight = 1200;
    act(() => sendFrame({ type: "tool_call", call_id: "c2", name: "bash", input: '{"command":"pwd"}' }));
    await waitFor(() => expect(screen.getAllByTestId("live-tool-entry")).toHaveLength(2));
    expect(scrollTop).toBe(0);

    // Back at the end, the body follows again.
    scrollTo(900);
    scrollHeight = 1400;
    act(() => sendFrame({ type: "tool_call", call_id: "c3", name: "bash", input: '{"command":"id"}' }));
    await waitFor(() => expect(screen.getAllByTestId("live-tool-entry")).toHaveLength(3));
    expect(scrollTop).toBe(1100);
  });

  // A failed run's task can become error, dead_lettered, or scheduled for a
  // retry: the chip cannot know which, and says failed in the error colour.
  it("shows a failed run in the header and the summary in the error colour", async () => {
    render(<LogViewer task={LIVE} onClose={() => {}} />);

    await send({ type: "status", status: "failed" });

    await waitFor(() => expect(screen.getByTestId("live-run-status").textContent).toBe("failed"));
    expect(screen.getByTestId("summary-run-status").textContent).toBe("failed");
    expect(tone(screen.getByTestId("live-run-status"))).toBe("error");
    expect(tone(screen.getByTestId("summary-run-status"))).toBe("error");
  });

  it("says leased until the run starts, then running", async () => {
    render(<LogViewer task={{ ...TASK, status: "leased" }} onClose={() => {}} />);
    expect(screen.getByTestId("live-run-status").textContent).toBe("leased");
    expect(screen.getByTestId("summary-run-status").textContent).toBe("leased");

    await send({ type: "status", status: "running" });

    await waitFor(() => expect(screen.getByTestId("live-run-status").textContent).toBe("running"));
    expect(screen.getByTestId("summary-run-status").textContent).toBe("running");
  });

  it("does not leave a call reading Running… once the run has ended", async () => {
    render(<LogViewer task={LIVE} onClose={() => {}} />);
    await send({ type: "tool_call", call_id: "c1", name: "bash", input: '{"command":"sleep 600"}' });
    expect(await screen.findByText("Running…")).toBeTruthy();

    act(() => sendFrame({ type: "status", status: "stopped", stopped_by: "ana@example.com" }));

    await waitFor(() => expect(screen.getByTestId("live-run-status").textContent).toBe("stopped"));
    expect(screen.getAllByTestId("live-tool-entry")).toHaveLength(1);
    expect(screen.queryByText("Running…")).toBeNull();
  });

  // A call the run ended before starting comes back flagged not_run: its
  // step reads "Not run", not "Failed", and is not drawn as an error.
  it("shows a call the run ended before starting as not run, not failed", async () => {
    render(<LogViewer task={LIVE} onClose={() => {}} />);
    await send({ type: "tool_call", call_id: "c1", name: "sleep", input: '{"seconds":60}' });
    act(() => sendFrame({ type: "tool_call", call_id: "c2", name: "write_file", input: '{"path":"a.txt"}' }));
    act(() => sendFrame({ type: "tool_result", call_id: "c1", name: "sleep", output: "Sleeping until 10:00.", error: false }));
    act(() =>
      sendFrame({
        type: "tool_result",
        call_id: "c2",
        name: "write_file",
        output: "Not run: the run ended before this call started, so it did nothing.",
        error: true,
        not_run: true,
      }),
    );

    await waitFor(() => expect(screen.getByText("Not run")).toBeTruthy());
    const steps = screen.getAllByTestId("live-tool-entry");
    expect(steps).toHaveLength(2);
    expect(steps[1].className).not.toContain("lt-step--error");
    expect(within(steps[1]).queryByText("Failed")).toBeNull();
  });

  it("says the run ended, not that it is waiting, when it ends with no activity", async () => {
    render(<LogViewer task={LIVE} onClose={() => {}} />);
    expect(screen.getByText("Waiting for activity…")).toBeTruthy();

    await send({ type: "status", status: "failed" });

    expect(await screen.findByTestId("live-no-activity")).toHaveTextContent(
      "The run ended with no activity to show.",
    );
    expect(screen.queryByText("Waiting for activity…")).toBeNull();
  });
});

describe("LogViewer inline images (#271)", () => {
  it("rewrites a relative agent-image reference to the task workspace proxy", async () => {
    mockSession({
      id: "sess-1",
      title: "Weekly run",
      messages: [
        { id: "u1", role: "user", content: "Generate a weekly infographic" },
        {
          id: "a1",
          role: "assistant",
          content: "Here is the infographic:\n\n![weekly infographic](weekly.png)",
        },
      ],
    });

    render(<LogViewer task={TASK} onClose={() => {}} />);

    const img = await screen.findByTestId("log-image");
    expect(img).toHaveAttribute(
      "src",
      `/api/orchestrator/tasks/${TASK_ID}/workspace/weekly.png`,
    );
    expect(img).toHaveAttribute("alt", "weekly infographic");
  });

  it("does NOT rewrite an absolute remote URL (no SSRF / remote fetch)", async () => {
    mockSession({
      id: "sess-2",
      messages: [
        {
          id: "a1",
          role: "assistant",
          content: "![tracker](https://evil.example/track.png)",
        },
      ],
    });

    render(<LogViewer task={TASK} onClose={() => {}} />);

    const img = await screen.findByTestId("log-image");
    // The remote URL is passed straight through — never rewritten to the
    // workspace proxy, and never fetched as if it were a local file.
    expect(img).toHaveAttribute("src", "https://evil.example/track.png");
    expect(img.getAttribute("src")).not.toContain("/api/orchestrator/");
  });

  it("degrades a broken workspace image to a download link", async () => {
    mockSession({
      id: "sess-3",
      messages: [
        {
          id: "a1",
          role: "assistant",
          content: "![chart](chart.png)",
        },
      ],
    });

    render(<LogViewer task={TASK} onClose={() => {}} />);

    const img = await screen.findByTestId("log-image");
    // Simulate the file being unavailable (GC'd / wrong type): the onError
    // handler swaps the <img> for a link so the user still sees a download
    // affordance instead of a broken-image icon.
    fireEvent.error(img);

    await waitFor(() => {
      const link = screen.getByRole("link", { name: "chart" });
      expect(link).toHaveAttribute(
        "href",
        `/api/orchestrator/tasks/${TASK_ID}/workspace/chart.png`,
      );
      expect(link).toHaveAttribute("download", "chart.png");
    });
  });

  it("rewrites a relative <a> link to the workspace proxy with a download attr", async () => {
    mockSession({
      id: "sess-4",
      messages: [
        {
          id: "a1",
          role: "assistant",
          content: "[report.png](report.png)",
        },
      ],
    });

    render(<LogViewer task={TASK} onClose={() => {}} />);

    const link = await screen.findByRole("link", { name: "report.png" });
    expect(link).toHaveAttribute(
      "href",
      `/api/orchestrator/tasks/${TASK_ID}/workspace/report.png`,
    );
    expect(link).toHaveAttribute("download", "report.png");
  });
});

// ── task-detail modal (moc parity): summary strip, metrics, filters,
// resubmit, download ─────────────────────────────────────────────────────────

const DONE_TASK: Task = {
  id: TASK_ID,
  prompt: "Generate a weekly infographic",
  status: "success",
  created_by_username: "junhao",
  created_at: "2026-07-14T09:00:00",
  recurrence: "0 9 * * 6,0",
};

const RICH_SESSION: LogSession = {
  id: "sess-9",
  title: "Weekly run",
  prompt_tokens: 507240,
  completion_tokens: 58225,
  cached_tokens: 2412434,
  cost: 1.0645,
  messages: [
    { id: "u1", role: "user", content: "Generate a weekly infographic", created_at: 1752500000 },
    {
      id: "a1",
      role: "assistant",
      content: "Working on it.",
      model: "z-ai/glm-5.2",
      provider: "StreamLake",
      created_at: 1752500010,
      tool_calls: [{ id: "c1", name: "run_python", arguments: "{\"code\":\"1+1\"}" }],
    },
    { id: "t1", role: "tool", content: "2", tool_call_id: "c1", created_at: 1752500020 },
    {
      id: "a2",
      role: "assistant",
      content: "Done — chart attached.",
      model: "z-ai/glm-5.2",
      provider: "StreamLake",
      created_at: 1752500030,
    },
  ],
};

describe("LogViewer task-detail modal", () => {
  it("renders the task summary strip mirroring the table row", async () => {
    mockSession(RICH_SESSION);
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    const summary = await screen.findByTestId("task-summary");
    expect(within(summary).getByTestId("summary-task-id")).toHaveTextContent(TASK_ID);
    expect(summary).toHaveTextContent("success");
    expect(summary).toHaveTextContent("junhao");
    expect(summary).toHaveTextContent(/9:00 AM · Sat, Sun/);
    // No tags, no Tags row.
    expect(within(summary).queryByTestId("summary-tags")).toBeNull();
  });

  // The row and the card cut a long tag, a long creator and the ID short,
  // with the rest in a tooltip a touch screen never shows (#2102 QA, FU-38):
  // the summary is where they are read whole, as text and with no tooltip.
  it("lists every tag, the whole creator and the whole ID in the summary", async () => {
    mockSession(RICH_SESSION);
    const longTag = "weekly-pacing-summary-for-every-emea-and-apac-client-account";
    const creator = "someone.with.a.long.address@subsidiary.example-corporation.com";
    render(
      <LogViewer task={{ ...DONE_TASK, created_by_username: creator, tags: ["finance", longTag] }} onClose={() => {}} />,
    );
    const summary = await screen.findByTestId("task-summary");
    const tags = within(summary).getByTestId("summary-tags");
    expect(tags.tagName).toBe("UL");
    const items = within(tags).getAllByRole("listitem");
    expect(items.map((li) => li.textContent)).toEqual(["finance", longTag]);
    for (const li of items) {
      expect(li.className).toBe("task-summary-tag");
      expect(li.getAttribute("title")).toBeNull();
      expect(li.querySelector(".truncate")).toBeNull();
      // The board's chip colour for the same tag.
      expect(li.style.getPropertyValue("--chip")).not.toBe("");
    }
    // Under its own label.
    expect(tags.closest(".task-summary-item")?.querySelector(".task-summary-label")?.textContent).toBe("Tags");
    expect(within(summary).getByTestId("summary-created-by")).toHaveTextContent(creator);
    const id = within(summary).getByTestId("summary-task-id");
    expect(id.textContent).toBe(TASK_ID);
    expect(id.getAttribute("title")).toBeNull();
    // A long-press on a phone selects all of it, not one part of the UUID.
    expect(id.className.split(" ")).toContain("select-all");
  });

  it("titles the record with all of the task's title", async () => {
    mockSession(RICH_SESSION);
    const title = "Quarterly margin review for every Southern Cone advertiser, their agencies and the regional finance team in Buenos Aires";
    expect(title).toHaveLength(120);
    render(<LogViewer task={{ ...DONE_TASK, title }} onClose={() => {}} />);
    const heading = await screen.findByRole("heading", { level: 3, name: `Task: ${title}` });
    expect(heading.className).toBe("modal-log-title");
  });

  // The server keeps a title to 120 characters, not 120 UTF-16 units: one
  // with characters outside the BMP is longer in JavaScript's count, and is
  // still shown as it was saved, not cut with "...".
  it("titles the record with a title as it was saved, whatever its length in UTF-16", async () => {
    mockSession(RICH_SESSION);
    const title = `📈📊 ${"Margin review for the Southern Cone ".repeat(3)}`.trim() + " 🇦🇷🇨🇱🇺🇾";
    expect(title.length).toBeGreaterThan(120);
    expect([...title].length).toBeLessThanOrEqual(120);
    render(<LogViewer task={{ ...DONE_TASK, title: `  ${title} ` }} onClose={() => {}} />);
    expect(await screen.findByRole("heading", { level: 3, name: `Task: ${title}` })).toBeTruthy();
  });

  it("shows the task's prompt in a record with no transcript", async () => {
    mockSession({ id: "sess", messages: [] } as unknown as LogSession);
    taskLogs.mockReset();
    taskLogs.mockRejectedValue(new OrchestratorError("Logs not found for this task", 404));
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    expect(await screen.findByText("No transcript available for this task.")).toBeTruthy();
    const prompt = screen.getByTestId("log-task-prompt");
    expect(prompt).toHaveTextContent("Task prompt");
    expect(prompt).toHaveTextContent(DONE_TASK.prompt!);
  });

  it("says a stopped schedule stopped, and why", async () => {
    mockSession(RICH_SESSION);
    const reason =
      'execution requirements: invalid server or tool identifier "fast_io + fastio_helpers" in mcp_servers[0]; allowed ^[a-zA-Z0-9_.-]{1,200}$.';
    render(
      <LogViewer
        task={{
          ...DONE_TASK,
          status: "dead_lettered",
          recurrence_parked_at: "2026-09-22T18:00:05Z",
          recurrence_parked_reason: reason,
        }}
        onClose={() => {}}
      />,
    );
    const summary = await screen.findByTestId("task-summary");
    expect(summary).toHaveTextContent("⏹ Schedule stopped");
    expect(screen.getByTestId("schedule-stopped")).toHaveTextContent(reason);
  });

  it("shows a Blocked run as blocked, with why, instead of plain success", async () => {
    mockSession(RICH_SESSION);
    render(
      <LogViewer
        task={{
          ...DONE_TASK,
          status: "success",
          run_outcome: "blocked",
          run_outcome_detail: "outcome=source_unreachable: the mailbox had no report for 2026-10-04",
        }}
        onClose={() => {}}
      />,
    );
    const summary = await screen.findByTestId("task-summary");
    expect(within(summary).getByTestId("status-blocked")).toHaveTextContent("blocked");
    expect(screen.getByTestId("blocked-reason")).toHaveTextContent(
      "outcome=source_unreachable: the mailbox had no report for 2026-10-04",
    );
  });

  it("shows no stop notice for a schedule that continues", async () => {
    mockSession(RICH_SESSION);
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    await screen.findByTestId("task-summary");
    expect(screen.queryByTestId("schedule-stopped")).toBeNull();
  });

  it("renders session token totals and cost in the metrics strip", async () => {
    mockSession(RICH_SESSION);
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    const metrics = await screen.findByTestId("log-metrics");
    expect(metrics).toHaveTextContent("507,240");
    expect(metrics).toHaveTextContent("58,225");
    expect(metrics).toHaveTextContent("2,412,434");
    expect(metrics).toHaveTextContent("1.0645 credits");
    expect(metrics).toHaveTextContent("4"); // messages
  });

  it("shows the run and trace ids with copy actions (#2052)", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    mockSession({
      ...RICH_SESSION,
      run_id: "7d0c1c1e-0000-4000-8000-000000000001",
      trace_id: "0af7651916cd43dd8448eb211c80319c",
    });
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    const ids = await screen.findByTestId("log-correlation");
    expect(ids).toHaveTextContent("7d0c1c1e-0000-4000-8000-000000000001");
    expect(ids).toHaveTextContent("0af7651916cd43dd8448eb211c80319c");
    fireEvent.click(within(ids).getByRole("button", { name: "Copy Trace ID" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith("0af7651916cd43dd8448eb211c80319c"));
    expect(await within(ids).findByText("Copied")).toBeInTheDocument();
  });

  it("shows no correlation strip for a run that recorded no ids", async () => {
    mockSession(RICH_SESSION);
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    await screen.findByTestId("log-metrics");
    expect(screen.queryByTestId("log-correlation")).toBeNull();
  });

  it("filters the transcript by interaction chips (union) and clears", async () => {
    mockSession(RICH_SESSION);
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    const filters = await screen.findByTestId("log-filters");
    expect(filters).toHaveTextContent("Showing all 4 messages");
    // tool chip resolves the tool-result's name via tool_call_id
    const chip = within(filters).getByRole("button", { name: /run_python/ });
    fireEvent.click(chip);
    await waitFor(() =>
      expect(screen.getByTestId("log-filters")).toHaveTextContent(
        "Showing 2 of 4 messages",
      ),
    );
    // union with responses highlight widens the selection
    fireEvent.click(within(screen.getByTestId("log-filters")).getByRole("button", { name: /^Responses/ }));
    await waitFor(() =>
      expect(screen.getByTestId("log-filters")).toHaveTextContent(
        "Showing 3 of 4 messages",
      ),
    );
    fireEvent.click(screen.getByRole("button", { name: "Clear all" }));
    await waitFor(() =>
      expect(screen.getByTestId("log-filters")).toHaveTextContent(
        "Showing all 4 messages",
      ),
    );
  });

  it("resubmits a terminal task and notifies the dashboard", async () => {
    mockSession(RICH_SESSION);
    rerunTask.mockReset();
    rerunTask.mockResolvedValue({ id: "99999999-9999-9999-9999-999999999999" });
    const onResubmitted = vi.fn();
    render(
      <LogViewer task={DONE_TASK} onClose={() => {}} onResubmitted={onResubmitted} />,
    );
    fireEvent.click(await screen.findByTestId("resubmit-task-button"));
    await waitFor(() => expect(rerunTask).toHaveBeenCalledWith(TASK_ID));
    await waitFor(() => expect(onResubmitted).toHaveBeenCalled());
  });

  it("offers Run now (not Resubmit) for a scheduled task that has not run yet", async () => {
    mockSession(RICH_SESSION);
    rerunTask.mockReset();
    rerunTask.mockResolvedValue({ id: "99999999-9999-9999-9999-999999999999" });
    const onResubmitted = vi.fn();
    render(
      <LogViewer
        task={{ ...DONE_TASK, status: "scheduled" }}
        onClose={() => {}}
        onResubmitted={onResubmitted}
      />,
    );
    const button = await screen.findByTestId("resubmit-task-button");
    // A job that has never run is kicked off, not "resubmitted".
    expect(button).toHaveTextContent("Run now");
    fireEvent.click(button);
    await waitFor(() => expect(rerunTask).toHaveBeenCalledWith(TASK_ID));
    await waitFor(() => expect(onResubmitted).toHaveBeenCalled());
  });

  // FU-85 review: once the run starts, the live view replaces the finished
  // record in the same dialog. As two components, it took a new place on the
  // dialog stack, and the toast the Run now had just raised waited behind
  // it, to come back only when the dialog closed.
  it("keeps the Run now toast on screen when the live view takes over", async () => {
    mockSession(RICH_SESSION);
    rerunTask.mockReset();
    rerunTask.mockResolvedValue({ id: TASK_ID });
    streamTaskActivity.mockReset();
    streamTaskActivity.mockImplementation(() => new Promise(() => {}));
    const scheduled: Task = { ...DONE_TASK, status: "scheduled" };
    const { rerender } = render(
      <ToastProvider>
        <LogViewer task={scheduled} onClose={() => {}} />
      </ToastProvider>,
    );
    fireEvent.click(await screen.findByTestId("resubmit-task-button"));
    expect(await screen.findByRole("alert")).toHaveTextContent(/^Started run 11111111…/);

    rerender(
      <ToastProvider>
        <LogViewer task={{ ...scheduled, status: "running" }} onClose={() => {}} />
      </ToastProvider>,
    );
    await waitFor(() => expect(streamTaskActivity).toHaveBeenCalled());
    expect(screen.getByRole("alert")).toHaveTextContent(/^Started run 11111111…/);
    streamTaskActivity.mockReset();
  });

  it("hides the kick-off button for an in-flight task and downloads the session JSON", async () => {
    mockSession(RICH_SESSION);
    render(
      // A paused task is not runnable but is past the live-stream view, so the
      // stored session body (and its download) still renders.
      <LogViewer
        task={{ ...DONE_TASK, status: "paused_awaiting_wake" }}
        onClose={() => {}}
      />,
    );
    const download = await screen.findByTestId("download-logs-button");
    // An in-flight task is already running: a second concurrent copy is a footgun.
    expect(screen.queryByTestId("resubmit-task-button")).toBeNull();

    const createObjectURL = vi.fn(() => "blob:mock");
    const revokeObjectURL = vi.fn();
    Object.assign(URL, { createObjectURL, revokeObjectURL });
    fireEvent.click(download);
    expect(createObjectURL).toHaveBeenCalledTimes(1);
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:mock");
  });

  it("fires the parked wake event from the log viewer", async () => {
    mockSession(RICH_SESSION);
    wakeTask.mockReset();
    wakeTask.mockResolvedValue({ status: "pending" });
    const onResubmitted = vi.fn();
    render(
      <LogViewer
        task={{
          ...DONE_TASK,
          status: "paused_awaiting_wake",
          wake_event_key: "deploy-finished",
          wake_at: "2026-08-15T12:00:00Z",
        }}
        onClose={() => {}}
        onResubmitted={onResubmitted}
      />,
    );
    expect(await screen.findByTestId("wake-summary")).toHaveTextContent("deploy-finished");
    fireEvent.change(screen.getByLabelText("Wake note"), {
      target: { value: "build 812 green" },
    });
    fireEvent.click(screen.getByTestId("fire-event-button"));
    await waitFor(() =>
      expect(wakeTask).toHaveBeenCalledWith(TASK_ID, "deploy-finished", "build 812 green"),
    );
    await waitFor(() => expect(onResubmitted).toHaveBeenCalled());
  });

  it("does not offer Fire event for a timer-only sleep", async () => {
    mockSession(RICH_SESSION);
    render(
      <LogViewer
        task={{ ...DONE_TASK, status: "paused_awaiting_wake", wake_at: "2026-08-15T12:00:00Z" }}
        onClose={() => {}}
      />,
    );
    await screen.findByTestId("wake-summary");
    expect(screen.queryByTestId("fire-event-button")).toBeNull();
  });

  // A readonly user is refused every write with 403, so the record offers
  // none: no wake event, no Resubmit, no feedback. The reads stay.
  it("offers a readonly viewer no wake, resubmit or feedback", async () => {
    mockSession(RICH_SESSION);
    render(
      <LogViewer
        task={{
          ...DONE_TASK,
          status: "paused_awaiting_wake",
          wake_event_key: "deploy-finished",
          wake_at: "2026-08-15T12:00:00Z",
        }}
        onClose={() => {}}
        readOnly
      />,
    );
    expect(await screen.findByTestId("wake-summary")).toHaveTextContent("deploy-finished");
    expect(screen.queryByTestId("fire-event-button")).toBeNull();
    expect(screen.queryByLabelText("Wake note")).toBeNull();
    expect(screen.getByTestId("history-button")).toBeTruthy();
  });

  it("offers a readonly viewer no Resubmit on a finished run", async () => {
    mockSession(RICH_SESSION);
    render(<LogViewer task={DONE_TASK} onClose={() => {}} readOnly />);
    await screen.findByTestId("task-summary");
    await waitFor(() => expect(taskLogs).toHaveBeenCalled());
    expect(screen.queryByTestId("resubmit-task-button")).toBeNull();
    expect(screen.getByTestId("download-logs-button")).toBeTruthy();
  });
});

// ── run history ───────────────────────────────────────────────────────────────

describe("LogViewer run history", () => {
  it("lists other runs with the same prompt (exact match), newest first; clicking swaps the task", async () => {
    mockSession(RICH_SESSION);
    tasks.mockReset();
    tasks.mockResolvedValue({
      data: [
        { id: "aaaa1111-0000-0000-0000-000000000000", prompt: "Generate a weekly infographic", status: "error", created_at: "2026-07-13T09:00:00" },
        DONE_TASK,
        { id: "bbbb2222-0000-0000-0000-000000000000", prompt: "Generate a weekly infographic", status: "success", created_at: "2026-07-15T09:00:00" },
        // ILIKE over-match with a different exact prompt: must be excluded
        { id: "cccc3333-0000-0000-0000-000000000000", prompt: "Generate a weekly infographic v2", status: "success", created_at: "2026-07-12T09:00:00" },
      ],
      total: 4,
    });
    const onSelectTask = vi.fn();
    render(
      <LogViewer task={DONE_TASK} onClose={() => {}} onSelectTask={onSelectTask} />,
    );
    fireEvent.click(await screen.findByTestId("history-button"));
    const rows = await screen.findAllByTestId("task-history-row");
    expect(rows).toHaveLength(3); // v2 prompt excluded
    // newest first; the query narrowed by the prompt
    expect(rows[0]).toHaveTextContent("bbbb2222");
    expect(rows[2]).toHaveTextContent("aaaa1111");
    expect(String(tasks.mock.calls[0][0])).toContain(encodeURIComponent("Generate a weekly infographic").replaceAll("%20", "+"));
    // the currently-viewed run is marked and inert
    const current = rows.find((r) => r.textContent?.includes("11111111"));
    expect(current).toHaveTextContent("viewing");
    expect(current).toBeDisabled();
    // clicking another run swaps the modal
    fireEvent.click(rows[0]);
    expect(onSelectTask).toHaveBeenCalledWith(
      expect.objectContaining({ id: "bbbb2222-0000-0000-0000-000000000000" }),
    );
  });

  it("says so when this is the only run", async () => {
    mockSession(RICH_SESSION);
    tasks.mockReset();
    tasks.mockResolvedValue({ data: [DONE_TASK], total: 1 });
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    fireEvent.click(await screen.findByTestId("history-button"));
    expect(await screen.findByText(/no other runs of this task yet/i)).toBeTruthy();
  });
});

describe("LogViewer discuss-this-run", () => {
  it("creates the seeded conversation via the BFF and navigates to chat", async () => {
    mockSession(RICH_SESSION);
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      json: async () => ({ conversation_id: "conv-42" }),
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    fireEvent.click(await screen.findByTestId("discuss-run-button"));
    await vi.waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        `/api/orchestrator/tasks/${DONE_TASK.id}/discuss`,
        { method: "POST" },
      );
    });
    vi.unstubAllGlobals();
  });

  it("hides the button when the task has no transcript", async () => {
    mockSession({ id: "empty", messages: [] });
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    await screen.findByTestId("task-detail-bar");
    expect(screen.queryByTestId("discuss-run-button")).toBeNull();
  });
});

describe("LogViewer per-attempt transcripts", () => {
  it("hides the attempt picker when nothing was superseded", async () => {
    mockSession(RICH_SESSION);
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    await screen.findByTestId("task-detail-bar");
    expect(screen.queryByTestId("attempt-picker")).toBeNull();
  });

  it("lists superseded attempts and swaps the transcript on selection", async () => {
    mockSession(RICH_SESSION);
    taskLogHistory.mockResolvedValue({
      entries: [{ id: 7, superseded_at: "2026-07-14T09:00:00Z" }],
    });
    taskLogHistoryEntry.mockResolvedValue({
      id: "sess-old",
      messages: [
        { id: "o1", role: "assistant", content: "transcript from the superseded attempt" },
      ],
    });
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    const picker = await screen.findByTestId("attempt-picker");
    fireEvent.change(picker, { target: { value: "7" } });
    expect(
      await screen.findByText(/transcript from the superseded attempt/),
    ).toBeTruthy();
    expect(taskLogHistoryEntry).toHaveBeenCalledWith(DONE_TASK.id, 7, expect.any(AbortSignal));
    // Back to the latest transcript.
    fireEvent.change(picker, { target: { value: "latest" } });
    expect(await screen.findByText(/token totals|infographic/i)).toBeTruthy();
  });
});

// The transcript endpoints return ONE status and message for two different
// conditions, deliberately: the task has never run, or the caller may not read
// its transcript (the server hides the denied case behind the same 404 so it
// cannot leak whether the task exists). The board gates nothing per row, so an
// unauthorized user can open this modal — the UI must not present either
// condition as a failure, must not claim which one it is, and must still
// surface every REAL failure.
describe("LogViewer transcript-absent 404 handling", () => {
  it("treats a 404 as 'no transcript yet', not a failure", async () => {
    mockSession({ id: "sess", messages: [] } as unknown as LogSession);
    taskLogs.mockReset();
    taskLogs.mockRejectedValue(new OrchestratorError("Logs not found for this task", 404));
    render(<LogViewer task={TASK} onClose={() => {}} />);

    expect(await screen.findByText("No transcript available for this task.")).toBeTruthy();
    expect(screen.queryByText(/Failed to load logs/)).toBeNull();
  });

  it("still surfaces a non-404 failure with its message", async () => {
    mockSession({ id: "sess", messages: [] } as unknown as LogSession);
    taskLogs.mockReset();
    taskLogs.mockRejectedValue(new OrchestratorError("Request failed (500)", 500));
    render(<LogViewer task={TASK} onClose={() => {}} />);

    expect(
      await screen.findByText(/Failed to load logs: Request failed \(500\)/),
    ).toBeTruthy();
    expect(screen.queryByText("No transcript available for this task.")).toBeNull();
  });

  it("does not banner when the run-history call 404s for a never-run task", async () => {
    // Main transcript loads fine (a session with no messages); only the
    // history list 404s — the same never-run condition. No error may surface.
    mockSession({ id: "sess", messages: [] } as unknown as LogSession);
    taskLogHistory.mockReset();
    taskLogHistory.mockRejectedValue(new OrchestratorError("Logs not found for this task", 404));
    render(<LogViewer task={TASK} onClose={() => {}} />);

    expect(await screen.findByText("No transcript available for this task.")).toBeTruthy();
    expect(screen.queryByText(/Failed to load logs/)).toBeNull();
  });
});

// ── the transcript timeline (LogTimeline.tsx) ──────────────────────────────────

const TIMELINE_SESSION: LogSession = {
  id: "sess-t",
  messages: [
    {
      id: "u1",
      role: "user",
      content: Array.from({ length: 30 }, (_, i) => `line ${i + 1} of the task prompt`).join("\n"),
      created_at: 1752500000,
    },
    {
      id: "a1",
      role: "assistant",
      content: "",
      created_at: 1752500001,
      tool_calls: [
        { id: "c1", name: "run_python", arguments: JSON.stringify({ code: "# Count the rows\nprint(len(rows))" }) },
        { id: "c2", name: "bash", arguments: JSON.stringify({ command: "ls sources" }) },
        { id: "c3", name: "run_python", arguments: JSON.stringify({ code: "rows['spend']" }) },
      ],
    },
    {
      id: "t1",
      role: "tool",
      tool_call_id: "c1",
      content: JSON.stringify({ status: "success", output: "1293", stdout: "1293\n", stderr: "", error: "", execution_time_ms: 7 }),
      created_at: 1752500002,
    },
    {
      id: "t2",
      role: "tool",
      tool_call_id: "c2",
      content: JSON.stringify({ command: "ls sources", exit_code: 0, stdout: "magnite.csv\n", stderr: "" }),
      created_at: 1752500003,
    },
    {
      id: "t3",
      role: "tool",
      tool_call_id: "c3",
      content: JSON.stringify({ status: "error", stdout: "", stderr: "", error: "Traceback (most recent call last):\nKeyError: 'spend'" }),
      created_at: 1752500004,
    },
    {
      id: "e1",
      role: "user",
      content: "[context_compacted] trigger=resend_budget used=187766 budget=80000 removed_turns=30 — the oldest half of the history was summarized",
      created_at: 1752500005,
    },
    { id: "s1", role: "user", message_type: "compaction_summary", content: "[context compaction] ## Progress\nCounted 1293 rows.", created_at: 1752500005 },
    {
      id: "e2",
      role: "user",
      content:
        "[context_elided] trigger=resend_budget used=220205 budget=80000 floor=140191 effective_budget=220191 elided_results=7 elided_bytes=270529 estimated_after=162595 token_rate=1.00 — tool results older than the recent window were replaced with short previews; that freed enough, so no summary was needed",
      created_at: 1752500005,
    },
    {
      id: "r1",
      role: "user",
      content:
        "[context_budget_raised] tool=tick budget=80000 raised_budget=240000 — the run re-ran a call whose result an elision had replaced with a preview, a sign it needs more of its data at once than the budget holds: it stops eliding, and its resend budget is raised for the rest of the run",
      created_at: 1752500005,
    },
    { id: "a2", role: "assistant", content: "Report built.", created_at: 1752500006 },
    { id: "f1", role: "user", message_type: "error", content: "[fatal] run aborted by its own self-audit: no send", created_at: 1752500007 },
  ],
};

describe("LogViewer transcript timeline", () => {
  it("folds each call and its result into one step, with code and terminal output instead of JSON", async () => {
    mockSession(TIMELINE_SESSION);
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    const steps = await screen.findAllByTestId("log-tool-step");
    expect(steps).toHaveLength(3);
    // Collapsed: the comment line summarizes the cell; nothing raw shows.
    expect(steps[0]).toHaveTextContent("Count the rows");
    expect(screen.queryByText(/"stdout"/)).toBeNull();

    fireEvent.click(within(steps[0]).getAllByRole("button")[0]);
    await waitFor(() => expect(steps[0]).toHaveTextContent("print(len(rows))"));
    expect(steps[0]).toHaveTextContent("1293");
    expect(steps[0]).toHaveTextContent("7 ms");
    expect(steps[0]).not.toHaveTextContent('"execution_time_ms"');
  });

  it("shows a failed step's last traceback line without opening it", async () => {
    mockSession(TIMELINE_SESSION);
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    const steps = await screen.findAllByTestId("log-tool-step");
    expect(steps[2]).toHaveTextContent("Failed");
    expect(steps[2]).toHaveTextContent("KeyError: 'spend'");
    expect(steps[1]).toHaveTextContent("$ ls sources");
  });

  it("renders runtime breadcrumbs as events, the summary on demand, and an abort as a banner", async () => {
    mockSession(TIMELINE_SESSION);
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    const events = await screen.findAllByTestId("log-event");
    expect(events[0]).toHaveTextContent("History compacted");
    expect(events[0]).toHaveTextContent("30 turns summarized");
    expect(events[1]).toHaveTextContent("Older tool results trimmed");
    expect(events[1]).toHaveTextContent("7 results trimmed");
    expect(events[2]).toHaveTextContent("Context budget raised");
    expect(events[2]).toHaveTextContent("budget raised to 240,000");
    // Both rewrites of the history show as gaps in the overview strip; the
    // raised budget rewrites nothing, so it is no gap.
    const strip = screen.getByTestId("log-step-strip");
    const gaps = Array.from(strip.querySelectorAll(".lt-strip-gap")).map((g) => g.getAttribute("title"));
    expect(gaps).toEqual(["History compacted", "Older tool results trimmed"]);
    expect(screen.getByTestId("log-compaction-summary")).toHaveTextContent("Compaction summary");
    expect(screen.getByRole("alert")).toHaveTextContent("Run aborted");
    expect(screen.getByRole("alert")).toHaveTextContent("run aborted by its own self-audit: no send");
    expect(screen.getByTestId("log-assistant")).toHaveTextContent("Final answer");
  });

  it("clamps a long task prompt behind a toggle", async () => {
    mockSession(TIMELINE_SESSION);
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    const prompt = await screen.findByTestId("log-task-prompt");
    const toggle = within(prompt).getByRole("button", { name: "Show full prompt" });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(toggle);
    expect(within(prompt).getByRole("button", { name: "Collapse" })).toHaveAttribute("aria-expanded", "true");
  });

  it("searches the run and filters to errors", async () => {
    mockSession(TIMELINE_SESSION);
    render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
    const search = await screen.findByRole("searchbox", { name: "Search the transcript" });
    fireEvent.change(search, { target: { value: "magnite.csv" } });
    await waitFor(() => expect(screen.getAllByTestId("log-tool-step")).toHaveLength(1));
    expect(screen.getByTestId("log-filters")).toHaveTextContent("Showing 2 of 11 messages");

    fireEvent.click(within(screen.getByTestId("log-filters")).getByRole("button", { name: "Clear all" }));
    fireEvent.click(within(screen.getByTestId("log-filters")).getByRole("button", { name: /^Errors/ }));
    await waitFor(() => expect(screen.getAllByTestId("log-tool-step")).toHaveLength(1));
    expect(screen.getByTestId("log-tool-step")).toHaveTextContent("KeyError");
  });

  it("jumps to a step from the overview strip", async () => {
    // jsdom has no scrollIntoView; the jump scrolls the opened card into view
    // on the next animation frame, so stub it and assert the scroll lands.
    const scrollIntoView = vi.fn();
    Element.prototype.scrollIntoView = scrollIntoView;
    try {
      mockSession(TIMELINE_SESSION);
      render(<LogViewer task={DONE_TASK} onClose={() => {}} />);
      // The strip is a group of buttons named Run overview (a role-less
      // <div> could not be named: src/app/ariaLabelNeedsRole.test.ts).
      const strip = await screen.findByRole("group", { name: "Run overview" });
      expect(strip).toHaveAttribute("data-testid", "log-step-strip");
      fireEvent.click(within(strip).getByRole("button", { name: "Step 2: bash" }));
      await waitFor(() =>
        expect(screen.getAllByTestId("log-tool-step")[1]).toHaveTextContent("magnite.csv"),
      );
      await waitFor(() => expect(scrollIntoView).toHaveBeenCalledTimes(1));
      expect(scrollIntoView).toHaveBeenCalledWith({ block: "start", behavior: "smooth" });
    } finally {
      delete (Element.prototype as Partial<Element>).scrollIntoView;
    }
  });
});
