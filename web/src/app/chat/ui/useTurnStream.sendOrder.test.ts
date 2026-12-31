import { renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { historyToMessages, type HistoryEntry, type Message } from "./history";
import { mergeReload, parseSentInputs } from "./tabOnly";
import { createTurnStreamHarness } from "./turnStreamTestHarness";
import { useTurnStream } from "./useTurnStream";

// Several messages in quick succession, in many random orders: how long each
// request, each turn and each closing stream takes, and which other path (the
// watchdog, a tab return, a settled card) looks at the chat meanwhile, all come
// from a seed. Whatever the order, every message and every answer is on screen
// once at the end and the chat is idle. A failure names the seed; run that one
// alone to see it again.

const CONV = "conv-1";
const SEEDS = 40;

type Faults = {
  // Chance that a turn fails before it stores its prompt.
  fail?: number;
  // Chance that a stream breaks just before the turn's last event.
  cut?: number;
  // Chance that a request other than a send gets no answer.
  loss?: number;
};
const faults: Record<string, Faults> = {
  "nothing goes wrong": {},
  "turns fail before they store their prompt": { fail: 0.3 },
  "streams break at their end": { cut: 0.3 },
  "requests are lost": { loss: 0.15, cut: 0.2 },
};

function random(seed: number): () => number {
  let a = seed;
  return () => {
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}
const sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));

type Queued = { id: string; submission: string; prompt: string; state: string; turnId: string };
type Turn = {
  id: string;
  submission: string;
  prompt: string;
  events: Array<[string, unknown]>;
  running: boolean;
  outcome: "running" | "completed" | "failed";
  promptRow?: number;
  reply?: string;
  wake: Array<() => void>;
};

// A server with one conversation, as fleet's is: one turn at a time, sends
// queued behind it, and a queued send whose turn stored nothing queued again.
function server(next: () => number, { fail = 0, cut = 0, loss = 0 }: Faults) {
  const turns: Turn[] = [];
  const queue: Queued[] = [];
  const history: HistoryEntry[] = [];
  let calm = false;
  const chance = (p: number) => next() < p && !calm;
  const wake = (turn: Turn) => turn.wake.splice(0).forEach((go) => go());
  const store = (role: string, text: string) =>
    history.push({ id: history.length + 1, role, type: "text", content: { text } } as HistoryEntry);

  const start = (prompt: string, submission: string, row?: Queued): Turn => {
    const id = `t${turns.length + 1}`;
    const turn: Turn = {
      id, submission, prompt, running: true, outcome: "running", wake: [],
      events: [["turn.started", { turn_id: id }], ["user.message", { text: prompt }]],
    };
    turns.push(turn);
    const emit = (event: string, data: unknown) => {
      turn.events.push([event, data]);
      wake(turn);
    };
    void (async () => {
      await sleep(next() * 100);
      if (chance(fail)) {
        turn.outcome = "failed";
        emit("turn.error", { message: "bad" });
      } else {
        turn.promptRow = store("user", prompt);
        let reply = "";
        for (let left = Math.floor(next() * 4); left >= 0; left--) {
          await sleep(next() * 300);
          reply += `${prompt}.${left} `;
          emit("text.delta", { text: `${prompt}.${left} ` });
        }
        store("assistant", reply);
        turn.reply = reply;
        turn.outcome = "completed";
        emit("turn.completed", { cost_usd: 0, duration_ms: 1 });
      }
      await sleep(next() * 60);
      turn.running = false;
      if (row) row.state = turn.promptRow ? "completed" : "queued";
      wake(turn);
      await sleep(next() * 20);
      const waiting = queue.find((q) => q.state === "queued");
      if (!waiting || turns.at(-1)?.running) return;
      waiting.state = "running";
      waiting.turnId = start(waiting.prompt, waiting.submission, waiting).id;
    })();
    return turn;
  };

  const stream = (turn: Turn, signal: AbortSignal | null | undefined, from: number) => {
    let at = from;
    // A stream closes a while after its turn is over, or not at all.
    const lingers = next() < 0.25 ? 40_000 : next() * 1_500;
    const breaks = chance(cut);
    const aborted = new Promise<void>((resolve) => signal?.addEventListener("abort", () => resolve()));
    return new ReadableStream<Uint8Array>({
      start: (c) => void aborted.then(() => c.error(new DOMException("aborted", "AbortError"))).catch(() => {}),
      async pull(c) {
        while (at >= turn.events.length) {
          if (turn.running) await new Promise<void>((resolve) => turn.wake.push(resolve));
          else {
            if (!calm) await Promise.race([sleep(lingers), aborted]);
            if (!signal?.aborted) c.close();
            return;
          }
        }
        if (signal?.aborted) return;
        const [event, data] = turn.events[at];
        if (breaks && !calm && /completed|error/.test(event)) {
          c.error(new TypeError("network error"));
          return;
        }
        at += 1;
        c.enqueue(new TextEncoder().encode(`id: ${at}\nevent: ${event}\ndata: ${JSON.stringify(data)}\n\n`));
      },
    });
  };

  const stateOf = (submission: string) => {
    const turn = turns.findLast((t) => t.submission === submission);
    const row = queue.find((q) => q.submission === submission);
    if (row && !turn?.promptRow) return { state: row.state };
    if (!turn) return undefined;
    return { state: turn.running ? "running" : turn.promptRow ? "completed" : "cancelled", message_id: turn.promptRow, turn_id: turn.id };
  };
  const answer = (url: string, init?: RequestInit): Response => {
    const json = (body: unknown, status = 200) =>
      new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });
    const sse = (turn: Turn, from = 0) =>
      new Response(stream(turn, init?.signal, from), {
        headers: { "content-type": "text/event-stream", "X-Fleet-Turn-Id": turn.id },
      });
    const last = turns.at(-1);
    if (url === "/api/chat") {
      const { message, submission_id } = JSON.parse(String(init?.body)) as { message: string; submission_id: string };
      if (!last?.running && !queue.some((q) => q.state === "queued")) return sse(start(message, submission_id));
      queue.push({ id: `q${queue.length}`, submission: submission_id, prompt: message, state: "queued", turnId: "" });
      return json({ queued: true, input: { state: "queued" } }, 202);
    }
    if (url.includes("/queue/inputs/")) {
      const input = stateOf(url.split("/").at(-1) ?? "");
      return input ? json({ input }) : json({}, 404);
    }
    if (url.includes("/queue"))
      return json({
        items: queue
          .filter((q) => q.state === "queued" || q.state === "running")
          .map((q) => ({ id: q.id, state: q.state, submission_id: q.submission, turn_id: q.turnId })),
      });
    if (url.includes("/inflight"))
      return json({
        inflight: last?.running ?? false,
        turn_id: last?.id,
        submission_id: last?.submission,
        last_event_id: last?.events.length,
        prompt_id: last?.promptRow,
        reply_stored: last?.reply !== undefined,
        history_mark: { last_id: history.length, rows: history.length, id_sum: 0 },
      });
    if (url.includes("/stream")) {
      const seen = Number(new Headers(init?.headers).get("Last-Event-ID") ?? 0);
      return last && url.endsWith(`turn_id=${last.id}`) ? sse(last, seen) : json({}, 404);
    }
    if (url.includes("/turns/")) {
      const turn = turns.find((t) => url.endsWith(`/${t.id}`));
      return turn ? json({ state: turn.outcome, detail: { message: "bad" } }) : json({}, 404);
    }
    const sent = Object.fromEntries(
      new URL(url, "http://fleet").searchParams.getAll("sent").flatMap((id) => (stateOf(id) ? [[id, stateOf(id)]] : [])),
    );
    return json({ history, sent });
  };
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    await sleep(next() * 60);
    if (url !== "/api/chat" && chance(loss)) {
      await sleep(next() * 200);
      throw new TypeError("Failed to fetch");
    }
    const response = answer(url, init);
    await sleep(next() * (url === "/api/chat" ? 60 : 200));
    if (init?.signal?.aborted) throw new DOMException("aborted", "AbortError");
    return response;
  });
  return { turns, queue, history, calmDown: () => (calm = true) };
}

function tab() {
  const h = createTurnStreamHarness({ conversationId: CONV });
  h.deps.streamingConvsRef.current = h.streaming;
  // What the chat page's loadConversation does with the transcript.
  h.deps.loadConversation = async (convId, options) => {
    const attached = () => h.deps.attachedConvIdsRef.current.has(convId);
    if (attached() || (!options?.adopt && hook.current.isRecoveringConv(convId))) return;
    const token = hook.current.recoveryToken(convId);
    const asked = (h.store.get(convId) ?? []).flatMap((m) => (m.sentAs && m.dbId === undefined ? [`sent=${m.sentAs}`] : []));
    const res = await fetch(`/api/conversations/${convId}?${asked.join("&")}`, { signal: options?.signal });
    const body = (await res.json()) as { history: HistoryEntry[]; sent: unknown };
    if (attached() || hook.current.recoveryToken(convId) !== token) return;
    h.deps.setConvMessages(convId, (before) =>
      mergeReload(before, historyToMessages(body.history), { adopt: options?.adopt, sent: parseSentInputs(body.sent) }),
    );
    options?.onApplied?.();
    if (!options?.adopt) void hook.current.followOpenReply(convId);
  };
  const { result: hook, unmount } = renderHook(() => useTurnStream(h.deps));
  return { h, hook, unmount };
}

// One run: 3 to 5 sends, each while the one before may be anywhere from just
// taken to long over, then a calm minute or three.
async function run(seed: number, what: Faults) {
  const next = random(seed);
  const s = server(next, what);
  const { h, hook, unmount } = tab();
  const messages = () => h.store.get(CONV) ?? [];
  let twice = false;
  const look = () => {
    const prompts = messages().filter((m) => m.role === "user").map((m) => m.content);
    if (new Set(prompts).size < prompts.length) twice = true;
  };
  const step = async (ms: number) => {
    await vi.advanceTimersByTimeAsync(ms);
    look();
  };
  for (let n = 3 + Math.floor(next() * 3), i = 0; i < n; i++) {
    void hook.current.submitPrompt(`m${i}`);
    await step(5);
    for (let left = next() * 2_500; left > 0; left -= 20) {
      await step(20);
      if (!s.turns.at(-1)?.running && next() < 0.3) break;
      if (next() < 0.01) {
        void hook.current.sweepStreamLiveness({ force: true });
        if (hook.current.isRecoveringConv(CONV)) hook.current.nudgeRecovery(CONV);
      }
      if (next() < 0.01) void hook.current.followOpenReply(CONV);
      if (next() < 0.005) void hook.current.followApprovalResume(CONV, 30_000);
    }
  }
  s.calmDown();
  for (let i = 0; i < 12; i++) {
    await step(15_000);
    void hook.current.sweepStreamLiveness();
  }
  // A message and what is under it. An unsent one has no fixed place among
  // stored ones a reload brings (tabOnly.ts), so only the sets are compared
  // when turns fail.
  const shown = messages().reduce<string[]>((out, m: Message) => {
    if (m.role === "user") out.push(`${m.content}:`);
    else out[out.length - 1] += m.failed ? " failed" : ` ${m.content}`;
    return out;
  }, []);
  const expected = s.turns
    .filter((t) => t.promptRow || !s.queue.some((q) => q.submission === t.submission))
    .map((t) => `${t.prompt}: ${t.promptRow ? t.reply : "failed"}`);
  if (what.fail) [shown, expected].forEach((list) => list.sort());
  const state = {
    seed, shown, twice,
    busy: h.streaming.has(CONV),
    recovering: hook.current.isRecoveringConv(CONV),
  };
  unmount();
  vi.clearAllTimers();
  return { state, wanted: { seed, shown: expected, twice: false, busy: false, recovering: false } };
}

beforeEach(() => vi.useFakeTimers());
afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("messages sent in quick succession, in random orders", () => {
  for (const [name, what] of Object.entries(faults))
    it(`are each on screen once with their answer when ${name}`, async () => {
      const wrong = [];
      for (let seed = 1; seed <= SEEDS; seed++) {
        const { state, wanted } = await run(seed, what);
        if (JSON.stringify(state) !== JSON.stringify(wanted)) wrong.push({ state, wanted });
      }
      expect(wrong).toEqual([]);
    }, 60_000);
});
