import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { CATCH_UP_RETRY_MS, CATCH_UP_WAIT_MS, ChatExperience, PATROL_TURN_POLL_MS, type ConversationSummary } from "./chat-experience";
import { clearChatSession } from "./chatSessionStore";
import type { HistoryEntry } from "./history";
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

const CHAT = "/api/conversations/conv-a";
const OTHER = "/api/conversations/conv-b";

// A server whose turn buffers are gone (evicted, or lost in a restart):
// /inflight knows of no turn, only what is stored.
function mockBackend(opts: { patrol?: boolean } = {}) {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  const conv = (id: string, title: string): ConversationSummary => ({
    id, title, persona: "assistant", model: "vendor/one", pinned: false, updated_at: 1767225600,
  });
  const history: HistoryEntry[] = [
    { id: 1, type: "text", role: "user", content: { text: "Hello there." } },
    { id: 2, type: "text", role: "assistant", content: { text: "Hello." } },
  ];
  const state = {
    history,
    pending: [] as string[],
    resolved: [] as Array<Record<string, unknown>>,
    chatStatus: 200,
    readsDown: false,
    inflightDown: 0,
    refuseSend: false,
    truncateDown: false,
    // What the server knows of each send, by its input_id.
    inputs: new Map<string, string>(),
    lastInputId: "",
  };
  const gates: Array<{ url: string; open: () => void }> = [];
  let gated: string | null = null;
  const ids = () => state.history.map((e) => e.id ?? 0);
  const mark = () => ({
    last_id: Math.max(0, ...ids()),
    rows: state.history.length,
    id_sum: ids().reduce((a, b) => a + b, 0),
  });
  // Ids only rise, deleted rows' too.
  let seq = 2;
  const store = (role: "user" | "assistant", text: string) => {
    seq += 1;
    state.history = [...state.history, { id: seq, type: "text", role, content: { text } }];
    return { id: seq, role };
  };
  // A turn as the server streams it, each frame on its own: in one chunk the
  // tab settles the reply by reading the chat, which hides what it missed.
  const streamTurn = (text: string) => {
    const encoder = new TextEncoder();
    const turnId = `turn-${seq}`;
    let n = 0;
    const body = new ReadableStream<Uint8Array>({
      async start(controller) {
        const send = async (event: string, data: unknown) => {
          n += 1;
          controller.enqueue(encoder.encode(`id: ${n}\nevent: ${event}\ndata: ${JSON.stringify(data)}\n\n`));
          await new Promise((r) => setTimeout(r, 60));
        };
        await send("turn.started", { turn_id: turnId });
        const prompt = store("user", text);
        await send("history.persisted", { entries: [prompt] });
        await send("text.delta", { text: `Answer to: ${text}` });
        const answer = store("assistant", `Answer to: ${text}`);
        await send("turn.completed", { turn_id: turnId });
        await send("history.persisted", { entries: [prompt, answer] });
        controller.close();
      },
    });
    return new Response(body, {
      status: 200,
      headers: { "Content-Type": "text/event-stream", "X-Fleet-Conversation-Id": "conv-a" },
    });
  };
  // mode=edit_last&row=N: that prompt and its turn, up to the next prompt.
  const truncate = (row: number) => {
    const from = state.history.findIndex((e) => e.id === row);
    const next = state.history.findIndex((e, i) => i > from && e.role === "user");
    state.history = state.history.filter((_, i) => i < from || (next >= 0 && i >= next));
  };
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    if (url === "/api/chat") {
      const sent = JSON.parse(String(init?.body)) as { message: string; input_id: string };
      state.lastInputId = sent.input_id;
      if (state.refuseSend) throw new TypeError("network down");
      state.inputs.set(sent.input_id, "completed");
      return streamTurn(sent.message);
    }
    if (url.includes("/truncate")) {
      if (state.truncateDown) return json({}, 500);
      truncate(Number(new URL(url, "http://x").searchParams.get("row")));
      return json({});
    }
    if (init?.method && init.method !== "GET") return json({}, 500);
    if (gated === url) {
      gated = null;
      await new Promise<void>((open) => gates.push({ url, open }));
    }
    if (url === "/api/conversations") return json({ conversations: [conv("conv-a", "Alpha chat"), conv("conv-b", "Beta chat")] });
    if (url === "/api/conversations?archived=true") return json({ conversations: [] });
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
    if (url === CHAT) {
      if (state.chatStatus !== 200) return json({ error: "gone" }, state.chatStatus);
      if (state.readsDown) return json({ error: "database unavailable" }, 500);
      return json({
        conversation: conv("conv-a", "Alpha chat"),
        history: [...state.history],
        history_mark: mark(),
        pending_approvals: state.pending.map((id) => ({
          approval_id: id, tool: "bash", summary: { command: "git push" }, tool_call_id: "",
        })),
        resolved_approvals: state.resolved,
        schedules: opts.patrol
          ? [{ id: "s1", conversation_id: "conv-a", kind: "interval", interval_seconds: 86400, prompt: "p", title: "Daily", status: "active", next_run_at: 4102444800, run_count: 1 }]
          : [],
      });
    }
    if (url === OTHER) {
      return json({
        conversation: conv("conv-b", "Beta chat"),
        history: [{ id: 50, type: "text", role: "user", content: { text: "Beta prompt." } }],
        history_mark: { last_id: 50, rows: 1 },
        schedules: [],
      });
    }
    if (url === `${CHAT}/inflight`) {
      if (state.chatStatus !== 200) return json({ error: "gone" }, state.chatStatus);
      if (state.inflightDown > 0) {
        state.inflightDown -= 1;
        throw new TypeError("network down");
      }
      return json({
        inflight: false,
        history_mark: mark(),
        open_cards: { approvals: state.pending, running: [], memories: [] },
      });
    }
    if (url.endsWith("/inflight")) return json({ inflight: false });
    if (url.includes("/queue/inputs/")) {
      const known = state.inputs.get(url.split("/").pop() ?? "");
      return known ? json({ input: { state: known } }) : json({}, 404);
    }
    if (url.includes("/queue")) return json({ items: [] });
    return json({}, 404);
  });
  vi.stubGlobal("fetch", fetchMock);
  const count = (want: string) =>
    fetchMock.mock.calls.filter(([u, i]) => (i?.method ?? "GET") === "GET" && withoutHistoryWindow(String(u)) === want).length;
  return {
    state,
    reads: () => count(CHAT),
    probes: () => count(`${CHAT}/inflight`),
    lists: () => count("/api/conversations"),
    sends: () => fetchMock.mock.calls.filter(([u]) => String(u) === "/api/chat").length,
    turnElsewhere: (prompt: string, answer: string) => {
      store("user", prompt);
      store("assistant", answer);
    },
    truncate,
    hold: (url: string) => {
      gated = url;
    },
    held: (url: string) => gates.some((g) => g.url === url),
    release: (url: string) => gates.splice(gates.findIndex((g) => g.url === url), 1)[0].open(),
  };
}

let visibility: DocumentVisibilityState = "visible";
async function advance(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}
// Time passing while a turn streams: in small steps, so that each frame is on
// screen before the next, as in a browser. In one step React commits nothing
// until the end, and the tab reads the chat to settle a reply it takes for cut
// off, which hides what it missed.
async function play(ms: number) {
  for (let t = 0; t < ms; t += 20) await advance(20);
}
// The tab is left and shown again. A browser fires both events.
async function comeBack(away = 60_000) {
  visibility = "hidden";
  act(() => void document.dispatchEvent(new Event("visibilitychange")));
  await advance(away);
  visibility = "visible";
  act(() => {
    document.dispatchEvent(new Event("visibilitychange"));
    window.dispatchEvent(new Event("focus"));
  });
  await advance(50);
}

async function openChat() {
  render(<ChatExperience initialUserEmail="user@example.com" />);
  expect(await screen.findByText("Hello.")).toBeInTheDocument();
  await advance(50);
}
const composer = () => screen.getByRole("textbox", { name: /message/i });

function type(text: string) {
  fireEvent.change(composer(), { target: { value: text } });
  fireEvent.keyDown(composer(), { key: "Enter" });
}
// A turn this tab sends and follows to its end.
async function runTurnHere(text = "From here.") {
  type(text);
  await play(1_000);
  expect(screen.getByText(`Answer to: ${text}`)).toBeInTheDocument();
}
// A send whose request never reached the server.
async function failSendHere(backend: ReturnType<typeof mockBackend>, text: string) {
  backend.state.refuseSend = true;
  type(text);
  await advance(3_000);
  expect(screen.getByText(text)).toBeInTheDocument();
  backend.state.refuseSend = false;
}
// The transcript's text, top to bottom, as far as `wanted` names it.
const order = (...wanted: string[]) => {
  const seen = screen.getByRole("region", { name: "Conversation" }).textContent ?? "";
  return wanted.map((w) => [seen.indexOf(w), w] as const).filter(([at]) => at >= 0).sort((a, b) => a[0] - b[0]).map(([, w]) => w);
};
const articleOf = (text: string) => screen.getByText(text).closest("article")!;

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

describe("coming back to an idle chat", () => {
  it("shows a turn of the person's own that ran on another device", async () => {
    const backend = mockBackend();
    await openChat();
    const reads = backend.reads();
    backend.turnElsewhere("From my phone.", "Answered on the phone.");
    await comeBack();
    await waitFor(() => expect(screen.getByText("Answered on the phone.")).toBeInTheDocument());
    expect(screen.getByText("From my phone.")).toBeInTheDocument();
    expect(backend.reads()).toBe(reads + 1);
    // Shown: the next return has nothing to read.
    await comeBack();
    expect(backend.reads()).toBe(reads + 1);
  });

  it("drops a turn another device's Edit or Retry deleted", async () => {
    const backend = mockBackend();
    backend.turnElsewhere("Second prompt.", "Second answer.");
    await openChat();
    backend.state.history = backend.state.history.slice(0, 2);
    await comeBack();
    await waitFor(() => expect(screen.queryByText("Second answer.")).not.toBeInTheDocument());
    expect(screen.getByText("Hello.")).toBeInTheDocument();
  });

  it("drops this tab's own turn when another device deletes it, back to what was caught up with before", async () => {
    const backend = mockBackend();
    await openChat();
    backend.turnElsewhere("From my phone.", "Answered on the phone.");
    await comeBack();
    await waitFor(() => expect(screen.getByText("Answered on the phone.")).toBeInTheDocument());
    const caughtUpWith = backend.state.history;
    await runTurnHere();
    backend.state.history = caughtUpWith;
    await comeBack();
    await waitFor(() => expect(screen.queryByText("Answer to: From here.")).not.toBeInTheDocument());
    expect(screen.getByText("Answered on the phone.")).toBeInTheDocument();
  });

  it("shows an approval decided on another device, with its result", async () => {
    const backend = mockBackend();
    backend.state.pending = ["ap-1"];
    await openChat();
    expect(screen.getByRole("button", { name: /approve/i })).toBeInTheDocument();
    // Settling a card adds nothing that history_mark counts.
    backend.state.pending = [];
    backend.state.resolved = [
      { approval_id: "ap-1", tool: "bash", summary: { command: "git push" }, status: "approved", is_err: false, result_text: "pushed to main", tool_call_id: "" },
    ];
    await comeBack();
    await waitFor(() => expect(screen.queryByRole("button", { name: /approve/i })).not.toBeInTheDocument());
    expect(screen.getByText(/pushed to main/)).toBeInTheDocument();
  });

  it("asks once per return, and reads nothing when nothing changed", async () => {
    const backend = mockBackend();
    await openChat();
    const [reads, probes, lists] = [backend.reads(), backend.probes(), backend.lists()];
    await comeBack();
    expect(backend.probes()).toBe(probes + 1);
    expect(backend.lists()).toBe(lists + 1);
    await comeBack();
    expect(backend.probes()).toBe(probes + 2);
    expect(backend.reads()).toBe(reads);
  });

  it("does not take the turn this tab just ran for news", async () => {
    const backend = mockBackend();
    await openChat();
    await runTurnHere();
    const reads = backend.reads();
    await comeBack();
    expect(backend.reads()).toBe(reads);
    // …and a turn that ran elsewhere after it is still seen.
    backend.turnElsewhere("Later, on the phone.", "Phone answer.");
    await comeBack();
    await waitFor(() => expect(screen.getByText("Phone answer.")).toBeInTheDocument());
  });

  it("keeps the composer's text, and rows already on screen are not mounted anew", async () => {
    const backend = mockBackend();
    await openChat();
    fireEvent.change(composer(), { target: { value: "half a thought" } });
    const row = screen.getByText("Hello.");
    backend.turnElsewhere("From my phone.", "Answered on the phone.");
    await comeBack();
    await waitFor(() => expect(screen.getByText("Answered on the phone.")).toBeInTheDocument());
    expect(composer()).toHaveValue("half a thought");
    expect(screen.getByText("Hello.")).toBe(row);
  });

  it("waits for an inline edit to end", async () => {
    const backend = mockBackend();
    await openChat();
    fireEvent.click(screen.getByRole("button", { name: /^edit/i }));
    const editor = screen.getByDisplayValue("Hello there.");
    fireEvent.change(editor, { target: { value: "Hello there, edited" } });
    const reads = backend.reads();
    backend.turnElsewhere("From my phone.", "Answered on the phone.");
    await comeBack();
    await advance(CATCH_UP_WAIT_MS * 3);
    expect(screen.getByDisplayValue("Hello there, edited")).toBeInTheDocument();
    expect(backend.reads()).toBe(reads);
    fireEvent.keyDown(editor, { key: "Escape" });
    await advance(CATCH_UP_WAIT_MS);
    await waitFor(() => expect(screen.getByText("Answered on the phone.")).toBeInTheDocument());
  });

  it("drops a reload an edit was begun under, and does it after", async () => {
    const backend = mockBackend();
    await openChat();
    backend.turnElsewhere("From my phone.", "Answered on the phone.");
    backend.hold(CHAT);
    await comeBack();
    expect(backend.held(CHAT)).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: /^edit/i }));
    backend.release(CHAT);
    await advance(50);
    expect(screen.queryByText("Answered on the phone.")).not.toBeInTheDocument();
    const editor = screen.getByDisplayValue("Hello there.");
    fireEvent.keyDown(editor, { key: "Escape" });
    await advance(CATCH_UP_WAIT_MS);
    await waitFor(() => expect(screen.getByText("Answered on the phone.")).toBeInTheDocument());
  });

  it("leaves a chat opened during the check alone", async () => {
    const backend = mockBackend();
    await openChat();
    const reads = backend.reads();
    backend.turnElsewhere("From my phone.", "Answered on the phone.");
    backend.hold(`${CHAT}/inflight`);
    await comeBack();
    expect(backend.held(`${CHAT}/inflight`)).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Beta chat" }));
    await waitFor(() => expect(screen.getByText("Beta prompt.")).toBeInTheDocument());
    backend.release(`${CHAT}/inflight`);
    await advance(CATCH_UP_WAIT_MS * 2);
    expect(screen.getByText("Beta prompt.")).toBeInTheDocument();
    expect(backend.reads()).toBe(reads);
  });

  it("tries again when the network is not up yet", async () => {
    const backend = mockBackend();
    await openChat();
    backend.turnElsewhere("From my phone.", "Answered on the phone.");
    backend.state.inflightDown = 1;
    await comeBack();
    expect(screen.queryByText("Answered on the phone.")).not.toBeInTheDocument();
    await advance(CATCH_UP_RETRY_MS[0]);
    await waitFor(() => expect(screen.getByText("Answered on the phone.")).toBeInTheDocument());
  });

  it("gives up after a few tries when the chat cannot be read", async () => {
    const backend = mockBackend();
    await openChat();
    const reads = backend.reads();
    backend.turnElsewhere("From my phone.", "Answered on the phone.");
    backend.state.readsDown = true;
    await comeBack();
    await advance(180_000);
    expect(backend.reads()).toBe(reads + 1 + CATCH_UP_RETRY_MS.length);
    expect(screen.getByText("Hello.")).toBeInTheDocument();
    // The next return starts over.
    backend.state.readsDown = false;
    await comeBack();
    await waitFor(() => expect(screen.getByText("Answered on the phone.")).toBeInTheDocument());
  });

  it("asks nothing more once the page is gone", async () => {
    const backend = mockBackend();
    await openChat();
    backend.hold(`${CHAT}/inflight`);
    await comeBack();
    const probes = backend.probes();
    backend.state.inflightDown = 1;
    cleanup();
    backend.release(`${CHAT}/inflight`);
    await advance(60_000);
    expect(backend.probes()).toBe(probes);
  });

  it("leaves what is on screen when the chat is no longer the viewer's", async () => {
    const backend = mockBackend();
    await openChat();
    const reads = backend.reads();
    const probes = backend.probes();
    backend.state.chatStatus = 404;
    await comeBack();
    await advance(60_000);
    expect(screen.getByText("Hello.")).toBeInTheDocument();
    expect(backend.probes()).toBe(probes + 1);
    expect(backend.reads()).toBe(reads);
  });
});

describe("what this tab missed before its own turn", () => {
  const phone = ["From my phone.", "Answered on the phone."] as const;
  const press = (name: RegExp | string) => fireEvent.click(screen.getByRole("button", { name }));
  async function editTo(text: string) {
    press(/^edit/i);
    const editor = screen.getByDisplayValue("Hello there.");
    fireEvent.change(editor, { target: { value: text } });
    fireEvent.keyDown(editor, { key: "Enter", ctrlKey: true });
    await play(1_000);
    expect(screen.getByText(`Answer to: ${text}`)).toBeInTheDocument();
  }

  it.each([["stored", false], ["refused by the server", true]])(
    "is shown after an Edit whose delete is %s",
    async (_, down) => {
      const backend = mockBackend();
      await openChat();
      backend.turnElsewhere(...phone);
      backend.state.truncateDown = down;
      await editTo("Hello again.");
      expect(screen.queryByText(phone[1])).not.toBeInTheDocument();
      await comeBack();
      expect(screen.getByText(phone[1])).toBeInTheDocument();
      expect(screen.getByText("Answer to: Hello again.")).toBeInTheDocument();
    },
  );

  it("is shown after a Regenerate", async () => {
    const backend = mockBackend();
    await openChat();
    backend.turnElsewhere(...phone);
    await runTurnHere();
    press("Regenerate");
    await play(1_000);
    expect(screen.queryByText(phone[1])).not.toBeInTheDocument();
    await comeBack();
    expect(screen.getByText(phone[1])).toBeInTheDocument();
  });

  it("is shown when it was the last turn, run again with as many rows", async () => {
    const backend = mockBackend();
    await openChat();
    backend.truncate(1);
    backend.turnElsewhere("Hello there.", "A better hello.");
    await runTurnHere();
    await comeBack();
    expect(screen.getByText("A better hello.")).toBeInTheDocument();
    expect(screen.queryByText("Hello.")).not.toBeInTheDocument();
  });

  it("is dropped again when it was deleted after the read that showed it", async () => {
    const backend = mockBackend();
    await openChat();
    backend.turnElsewhere("Kept.", "Kept answer.");
    backend.hold(CHAT);
    await comeBack();
    // Stored after the probe, so in the chat read alone.
    const probed = backend.state.history;
    backend.turnElsewhere(...phone);
    backend.release(CHAT);
    await advance(50);
    expect(screen.getByText(phone[1])).toBeInTheDocument();
    backend.state.history = probed;
    await comeBack();
    expect(screen.queryByText(phone[1])).not.toBeInTheDocument();
    expect(screen.getByText("Kept answer.")).toBeInTheDocument();
  });
});

describe("a message the server never took", () => {
  it("stays under what came from elsewhere, and its Retry sends it once", async () => {
    const backend = mockBackend();
    await openChat();
    await failSendHere(backend, "Never arrived.");
    backend.turnElsewhere("From my phone.", "Answered on the phone.");
    await comeBack();
    expect(order("Never arrived.", "Answered on the phone.", "Hello.")).toEqual([
      "Hello.", "Answered on the phone.", "Never arrived.",
    ]);
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await play(1_000);
    expect(screen.getByText("Answer to: Never arrived.")).toBeInTheDocument();
    expect(screen.getAllByText("Never arrived.")).toHaveLength(1);
    expect(backend.sends()).toBe(2);
    expect(screen.getByText("Answered on the phone.")).toBeInTheDocument();
  });

  it("does not keep a patrol's runs away, and can still be retried or edited under later turns", async () => {
    const backend = mockBackend({ patrol: true });
    await openChat();
    await failSendHere(backend, "Never arrived.");
    await failSendHere(backend, "Nor did this.");
    await runTurnHere("This one did.");
    backend.turnElsewhere("Morning check.", "All quiet at 6 am.");
    await advance(PATROL_TURN_POLL_MS + 50);
    const all = ["Hello.", "Never arrived.", "Nor did this.", "Answer to: This one did.", "All quiet at 6 am."];
    expect(order(...all)).toEqual(all);

    fireEvent.click(screen.getAllByRole("button", { name: "Retry" })[0]);
    await play(1_000);
    expect(screen.getAllByText("Never arrived.")).toHaveLength(1);
    expect(order(...all, "Answer to: Never arrived.")).toEqual([
      "Hello.", "Nor did this.", "Answer to: This one did.", "All quiet at 6 am.", "Never arrived.", "Answer to: Never arrived.",
    ]);

    fireEvent.click(articleOf("Nor did this.").querySelector('button[aria-label="Edit"]')!);
    const editor = screen.getByDisplayValue("Nor did this.");
    fireEvent.change(editor, { target: { value: "But now it does." } });
    fireEvent.keyDown(editor, { key: "Enter", ctrlKey: true });
    await play(1_000);
    expect(screen.queryByText("Nor did this.")).not.toBeInTheDocument();
    expect(screen.getByText("Answer to: But now it does.")).toBeInTheDocument();
    // Nothing that was stored went with either.
    expect(screen.getByText("Answer to: This one did.")).toBeInTheDocument();
    expect(backend.state.history.map((e) => e.content.text)).toContain("All quiet at 6 am.");
  });

  it("is not shown twice when it did arrive", async () => {
    const backend = mockBackend();
    await openChat();
    await failSendHere(backend, "Arrived late.");
    backend.turnElsewhere("Arrived late.", "Late answer.");
    backend.state.inputs.set(backend.state.lastInputId, "completed");
    await comeBack();
    expect(screen.getByText("Late answer.")).toBeInTheDocument();
    expect(screen.getAllByText("Arrived late.")).toHaveLength(1);
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  });
});

describe("a chat with a patrol", () => {
  it("shows a run whose turn the server no longer remembers", async () => {
    const backend = mockBackend({ patrol: true });
    await openChat();
    const reads = backend.reads();
    backend.turnElsewhere("Morning check.", "All quiet at 6 am.");
    await advance(PATROL_TURN_POLL_MS + 50);
    await waitFor(() => expect(screen.getByText("All quiet at 6 am.")).toBeInTheDocument());
    await advance(PATROL_TURN_POLL_MS * 3);
    expect(backend.reads()).toBe(reads + 1);
  });
});
