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
type Turn = { id: string; input?: string; row?: number; stored?: boolean; frames: string[]; running: boolean; readers: Set<(f: string | null) => void> };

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
    settled: [] as Array<{ approval_id: string; tool_call_id: string }>,
    latency: 10,
    // The next chat read fails.
    readDown: false,
    // What becomes of the next sends: they start a turn (or wait in the queue
    // while one runs); start one whose response is lost, after a while; start one
    // that has yet to store its prompt; or never arrive.
    sends: "run" as "run" | "lost" | "unstored" | "refused" | "503",
    streamDown: false,
    lookupsDown: false,
    offline: false,
    // Chat reads wait here once taken: the answer is what was stored then.
    holdReads: false,
    // The /inflight answer this many from now waits there too.
    holdProbe: 0,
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
  // Answering a card stores its outcome at once, as a row of no turn, also
  // while a turn runs.
  const settle = (id: string, call: string) => {
    s.approvals = s.approvals.filter((a) => a !== id);
    s.settled = [...s.settled, { approval_id: id, tool_call_id: call }];
    seq += 1;
    s.rows = [...s.rows, { id: seq, type: "tool_result", role: "tool", content: { id: call, name: "bash", text: "pushed", is_err: false } }];
  };
  const say = (event: string, data: unknown) => {
    const t = s.turn!;
    const frame = `id: ${t.frames.length + 1}\nevent: ${event}\ndata: ${JSON.stringify(data)}\n\n`;
    t.frames.push(frame);
    for (const r of t.readers) r(frame);
  };
  const start = (text: string, o: { input?: string; stored?: boolean; kind?: string; from?: string } = {}) => {
    // A patrol's turn is started for no send.
    const input = o.input ?? (o.kind ? undefined : `phone-${turns}`);
    const t: Turn = { id: `turn-${++turns}`, input, frames: [], running: true, readers: new Set() };
    s.turn = t;
    say("turn.started", { turn_id: t.id });
    say("user.message", { text, ...sender, ...(o.from ? { sender_email: o.from } : {}), ...(o.kind ? { kind: o.kind } : {}) });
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
    t.stored = true;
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
    let left = () => {};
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
          left = () => t.readers.delete(read);
          signal?.addEventListener("abort", left);
        },
        cancel: () => left(),
      }),
      { status: 200, headers: { "Content-Type": "text/event-stream", "X-Fleet-Conversation-Id": "conv-a" } },
    );
  };
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    const query = new URL(String(input), "http://x").searchParams;
    s.requests.push(`${init?.method ?? "GET"} ${url}`);
    // Time for React to render the answer before this one.
    if (s.latency > 0) await new Promise((r) => setTimeout(r, s.latency));
    if (s.offline) throw new TypeError("network down");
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
    if (init?.method === "POST" && url === `${CHAT}/approvals/ap-1`) {
      settle("ap-1", "call-1");
      return json({ status: "approved", is_err: false, result_text: "pushed-ok" });
    }
    if (init?.method && init.method !== "GET") return json({}, 500);
    // The mark leaves the outcomes of cards out (store.HistoryMark).
    const ids = s.rows.filter((r) => r.type !== "tool_result").map((r) => r.id ?? 0);
    const history_mark = { last_id: Math.max(0, ...ids), rows: ids.length, id_sum: ids.reduce((a, b) => a + b, 0) };
    const conversation = {
      id: "conv-a", title: "Alpha chat", persona: "assistant", model: "vendor/one", pinned: false, updated_at: 1767225600,
      ...(mode === "multiplayer" ? { multiplayer: true } : {}),
    };
    if (url === "/api/conversations") return json({ conversations: [conversation] });
    if (url === "/api/conversations?archived=true") return json({ conversations: [] });
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
    if (url === "/api/session") return json({ email: "user@example.com" });
    if (url === CHAT && s.readDown) {
      s.readDown = false;
      return json({}, 502);
    }
    if (url === CHAT) {
      const body = json({
        conversation,
        history: s.rows,
        history_mark,
        sent: Object.fromEntries(query.getAll("sent").flatMap((id) => (s.inputs.has(id) ? [[id, s.inputs.get(id)]] : []))),
        pending_approvals: s.approvals.map((id) => ({ approval_id: id, tool: "bash", summary: { command: "git push" }, tool_call_id: "" })),
        resolved_approvals: s.settled.map((c) => ({
          ...c, tool: "bash", summary: { command: "git push" }, status: "approved", is_err: false, result_text: "pushed-ok",
        })),
        schedules: mode === "patrol"
          ? [{ id: "s1", conversation_id: "conv-a", kind: "interval", interval_seconds: 86400, prompt: "p", title: "Daily", status: "active", next_run_at: 4102444800, run_count: 1 }]
          : [],
      });
      if (s.holdReads) await new Promise<void>((go) => s.held.push(go));
      return body;
    }
    const t = s.turn;
    if (url === `${CHAT}/inflight`) {
      const body = json({
        inflight: t?.running ?? false,
        ...(t ? { turn_id: t.id, last_event_id: t.frames.length, submission_id: t.input, prompt_id: t.row, reply_stored: t.stored } : {}),
        history_mark,
        open_cards: { approvals: s.approvals, running: [], memories: [] },
      });
      if (s.holdProbe > 0 && --s.holdProbe === 0) await new Promise<void>((go) => s.held.push(go));
      return body;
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
  return { s, store, settle, say, start, answer, fail, end };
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

  it.each([["its rows are stored", true], ["it runs", false]])(
    "when %s, and the server names it before the page has drawn what it read",
    async (_, stored) => {
      const { s, start, answer, end } = server();
      await openChat();
      start("From my phone.");
      if (stored) answer("Answered on the phone.");
      s.latency = 0;
      await comeBack();
      expect(times("From my phone.")).toBe(1);
      if (!stored) answer("Answered on the phone.");
      end();
      await pass(4_000);
      inOrder("Hello.", "From my phone.", "Answered on the phone.");
      expect(busy()).toBe(false);
    },
  );

  it("when its prompt was read from the chat after /inflight had said that none was stored", async () => {
    const { s, store, say, start, answer, end } = server("multiplayer");
    await openChat();
    const t = start("From my phone.", { stored: false });
    // The check asks once before it reads the chat, and once to follow the turn.
    s.holdProbe = 2;
    await pass(MULTIPLAYER_POLL_MS);
    expect(s.held).toHaveLength(1);
    t.row = store("user", "From my phone.");
    say("history.persisted", { entries: [{ id: t.row, role: "user" }] });
    await pass(MULTIPLAYER_POLL_MS);
    expect([times("From my phone."), busy()]).toEqual([1, false]);
    s.held.forEach((go) => go());
    await pass(500);
    expect([times("From my phone."), busy()]).toEqual([1, true]);
    answer("Answered on the phone.");
    end();
    await pass(4_000);
    inOrder("Hello.", "From my phone.", "Answered on the phone.");
  });

  it.each([
    ["the person leaves and comes back", () => leaveAndReturn()],
    ["the page is loaded again", async () => {
      clearChatSession();
      await leaveAndReturn();
    }],
  ])("when a card in it was approved while it runs, and %s", async (_, look) => {
    const { s, say, answer, end } = server();
    await openChat();
    await send("Please push.");
    say("tool.call", { id: "call-1", name: "bash", input: "{}" });
    s.approvals = ["ap-1"];
    say("tool.approval_required", { approval_id: "ap-1", tool: "bash", summary: { command: "git push" } });
    say("tool.result", { id: "call-1", name: "bash", text: "APPROVAL_REQUIRED", is_err: false });
    await pass(200);
    fireEvent.click(button(/^approve/i)[0]);
    await pass(200);
    await look();
    expect(button("Stop generating")).toHaveLength(1);
    inOrder("Please push.", "pushed-ok");
    expect(transcript()).not.toContain("finished without a written reply");
    answer("Pushed.");
    end();
    await pass(4_000);
    await comeBack();
    inOrder("Please push.", "Pushed.");
    expect([times("pushed-ok"), button(/^approve/i).length, busy()]).toEqual([1, 0, false]);
  });

  it.each([
    ["it is opened", async (open: () => Promise<void>) => open()],
    ["the person comes back", async (open: () => Promise<void>, start: () => void) => {
      await open();
      start();
      await comeBack();
    }],
  ])("when an earlier card was answered or waits, or a notice was stored, while it runs elsewhere, and %s", async (when, look) => {
    for (const beside of ["card", "waiting card", "notice"] as const) {
      const { s, settle, start, answer, end } = server();
      const run = () => {
        start("From my phone.");
        if (beside === "card") settle("ap-0", "call-0");
        else if (beside === "waiting card") s.approvals = ["ap-0"];
        else s.rows = [...s.rows, { id: 90, type: "notice", role: "system", content: { text: "Model changed." } }];
      };
      if (when === "it is opened") run();
      await look(openChat, run);
      expect([beside, button("Stop generating").length, times("From my phone.")]).toEqual([beside, 1, 1]);
      expect(transcript()).not.toContain("finished without a written reply");
      answer("Answered on the phone.");
      end();
      await pass(4_000);
      inOrder("Hello.", "From my phone.", "Answered on the phone.");
      if (beside === "notice") expect(times("Model changed.")).toBe(1);
      expect(button(/^approve/i)).toHaveLength(beside === "waiting card" ? 1 : 0);
      expect(busy()).toBe(false);
      cleanup();
      clearChatSession();
    }
  });

  it("when a card in it was approved and the chat cannot be read as the person returns", async () => {
    const { s, say, answer, end } = server();
    await openChat();
    await send("Please push.");
    say("tool.call", { id: "call-1", name: "bash", input: "{}" });
    s.approvals = ["ap-1"];
    say("tool.approval_required", { approval_id: "ap-1", tool: "bash", summary: { command: "git push" } });
    say("memory.auto_saved", { id: "mem-1", content: "Likes tea." });
    await pass(200);
    fireEvent.click(button(/^approve/i)[0]);
    await pass(200);
    s.readDown = true;
    await leaveAndReturn();
    // Told again from its start, the turn does not ask for the card again.
    expect([button(/^approve/i).length, times("pushed-ok"), times("Likes tea.")]).toEqual([0, 1, 1]);
    answer("Pushed.");
    end();
    await pass(4_000);
    inOrder("Please push.", "Pushed.");
  });

  it.each([
    ["stored", true, []],
    ["never stored", false, []],
    ["stored, with an earlier card still waiting", true, ["ap-0"]],
  ] as const)(
    "when it failed, its prompt %s, and it still counts as running as the person comes back",
    async (_, stored, waiting) => {
      const { s, fail, end } = server();
      s.approvals = [...waiting];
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

describe("a turn that failed with only its prompt stored", () => {
  it.each([["", false], [", and a notice was stored after it", true]])("offers Retry though a card from an earlier turn still waits%s", async (_, notice) => {
    const { s, fail, end } = server();
    s.approvals = ["ap-0"];
    await openChat();
    await send("Please run.");
    fail();
    end();
    await pass(500);
    // The turn above it was deleted on the phone, so the return reads the chat.
    s.rows = s.rows.filter((r) => (r.id ?? 0) > 2);
    if (notice) s.rows = [...s.rows, { id: 90, type: "notice", role: "system", content: { text: "Model changed." } }];
    await comeBack();
    expect(times("Hello.")).toBe(0);
    inOrder("Please run.", REASON);
    expect([button("Retry").length, button(/^approve/i).length]).toEqual([1, 1]);
  });
});

describe("a prompt whose turn failed right after it was stored", () => {
  const failElsewhere = ({ start, fail, end }: ReturnType<typeof server>, text = "Failed ask.") => {
    start(text);
    fail();
    end();
  };

  it.each([
    ["", async () => {}],
    [", where a turn was deleted", async ({ s, answer, end }: ReturnType<typeof server>) => {
      await send("Please run.");
      answer("Done.");
      end();
      await pass(500);
      s.rows = s.rows.slice(0, 2);
    }],
  ])("stays above the turn stored after it, though the server still names it%s", async (_, before) => {
    const srv = server();
    await openChat();
    await before(srv);
    failElsewhere(srv);
    srv.store("user", "Asked later.");
    srv.store("assistant", "Answered later.");
    await comeBack();
    inOrder("Hello.", "Failed ask.", "Asked later.", "Answered later.");
    await pass(4_000);
    inOrder("Hello.", "Failed ask.", "Asked later.", "Answered later.");
    expect(srv.s.requests.filter((r) => r.includes("/stream"))).toEqual([]);
    expect([times("Please run."), busy()]).toEqual([0, false]);
  });

  it.each([
    ["stored, and the person comes back", "plain", true, () => comeBack()],
    ["yet to be stored, and the person comes back", "plain", false, () => comeBack()],
    ["yet to be stored, and the Multiplayer check finds it", "multiplayer", false, () => pass(MULTIPLAYER_POLL_MS + 500)],
  ] as const)("does not take the next turn's answer for its own: that turn runs, its prompt %s", async (_, mode, stored, look) => {
    const srv = server(mode);
    const { store, say, start, answer, end } = srv;
    await openChat();
    failElsewhere(srv);
    const next = start("Next ask.", { stored });
    await look();
    inOrder("Hello.", "Failed ask.", "Next ask.");
    if (!stored) {
      next.row = store("user", "Next ask.");
      say("history.persisted", { entries: [{ id: next.row, role: "user" }] });
    }
    answer("Next answer.");
    end();
    await pass(4_000);
    inOrder("Hello.", "Failed ask.", "Next ask.", "Next answer.");
    await comeBack();
    await pass(500);
    inOrder("Hello.", "Failed ask.", "Next ask.", "Next answer.");
    expect(busy()).toBe(false);
  });
});

describe("a message whose turn failed before it was stored", () => {
  it("is on screen once when Retry was pressed while the server still counted that turn as running", async () => {
    const { s, start, fail, answer, end } = server();
    await openChat();
    s.sends = "unstored";
    await send("Please run.");
    fail();
    await pass(200);
    // Offline, the page that opens again cannot follow the turn.
    s.offline = true;
    await leaveAndReturn();
    s.offline = false;
    fireEvent.click(button("Retry")[0]);
    await pass(200);
    expect(times("Please run.")).toBe(1);
    end();
    start("Please run.", { input: [...s.inputs].find(([, i]) => i.state === "queued")![0] });
    await pass(4_000);
    answer("Done.");
    end();
    await pass(4_000);
    inOrder("Please run.", "Done.");
    expect([times(REASON), busy()]).toEqual([0, false]);
  });

  it("stays, with Retry, when the page was loaded again while it ran", async () => {
    const { s, start, answer, fail, end } = server();
    await openChat();
    s.sends = "unstored";
    await send("Please run.");
    // Only the turn's stream tells the new page of the message.
    clearChatSession();
    await leaveAndReturn();
    expect(times("Please run.")).toBe(1);
    fail();
    end();
    await pass(500);
    start("From my phone.");
    answer("Answered on the phone.");
    end();
    await comeBack();
    inOrder("Hello.", "From my phone.", "Answered on the phone.", "Please run.", REASON);
    s.sends = "run";
    fireEvent.click(button("Retry")[0]);
    await pass(200);
    answer("Done.");
    end();
    await pass(500);
    inOrder("Answered on the phone.", "Please run.", "Done.");
  });

  it.each([
    ["a teammate's", "multiplayer", { from: "mate@example.com" }, MULTIPLAYER_POLL_MS],
    ["a patrol's", "patrol", { kind: CHAT_PATROL_KIND }, PATROL_TURN_POLL_MS],
  ] as const)("is not left as an unsent one of the person's own when it was %s", async (_, mode, by, poll) => {
    const { start, answer, fail, end } = server(mode);
    await openChat();
    start("Not mine.", { ...by, input: undefined, stored: false });
    await pass(poll + 500);
    expect([times("Not mine."), button("Stop generating").length]).toEqual([1, 1]);
    fail();
    end();
    await pass(500);
    expect(button("Retry")).toHaveLength(0);
    start("From my phone.");
    answer("Answered on the phone.");
    end();
    await comeBack();
    inOrder("From my phone.", "Answered on the phone.");
    expect(times("Not mine.")).toBe(0);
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

  it.each([["stored", true], ["yet to be stored", false]])(
    "stays, with Retry, when a patrol starts just then, its prompt %s, and the server cannot be asked about it",
    async (_, stored) => {
      const { s, store, say, start, answer, end } = server("patrol");
      await openChat();
      s.lookupsDown = true;
      s.sends = "503";
      await send("From here.", 0);
      const patrol = start("Morning check.", { kind: CHAT_PATROL_KIND, stored });
      await pass(200);
      if (!stored) {
        patrol.row = store("user", "Morning check.", { kind: CHAT_PATROL_KIND });
        say("history.persisted", { entries: [{ id: patrol.row, role: "user" }] });
      }
      await pass(3_000);
      s.lookupsDown = false;
      await leaveAndReturn();
      answer("All quiet.");
      end();
      await pass(4_000);
      expect([times("Morning check."), times("All quiet."), times("From here."), button("Retry").length]).toEqual([1, 1, 1, 1]);
    },
  );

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
