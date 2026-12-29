import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { CATCH_UP_WAIT_MS, ChatExperience, MULTIPLAYER_POLL_MS, PATROL_TURN_POLL_MS } from "./chat-experience";
import { clearChatSession } from "./chatSessionStore";
import { CHAT_PATROL_KIND, type HistoryEntry } from "./history";
import { withoutHistoryWindow } from "./historyWindow.testing";

// Sequences in which a turn is on screen twice over: from its rows, and from
// its stream. Each was found by random walks over the chat against a model of
// the server, and each test plays the server's part frame by frame.

// jsdom has no layout, so the real virtualizer mounts no transcript rows.
vi.mock("@tanstack/react-virtual", () => ({
  useVirtualizer: (opts: { count: number; getItemKey: (i: number) => string | number }) => ({
    getVirtualItems: () =>
      Array.from({ length: opts.count }, (_, i) => ({
        index: i, key: opts.getItemKey(i), start: i * 180, size: 180, end: (i + 1) * 180, lane: 0,
      })),
    getTotalSize: () => opts.count * 180,
    measureElement: () => {},
    scrollToIndex: () => {},
    getOffsetForIndex: () => [0, "start"],
  }),
}));

const CHAT = "/api/conversations/conv-a";
const REASON = "The model is not available.";
type Turn = { id: string; input?: string; row?: number; frames: string[]; running: boolean; readers: Set<(f: string | null) => void> };

function server(mode: "plain" | "multiplayer" | "patrol" = "plain") {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  const sender = mode === "multiplayer" ? { sender_email: "user@example.com" } : {};
  const s = {
    rows: [
      { id: 1, type: "text", role: "user", content: { text: "Hello there.", ...sender } },
      { id: 2, type: "text", role: "assistant", content: { text: "Hello." } },
    ] as HistoryEntry[],
    // The turn /inflight names. The server keeps it when it is over.
    turn: null as Turn | null,
    inputs: new Map<string, { state: string; message_id?: number; turn_id?: string }>(),
    outcomes: new Map<string, unknown>(),
    approvals: [] as string[],
    // What becomes of the next sends: they start a turn (or wait in the queue
    // while one runs); start one whose response is lost, after a while; start one that has yet to store its prompt; or never
    // arrive.
    sends: "run" as "run" | "lost" | "unstored" | "refused" | "503",
    streamDown: false,
    lookupsDown: false,
    // Chat reads wait here once taken: the answer is what was stored then.
    holdReads: false,
    held: [] as Array<() => void>,
    requests: [] as string[],
  };
  let seq = 2;
  let turns = 0;
  const store = (role: "user" | "assistant", text: string, content: Record<string, unknown> = {}) => {
    seq += 1;
    s.rows = [...s.rows, { id: seq, type: "text", role, content: { text, ...(role === "user" ? sender : {}), ...content } }];
    return seq;
  };
  const say = (event: string, data: unknown) => {
    const t = s.turn!;
    const frame = `id: ${t.frames.length + 1}\nevent: ${event}\ndata: ${JSON.stringify(data)}\n\n`;
    t.frames.push(frame);
    for (const r of t.readers) r(frame);
  };
  const start = (text: string, o: { input?: string; stored?: boolean; kind?: string } = {}) => {
    // A patrol's turn is started for no send.
    const input = o.input ?? (o.kind ? undefined : `phone-${turns}`);
    const t: Turn = { id: `turn-${++turns}`, input, frames: [], running: true, readers: new Set() };
    s.turn = t;
    say("turn.started", { turn_id: t.id });
    say("user.message", { text, ...sender, ...(o.kind ? { kind: o.kind } : {}) });
    if (input) s.inputs.set(input, { state: "running", turn_id: t.id });
    if (o.stored === false) return t;
    t.row = store("user", text, o.kind ? { kind: o.kind } : {});
    if (input) s.inputs.set(input, { state: "running", turn_id: t.id, message_id: t.row });
    say("history.persisted", { entries: [{ id: t.row, role: "user" }] });
    return t;
  };
  // The reply's rows are stored. The turn runs on: title, memory, escalation.
  const answer = (text: string, soFar = "") => {
    const t = s.turn!;
    say("text.delta", { text });
    const id = store("assistant", soFar + text);
    say("turn.completed", { turn_id: t.id });
    say("history.persisted", { entries: [{ id: t.row, role: "user" }, { id, role: "assistant" }] });
  };
  const fail = () => {
    say("turn.error", { message: REASON });
    s.outcomes.set(s.turn!.id, { turn_id: s.turn!.id, state: "failed", reason: "error", detail: { message: REASON } });
  };
  const end = () => {
    const t = s.turn!;
    t.running = false;
    if (t.input) s.inputs.set(t.input, { ...s.inputs.get(t.input), state: t.row ? "completed" : "cancelled" });
    for (const r of t.readers) r(null);
  };
  const stream = (t: Turn, after: number, signal?: AbortSignal | null) => {
    const encoder = new TextEncoder();
    return new Response(
      new ReadableStream<Uint8Array>({
        start(c) {
          for (const f of t.frames.slice(after)) c.enqueue(encoder.encode(f));
          if (!t.running) return c.close();
          const read = (f: string | null) => {
            if (f !== null) return c.enqueue(encoder.encode(f));
            t.readers.delete(read);
            c.close();
          };
          t.readers.add(read);
          signal?.addEventListener("abort", () => t.readers.delete(read));
        },
      }),
      { status: 200, headers: { "Content-Type": "text/event-stream", "X-Fleet-Conversation-Id": "conv-a" } },
    );
  };
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    const query = new URL(String(input), "http://x").searchParams;
    s.requests.push(`${init?.method ?? "GET"} ${url}`);
    // Time for React to render the answer before this one.
    await new Promise((r) => setTimeout(r, 10));
    if (url === "/api/chat") {
      const sent = JSON.parse(String(init?.body)) as { message: string; input_id: string };
      if (s.sends === "refused") throw new TypeError("network down");
      if (s.sends === "503") return new Response("upstream unavailable", { status: 503 });
      if (s.turn?.running) {
        s.inputs.set(sent.input_id, { state: "queued" });
        if (s.sends === "lost") throw new TypeError("network down");
        return json({ input: { id: `row-${sent.input_id}`, state: "queued" } }, 202);
      }
      const t = start(sent.message, { input: sent.input_id, stored: s.sends !== "unstored" });
      if (s.sends === "lost") {
        await new Promise((r) => setTimeout(r, 300));
        throw new TypeError("network down");
      }
      return stream(t, 0, init?.signal);
    }
    if (url.includes("/truncate")) {
      const from = s.rows.findIndex((r) => r.id === Number(query.get("row")));
      const next = s.rows.findIndex((r, i) => i > from && r.role === "user");
      s.rows = s.rows.filter((_, i) => i < from || (next >= 0 && i >= next));
      return json({});
    }
    if (init?.method && init.method !== "GET") return json({}, 500);
    const ids = s.rows.map((r) => r.id ?? 0);
    const history_mark = { last_id: Math.max(0, ...ids), rows: ids.length, id_sum: ids.reduce((a, b) => a + b, 0) };
    const conversation = {
      id: "conv-a", title: "Alpha chat", persona: "assistant", model: "vendor/one", pinned: false, updated_at: 1767225600,
      ...(mode === "multiplayer" ? { multiplayer: true } : {}),
    };
    if (url === "/api/conversations") return json({ conversations: [conversation] });
    if (url === "/api/conversations?archived=true") return json({ conversations: [] });
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
    if (url === "/api/session") return json({ email: "user@example.com" });
    if (url === CHAT) {
      const body = json({
        conversation,
        history: s.rows,
        history_mark,
        sent: Object.fromEntries(query.getAll("sent").flatMap((id) => (s.inputs.has(id) ? [[id, s.inputs.get(id)]] : []))),
        pending_approvals: s.approvals.map((id) => ({ approval_id: id, tool: "bash", summary: { command: "git push" }, tool_call_id: "" })),
        schedules: mode === "patrol"
          ? [{ id: "s1", conversation_id: "conv-a", kind: "interval", interval_seconds: 86400, prompt: "p", title: "Daily", status: "active", next_run_at: 4102444800, run_count: 1 }]
          : [],
      });
      if (s.holdReads) await new Promise<void>((go) => s.held.push(go));
      return body;
    }
    const t = s.turn;
    if (url === `${CHAT}/inflight`) {
      return json({
        inflight: t?.running ?? false,
        ...(t ? { turn_id: t.id, last_event_id: t.frames.length, submission_id: t.input, prompt_id: t.row } : {}),
        history_mark,
        open_cards: { approvals: s.approvals, running: [], memories: [] },
      });
    }
    if (url.includes("/stream")) {
      if (s.streamDown) throw new TypeError("network down");
      return t && query.get("turn_id") === t.id ? stream(t, Number(new Headers(init?.headers).get("Last-Event-ID") ?? 0), init?.signal) : json({}, 404);
    }
    if (url.includes("/queue/inputs/")) {
      if (s.lookupsDown) throw new TypeError("network down");
      const known = s.inputs.get(url.split("/").pop()!);
      return known ? json({ input: { state: known.state } }) : json({}, 404);
    }
    if (url.includes("/queue")) {
      const waiting = [...s.inputs].filter(([, i]) => i.state === "queued");
      return json({
        items: waiting.map(([id], position) => ({
          id: `row-${id}`, client_input_id: id, submission_id: id, mode: "queue", state: "queued", position, message_preview: "", has_attachments: false,
        })),
      });
    }
    if (url.includes("/turns/")) {
      const outcome = s.outcomes.get(url.split("/").pop()!);
      return outcome ? json(outcome) : json({}, 404);
    }
    return json({}, 404);
  }));
  return { s, store, say, start, answer, fail, end };
}

let visibility: DocumentVisibilityState = "visible";
// In small steps, so that React renders between two answers, as in a browser.
async function pass(ms: number) {
  for (let t = 0; t < ms; t += 20) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20);
    });
  }
}
async function openChat() {
  render(<ChatExperience initialUserEmail="user@example.com" />);
  expect(await screen.findByText("Hello.")).toBeInTheDocument();
  await pass(100);
}
async function comeBack() {
  visibility = "hidden";
  act(() => void document.dispatchEvent(new Event("visibilitychange")));
  await pass(1_000);
  visibility = "visible";
  act(() => {
    document.dispatchEvent(new Event("visibilitychange"));
    window.dispatchEvent(new Event("focus"));
  });
  await pass(100);
}
// To Patrols or Background tasks and back: the page lives on, the chat does not.
async function leaveAndReturn() {
  cleanup();
  await pass(500);
  render(<ChatExperience initialUserEmail="user@example.com" />);
  await pass(1_500);
}
async function send(text: string, wait = 200) {
  const box = screen.getByRole("textbox", { name: /message/i });
  fireEvent.change(box, { target: { value: text } });
  fireEvent.keyDown(box, { key: "Enter" });
  await pass(wait);
}
const transcript = () => screen.getByRole("region", { name: "Conversation" }).textContent ?? "";
const times = (text: string) => transcript().split(text).length - 1;
const inOrder = (...wanted: string[]) => {
  for (const w of wanted) expect([w, times(w)]).toEqual([w, 1]);
  expect(wanted.toSorted((a, b) => transcript().indexOf(a) - transcript().indexOf(b))).toEqual(wanted);
};
const button = (name: RegExp | string) => screen.queryAllByRole("button", { name });
const busy = () => button("Stop generating").length > 0 || /Thinking/.test(transcript());

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  visibility = "visible";
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => visibility });
  vi.stubGlobal("matchMedia", vi.fn(() => ({
    matches: false, addEventListener: () => {}, removeEventListener: () => {}, addListener: () => {}, removeListener: () => {},
  })));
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

describe("a turn is on screen once", () => {
  it("when the person leaves in the middle of its reply and comes back", async () => {
    const { say, store, answer, end } = server();
    await openChat();
    await send("Please run.");
    say("tool.call", { id: "call-1", name: "bash", input: "{}" });
    say("tool.result", { id: "call-1", name: "bash", text: "ok", is_err: false });
    say("user.message", { text: "Also this.", steered: true });
    say("text.delta", { text: "First half" });
    await pass(200);
    await leaveAndReturn();
    inOrder("Please run.", "Also this.", "1 step");
    store("user", "Also this.", { steered: true });
    answer(", second half.", "First half");
    end();
    await pass(3_000);
    inOrder("Please run.", "Also this.", "First half, second half.");
    expect(times("First half")).toBe(1);
    expect(busy()).toBe(false);
  });

  it("when the person leaves while a card in it waits and comes back", async () => {
    const { s, say } = server();
    await openChat();
    await send("Please run.");
    s.approvals = ["ap-1"];
    say("tool.approval_required", { approval_id: "ap-1", tool: "bash", summary: { command: "git push" }, tool_call_id: "" });
    await pass(200);
    await leaveAndReturn();
    expect(times("Please run.")).toBe(1);
    expect(button(/^approve/i)).toHaveLength(1);
  });

  it.each([
    ["the person comes back", "plain", () => comeBack()],
    ["the Multiplayer check finds it", "multiplayer", () => pass(MULTIPLAYER_POLL_MS + 500)],
    ["the patrol check finds it", "patrol", () => pass(PATROL_TURN_POLL_MS + 500)],
  ] as const)("when its rows are stored, it still counts as running, and %s", async (_, mode, look) => {
    const { s, start, answer, end } = server(mode);
    await openChat();
    start("From my phone.");
    answer("Answered on the phone.");
    await look();
    inOrder("Hello.", "From my phone.", "Answered on the phone.");
    expect(s.requests.filter((r) => r.includes("/stream"))).toEqual([]);
    expect(busy()).toBe(false);
    end();
    await look();
    inOrder("Hello.", "From my phone.", "Answered on the phone.");
  });

  it.each([["stored", true], ["never stored", false]])(
    "when it failed, its prompt %s, and it still counts as running as the person comes back",
    async (_, stored) => {
      const { s, fail, end } = server();
      await openChat();
      if (!stored) s.sends = "unstored";
      await send("Please run.");
      fail();
      await pass(200);
      await leaveAndReturn();
      inOrder("Please run.", REASON);
      end();
      await pass(500);
      inOrder("Please run.", REASON);
      expect(button("Retry")).toHaveLength(1);
      expect(busy()).toBe(false);
    },
  );

  it("when it runs above a message that never arrived", async () => {
    const { s, start, answer, end } = server();
    await openChat();
    start("From my phone.");
    s.sends = "refused";
    await send("Offline send.");
    await leaveAndReturn();
    answer("Answered on the phone.");
    end();
    await pass(4_000);
    for (const text of ["From my phone.", "Answered on the phone.", "Offline send."]) expect([text, times(text)]).toEqual([text, 1]);
  });

  it("when Retry is pressed while the chat is being read again", async () => {
    const { s, store, fail, answer, end } = server();
    await openChat();
    await send("Please run.");
    fail();
    end();
    await pass(500);
    // Something else is news, so the return reads the chat.
    store("assistant", "Written elsewhere.");
    s.holdReads = true;
    await comeBack();
    expect(s.held).toHaveLength(1);
    fireEvent.click(button("Retry")[0]);
    s.holdReads = false;
    s.held.forEach((go) => go());
    await pass(200);
    expect(times("Please run.")).toBe(1);
    answer("Done.");
    end();
    await pass(500);
    inOrder("Please run.", "Done.");
  });
});

describe("a send whose answer was lost", () => {
  it("does not take a patrol's answer for its own while it waits in the queue", async () => {
    const { s, start, answer, end } = server("patrol");
    await openChat();
    start("Morning check.", { kind: CHAT_PATROL_KIND });
    s.sends = "lost";
    await send("From here.");
    await pass(500);
    answer("All quiet.");
    await pass(200);
    expect(times("All quiet.")).toBe(0);
    end();
    s.sends = "run";
    start("From here.", { input: [...s.inputs].find(([, i]) => i.state === "queued")![0] });
    answer("Queued answer.");
    end();
    await pass(8_000);
    inOrder("All quiet.", "From here.", "Queued answer.");
    expect(busy()).toBe(false);
  });

  it("ends with its own reason once another turn runs, and that turn is shown", async () => {
    const { s, start, fail, answer, end } = server();
    await openChat();
    s.sends = "lost";
    await send("First.");
    fail();
    end();
    start("From my phone.");
    await pass(4_000);
    answer("Answered on the phone.");
    end();
    await pass(8_000);
    inOrder("First.", REASON);
    expect(busy()).toBe(false);
    await comeBack();
    await pass(200);
    inOrder("First.", REASON, "From my phone.", "Answered on the phone.");
    expect(busy()).toBe(false);
    const asked = s.requests.length;
    await pass(CATCH_UP_WAIT_MS);
    expect(s.requests.slice(asked).filter((r) => r.includes("/turns/"))).toEqual([]);
  });

  it("is a stored one: Retry deletes its turn first, and the answer above it offers no Regenerate", async () => {
    const { s, fail, answer, end } = server();
    await openChat();
    s.sends = "lost";
    await send("Please run.");
    fail();
    end();
    await pass(4_000);
    expect(times("Please run.")).toBe(1);
    expect(button(/^(Regenerate|Retry with)/)).toHaveLength(0);
    inOrder("Please run.", REASON);
    s.sends = "run";
    fireEvent.click(button("Retry")[0]);
    await pass(200);
    expect(s.requests).toContain(`POST ${CHAT}/truncate?mode=edit_last&row=3`);
    answer("Done.");
    end();
    await pass(500);
    inOrder("Please run.", "Done.");
    expect(s.rows.filter((r) => r.role === "user")).toHaveLength(2);
  });
});

describe("a message that never arrived", () => {
  it("has no reply in progress left under it when the next message's stream fails to open", async () => {
    const { s, start, answer, end } = server();
    await openChat();
    s.sends = "refused";
    await send("Offline send.");
    await pass(3_000);
    // The next one is queued, and runs before this tab looks at the queue.
    // The stream it is then followed on fails.
    s.sends = "run";
    start("From my phone.");
    await send("Queued send.", 20);
    answer("Answered on the phone.");
    end();
    s.streamDown = true;
    start("Queued send.", { input: [...s.inputs].find(([, i]) => i.state === "queued")![0] });
    await pass(500);
    s.streamDown = false;
    answer("Queued answer.");
    end();
    await pass(8_000);
    await comeBack();
    await pass(4_000);
    for (const text of ["Offline send.", "From my phone.", "Answered on the phone.", "Queued send.", "Queued answer."])
      expect([text, times(text)]).toEqual([text, 1]);
    expect(busy()).toBe(false);
  });

  it.each([
    ["", false],
    [", though the server cannot be asked about it at first", true],
  ])("stays, with Retry, when a patrol was running%s", async (_, lookupsDown) => {
    const { s, start, answer, end } = server("patrol");
    await openChat();
    s.lookupsDown = lookupsDown;
    start("Morning check.", { kind: CHAT_PATROL_KIND });
    s.sends = "503";
    await send("From here.");
    s.lookupsDown = false;
    answer("All quiet.");
    end();
    await pass(4_000);
    await leaveAndReturn();
    expect(times("All quiet.")).toBe(1);
    expect(times("From here.")).toBe(1);
    expect(button("Retry")).toHaveLength(1);
    expect(busy()).toBe(false);
  });
});
