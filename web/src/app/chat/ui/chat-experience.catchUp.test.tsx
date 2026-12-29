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
    // What happens to the next sends: they run; never arrive; are stored and
    // then fail; run with the response lost; or are stored, and nothing more
    // is heard of them.
    sends: "run" as "run" | "refused" | "fail" | "lost" | "stall",
    // The server cannot say what became of a send.
    sentDown: false,
    truncateDown: false,
    // What the server knows of each send, by its input_id.
    inputs: new Map<string, { state: string; message_id?: number }>(),
    lookups: "ok" as "ok" | "hang",
    // The finished turn the server still remembers, if any.
    remembers: {} as { inflight?: boolean; turn_id?: string; submission_id?: string },
    // What the server says became of any turn it is asked about.
    outcome: null as Record<string, unknown> | null,
    sessionDown: false,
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
  let lastTurnId = "";
  const store = (role: "user" | "assistant", text: string) => {
    seq += 1;
    state.history = [...state.history, { id: seq, type: "text", role, content: { text } }];
    return { id: seq, role };
  };
  // A turn as the server streams it, each frame on its own: in one chunk the
  // tab settles the reply by reading the chat, which hides what it missed.
  const streamTurn = (text: string, inputId: string) => {
    const fails = state.sends === "fail";
    const encoder = new TextEncoder();
    const turnId = `turn-${seq}`;
    lastTurnId = turnId;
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
        state.inputs.set(inputId, { state: "completed", message_id: prompt.id });
        await send("history.persisted", { entries: [prompt] });
        if (state.sends === "stall") return;
        if (fails) {
          await send("turn.error", { message: "The model is not available." });
          controller.close();
          return;
        }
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
      if (state.sends === "lost") {
        const prompt = store("user", sent.message);
        store("assistant", `Answer to: ${sent.message}`);
        state.inputs.set(sent.input_id, { state: "completed", message_id: prompt.id });
      }
      if (state.sends === "lost" || state.sends === "refused") throw new TypeError("network down");
      return streamTurn(sent.message, sent.input_id);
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
      const asked = new URL(String(input), "http://x").searchParams.getAll("sent");
      if (state.readsDown || (state.sentDown && asked.length > 0)) return json({ error: "database unavailable" }, 500);
      return json({
        conversation: conv("conv-a", "Alpha chat"),
        history: [...state.history],
        history_mark: mark(),
        ...(asked.length > 0
          ? { sent: Object.fromEntries(asked.flatMap((id) => (state.inputs.has(id) ? [[id, state.inputs.get(id)]] : []))) }
          : {}),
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
        ...state.remembers,
        history_mark: mark(),
        open_cards: { approvals: state.pending, running: [], memories: [] },
      });
    }
    if (url.endsWith("/inflight")) return json({ inflight: false });
    if (url.includes("/queue/inputs/")) {
      if (state.lookups === "hang") return await new Promise<Response>(() => {});
      if (state.sentDown) return json({}, 500);
      const known = state.inputs.get(url.split("/").pop() ?? "");
      return known ? json({ input: { state: known.state } }) : json({}, 404);
    }
    if (url.includes("/queue")) return json({ items: [] });
    if (url.includes("/turns/")) return state.outcome ? json(state.outcome) : json({}, 404);
    // The remembered turn, replayed.
    if (url.includes("/stream")) {
      const frames = [["text.delta", { text: "Replayed answer." }], ["turn.completed", {}]] as const;
      return new Response(frames.map(([event, data], i) => `id: ${i + 1}\nevent: ${event}\ndata: ${JSON.stringify(data)}\n\n`).join(""), {
        status: 200, headers: { "Content-Type": "text/event-stream" },
      });
    }
    if (url === "/api/session") return state.sessionDown ? json({}, 503) : json({ email: "user@example.com" });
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
    sentIds: () =>
      fetchMock.mock.calls.flatMap(([u, i]) => (String(u) === "/api/chat" ? [(JSON.parse(String(i?.body)) as { input_id: string }).input_id] : [])),
    lastTurnId: () => lastTurnId,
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
  backend.state.sends = "refused";
  type(text);
  await advance(3_000);
  expect(screen.getAllByText(text).length).toBeGreaterThan(0);
  backend.state.sends = "run";
}
// A turn the server stores the prompt of, and that then fails.
const REASON = "The model is not available.";
async function failTurnHere(backend: ReturnType<typeof mockBackend>, start: () => void) {
  backend.state.sends = "fail";
  start();
  await play(1_000);
  expect(screen.getByText(REASON)).toBeInTheDocument();
  backend.state.sends = "run";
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
    // The server ran it after all.
    backend.turnElsewhere("Arrived late.", "Late answer.");
    const [prompt] = backend.state.history.slice(-2);
    backend.state.inputs.set(backend.sentIds().at(-1)!, { state: "completed", message_id: prompt.id });
    await comeBack();
    expect(screen.getByText("Late answer.")).toBeInTheDocument();
    expect(screen.getAllByText("Arrived late.")).toHaveLength(1);
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  });

  it("is not taken for the same words sent from the phone while the server cannot say", async () => {
    const backend = mockBackend();
    await openChat();
    await failSendHere(backend, "continue");
    backend.turnElsewhere("continue", "Continued on the phone.");
    backend.state.sentDown = true;
    await comeBack();
    expect(screen.getAllByText("continue")).toHaveLength(1);
    expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
    // Once it can, both are there.
    backend.state.sentDown = false;
    await comeBack();
    expect(screen.getByText("Continued on the phone.")).toBeInTheDocument();
    expect(screen.getAllByText("continue")).toHaveLength(2);
  });

  it("stays above a later message whose answer came back from the server", async () => {
    const backend = mockBackend();
    await openChat();
    await failSendHere(backend, "First.");
    backend.state.sends = "lost";
    type("Second.");
    await play(3_000);
    const all = ["Hello.", "First.", "Answer to: Second."];
    expect(order(...all)).toEqual(all);
    expect(screen.getAllByText("Second.")).toHaveLength(1);
  });

  it("is not taken for answered by a turn that ran elsewhere", async () => {
    const backend = mockBackend();
    await openChat();
    backend.turnElsewhere("From my phone.", "Answered on the phone.");
    await failSendHere(backend, "Never arrived.");
    expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
    await comeBack();
    const all = ["Answered on the phone.", "Never arrived."];
    expect(order(...all)).toEqual(all);
    expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
  });

  it.each([
    ["this tab's", false],
    ["another device's", true],
  ])("can be sent again at once while the server remembers %s last turn", async (_, elsewhere) => {
    const backend = mockBackend();
    await openChat();
    type("Mine.");
    await play(1_000);
    backend.state.remembers = { turn_id: backend.lastTurnId(), submission_id: backend.sentIds()[0] };
    if (elsewhere) {
      backend.turnElsewhere("From my phone.", "Answered on the phone.");
      backend.state.remembers = { turn_id: "elsewhere" };
      await comeBack();
      expect(screen.getByText("Answered on the phone.")).toBeInTheDocument();
    }
    await failSendHere(backend, "Never arrived.");
    await advance(10_000);
    expect(screen.queryByRole("button", { name: "Stop generating" })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await play(1_000);
    expect(screen.getByText("Answer to: Never arrived.")).toBeInTheDocument();
    expect(screen.getAllByText("Never arrived.")).toHaveLength(1);
  });

  it("lets go of a message whose answer it had to fetch, though the server remembers its turn", async () => {
    const backend = mockBackend();
    await openChat();
    type("Mine.");
    await play(1_000);
    backend.state.remembers = { turn_id: "second" };
    backend.state.sends = "lost";
    // The server cannot be asked at first, so recovery owns it.
    backend.state.inflightDown = 1;
    type("Second.");
    await play(3_000);
    await advance(10_000);
    expect(screen.getByText("Answer to: Second.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Stop generating" })).not.toBeInTheDocument();
  });

  it("does not hold up the answer to a later message", async () => {
    const backend = mockBackend();
    await openChat();
    await failSendHere(backend, "First.");
    backend.state.lookups = "hang";
    backend.state.sends = "lost";
    type("Second.");
    await play(3_000);
    expect(screen.getByText("Answer to: Second.")).toBeInTheDocument();
  });

  it("stays below an earlier message whose turn failed", async () => {
    const backend = mockBackend();
    await openChat();
    await failTurnHere(backend, () => type("Stored."));
    await failSendHere(backend, "Never arrived.");
    backend.state.pending = ["card-1"];
    await comeBack();
    await waitFor(() => expect(screen.getByRole("button", { name: /approve/i })).toBeInTheDocument());
    const all = ["Hello.", "Stored.", REASON, "Never arrived."];
    expect(order(...all)).toEqual(all);
  });

  it("leaves the last real reply its Regenerate, and is not lost by it", async () => {
    const backend = mockBackend();
    await openChat();
    await failSendHere(backend, "Never arrived.");
    fireEvent.click(screen.getByRole("button", { name: "Regenerate" }));
    await play(1_000);
    expect(screen.getByText("Answer to: Hello there.")).toBeInTheDocument();
    expect(screen.queryByText("Hello.")).not.toBeInTheDocument();
    expect(screen.getAllByText("Never arrived.")).toHaveLength(1);
    expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
  });
});

describe("a turn that failed", () => {
  const retry = () => fireEvent.click(screen.getByRole("button", { name: "Retry" }));

  it("keeps its reason and Retry after a Retry that fails again", async () => {
    const backend = mockBackend({ patrol: true });
    await openChat();
    await failTurnHere(backend, () => type("Please run."));
    await failTurnHere(backend, retry);
    const reads = backend.reads();
    await advance(PATROL_TURN_POLL_MS + 50);
    expect(backend.reads()).toBeGreaterThan(reads);
    expect(screen.getByText(REASON)).toBeInTheDocument();
    retry();
    await play(1_000);
    expect(screen.getByText("Answer to: Please run.")).toBeInTheDocument();
    expect(screen.getAllByText("Please run.")).toHaveLength(1);
  });

  it("shows a notice written under it once, however often the chat is read again", async () => {
    const backend = mockBackend({ patrol: true });
    await openChat();
    await failTurnHere(backend, () => type("Please run."));
    const notice = { id: 90, type: "notice", role: "system", content: { kind: "admin", text: "Your administrator changed the model." } };
    backend.state.history = [...backend.state.history, notice as unknown as HistoryEntry];
    for (let i = 0; i < 3; i++) {
      await advance(PATROL_TURN_POLL_MS + 50);
      expect(screen.getAllByText(/administrator changed the model/)).toHaveLength(1);
      backend.state.history = [...backend.state.history,
        { id: 100 + 2 * i, type: "text", role: "user", content: { text: `Check ${i}` } },
        { id: 101 + 2 * i, type: "text", role: "assistant", content: { text: `Quiet ${i}` } }];
    }
    expect(screen.getByText(REASON)).toBeInTheDocument();
  });

  it("is said to have failed at once when it never arrived, though another turn is running", async () => {
    const backend = mockBackend();
    await openChat();
    await runTurnHere();
    backend.state.remembers = { inflight: true, turn_id: backend.lastTurnId(), submission_id: backend.sentIds()[0] };
    backend.state.outcome = { state: "running" };
    await failSendHere(backend, "Never arrived.");
    const all = ["Never arrived.", "The connection dropped before the response finished."];
    expect(order(...all)).toEqual(all);
  });

  it.each([
    ["a notice", { type: "notice", role: "system", content: { kind: "admin", text: "Your administrator changed the model." } }],
    ["an empty reply", { type: "turn_summary", role: "assistant", content: { cost_usd: 0.01 } }],
  ])("is not taken for one in progress when the chat ends in %s", async (_, row) => {
    const backend = mockBackend();
    backend.state.history = [...backend.state.history,
      { id: 50, type: "text", role: "user", content: { text: "Please run." } }, { id: 51, ...row } as unknown as HistoryEntry];
    await openChat();
    // Back from Patrols: the transcript is held while the chat is read again.
    cleanup();
    render(<ChatExperience initialUserEmail="user@example.com" />);
    for (let t = 0; t < 3_000; t += 100) {
      await advance(100);
      expect(screen.queryByRole("button", { name: "Stop generating" })).not.toBeInTheDocument();
    }
    expect(screen.getByText("Please run.")).toBeInTheDocument();
    expect(screen.queryByText("The connection dropped before the response finished.")).not.toBeInTheDocument();
  });

  it("does not lend its reason to a later message that never arrived", async () => {
    const backend = mockBackend();
    await openChat();
    await failTurnHere(backend, () => type("Please run."));
    backend.state.outcome = { state: "failed", reason: "error", detail: { message: "Out of credits." }, user_committed: true };
    await failSendHere(backend, "Never arrived.");
    await advance(10_000);
    expect(screen.queryByText(/Out of credits/)).not.toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "Retry" }).length).toBeGreaterThan(0);
  });

  it("keeps its reason above a turn that ran elsewhere since", async () => {
    const backend = mockBackend();
    await openChat();
    await failTurnHere(backend, () => type("Please run."));
    backend.turnElsewhere("From my phone.", "Answered on the phone.");
    await comeBack();
    const all = ["Please run.", REASON, "Answered on the phone."];
    expect(order(...all)).toEqual(all);
  });
});

describe("a turn in progress when the person leaves for Patrols or Background tasks", () => {
  const CUT = "The connection dropped before the response finished.";
  // The route unmounts the chat, with its streams and its recovery.
  async function leaveAndReturn(meanwhile: () => void = () => {}) {
    cleanup();
    await advance(1_000);
    meanwhile();
    render(<ChatExperience initialUserEmail="user@example.com" />);
    await play(4_000);
  }
  const settledWithRetry = (backend: ReturnType<typeof mockBackend>, prompt: string) => {
    expect(screen.getByText(CUT)).toBeInTheDocument();
    expect(screen.getAllByText(prompt)).toHaveLength(1);
    expect(screen.queryByRole("button", { name: "Stop generating" })).not.toBeInTheDocument();
    backend.state.sends = "run";
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  };

  it("ends with a reason and Retry when it failed, and the server has forgotten it", async () => {
    const backend = mockBackend();
    await openChat();
    backend.state.sends = "stall";
    type("Please run.");
    await play(1_000);
    await leaveAndReturn();
    settledWithRetry(backend, "Please run.");
    await play(1_000);
    expect(screen.getByText("Answer to: Please run.")).toBeInTheDocument();
    expect(screen.getAllByText("Please run.")).toHaveLength(1);
  });

  it("ends where it stands when another turn ran since", async () => {
    const backend = mockBackend();
    await openChat();
    backend.state.sends = "stall";
    type("Please run.");
    await play(1_000);
    await leaveAndReturn(() => backend.turnElsewhere("From my phone.", "Answered on the phone."));
    const all = ["Please run.", CUT, "From my phone.", "Answered on the phone."];
    expect(order(...all)).toEqual(all);
    expect(screen.queryByRole("button", { name: "Stop generating" })).not.toBeInTheDocument();
  });

  it.each([
    ["", {}, false],
    [", with the turn before it still remembered", { turn_id: "turn-2" }, false],
    [", with a patrol's run still remembered", { turn_id: "patrol" }, false],
    [", and is asked about once the server answers again", {}, true],
  ])("ends with a reason and Retry when it never arrived%s", async (_, remembers, sessionDown) => {
    const backend = mockBackend();
    await openChat();
    await runTurnHere();
    backend.state.sends = "refused";
    backend.state.inflightDown = 99;
    type("Offline send.");
    await advance(500);
    await leaveAndReturn(() => Object.assign(backend.state, { inflightDown: 0, remembers, sessionDown }));
    expect(screen.queryByText("Replayed answer.")).not.toBeInTheDocument();
    settledWithRetry(backend, "Offline send.");
    await play(1_000);
    expect(screen.getByText("Answer to: Offline send.")).toBeInTheDocument();
  });

  it("ends the same way in a chat that has no id yet", async () => {
    const backend = mockBackend();
    await openChat();
    fireEvent.click(screen.getAllByRole("button", { name: /new chat/i })[0]);
    await advance(100);
    backend.state.sends = "refused";
    backend.state.inflightDown = 99;
    type("Offline send.");
    cleanup();
    await leaveAndReturn(() => (backend.state.inflightDown = 0));
    expect(screen.queryByRole("button", { name: "Stop generating" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
  });

  it("is followed on when it still runs", async () => {
    const backend = mockBackend();
    await openChat();
    backend.state.sends = "stall";
    type("Please run.");
    await play(1_000);
    await leaveAndReturn(() => (backend.state.remembers = { turn_id: backend.lastTurnId(), submission_id: backend.sentIds()[0] }));
    expect(screen.getByText("Replayed answer.")).toBeInTheDocument();
    expect(screen.getAllByText("Please run.")).toHaveLength(1);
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
