import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { createTurnStreamHarness } from "./turnStreamTestHarness";
import { useTurnStream } from "./useTurnStream";

// The live snapshot and "finish with what you have" (docs/LIVE-TURN-BAR.md),
// through the real hook: a turn the browser reattaches to.
const CONV = "11111111-1111-4111-8111-111111111111";
const sse = (event: string, data: unknown, id?: number) =>
  `event: ${event}\n${id === undefined ? "" : `id: ${id}\n`}data: ${JSON.stringify(data)}\n\n`;

// how: "send" posts a new message, so the turn has no id until turn.started;
// "reattach" follows a running turn that /inflight names.
function openTurn(finishStatus: number | "offline", how: "reattach" | "send" = "reattach") {
  const h = createTurnStreamHarness({ conversationId: CONV });
  let push: (chunk: string) => void = () => {};
  let end: () => void = () => {};
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      push = (chunk) => c.enqueue(new TextEncoder().encode(chunk));
      end = () => c.close();
    },
  });
  const finishes: unknown[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (url.endsWith("/finish")) {
      finishes.push(JSON.parse(String(init?.body)));
      if (finishStatus === "offline") throw new TypeError("offline");
      return new Response("{}", { status: finishStatus });
    }
    if (url.includes("/inflight")) {
      return Response.json({ running: true, turn_id: "turn-1", last_event_id: 0 });
    }
    if (url.includes("/stream") || url.endsWith("/api/chat")) {
      return new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } });
    }
    return Response.json({ items: [] });
  });
  const { result } = renderHook(() => useTurnStream(h.deps));
  let attached: Promise<unknown> = Promise.resolve();
  act(() => {
    attached = how === "send" ? result.current.submitPrompt("go") : result.current.reattachToConv(CONV);
  });
  return { result, finishes, attached, push: (c: string) => act(async () => push(c)), end: () => act(async () => end()) };
}

afterEach(() => vi.unstubAllGlobals());

describe("the running turn's live snapshot", () => {
  it("keeps the newest, survives a late id, and goes when the turn ends", async () => {
    const t = openTurn(200);
    await t.push(sse("turn.started", { turn_id: "turn-1" }, 1));
    await t.push(sse("text.delta", { text: "hi" }, 2));
    await t.push(sse("turn.progress", { tool_calls: 1, cost_usd: 0.5 }) + sse("turn.progress", { tool_calls: 2, cost_usd: 1.5 }));
    await waitFor(() => expect(t.result.current.liveTurns.get(CONV)?.progress).toMatchObject({ toolCalls: 2, costUsd: 1.5 }));

    await act(() => t.result.current.finishTurn(CONV));
    expect(t.finishes).toEqual([{ turn_id: "turn-1" }]);
    // A frame sent before the server took the request does not undo the click.
    await t.push(sse("turn.progress", { tool_calls: 3, finishing: false }));
    expect(t.result.current.liveTurns.get(CONV)).toMatchObject({ finishing: true, finishFailed: false });

    await t.push(sse("turn.completed", { cost_usd: 2 }, 3));
    await waitFor(() => expect(t.result.current.liveTurns.has(CONV)).toBe(false));
    await t.end();
    await t.attached;
  });

  // An unnamed request would finish whichever turn is running when it lands,
  // which may be the next queued one.
  it("asks nothing until turn.started names the turn, then names it", async () => {
    const t = openTurn(200, "send");
    await t.push(sse("conversation", { id: CONV, title: "t", persona: "victoria" }, 1));
    await act(() => t.result.current.finishTurn(CONV));
    expect(t.finishes).toEqual([]);
    expect(t.result.current.liveTurns.get(CONV)?.finishing ?? false).toBe(false);

    await t.push(sse("turn.started", { turn_id: "turn-1" }, 2));
    // The agent's own turn.started has no id and must not forget it.
    await t.push(sse("turn.started", { persona: "victoria" }, 3));
    await waitFor(() => expect(t.result.current.liveTurns.get(CONV)?.turnId).toBe("turn-1"));
    await act(() => t.result.current.finishTurn(CONV));
    expect(t.finishes).toEqual([{ turn_id: "turn-1" }]);

    await t.push(sse("turn.completed", {}, 4));
    await act(() => t.result.current.finishTurn(CONV));
    expect(t.finishes).toHaveLength(1);
    await t.end();
    await act(async () => void (await t.attached));
  });

  it.each([
    ["offline", true],
    [500, true],
    [409, false],
  ] as const)("a request answered %s: offered again, said to have failed: %s", async (status, failed) => {
    const t = openTurn(status);
    await t.push(sse("turn.started", { turn_id: "turn-1" }, 1));
    await act(() => t.result.current.finishTurn(CONV));
    expect(t.result.current.liveTurns.get(CONV)).toMatchObject({ finishing: false, finishFailed: failed });
    await t.push(sse("turn.completed", {}, 2));
    await t.end();
    await t.attached;
  });
});
