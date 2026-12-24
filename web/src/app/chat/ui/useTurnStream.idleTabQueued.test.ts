import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { HistoryEntry, Message } from "./history";
import { useTurnStream } from "./useTurnStream";
import { closedStream, createTurnStreamHarness } from "./turnStreamTestHarness";

// A tab that thinks the conversation is idle sends a message, and the server
// queues it (202 JSON) behind a turn another tab, a teammate or a patrol is
// running. The tab has to put the queued message and its reply on screen once
// they run, and must not let go of a stream another path attached meanwhile.

const CONV = "conv-q";

const sse = (id: number, event: string, data: unknown) =>
  `id: ${id}\nevent: ${event}\ndata: ${JSON.stringify(data)}\n\n`;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

const queuedAck = () =>
  json(
    {
      queued: true,
      input: { id: "q2", client_input_id: "c-q2", mode: "queued", state: "queued", position: 1 },
      conversation_id: CONV,
    },
    202,
  );

// A claimed row names the turn it runs in (claimed rows only).
const row = (state: string) => ({
  id: "q2",
  client_input_id: "c-q2",
  mode: "queued",
  state,
  position: 1,
  message_preview: "and the totals",
  has_attachments: false,
  turn_id: state === "queued" ? "" : "t2",
});

const initial = (): Message[] => [
  { id: 1, role: "user", content: "run the analysis", state: "done" },
  { id: 2, role: "assistant", content: "Here is the analysis.", state: "done" },
];

// Postgres once both turns have run: Turn 1 (someone else's) and the queued
// message's own turn.
const persisted = (): HistoryEntry[] => [
  { role: "user", type: "text", content: { text: "run the analysis" } },
  { role: "assistant", type: "text", content: { text: "Here is the analysis." } },
  { role: "user", type: "text", content: { text: "rerun it for March" } },
  { role: "assistant", type: "text", content: { text: "March is done." } },
  { role: "user", type: "text", content: { text: "and the totals" } },
  { role: "assistant", type: "text", content: { text: "Totals: 42." } },
];

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("an idle tab's message queued behind someone else's turn", () => {
  // The drain follower's first snapshot lists the queued row, so it attaches
  // to what is running: Turn 1, not the queued message's turn. That turn
  // drains and finishes while Turn 1 is still on its way to the screen, so
  // the next snapshot is empty. Streaming Turn 1 showed nothing of the
  // queued message: the transcript must still be reloaded. The snapshot can
  // list the row as already "running" too: the server claims it as Turn 1
  // ends, before its own turn registers, while /inflight still names Turn 1.
  it.each(["queued", "running"])(
    "reloads the transcript when the %s row's turn finished while the follower streamed the one before it",
    async (state) => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: initial(), persisted: persisted() });
    let turn1Streamed = false;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url === "/api/chat") return queuedAck();
        if (url.includes("/queue")) return json({ items: turn1Streamed ? [] : [row(state)] });
        if (url.includes("/inflight")) return json(turn1Streamed ? { inflight: false } : { inflight: true, turn_id: "t1" });
        if (url.includes("/stream")) {
          turn1Streamed = true;
          return new Response(
            closedStream([
              sse(1, "turn.started", { turn_id: "t1" }),
              sse(2, "user.message", { text: "rerun it for March" }),
              sse(3, "text.delta", { text: "March is done." }),
              sse(4, "turn.completed", {}),
            ]),
            { status: 200, headers: { "content-type": "text/event-stream" } },
          );
        }
        if (url.includes("/api/conversations/")) return json({ history: persisted() });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    await act(async () => {
      expect(await result.current.submitPrompt("and the totals")).toBe(true);
    });
    await vi.waitFor(() => expect(turn1Streamed).toBe(true), { timeout: 5000, interval: 10 });
    await vi.waitFor(() => expect(h.loadConversationCalls).toContain(CONV), { timeout: 5000, interval: 10 });
    expect((h.store.get(CONV) ?? []).map((m) => m.content)).toContain("Totals: 42.");
    },
  );

  // While the tab is still refreshing the conversation list after the ack, a
  // focus or visibility reattach (or the patrol poller) attaches to the
  // running Turn 1. The send's own cleanup must leave that stream alone: it
  // gave the conversation up the moment the server queued the message.
  it("leaves a stream attached during the post-ack refresh attached, and the chat busy", async () => {
    let releaseRefresh: () => void = () => {};
    const refreshGate = new Promise<void>((resolve) => (releaseRefresh = resolve));
    let refreshes = 0;
    const h = createTurnStreamHarness({
      conversationId: CONV,
      initial: initial(),
      persisted: persisted(),
      overrides: {
        refreshConversations: async () => {
          refreshes += 1;
          await refreshGate;
        },
      },
    });
    const encoder = new TextEncoder();
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url === "/api/chat") return queuedAck();
        if (url.includes("/queue")) return json({ items: [row("queued")] });
        if (url.includes("/inflight")) return json({ inflight: true, turn_id: "t1" });
        if (url.includes("/stream")) {
          // Turn 1 is still generating: the stream stays open.
          const signal = init?.signal;
          const body = new ReadableStream<Uint8Array>({
            start(controller) {
              controller.enqueue(encoder.encode(sse(1, "turn.started", { turn_id: "t1" })));
              signal?.addEventListener("abort", () => controller.error(new DOMException("aborted", "AbortError")));
            },
          });
          return new Response(body, { status: 200, headers: { "content-type": "text/event-stream" } });
        }
        if (url.includes("/api/conversations/")) return json({ history: persisted() });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result, unmount } = renderHook(() => useTurnStream(h.deps));
    let sending: Promise<boolean> | undefined;
    act(() => {
      sending = result.current.submitPrompt("and the totals");
    });
    await vi.waitFor(() => expect(refreshes).toBeGreaterThan(0), { timeout: 5000, interval: 10 });
    // The tab regains focus: its reattach claims the running turn.
    let attached = false;
    void act(async () => {
      attached = await result.current.reattachToConv(CONV);
    });
    await vi.waitFor(() => expect(h.deps.attachedConvIdsRef.current.has(CONV)).toBe(true), { timeout: 5000, interval: 10 });
    await act(async () => {
      releaseRefresh();
      expect(await sending).toBe(true);
    });
    expect(h.deps.attachedConvIdsRef.current.has(CONV)).toBe(true);
    expect(h.streaming.has(CONV)).toBe(true);
    void attached;
    unmount();
  });
});
