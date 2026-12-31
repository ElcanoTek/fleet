import { renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { historyToMessages, type HistoryEntry, type Message } from "./history";
import { mergeReload, parseSentInputs, unsentEnd } from "./tabOnly";
import { createTurnStreamHarness } from "./turnStreamTestHarness";
import { useTurnStream } from "./useTurnStream";

// A message sent just as an answer ends. The server is done with the turn, this
// tab is still closing its stream, so the tab sends the message as one for the
// queue and the server, with nothing to queue it behind, answers with a turn of
// its own. That turn must appear here by itself, once, with the busy flag right
// for as long as it runs.

const CONV = "conv-1";
const OTHER = "conv-2";

type Frame = [event: string, data?: unknown];
type Turn = {
  id: string;
  submission: string;
  prompt: string;
  frames: Frame[];
  running: boolean;
  promptRow?: number;
  // Drop its reader for falling behind, once.
  evict?: boolean;
  // Break its reader's connection, once.
  cut?: boolean;
  readers: Array<() => void>;
};

// A server with one conversation: turns with their events, stored rows, and
// /inflight answered from the newest turn, as fleet's is.
function fakeServer() {
  const turns: Turn[] = [];
  const history: HistoryEntry[] = [];
  let lost: RegExp | null = null;
  let refused: { what: RegExp; status: number } | undefined;
  const holdPost = new Map<string, Promise<void>>();
  let endless = false;
  let unnamed = false;
  const posts: string[] = [];
  const asked: string[] = [];
  let unrecorded = false;
  const latest = () => turns.at(-1);

  const start = (prompt: string, submission: string) => {
    const turn: Turn = { id: `t${turns.length + 1}`, submission, prompt, frames: [], running: true, readers: [] };
    turns.push(turn);
    emit(turn, ["turn.started", { turn_id: turn.id }], ["user.message", { text: prompt }]);
    return turn;
  };
  function emit(turn: Turn, ...frames: Frame[]) {
    turn.frames.push(...frames);
    for (const wake of turn.readers.splice(0)) wake();
  }
  const storePrompt = (turn: Turn) => {
    turn.promptRow = history.length + 1;
    history.push({ id: turn.promptRow, role: "user", type: "text", content: { text: turn.prompt } } as HistoryEntry);
  };
  // `text` is what is still to come of the reply `whole`.
  const answer = (turn: Turn, text: string, whole = text) => {
    if (turn.promptRow === undefined) storePrompt(turn);
    emit(turn, ["text.delta", { text }], ["turn.completed", { cost_usd: 0, duration_ms: 1 }]);
    history.push({ id: history.length + 1, role: "assistant", type: "text", content: { text: whole } } as HistoryEntry);
  };
  const end = (turn: Turn) => {
    turn.running = false;
    for (const wake of turn.readers.splice(0)) wake();
  };
  // A turn's events so far, then live, until it ends; `held` keeps the
  // response open after that, as a slow or dead connection does.
  const stream = (turn: Turn, signal: AbortSignal | null | undefined, held?: Promise<void>) => {
    let next = 0;
    return new ReadableStream<Uint8Array>({
      start(controller) {
        signal?.addEventListener("abort", () => {
          try {
            controller.error(new DOMException("aborted", "AbortError"));
          } catch {
            // Closed already.
          }
        });
      },
      async pull(controller) {
        while (next >= turn.frames.length) {
          if (turn.evict) {
            turn.evict = false;
            controller.enqueue(new TextEncoder().encode('event: reconnect\ndata: {"type":"evicted"}\n\n'));
            controller.close();
            return;
          }
          if (turn.cut) {
            turn.cut = false;
            controller.error(new TypeError("network error"));
            return;
          }
          if (!turn.running) {
            await held;
            if (!signal?.aborted) controller.close();
            return;
          }
          await new Promise<void>((resolve) => turn.readers.push(resolve));
        }
        const [event, data] = turn.frames[next++];
        controller.enqueue(
          new TextEncoder().encode(`id: ${next}\nevent: ${event}\ndata: ${JSON.stringify(data ?? {})}\n\n`),
        );
      },
    });
  };
  const sse = (turn: Turn, signal?: AbortSignal | null, held?: Promise<void>) =>
    new Response(stream(turn, signal, held), {
      headers: { "content-type": "text/event-stream", ...(unnamed ? {} : { "X-Fleet-Turn-Id": turn.id }) },
    });

  // What a chat read says of the sends it is asked about.
  const sent = () =>
    Object.fromEntries(
      turns.map((t) => [
        t.submission,
        { state: t.running ? "running" : t.promptRow ? "completed" : "cancelled", message_id: t.promptRow, turn_id: t.id },
      ]),
    );
  let holdFirst: Promise<void> | undefined;
  let holdReplay: Promise<void> | undefined;
  let forgetful = false;
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const json = (body: unknown, status = 200) =>
      new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });
    asked.push(url);
    if (lost?.test(url)) throw new TypeError("Failed to fetch");
    if (refused?.what.test(url)) return json({}, refused.status);
    if (url === "/api/chat") {
      const body = JSON.parse(String(init?.body)) as { message: string; submission_id: string };
      posts.push(body.message);
      if (latest()?.running) return json({ queued: true, input: { state: "queued" } }, 202);
      const turn = start(body.message, body.submission_id);
      const first = posts.length === 1;
      await holdPost.get(body.message);
      return sse(turn, init?.signal, first ? (endless ? new Promise(() => {}) : holdFirst) : undefined);
    }
    if (url.includes("/queue/inputs/")) {
      const turn = turns.find((t) => url.endsWith(t.submission));
      if (!turn) return json({}, 404);
      return json({ input: { state: turn.running ? "running" : turn.promptRow ? "completed" : "cancelled" } });
    }
    if (url.includes("/queue")) return json({ items: [] });
    if (url.includes("/inflight")) {
      const turn = latest();
      if (forgetful && !turn?.running) return json({ inflight: false });
      return json({
        inflight: turn?.running ?? false,
        turn_id: turn?.id,
        submission_id: turn?.submission,
        last_event_id: turn?.frames.length,
        prompt_id: turn?.promptRow,
        reply_stored: turn ? history.length > (turn.promptRow ?? Infinity) : undefined,
        history_mark: { last_id: history.length, rows: history.length, id_sum: 0 },
      });
    }
    if (url.includes("/stream")) {
      const turn = turns.find((t) => url.includes(`turn_id=${t.id}`));
      const held = holdReplay;
      holdReplay = undefined;
      return turn ? sse(turn, init?.signal, held) : json({}, 404);
    }
    if (url.includes("/turns/")) {
      const turn = turns.find((t) => url.endsWith(`/${t.id}`));
      const error = turn?.frames.find(([event]) => event === "turn.error")?.[1];
      return json(turn?.running ? { state: "running" } : error ? { state: "failed", detail: error } : { state: "completed" });
    }
    if (url.includes("/api/conversations/")) return json({ history, sent: unrecorded ? {} : sent() });
    return json({}, 404);
  });

  return {
    turns, history, posts, asked, sent, start, emit, answer, end, storePrompt,
    holdFirstUntil: (p: Promise<void>) => (holdFirst = p),
    // The next stream the tab comes back to stays open after its turn.
    holdReplayUntil: (p: Promise<void>) => (holdReplay = p),
    holdPostUntil: (p: Promise<void>, prompt = "second") => holdPost.set(prompt, p),
    neverCloseFirst: () => (endless = true),
    nameNoTurn: () => (unnamed = true),
    // It has no record of any send.
    forgetSends: () => (unrecorded = true),
    // Its events are gone as soon as a turn is over.
    forgetTurns: () => (forgetful = true),
    lose: (what: RegExp | null) => (lost = what),
    refuse: (what: RegExp, status: number) => (refused = { what, status }),
    serveAgain: () => (refused = undefined),
  };
}

const gate = () => {
  let open = () => {};
  const opened = new Promise<void>((resolve) => (open = resolve));
  return { opened, open: () => open() };
};
const settle = (ms = 0) => vi.advanceTimersByTimeAsync(ms);
// Every answer takes `ms(url)` to arrive.
const slowly = (ms: (url: string) => number) => {
  const answer = globalThis.fetch;
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const res = await answer(input, init);
    await new Promise((resolve) => setTimeout(resolve, ms(String(input))));
    return res;
  });
};

function setup(overrides: { refreshConversations?: () => Promise<void> } = {}) {
  const server = fakeServer();
  const reloads: string[] = [];
  let heldLoad: Promise<void> | undefined;
  const h = createTurnStreamHarness({ conversationId: CONV, overrides });
  h.deps.streamingConvsRef.current = h.streaming;
  h.deps.loadConversation = async (convId, options) => {
    reloads.push(convId);
    if (h.deps.attachedConvIdsRef.current.has(convId)) return;
    if (!(await fetch(`/api/conversations/${convId}`)).ok) throw new Error("Unable to load conversation.");
    const loaded = historyToMessages(server.history);
    h.deps.setConvMessages(convId, (before) => mergeReload(before, loaded, { adopt: options?.adopt, sent: parseSentInputs(server.sent()) }));
    options?.onApplied?.();
    const held = heldLoad;
    heldLoad = undefined;
    await held;
  };
  h.store.set(OTHER, [{ id: 900, role: "user", content: "another chat", state: "done" }]);
  const { result } = renderHook(() => useTurnStream(h.deps));
  const transcript = (conv = CONV) => (h.store.get(conv) ?? []).map((m: Message) => [m.role, m.content, m.state]);
  const submit = (text: string, opts?: Parameters<typeof result.current.submitPrompt>[1]) =>
    result.current.submitPrompt(text, opts);
  // The first turn's answer is on screen and over on the server, and the tab
  // has not let go of its stream.
  const firstAnswered = async () => {
    void submit("first");
    await settle();
    server.answer(server.turns[0], "one");
    server.end(server.turns[0]);
    await settle(300);
    expect(transcript()).toEqual([["user", "first", "done"], ["assistant", "one", expect.anything()]]);
    expect(h.streaming.has(CONV)).toBe(true);
  };
  // The next database read is applied, and does not return before `p`.
  const holdLoadUntil = (p: Promise<void>) => (heldLoad = p);
  return { server, h, reloads, holdLoadUntil, result, transcript, submit, firstAnswered };
}

const FIRST = [["user", "first", "done"], ["assistant", "one", "done"]];
const withSecond = (reply: string, state: string, prompt = "second") => [
  ...FIRST,
  ["user", prompt, "done"],
  ["assistant", reply, state],
];

beforeEach(() => vi.useFakeTimers());
afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("a message sent while the previous answer's stream is closing", () => {
  it("appears once the stream closes, streams, and frees the chat at its end", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    expect(await t.submit("second")).toBe(true);
    await settle(100);

    close.open();
    await settle();
    const [, second] = t.server.turns;
    t.server.emit(second, ["text.delta", { text: "tw" }]);
    await settle(300);
    expect(t.transcript()).toEqual(withSecond("tw", "streaming"));
    expect(t.h.streaming.has(CONV)).toBe(true);

    t.server.answer(second, "o");
    t.server.end(second);
    await settle(300);
    expect(t.transcript()).toEqual(withSecond("two", "done"));
    expect(t.h.streaming.has(CONV)).toBe(false);
    // Nothing keeps looking, and the rows on screen were never swapped.
    expect(t.reloads).toEqual([]);
    await settle(3_000);
    expect(vi.getTimerCount()).toBe(0);
  });

  for (const reattached of [false, true])
    it(`never goes idle in between (the tab had come back to the first turn: ${reattached})`, async () => {
      const t = setup();
      const close = gate();
      if (reattached) {
        t.server.start("first", "elsewhere");
        t.server.storePrompt(t.server.turns[0]);
        t.server.holdReplayUntil(close.opened);
        t.h.store.set(CONV, [{ id: 1, role: "user", content: "first", state: "done", dbId: 1 }]);
        void t.result.current.reattachToConv(CONV);
        await settle();
        t.server.answer(t.server.turns[0], "one");
        t.server.end(t.server.turns[0]);
        await settle(300);
      } else {
        t.server.holdFirstUntil(close.opened);
        await t.firstAnswered();
      }
      await t.submit("second");
      const idled = vi.spyOn(t.h.streaming, "delete");
      close.open();
      await settle(300);
      expect(t.transcript()).toHaveLength(4);
      expect(idled).not.toHaveBeenCalled();
    });

  it("leaves a stream that still delivers alone", async () => {
    const t = setup();
    t.server.neverCloseFirst();
    await t.firstAnswered();
    const stream = t.h.deps.abortControllersRef.current.get(CONV);
    void t.submit("second");
    await settle(1_000);
    t.h.deps.streamPulseRef.current.set(CONV, { at: Date.now(), seq: 1_000 });
    await settle(3_000);
    expect(stream?.signal.aborted).toBe(false);
  });

  it("appears when the stream closes before the server's answer arrives", async () => {
    const t = setup();
    const close = gate();
    const answered = gate();
    t.server.holdFirstUntil(close.opened);
    t.server.holdPostUntil(answered.opened);
    await t.firstAnswered();
    void t.submit("second");
    await settle();
    close.open();
    await settle(50);
    answered.open();
    await settle(300);
    expect(t.h.streaming.has(CONV)).toBe(true);
    t.server.answer(t.server.turns[1], "two");
    t.server.end(t.server.turns[1]);
    await settle(300);
    expect(t.transcript()).toEqual(withSecond("two", "done"));
    expect(t.h.streaming.has(CONV)).toBe(false);
  });

  it("appears although the stream never closes", async () => {
    const t = setup();
    t.server.neverCloseFirst();
    await t.firstAnswered();
    await t.submit("second");
    // Inside one grace window, with no tab return and no watchdog tick.
    await settle(3_000);
    t.server.answer(t.server.turns[1], "two");
    t.server.end(t.server.turns[1]);
    await settle(300);
    expect(t.transcript()).toEqual(withSecond("two", "done"));
    expect(t.h.streaming.has(CONV)).toBe(false);
  });

  it("appears on a later watchdog tick when the server could not be asked at first", async () => {
    const t = setup();
    t.server.neverCloseFirst();
    await t.firstAnswered();
    t.server.lose(/inflight/);
    await t.submit("second");
    await settle(10_000);
    expect(t.transcript()).toHaveLength(2);
    t.server.lose(null);
    void t.result.current.sweepStreamLiveness();
    await settle(3_000);
    expect(t.transcript()).toEqual(withSecond("", "thinking"));
  });

  it("appears although the work after the stream hangs", async () => {
    // The body is read to its end and the chat list's request is not answered.
    let hang = false;
    const t = setup({ refreshConversations: () => (hang ? new Promise(() => {}) : Promise.resolve()) });
    hang = true;
    await t.firstAnswered();
    await t.submit("second");
    await settle(3_000);
    expect(t.transcript()).toEqual(withSecond("", "thinking"));
    expect(t.h.streaming.has(CONV)).toBe(true);
  });

  it("settles a reply the closing stream left open before it shows the next turn", async () => {
    const t = setup();
    t.server.neverCloseFirst();
    void t.submit("first");
    await settle();
    // Its last events never reach the tab.
    const [first] = t.server.turns;
    t.server.storePrompt(first);
    t.server.history.push({ id: 2, role: "assistant", type: "text", content: { text: "one" } } as HistoryEntry);
    t.server.end(first);
    await settle();
    await t.submit("second");
    await settle(3_000);
    t.server.answer(t.server.turns[1], "two");
    t.server.end(t.server.turns[1]);
    await settle(300);
    expect(t.transcript()).toEqual(withSecond("two", "done"));
  });

  it("stays in its own chat when the person opens another one", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    await t.submit("second");
    t.h.deps.activeConversationIdRef.current = OTHER;
    close.open();
    await settle();
    t.server.answer(t.server.turns[1], "two");
    t.server.end(t.server.turns[1]);
    await settle(300);
    expect(t.transcript(OTHER)).toEqual([["user", "another chat", "done"]]);
    expect(t.transcript()).toEqual(withSecond("two", "done"));
    expect(t.h.deps.activeConversationIdRef.current).toBe(OTHER);
  });

  it("shows a turn that finished before the stream closed", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    await t.submit("second");
    t.server.answer(t.server.turns[1], "two");
    t.server.end(t.server.turns[1]);
    await settle(50);
    close.open();
    await settle(300);
    expect(t.transcript()).toEqual(withSecond("two", "done"));
    expect(t.h.streaming.has(CONV)).toBe(false);
  });

  it("shows a turn that failed before it stored its prompt", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    await t.submit("second");
    t.server.emit(t.server.turns[1], ["turn.error", { message: "no such model" }]);
    t.server.end(t.server.turns[1]);
    await settle(50);
    close.open();
    await settle(300);
    expect(t.transcript().slice(0, 3)).toEqual([...FIRST, ["user", "second", "done"]]);
    expect(t.h.store.get(CONV)?.at(-1)).toMatchObject({ role: "assistant", failed: true });
  });

  // The new message says what the one before it said.
  for (const ok of [true, false])
    it(`is found by its send when the response names no turn (the turn stored its prompt: ${ok})`, async () => {
      const t = setup();
      const close = gate();
      t.server.nameNoTurn();
      t.server.holdFirstUntil(close.opened);
      await t.firstAnswered();
      await t.submit("first");
      const [, second] = t.server.turns;
      if (!ok) {
        t.server.emit(second, ["turn.error", { message: "no such model" }]);
        t.server.end(second);
      }
      close.open();
      await settle(500);
      if (ok) {
        expect(t.transcript()).toEqual(withSecond("", "thinking", "first"));
        expect(t.h.streaming.has(CONV)).toBe(true);
        t.server.answer(second, "two");
        t.server.end(second);
        await settle(500);
      }
      expect(t.transcript()).toEqual(withSecond(ok ? "two" : expect.anything(), "done", "first"));
      expect(t.h.store.get(CONV)?.at(-1)?.failed ?? false).toBe(!ok);
      expect(t.h.streaming.has(CONV)).toBe(false);
    });

  // Neither answer changes, however often the server is asked.
  for (const [what, status] of [["deleted", 404], ["closed to us", 403]] as const)
    for (const named of [true, false])
      it(`ends when the chat is ${what} (the response named the turn: ${named})`, async () => {
        const t = setup();
        const close = gate();
        if (!named) t.server.nameNoTurn();
        t.server.holdFirstUntil(close.opened);
        await t.firstAnswered();
        await t.submit("second");
        t.server.refuse(/conversations/, status);
        close.open();
        await settle(60_000);
        expect(t.h.streaming.has(CONV)).toBe(false);
        expect(t.result.current.isRecoveringConv(CONV)).toBe(false);
        // The text is not lost with it.
        expect(t.transcript().slice(0, 3)).toEqual([...FIRST, ["user", "second", "done"]]);
        expect(unsentEnd(t.h.store.get(CONV) ?? [], 2)).toBe(4);
        expect(vi.getTimerCount()).toBe(0);
      });

  it("ends when the server names neither its turn nor its send", async () => {
    const t = setup();
    const close = gate();
    t.server.nameNoTurn();
    t.server.forgetSends();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    await t.submit("second");
    t.server.end(t.server.turns[1]);
    close.open();
    await settle(60_000);
    expect(t.h.streaming.has(CONV)).toBe(false);
    expect(t.transcript().slice(0, 3)).toEqual([...FIRST, ["user", "second", "done"]]);
    expect(vi.getTimerCount()).toBe(0);
  });

  // Recovery settles that reply first, and hands over at its end.
  describe("with an older reply still open", () => {
    // Its stream is about to be retired, so the hand-off finds it.
    const halfAnswered = async () => {
      const t = setup();
      t.server.neverCloseFirst();
      void t.submit("first");
      await settle();
      const [first] = t.server.turns;
      t.server.storePrompt(first);
      t.server.emit(first, ["text.delta", { text: "on" }]);
      t.server.history.push({ id: 2, role: "assistant", type: "text", content: { text: "one" } } as HistoryEntry);
      t.server.end(first);
      await settle(300);
      void t.submit("second");
      await settle(2_400);
      return t;
    };

    it("does not ask beside recovery", async () => {
      const t = await halfAnswered();
      t.server.lose(/conversations/);
      await settle(120_000);
      expect(t.result.current.isRecoveringConv(CONV)).toBe(true);
      expect(t.server.asked.filter((url) => url.includes("omit_history")).length).toBeLessThan(2);
      t.server.lose(null);
      t.server.answer(t.server.turns[1], "two");
      t.server.end(t.server.turns[1]);
      await settle(60_000);
      expect(t.transcript()).toEqual(withSecond("two", "done"));
      expect(t.h.streaming.has(CONV)).toBe(false);
    });

    it("does not idle the chat recovery has when the chat is closed to us", async () => {
      const t = await halfAnswered();
      t.server.refuse(/conversations/, 403);
      await settle(5_000);
      expect(t.result.current.isRecoveringConv(CONV)).toBe(true);
      expect(t.h.streaming.has(CONV)).toBe(true);
    });
  });

  it("shows no empty reply while its events cannot be had", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    await t.submit("second");
    t.server.refuse(/\/stream/, 502);
    close.open();
    await settle(300);
    expect(t.transcript()).toEqual(FIRST);
    expect(t.h.streaming.has(CONV)).toBe(true);
    t.server.serveAgain();
    await settle(5_000);
    expect(t.transcript()).toEqual(withSecond("", "thinking"));
  });

  it("leaves the quiet stream of a turn that still runs alone", async () => {
    const t = setup();
    const close = gate();
    const answered = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    t.server.holdPostUntil(answered.opened);
    void t.submit("second");
    close.open();
    await settle(300);
    t.server.answer(t.server.turns[1], "two");
    t.server.end(t.server.turns[1]);
    const other = t.server.start("a patrol's", "not-ours");
    t.server.storePrompt(other);
    void t.result.current.reattachToConv(CONV);
    await settle(300);
    const stream = t.h.deps.abortControllersRef.current.get(CONV);
    expect(stream).toBeDefined();
    answered.open();
    await settle(10_000);
    expect(stream?.signal.aborted).toBe(false);
    t.server.answer(other, "patrolled");
    t.server.end(other);
    await settle(5_000);
    expect(t.transcript()).toEqual([
      ...withSecond("two", "done"),
      ["user", "a patrol's", "done"],
      ["assistant", "patrolled", "done"],
    ]);
  });

  it("shows both of two messages when the server started each directly", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    await t.submit("second");
    t.server.answer(t.server.turns[1], "two");
    t.server.end(t.server.turns[1]);
    await t.submit("third");
    close.open();
    await settle(300);
    t.server.answer(t.server.turns[2], "three");
    t.server.end(t.server.turns[2]);
    await settle(300);
    expect(t.transcript()).toEqual([
      ...withSecond("two", "done"),
      ["user", "third", "done"],
      ["assistant", "three", "done"],
    ]);
    expect(t.h.streaming.has(CONV)).toBe(false);
    // Past the time limit of the database read, which outlives it.
    await settle(10_000);
    expect(vi.getTimerCount()).toBe(0);
  });

  it("shows both when the second ran from the queue before the stream closed", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    await t.submit("second");
    await t.submit("third");
    t.server.answer(t.server.turns[1], "two");
    t.server.end(t.server.turns[1]);
    const third = t.server.start("third", "from-the-queue");
    await settle(50);
    close.open();
    await settle(300);
    t.server.answer(third, "three");
    t.server.end(third);
    await settle(5_000);
    expect(t.transcript()).toEqual([
      ...withSecond("two", "done"),
      ["user", "third", "done"],
      ["assistant", "three", "done"],
    ]);
    expect(t.h.streaming.has(CONV)).toBe(false);
  });

  it("shows a queued message that ran before it first", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    void t.submit("first");
    await settle();
    const [first] = t.server.turns;
    t.server.emit(first, ["text.delta", { text: "o" }]);
    await t.submit("second");
    t.server.answer(first, "ne", "one");
    t.server.end(first);
    const second = t.server.start("second", "from-the-queue");
    t.server.answer(second, "two");
    t.server.end(second);
    await settle(50);
    await t.submit("third");
    close.open();
    await settle(300);
    expect(t.transcript()).toEqual([
      ...withSecond("two", "done"),
      ["user", "third", "done"],
      ["assistant", "", "thinking"],
    ]);
  });

  it("comes back until the server can be reached", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    await t.submit("second");
    t.server.lose(/conversations/);
    close.open();
    await settle(2_000);
    expect(t.h.streaming.has(CONV)).toBe(true);
    t.server.lose(null);
    t.server.answer(t.server.turns[1], "two");
    t.server.end(t.server.turns[1]);
    await settle(10_000);
    expect(t.transcript()).toEqual(withSecond("two", "done"));
    expect(t.h.streaming.has(CONV)).toBe(false);
  });

  it("is dropped by Stop, which shows what the server has", async () => {
    const t = setup();
    t.server.neverCloseFirst();
    await t.firstAnswered();
    await t.submit("second");
    t.server.storePrompt(t.server.turns[1]);
    t.server.end(t.server.turns[1]);
    t.result.current.cancelRecovery(CONV);
    await settle(20_000);
    expect(t.transcript()).toEqual([...FIRST, ["user", "second", "done"]]);
    expect(t.h.streaming.has(CONV)).toBe(false);
    await settle(3_000);
    expect(vi.getTimerCount()).toBe(0);
  });

  it("does not mark the finished answer stopped when Stop is pressed for the next turn", async () => {
    const t = setup();
    t.server.neverCloseFirst();
    await t.firstAnswered();
    await t.submit("second");
    t.h.deps.abortControllersRef.current.get(CONV)?.abort();
    await settle(300);
    expect(t.h.store.get(CONV)?.[1].cancelled).toBeFalsy();
    expect(t.transcript()).toEqual(withSecond("", "thinking"));
  });

  it("shows a card's answer the same way, and ends the card's hold", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    const onLanded = vi.fn();
    const onUnsent = vi.fn();
    expect(await t.submit("the card's answer", { fromCard: true, onLanded, onUnsent, stillHeld: () => true })).toBe(true);
    close.open();
    await settle();
    t.server.answer(t.server.turns[1], "two");
    t.server.end(t.server.turns[1]);
    await settle(5_000);
    expect(t.transcript()).toEqual(withSecond("two", "done", "the card's answer"));
    expect(onLanded).toHaveBeenCalledTimes(1);
    expect(onUnsent).not.toHaveBeenCalled();
  });
});

describe("a send whose answer was lost while the previous stream was closing", () => {
  it("is shown when the server says its turn is running", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    const original = globalThis.fetch;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const res = await original(input, init);
      if (String(input) === "/api/chat") throw new TypeError("Failed to fetch");
      return res;
    });
    expect(await t.submit("second")).toBe(true);
    t.server.answer(t.server.turns[1], "two");
    t.server.end(t.server.turns[1]);
    close.open();
    await settle(1_000);
    expect(t.transcript()).toEqual(withSecond("two", "done"));
    expect(t.h.streaming.has(CONV)).toBe(false);
  });
});

describe("a hand-off while something else has the chat", () => {
  // The first stream breaks at its very end, so recovery has the chat when the
  // second message is sent, and finds the reply settled by that send.
  for (const nudge of [false, true])
    for (const stored of [false, true])
      it(`is made by recovery that finds nothing left to do (tab return: ${nudge}, prompt stored: ${stored})`, async () => {
        const t = setup();
        void t.submit("first");
        await settle();
        const [first] = t.server.turns;
        t.server.storePrompt(first);
        t.server.emit(first, ["text.delta", { text: "one" }]);
        await settle(300);
        t.server.history.push({ id: 2, role: "assistant", type: "text", content: { text: "one" } } as HistoryEntry);
        slowly((url) => (url === "/api/chat" ? 0 : 50));
        first.cut = true;
        t.server.emit(first);
        await settle(10);
        t.server.end(first);
        void t.submit("second");
        await settle(1);
        const [, second] = t.server.turns;
        if (stored) t.server.storePrompt(second);
        await settle(900);
        if (nudge) t.result.current.nudgeRecovery(CONV);
        await settle(5_000);
        expect(t.transcript()).toEqual(withSecond("", "thinking"));
        expect(t.h.streaming.has(CONV)).toBe(true);
        t.server.answer(second, "two");
        t.server.end(second);
        await settle(5_000);
        expect(t.transcript()).toEqual(withSecond("two", "done"));
        expect(t.h.streaming.has(CONV)).toBe(false);
        expect(t.result.current.isRecoveringConv(CONV)).toBe(false);
      });

  // The hand-off reads the database for "second"; the follower a settled card
  // started looks for a running turn meanwhile.
  for (const late of [false, true])
    it(`is not overtaken by another path that finds its turn (the hand-off's answer is late: ${late})`, async () => {
      const t = setup();
      t.server.neverCloseFirst();
      await t.firstAnswered();
      let probes = -1;
      slowly((url) => {
        if (url === "/api/chat") return 0;
        return url.includes("/inflight") && probes >= 0 && ++probes === 2 && late ? 120 : 50;
      });
      void t.submit("second");
      await settle(1);
      t.server.answer(t.server.turns[1], "two");
      t.server.end(t.server.turns[1]);
      await settle(10);
      void t.submit("third");
      await settle(51);
      void t.result.current.followApprovalResume(CONV, 30_000);
      await settle(2_485);
      probes = 0;
      await settle(45);
      const [, , third] = t.server.turns;
      t.server.storePrompt(third);
      await settle(2_000);
      const all = (reply: string, state: string) => [
        ...withSecond("two", "done"),
        ["user", "third", "done"],
        ["assistant", reply, state],
      ];
      expect(t.transcript()).toEqual(all("", "thinking"));
      t.server.answer(third, "three");
      t.server.end(third);
      await settle(5_000);
      expect(t.transcript()).toEqual(all("three", "done"));
      expect(t.h.streaming.has(CONV)).toBe(false);
    });

  it("is made by an attach that came to nothing", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    const answered = gate();
    t.server.holdPostUntil(answered.opened);
    await t.firstAnswered();
    void t.submit("second");
    await settle();
    close.open();
    await settle(50);
    // The tab-return attach is asking when the server's answer to the send
    // arrives. Nothing else will let go of the chat after it.
    slowly((url) => (url.includes("/inflight") ? 100 : 0));
    void t.result.current.reattachToConv(CONV);
    await settle(10);
    answered.open();
    await settle(20);
    expect(t.transcript()).toEqual(FIRST);
    await settle(500);
    expect(t.transcript()).toEqual(withSecond("", "thinking"));
  });

  it("is left alone when another path shows its turn already", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    const answered = gate();
    t.server.holdPostUntil(answered.opened);
    await t.firstAnswered();
    void t.submit("second");
    await settle();
    close.open();
    await settle(50);
    void t.result.current.reattachToConv(CONV);
    await settle(50);
    expect(t.transcript()).toEqual(withSecond("", "thinking"));
    answered.open();
    await settle(50);
    expect(t.result.current.isRecoveringConv(CONV)).toBe(false);
    t.server.answer(t.server.turns[1], "two");
    t.server.end(t.server.turns[1]);
    await settle(5_000);
    expect(t.transcript()).toEqual(withSecond("two", "done"));
    expect(t.reloads).toEqual([]);
  });

  it("is made at once when the person returns to the tab", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    await t.submit("second");
    t.server.lose(/conversations/);
    close.open();
    await settle(120_000);
    t.server.lose(null);
    await settle(10);
    expect(t.transcript()).toEqual(FIRST);
    t.result.current.nudgeRecovery(CONV);
    await settle(10);
    expect(t.transcript()).toEqual(withSecond("", "thinking"));
  });

  it("waits for the chat's recovery when the database could not be read", async () => {
    const t = setup();
    void t.submit("first");
    await settle();
    const [first] = t.server.turns;
    t.server.storePrompt(first);
    t.server.lose(/conversations/);
    first.cut = true;
    t.server.emit(first);
    await settle(10);
    t.server.history.push({ id: 2, role: "assistant", type: "text", content: { text: "one" } } as HistoryEntry);
    t.server.end(first);
    void t.submit("second");
    await settle(100);
    const [, second] = t.server.turns;
    t.server.emit(second, ["turn.error", { message: "no such model" }]);
    t.server.end(second);
    t.server.lose(null);
    await settle(60_000);
    expect(t.transcript()).toEqual(withSecond("no such model", "done"));
    expect(t.h.streaming.has(CONV)).toBe(false);
  });

  it("shows what the database holds before it when recovery could not read that", async () => {
    const t = setup();
    void t.submit("first");
    await settle();
    const [first] = t.server.turns;
    t.server.storePrompt(first);
    t.server.lose(/conversations/);
    first.cut = true;
    t.server.emit(first);
    await settle(10);
    t.server.emit(first, ["turn.error", { message: "gone wrong" }]);
    t.server.end(first);
    const other = t.server.start("a patrol's", "not-ours");
    t.server.answer(other, "patrolled");
    t.server.end(other);
    void t.submit("second");
    await settle(100);
    t.server.lose(null);
    await settle(20_000);
    expect(t.transcript()).toEqual([
      ["user", "first", "done"],
      ["assistant", "gone wrong", "done"],
      ["user", "a patrol's", "done"],
      ["assistant", "patrolled", "done"],
      ["user", "second", "done"],
      ["assistant", "", "thinking"],
    ]);
  });

  for (const lost of ["inflight", "stream"])
    it(`is made by the chase of another turn (its ${lost} request is lost)`, async () => {
      const t = setup();
      void t.submit("first");
      await settle();
      const [first] = t.server.turns;
      t.server.lose(/conversations/);
      first.cut = true;
      t.server.emit(first);
      await settle(10);
      t.server.answer(first, "one");
      t.server.end(first);
      // Recovery settles the first reply and goes after the running turn, which
      // it cannot attach to.
      const other = t.server.start("a patrol's", "not-ours");
      const answer = globalThis.fetch;
      let asked = 0;
      vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
        if (String(input).includes(lost) && ++asked > (lost === "inflight" ? 1 : 0)) throw new TypeError("Failed to fetch");
        return answer(input, init);
      });
      t.server.lose(null);
      for (let i = 0; i < 100 && t.reloads.length === 0; i++) await settle(100);
      await settle(100);
      expect(t.transcript().slice(0, 2)).toEqual(FIRST);
      t.server.answer(other, "patrolled");
      t.server.end(other);
      void t.submit("second");
      await settle(10);
      vi.stubGlobal("fetch", answer);
      await settle(35_000);
      expect(t.transcript()).toEqual([
        ...FIRST,
        ["user", "a patrol's", "done"],
        ["assistant", "patrolled", "done"],
        ["user", "second", "done"],
        ["assistant", "", "thinking"],
      ]);
    });

  it("keeps the chat busy when the previous send gives up after it was shown", async () => {
    const t = setup();
    t.server.forgetTurns();
    void t.submit("first");
    await settle();
    const [first] = t.server.turns;
    t.server.answer(first, "one");
    first.frames.pop();
    t.server.end(first);
    // Its stream breaks, and the database read it then makes hangs.
    const read = gate();
    t.holdLoadUntil(read.opened);
    first.cut = true;
    t.server.emit(first);
    await settle(300);
    expect(t.transcript()).toEqual(FIRST);
    void t.submit("second");
    await settle(100);
    expect(t.transcript()).toEqual(withSecond("", "thinking"));
    read.open();
    await settle(500);
    expect(t.h.streaming.has(CONV)).toBe(true);
    expect(t.h.deps.attachedConvIdsRef.current.has(CONV)).toBe(true);
  });

  it("is dropped by Stop although its turn is being asked about", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    await t.submit("second");
    t.server.storePrompt(t.server.turns[1]);
    slowly((url) => (url.includes("/inflight") ? 100 : 0));
    close.open();
    await settle(50);
    t.result.current.cancelRecovery(CONV);
    await settle(500);
    expect(t.h.streaming.has(CONV)).toBe(false);
    expect(t.h.deps.attachedConvIdsRef.current.has(CONV)).toBe(false);
  });

  it("goes on to a message sent while its events were on their way", async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    await t.submit("second");
    slowly((url) => (url.includes("/stream") ? 100 : 0));
    close.open();
    await settle(50);
    t.server.answer(t.server.turns[1], "two");
    t.server.end(t.server.turns[1]);
    void t.submit("third");
    await settle(2_000);
    expect(t.transcript()).toEqual([
      ...withSecond("two", "done"),
      ["user", "third", "done"],
      ["assistant", "", "thinking"],
    ]);
  });
});

describe("a direct send whose turn failed before it stored its prompt", () => {
  const fail = (t: ReturnType<typeof setup>, n: number) => {
    t.server.emit(t.server.turns[n], ["turn.error", { message: "no such model" }]);
    t.server.end(t.server.turns[n]);
  };
  const failed = (prompt: string) => [
    ["user", prompt, "done"],
    ["assistant", "no such model", "done"],
  ];
  const closing = async () => {
    const t = setup();
    const close = gate();
    t.server.holdFirstUntil(close.opened);
    await t.firstAnswered();
    return { t, close };
  };

  for (const lost of [null, /omit_history/, /turns/])
    it(`stays as an unsent message above the next one (lost at first: ${lost})`, async () => {
      const { t, close } = await closing();
      await t.submit("second");
      fail(t, 1);
      await t.submit("third");
      t.server.lose(lost);
      close.open();
      await settle(300);
      t.server.answer(t.server.turns[2], "three");
      t.server.end(t.server.turns[2]);
      await settle(300);
      t.server.lose(null);
      await settle(10_000);
      const all = [...FIRST, ...failed("second"), ["user", "third", "done"], ["assistant", "three", "done"]];
      expect(t.transcript()).toEqual(all);
      // Retry sends it again (unsentEnd), and a reload keeps it.
      expect(unsentEnd(t.h.store.get(CONV) ?? [], 2)).toBe(4);
      await t.h.deps.loadConversation(CONV, { background: true });
      expect(t.transcript()).toEqual(all);
      expect(vi.getTimerCount()).toBe(0);
    });

  it("stays in its place among several", async () => {
    const { t, close } = await closing();
    await t.submit("second");
    fail(t, 1);
    await t.submit("third");
    t.server.answer(t.server.turns[2], "three");
    t.server.end(t.server.turns[2]);
    await t.submit("fourth");
    fail(t, 3);
    await t.submit("fifth");
    t.server.answer(t.server.turns[4], "five");
    t.server.end(t.server.turns[4]);
    close.open();
    await settle(5_000);
    expect(t.transcript()).toEqual([
      ...FIRST,
      ...failed("second"),
      ["user", "third", "done"],
      ["assistant", "three", "done"],
      ...failed("fourth"),
      ["user", "fifth", "done"],
      ["assistant", "five", "done"],
    ]);
  });

  // The person has said "go on" before: in an old turn, or in the one whose
  // stream is closing.
  for (const before of ["old", "last"])
    it(`stays above a later one whose text was in the chat before (in the ${before} turn)`, async () => {
      const t = setup();
      const close = gate();
      const prompts = before === "old" ? ["go on", "first"] : ["first", "go on"];
      t.server.answer(t.server.start(prompts[0], "elsewhere"), "one");
      t.server.end(t.server.turns[0]);
      await t.h.deps.loadConversation(CONV);
      t.server.holdFirstUntil(close.opened);
      void t.submit(prompts[1]);
      await settle();
      t.server.answer(t.server.turns[1], "two");
      t.server.end(t.server.turns[1]);
      await settle(300);
      await t.submit("try X");
      fail(t, 2);
      await t.submit("go on");
      fail(t, 3);
      await t.submit("third");
      close.open();
      await settle(2_000);
      t.server.answer(t.server.turns[4], "three");
      t.server.end(t.server.turns[4]);
      await settle(20_000);
      expect(t.transcript()).toEqual([
        ["user", prompts[0], "done"],
        ["assistant", "one", "done"],
        ["user", prompts[1], "done"],
        ["assistant", "two", "done"],
        ...failed("try X"),
        ...failed("go on"),
        ["user", "third", "done"],
        ["assistant", "three", "done"],
      ]);
    });

  it("stays when the server went on to somebody else's turn", async () => {
    const { t, close } = await closing();
    await t.submit("second");
    fail(t, 1);
    const other = t.server.start("a patrol's", "not-ours");
    t.server.storePrompt(other);
    close.open();
    await settle(2_000);
    t.server.answer(other, "patrolled");
    t.server.end(other);
    await settle(5_000);
    expect(t.transcript()).toEqual([
      ...FIRST,
      ...failed("second"),
      ["user", "a patrol's", "done"],
      ["assistant", "patrolled", "done"],
    ]);
  });

  it("stays when Stop is pressed for it", async () => {
    const { t, close } = await closing();
    await t.submit("second");
    t.result.current.cancelRecovery(CONV);
    close.open();
    await settle(100);
    // The server takes a moment to end it.
    t.server.end(t.server.turns[1]);
    await settle(10_000);
    expect(t.transcript().slice(0, 3)).toEqual([...FIRST, ["user", "second", "done"]]);
    expect(unsentEnd(t.h.store.get(CONV) ?? [], 2)).toBe(4);
    expect(t.h.streaming.has(CONV)).toBe(false);
  });
});

describe("two direct sends answered in the other order", () => {
  for (const closed of [false, true])
    for (const ok of [false, true])
      it(`shows both in the order they were sent (first stream closed: ${closed}, the older one ran: ${ok})`, async () => {
        const t = setup();
        const close = gate();
        const late = gate();
        t.server.holdFirstUntil(close.opened);
        t.server.holdPostUntil(late.opened, "second");
        await t.firstAnswered();
        void t.submit("second");
        await settle();
        const [, second] = t.server.turns;
        if (ok) t.server.answer(second, "two");
        else t.server.emit(second, ["turn.error", { message: "no such model" }]);
        t.server.end(second);
        await t.submit("third");
        if (closed) close.open();
        await settle(300);
        late.open();
        await settle(300);
        close.open();
        await settle(300);
        expect(t.transcript().slice(-2)).toEqual([["user", "third", "done"], ["assistant", "", "thinking"]]);
        // It is the later one's stream that is kept, and taken up again.
        const [, , third] = t.server.turns;
        t.server.storePrompt(third);
        third.evict = true;
        t.server.emit(third);
        await settle(300);
        t.server.emit(third, ["text.delta", { text: "th" }]);
        await settle(300);
        expect(t.transcript().at(-1)).toEqual(["assistant", "th", "streaming"]);
        t.server.answer(third, "ree", "three");
        t.server.end(third);
        await settle(5_000);
        expect(t.transcript()).toEqual([
          ...withSecond(ok ? "two" : "no such model", "done"),
          ["user", "third", "done"],
          ["assistant", "three", "done"],
        ]);
        expect(t.h.streaming.has(CONV)).toBe(false);
      });
});

describe("a reply whose stream was lost just as the next message was sent", () => {
  // A stored prompt and a reply half written, as after a reload of the page.
  const halfWritten = async () => {
    const t = setup();
    const first = t.server.start("first", "elsewhere");
    t.server.storePrompt(first);
    t.server.emit(first, ["text.delta", { text: "on" }]);
    t.h.store.set(CONV, [{ id: 1, role: "user", content: "first", state: "done", dbId: 1 }]);
    void t.result.current.reattachToConv(CONV);
    await settle(300);
    expect(t.transcript()).toEqual([FIRST[0], ["assistant", "on", "streaming"]]);
    return { t, first };
  };
  // It ends, and nobody here hears of it.
  const over = ({ t, first }: Awaited<ReturnType<typeof halfWritten>>) => {
    t.server.history.push({ id: 2, role: "assistant", type: "text", content: { text: "one" } } as HistoryEntry);
    t.server.end(first);
  };
  const finish = async ({ t, first }: Awaited<ReturnType<typeof halfWritten>>) => {
    // Recovery comes back by itself: nobody returns to the tab, no watchdog.
    expect(t.result.current.isRecoveringConv(CONV)).toBe(true);
    t.server.lose(null);
    t.server.answer(first, "e", "one");
    t.server.end(first);
    await settle(10_000);
    expect(t.transcript()).toEqual(FIRST);
    expect(t.h.streaming.has(CONV)).toBe(false);
  };
  // This socket delivers nothing more, and does not close.
  const goSilent = async (first: Turn) => {
    first.readers = [];
    first.frames.push(["text.delta", { text: "" }]);
    await settle(60_000);
  };

  it("goes to recovery when the server had dropped the stream and cannot be asked", async () => {
    const { t, first } = await halfWritten();
    first.evict = true;
    t.server.emit(first);
    await settle(10);
    t.server.lose(/inflight/);
    await settle(1_000);
    await finish({ t, first });
  });

  it("goes to recovery when the tab had given up a dead stream and the server cannot be asked", async () => {
    const { t, first } = await halfWritten();
    await goSilent(first);
    void t.result.current.checkStreamLiveness(CONV, { force: true });
    await settle(10);
    t.server.lose(/inflight/);
    await settle(3_000);
    await finish({ t, first });
  });

  // The next message's turn runs already, and the answer that says so has not
  // come. The reply is looked for again, and the server names the new turn.
  const notWrittenInto = async (t: Awaited<ReturnType<typeof halfWritten>>["t"], answered: ReturnType<typeof gate>) => {
    await settle(5_000);
    answered.open();
    await settle(5_000);
    const [, second] = t.server.turns;
    t.server.answer(second, "two");
    t.server.end(second);
    await settle(20_000);
    expect(t.transcript()).toEqual(withSecond("two", "done"));
    expect(t.h.streaming.has(CONV)).toBe(false);
  };
  const sendUnanswered = (t: Awaited<ReturnType<typeof halfWritten>>["t"]) => {
    const answered = gate();
    t.server.holdPostUntil(answered.opened);
    void t.submit("second");
    return answered;
  };

  it("does not take the new turn's answer when the server had dropped the stream", async () => {
    const { t, first } = await halfWritten();
    first.evict = true;
    t.server.emit(first);
    await settle(10);
    over({ t, first });
    await notWrittenInto(t, sendUnanswered(t));
  });

  it("does not take the new turn's answer when the tab gives up a dead stream", async () => {
    const { t, first } = await halfWritten();
    await goSilent(first);
    void t.result.current.checkStreamLiveness(CONV, { force: true });
    await settle(10);
    over({ t, first });
    await notWrittenInto(t, sendUnanswered(t));
  });

  it("does not take the new turn's answer when the send's own stream broke", async () => {
    const t = setup();
    void t.submit("first");
    await settle();
    const [first] = t.server.turns;
    t.server.storePrompt(first);
    slowly((url) => (url.includes("/inflight") ? 50 : 0));
    first.cut = true;
    t.server.emit(first);
    await settle(20);
    over({ t, first });
    await notWrittenInto(t, sendUnanswered(t));
  });

  // The reply's prompt came with a reload, so it names no send.
  it("does not take the new turn's answer when the person returns to the tab", async () => {
    const { t, first } = await halfWritten();
    t.server.lose(/inflight/);
    first.evict = true;
    t.server.emit(first);
    await settle(10);
    t.result.current.cancelRecovery(CONV);
    t.h.store.set(CONV, [
      { id: 1, role: "user", content: "first", state: "done", dbId: 1 },
      { id: 2, role: "assistant", content: "on", state: "streaming", madeHere: true },
    ]);
    t.server.lose(null);
    over({ t, first });
    const answered = sendUnanswered(t);
    await settle();
    t.server.storePrompt(t.server.turns[1]);
    void t.result.current.followOpenReply(CONV);
    await notWrittenInto(t, answered);
  });

  it("does not take the new turn's answer while recovery is settling it", async () => {
    const { t, first } = await halfWritten();
    first.evict = true;
    t.server.emit(first);
    await settle(10);
    t.server.lose(/inflight/);
    await settle(200);
    expect(t.result.current.isRecoveringConv(CONV)).toBe(true);
    t.server.lose(null);
    over({ t, first });
    slowly((url) => (url === "/api/chat" ? 0 : url.includes("/inflight") ? 20 : 100));
    void t.submit("second");
    await settle(1);
    void t.result.current.reattachToConv(CONV);
    await settle(1_000);
    expect(t.transcript()).toEqual(withSecond("", "thinking"));
    await notWrittenInto(t, gate());
  });
});
