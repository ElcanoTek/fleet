import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ChatExperience, SCHEDULE_POLL_MS, type ConversationSummary } from "./chat-experience";
import { clearChatSession } from "./chatSessionStore";
import type { ChatSchedule, HistoryEntry } from "./history";
import { withoutHistoryWindow } from "./historyWindow.testing";

// jsdom has no layout, so the real virtualizer mounts no transcript rows.
vi.mock("@tanstack/react-virtual", () => ({
  useVirtualizer: (opts: { count: number; getItemKey: (i: number) => string | number }) => ({
    getVirtualItems: () =>
      Array.from({ length: opts.count }, (_, i) => ({
        index: i,
        key: opts.getItemKey(i),
        start: i * 180,
        size: 180,
        end: (i + 1) * 180,
        lane: 0,
      })),
    getTotalSize: () => opts.count * 180,
    measureElement: () => {},
    scrollToIndex: () => {},
    getOffsetForIndex: () => [0, "start"],
  }),
}));

// A chat's patrols change from places this tab does not follow: the
// chat_patrol card approved in another tab, the Patrols & timers dialog or
// the Patrols page on another device, an administrator, the scheduler
// finishing a timer, a delete. The open chat re-reads its schedules every
// SCHEDULE_POLL_MS while the tab is visible, and once when it is shown again,
// so its Patrol bar follows without a reload. Before, only a tab following a
// turn in the chat heard of a change (patrol.updated).

const CONV: ConversationSummary = {
  id: "conv-a",
  title: "Deal watch",
  persona: "assistant",
  model: "vendor/one",
  pinned: false,
  updated_at: 1767225600,
};

function patrol(cron: string, status: ChatSchedule["status"] = "active"): ChatSchedule {
  return {
    id: "sched-1",
    conversation_id: "conv-a",
    kind: "patrol",
    title: "Deal patrol",
    prompt: "check the deals",
    cron,
    timezone: "UTC",
    status,
    run_count: 0,
    next_run_at: Math.floor(Date.now() / 1000) + 3600,
  };
}

const SCHEDULES = "/api/conversations/conv-a/schedules";

type Frame = { event: string; data: unknown };

// controlledStream is a POST /chat answer the test feeds frame by frame.
function controlledStream() {
  const encoder = new TextEncoder();
  let controller!: ReadableStreamDefaultController<Uint8Array>;
  let id = 0;
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      controller = c;
    },
  });
  return {
    body,
    async push(...frames: Frame[]) {
      await act(async () => {
        for (const f of frames) {
          id += 1;
          controller.enqueue(encoder.encode(`id: ${id}\nevent: ${f.event}\ndata: ${JSON.stringify(f.data)}\n\n`));
        }
        await new Promise((r) => setTimeout(r, 300));
      });
    },
  };
}

// mockBackend serves the open chat and its schedules: the list in `state`,
// a refusal once `refuse` is set, or a read held open while `hold` is set
// (answered with what the server held when it was asked). The chat's
// approval mode is `state.mode`, which POST …/auto-approve sets. With a
// stream, a sent message starts a turn on it.
function mockBackend(initial: ChatSchedule[], stream?: ReturnType<typeof controlledStream>) {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  const state = {
    schedules: initial,
    refuse: 0,
    hold: null as Promise<void> | null,
    mode: "manual" as "manual" | "auto" | "autonomous",
  };
  const history: HistoryEntry[] = [
    { id: 1, type: "text", role: "user", content: { text: "Keep an eye on the deals." } },
    { id: 2, type: "text", role: "assistant", content: { text: "I will." } },
  ];
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    if (url === "/api/conversations/conv-a/auto-approve" && init?.method === "POST") {
      const body = JSON.parse(String(init.body)) as { approval_mode: typeof state.mode };
      state.mode = body.approval_mode;
      return json({ approval_mode: state.mode, auto_approve: state.mode !== "manual" });
    }
    if (stream && init?.method === "POST" && url === "/api/chat") {
      return new Response(stream.body, {
        status: 200,
        headers: { "content-type": "text/event-stream", "X-Fleet-Conversation-Id": "conv-a" },
      });
    }
    if (init?.method && init.method !== "GET") return json({}, 500);
    const conv = () => ({ ...CONV, approval_mode: state.mode, auto_approve: state.mode !== "manual" });
    if (url === "/api/conversations") return json({ conversations: [conv()] });
    if (url === "/api/conversations?archived=true") return json({ conversations: [] });
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
    if (url === "/api/conversations/conv-a") {
      return json({ conversation: conv(), history: [...history], schedules: state.schedules });
    }
    if (url === SCHEDULES) {
      const { schedules, mode, refuse } = state;
      if (state.hold) await state.hold;
      if (refuse) return new Response("conversation not found", { status: refuse });
      return json({ schedules, auto_approve: mode !== "manual", approval_mode: mode });
    }
    if (url === "/api/conversations/conv-a/inflight") return json({ inflight: false });
    if (url.includes("/queue")) return json({ items: [] });
    return json({}, 404);
  });
  vi.stubGlobal("fetch", fetchMock);
  const calls = (path: string, method = "GET") =>
    fetchMock.mock.calls.filter(
      ([u, i]) => withoutHistoryWindow(String(u)) === path && (i?.method ?? "GET") === method,
    ).length;
  return { state, calls };
}

let visibility: DocumentVisibilityState = "visible";
function setVisibility(next: DocumentVisibilityState) {
  visibility = next;
  document.dispatchEvent(new Event("visibilitychange"));
}

async function advance(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

async function openChat() {
  render(<ChatExperience initialUserEmail="user@example.com" />);
  expect(await screen.findByText("I will.")).toBeInTheDocument();
}

// The bar's line for a patrol: "Every 2h · in 59m · Run #0".
const barText = () => screen.getByTestId("patrol-banner").textContent ?? "";

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  visibility = "visible";
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => visibility });
  vi.stubGlobal(
    "matchMedia",
    vi.fn(() => ({
      matches: false,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
    })),
  );
  Element.prototype.scrollIntoView = vi.fn();
  vi.spyOn(console, "error").mockImplementation(() => {});
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  delete (document as { visibilityState?: unknown }).visibilityState;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  clearChatSession();
  window.history.replaceState(null, "", "/");
});

describe("the open chat follows patrol changes made elsewhere", () => {
  it("re-reads on the interval, and a patrol set up elsewhere shows on the next tick", async () => {
    const backend = mockBackend([]);
    await openChat();
    expect(backend.calls(SCHEDULES)).toBe(0);

    backend.state.schedules = [patrol("0 */2 * * *")];
    await advance(SCHEDULE_POLL_MS - 1_000);
    expect(screen.queryByTestId("patrol-banner")).not.toBeInTheDocument();
    const patrolReads = backend.calls("/api/patrols");

    await advance(1_000);
    await waitFor(() => expect(barText()).toContain("Every 2h"));
    expect(backend.calls(SCHEDULES)).toBe(1);
    // The rail's patrol marks follow the change.
    await waitFor(() => expect(backend.calls("/api/patrols")).toBeGreaterThan(patrolReads));

    // A cadence change and a pause each show on the tick after them.
    backend.state.schedules = [patrol("0 */4 * * *")];
    await advance(SCHEDULE_POLL_MS);
    await waitFor(() => expect(barText()).toContain("Every 4h"));
    backend.state.schedules = [patrol("0 */4 * * *", "paused")];
    await advance(SCHEDULE_POLL_MS);
    await waitFor(() => expect(barText()).toContain("Paused"));
    expect(backend.calls(SCHEDULES)).toBe(3);
  });

  it("reads nothing while the tab is hidden, and reads at once when it is shown again", async () => {
    const backend = mockBackend([patrol("0 * * * *")]);
    await openChat();
    await waitFor(() => expect(barText()).toContain("Every hour"));

    setVisibility("hidden");
    backend.state.schedules = [patrol("0 */2 * * *")];
    await advance(SCHEDULE_POLL_MS * 4);
    expect(backend.calls(SCHEDULES)).toBe(0);
    expect(barText()).toContain("Every hour");

    act(() => setVisibility("visible"));
    await waitFor(() => expect(barText()).toContain("Every 2h"));
    expect(backend.calls(SCHEDULES)).toBe(1);
  });

  it("skips a tick while the last read is still out", async () => {
    const backend = mockBackend([]);
    await openChat();
    let release = () => {};
    backend.state.hold = new Promise<void>((resolve) => {
      release = resolve;
    });

    await advance(SCHEDULE_POLL_MS);
    expect(backend.calls(SCHEDULES)).toBe(1);
    await advance(SCHEDULE_POLL_MS * 2);
    expect(backend.calls(SCHEDULES)).toBe(1);

    backend.state.hold = null;
    backend.state.schedules = [patrol("0 */2 * * *")];
    await act(async () => release());
    await advance(SCHEDULE_POLL_MS);
    await waitFor(() => expect(barText()).toContain("Every 2h"));
    expect(backend.calls(SCHEDULES)).toBe(2);
  });

  it("keeps an approval mode chosen here while a read was out", async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    const backend = mockBackend([patrol("0 * * * *")]);
    backend.state.mode = "auto";
    await openChat();
    await screen.findByRole("button", { name: "Approval mode: Auto-approve" });

    // The patrol ran (elsewhere) and a read goes out, held, still in Auto-approve.
    backend.state.schedules = [{ ...patrol("0 * * * *"), run_count: 1 }];
    let release = () => {};
    backend.state.hold = new Promise<void>((resolve) => {
      release = resolve;
    });
    await advance(SCHEDULE_POLL_MS);
    expect(backend.calls(SCHEDULES)).toBe(1);

    // Meanwhile this tab switches to Manual, and the server takes it.
    await user.click(screen.getByRole("button", { name: "Approval mode: Auto-approve" }));
    const menu = await screen.findByTestId("patrol-mode-menu-content");
    await user.click(within(menu).getByRole("menuitemradio", { name: /Manual/ }));
    await screen.findByRole("button", { name: "Approval mode: Manual" });
    expect(backend.state.mode).toBe("manual");

    // The older reply brings the run, not its older mode.
    backend.state.hold = null;
    await act(async () => release());
    await waitFor(() => expect(barText()).toContain("Run #1"));
    expect(screen.getByRole("button", { name: "Approval mode: Manual" })).toBeInTheDocument();
  });

  it("drops a reply that a patrol turn's update overtook", async () => {
    const stream = controlledStream();
    const backend = mockBackend([patrol("0 * * * *")], stream);
    await openChat();
    await waitFor(() => expect(barText()).toContain("Every hour"));
    const composer = await screen.findByRole("textbox", { name: /message/i });
    fireEvent.change(composer, { target: { value: "Pause the patrol." } });
    fireEvent.keyDown(composer, { key: "Enter" });
    await screen.findByTestId("assistant-working-status");

    // Its cadence was changed elsewhere, and a read goes out, held, while
    // the patrol is still active.
    backend.state.schedules = [patrol("0 */2 * * *")];
    let release = () => {};
    backend.state.hold = new Promise<void>((resolve) => {
      release = resolve;
    });
    await advance(SCHEDULE_POLL_MS);
    expect(backend.calls(SCHEDULES)).toBe(1);

    // The turn pauses it (chat_patrol), and its stream says so.
    backend.state.schedules = [patrol("0 */2 * * *", "paused")];
    await stream.push({
      event: "patrol.updated",
      data: { schedules: [patrol("0 */2 * * *", "paused")], auto_approve: false, approval_mode: "manual" },
    });
    await waitFor(() => expect(barText()).toContain("Paused"));
    expect(barText()).toContain("Every 2h");

    // The older reply does not bring the active patrol back.
    backend.state.hold = null;
    await act(async () => release());
    await act(async () => {
      await new Promise((r) => setTimeout(r, 100));
    });
    expect(barText()).toContain("Paused");
  });

  // Opening a chat replays its last turn, whose patrol.updated carries the
  // list from when the run was delivered. fleet can have paused the patrol
  // since (docs/PATROL-ALERTS.md); Resume must not turn into Pause.
  it.each([
    ["an older", 1000],
    ["a same-second", 2000],
  ])("%s list in a replayed turn does not undo a pause", async (_name, stamp) => {
    const stream = controlledStream();
    const paused: ChatSchedule = { ...patrol("0 * * * *", "paused"), updated_at: 2000, last_result: "failed", pause_reason: "failures", pause_cause: "model_error" };
    const backend = mockBackend([paused], stream);
    await openChat();
    await waitFor(() => expect(barText()).toContain("Paused"));
    const composer = await screen.findByRole("textbox", { name: /message/i });
    fireEvent.change(composer, { target: { value: "Hello." } });
    fireEvent.keyDown(composer, { key: "Enter" });
    await screen.findByTestId("assistant-working-status");
    await stream.push({
      event: "patrol.updated",
      data: { schedules: [{ ...patrol("0 * * * *"), updated_at: stamp }], auto_approve: false, approval_mode: "manual" },
    });
    expect(screen.getByRole("button", { name: "Resume" })).toBeInTheDocument();
    // It asks the server instead, and a newer list is still taken as it is.
    expect(backend.calls(SCHEDULES)).toBe(1);
    await stream.push({
      event: "patrol.updated",
      data: { schedules: [{ ...patrol("0 * * * *"), updated_at: 3000 }], auto_approve: false, approval_mode: "manual" },
    });
    expect(screen.getByRole("button", { name: "Pause" })).toBeInTheDocument();
    expect(backend.calls(SCHEDULES)).toBe(1);
  });

  it("drops the bar when the re-read after a slot finds the chat gone", async () => {
    // The bar re-reads once its next slot has passed (20 s after it), also
    // in a tab that is not being looked at, where the poll rests.
    const soon = { ...patrol("*/5 * * * *"), next_run_at: Math.floor(Date.now() / 1000) + 60 };
    const backend = mockBackend([soon]);
    await openChat();
    await waitFor(() => expect(barText()).toContain("Every 5m"));

    act(() => setVisibility("hidden"));
    backend.state.refuse = 404;
    await advance(90_000);
    await waitFor(() => expect(screen.queryByTestId("patrol-banner")).not.toBeInTheDocument());
    expect(backend.calls(SCHEDULES)).toBe(1);
  });

  it("follows an approval mode changed elsewhere, and this tab's earlier mode can be chosen again", async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    const backend = mockBackend([patrol("0 * * * *")]);
    await openChat();
    const chooseMode = async (from: string, to: RegExp) => {
      await user.click(screen.getByRole("button", { name: `Approval mode: ${from}` }));
      const menu = await screen.findByTestId("patrol-mode-menu-content");
      await user.click(within(menu).getByRole("menuitemradio", { name: to }));
    };
    await chooseMode("Manual", /Auto-approve/);
    await screen.findByRole("button", { name: "Approval mode: Auto-approve" });
    expect(backend.calls("/api/conversations/conv-a/auto-approve", "POST")).toBe(1);

    // Switched back to Manual in another tab: the next tick shows it.
    backend.state.mode = "manual";
    await advance(SCHEDULE_POLL_MS);
    await screen.findByRole("button", { name: "Approval mode: Manual" });

    // Choosing Auto-approve here again is a change, and is sent.
    await chooseMode("Manual", /Auto-approve/);
    await screen.findByRole("button", { name: "Approval mode: Auto-approve" });
    expect(backend.calls("/api/conversations/conv-a/auto-approve", "POST")).toBe(2);
    expect(backend.state.mode).toBe("auto");
  });

  it.each([
    [404, "gone (deleted, transferred, or this viewer was removed from it)"],
    [403, "not this viewer's"],
  ])("clears the bar and stops for a chat that answers %i: %s", async (status) => {
    const backend = mockBackend([patrol("0 * * * *")]);
    await openChat();
    await waitFor(() => expect(barText()).toContain("Every hour"));

    backend.state.refuse = status;
    await advance(SCHEDULE_POLL_MS);
    await waitFor(() => expect(screen.queryByTestId("patrol-banner")).not.toBeInTheDocument());
    expect(backend.calls(SCHEDULES)).toBe(1);

    await advance(SCHEDULE_POLL_MS * 4);
    act(() => setVisibility("hidden"));
    act(() => setVisibility("visible"));
    await advance(1_000);
    expect(backend.calls(SCHEDULES)).toBe(1);
  });
});
