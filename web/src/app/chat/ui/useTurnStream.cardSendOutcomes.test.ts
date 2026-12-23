import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { buildSubmissionMessage, retryHoldPending } from "./genui/model";
import type { HistoryEntry, Message } from "./history";
import { useTurnStream } from "./useTurnStream";
import { closedStream, createTurnStreamHarness } from "./turnStreamTestHarness";

// What the chat tells a card about a send it could not simply watch stream
// to the end: one whose response was lost, one the server queued, one that
// landed while the page held only part of the history.

const CONV = "conv-o";

const sse = (id: number, event: string, data: unknown) =>
  `id: ${id}\nevent: ${event}\ndata: ${JSON.stringify(data)}\n\n`;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

const answer = buildSubmissionMessage("pw", "go", { user: "ann", password: "hunter3" });
const stored = buildSubmissionMessage("pw", "go", { password: "$secret:password", user: "ann" });

const prior = (): Message[] => [
  { id: 1, role: "user", content: "connect the portal", state: "done", dbId: 10 },
  { id: 2, role: "assistant", content: "Fill in the card.", state: "done", dbId: 11 },
];

const priorHistory = (): HistoryEntry[] => [
  { id: 10, role: "user", type: "text", content: { text: "connect the portal" } },
  { id: 11, role: "assistant", type: "text", content: { text: "Fill in the card." } },
];

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("a card send whose response was lost", () => {
  // A turn was running, so the answer went to the queue, and the response
  // never came back. By the time the chat asks, the answer has already run:
  // its row is gone and its stored copy is in the history. There is nothing
  // left to watch, so the card must not be told the send is held.
  it("is not held when the server already stored it", async () => {
    const persisted: HistoryEntry[] = [
      ...priorHistory(),
      { id: 12, role: "user", type: "text", content: { text: stored } },
      { id: 13, role: "assistant", type: "text", content: { text: "Connected." } },
    ];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted });
    h.deps.streamingConvsRef.current.add(CONV);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url === "/api/chat") throw new TypeError("network error");
        if (url.includes("/queue")) return json({ items: [] });
        if (url.includes("/api/conversations/")) return json({ history: persisted });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onHeld = vi.fn();
    let sent: boolean | undefined;
    await act(async () => {
      sent = await result.current.submitPrompt(answer, { fromCard: true, onUnsent: vi.fn(), onHeld });
    });
    expect(sent).toBe(true);
    expect(onHeld).not.toHaveBeenCalled();
    // It ran unseen: the transcript is reloaded to show it.
    await vi.waitFor(() => expect(h.loadConversationCalls).toContain(CONV), { timeout: 2000, interval: 10 });
  });

  // No turn was running here, but another tab's turn was: the server queued
  // the answer behind it, and the response was lost. The queue holds its row,
  // so the card must hold it, watched, not take it as already run.
  it("is held and watched when the server queued it behind another turn", async () => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    let ours = "";
    let stillQueued = true;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url === "/api/chat") {
          ours = (JSON.parse(String(init?.body)) as { submission_id?: string }).submission_id ?? "";
          throw new TypeError("network error");
        }
        if (url.includes("/inflight")) return json({ inflight: true, turn_id: "t-other", submission_id: "sub-other" });
        if (url.includes("/queue")) {
          return json({
            items: !stillQueued ? [] : [
              {
                id: "q2",
                client_input_id: "c-q2",
                mode: "queued",
                state: "queued",
                position: 1,
                message_preview: "[UI submission]",
                has_attachments: false,
                submission_id: ours,
              },
            ],
          });
        }
        if (url.includes("/api/conversations/")) return json({ history: priorHistory() });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onHeld = vi.fn();
    const onLanded = vi.fn();
    const onUnsent = vi.fn();
    await act(async () => {
      expect(
        await result.current.submitPrompt(answer, { fromCard: true, onUnsent, onHeld, onLanded, stillHeld: () => true }),
      ).toBe(true);
    });
    expect(ours).not.toBe("");
    expect(onHeld).toHaveBeenCalledWith(CONV, ours, { after: 11, pending: 0 });
    expect(onLanded).not.toHaveBeenCalled();
    // The answer is not in until it runs: the card, which reads its answer
    // off the transcript, must not see one yet.
    expect(h.store.get(CONV)?.map((m) => m.content)).toEqual(prior().map((m) => m.content));
    // Stopped from the queue: the card is told it was never sent.
    stillQueued = false;
    await act(async () => {
      await result.current.followQueueDrain(CONV);
    });
    await vi.waitFor(() => expect(onUnsent).toHaveBeenCalledTimes(1), { timeout: 5000, interval: 10 });
  });
});

describe("a card's direct send", () => {
  // Its turn stores the answer before it first asks the model, so the first
  // model output shows the answer is in: the card's hold ends then, not when
  // the turn finishes (a resend that changed only a password reads exactly
  // like the answer before it, and a page reloaded mid-turn would otherwise
  // find a hold nothing resolves).
  it("is reported landed once its turn shows it stored the answer", async () => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const order: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url === "/api/chat") {
          return new Response(
            closedStream([
              sse(1, "turn.started", { turn_id: "t1" }),
              sse(2, "user.message", { text: stored }),
              sse(3, "text.delta", { text: "Connected." }),
              sse(4, "turn.completed", {}),
            ]),
            { status: 200, headers: { "content-type": "text/event-stream" } },
          );
        }
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    await act(async () => {
      await result.current.submitPrompt(answer, { fromCard: true, onUnsent: vi.fn(), onLanded: () => order.push("landed") });
      order.push("returned");
    });
    expect(order).toEqual(["landed", "returned"]);
  });

  // The turn started, but failed before it stored anything (a model that
  // could not be resolved, a sandbox that would not start): no stored copy,
  // so the chat must not report it landed. (The card still counts an
  // accepted send whose turn failed as sent: the turn shows the failure,
  // with Retry.)
  it("is not reported landed by a turn that failed before storing it", async () => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url === "/api/chat") {
          return new Response(
            closedStream([
              sse(1, "turn.started", { turn_id: "t1" }),
              sse(2, "user.message", { text: stored }),
              sse(3, "turn.error", { message: "The model is not available." }),
            ]),
            { status: 200, headers: { "content-type": "text/event-stream" } },
          );
        }
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onLanded = vi.fn();
    await act(async () => {
      await result.current.submitPrompt(answer, { fromCard: true, onUnsent: vi.fn(), onLanded });
    });
    expect(onLanded).not.toHaveBeenCalled();
  });
});

describe("a held password resend after an answer whose turn never got its ids", () => {
  // The first answer's turn asked the model and then failed, so the server
  // stored it (id 12) but the page never learned its id. A later turn did
  // finish and gave its rows ids above 12. The resend then drained and was
  // stored as id 16. Measured against the later turn's ids, the first
  // answer's copy looks older than the send, and the resend alone is not
  // enough to count it in.
  it("is reported landed", async () => {
    const transcript: Message[] = [
      ...prior(),
      { id: 3, role: "user", content: answer, state: "done" },
      { id: 4, role: "assistant", content: "That model is not available.", state: "done", failed: true, reasoning: "Connecting…" },
      { id: 5, role: "user", content: "and the weekly report", state: "done", dbId: 14 },
      { id: 6, role: "assistant", content: "Sent.", state: "done", dbId: 15 },
    ];
    const persisted: HistoryEntry[] = [
      ...priorHistory(),
      { id: 12, role: "user", type: "text", content: { text: stored } },
      { id: 14, role: "user", type: "text", content: { text: "and the weekly report" } },
      { id: 15, role: "assistant", type: "text", content: { text: "Sent." } },
      { id: 16, role: "user", type: "text", content: { text: stored } },
      { id: 17, role: "assistant", type: "text", content: { text: "Connected." } },
    ];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: transcript, persisted });
    h.deps.streamingConvsRef.current.add(CONV);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url === "/api/chat") {
          return json({ queued: true, input: { id: "q2", client_input_id: "c-q2", mode: "queued", state: "queued", position: 1 } }, 202);
        }
        if (url.includes("/queue")) return json({ items: [] });
        if (url.includes("/api/conversations/")) return json({ history: persisted });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onUnsent = vi.fn();
    const onLanded = vi.fn();
    await act(async () => {
      await result.current.submitPrompt(answer, {
        fromCard: true,
        onUnsent,
        onHeld: vi.fn(),
        onLanded,
        stillHeld: () => true,
        sameAnswer: (t) => t === stored || t === answer,
      });
    });
    await vi.waitFor(() => expect(onLanded.mock.calls.length + onUnsent.mock.calls.length).toBe(1), {
      timeout: 5000,
      interval: 10,
    });
    expect(onUnsent).not.toHaveBeenCalled();
  });
});

describe("a held card send resumed in a tab with no stream", () => {
  // Another tab sent it and closed, or the page reloaded: nothing streams
  // here to report the queue. The chat must keep reading it, or the card
  // stays held after the answer runs.
  it("is reported landed when its row drains", async () => {
    let drained = false;
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const row = {
      id: "q2",
      client_input_id: "c-q2",
      mode: "queued",
      state: "queued",
      position: 1,
      message_preview: "[UI submission]",
      has_attachments: false,
      submission_id: "sub-1",
    };
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.includes("/queue")) {
          const items = drained ? [] : [row];
          return json({ items });
        }
        if (url.includes("/api/conversations/")) {
          return json({
            history: [...priorHistory(), ...(drained ? [{ id: 14, role: "user", type: "text", content: { text: stored } }] : [])],
          });
        }
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onUnsent = vi.fn();
    const onLanded = vi.fn();
    act(() =>
      result.current.resumeHeldCardSend(CONV, (t) => t === stored, "sub-1", onUnsent, () => true, { after: 13, pending: 0 }, onLanded),
    );
    await act(async () => {
      await new Promise((r) => setTimeout(r, 100));
    });
    drained = true;
    await vi.waitFor(() => expect(onLanded).toHaveBeenCalledTimes(1), { timeout: 8000, interval: 20 });
    expect(onUnsent).not.toHaveBeenCalled();
  }, 10000);
});

describe("a Retry of a card answer while the card is off screen", () => {
  // The chat keeps the hold for the card to take over when it scrolls back.
  // Once the retried answer has run, there is nothing to take over.
  it("drops the hold it kept once the retry lands", async () => {
    const lastAnswer: Message[] = [
      ...prior(),
      { id: 3, role: "user", content: stored, state: "done", dbId: 12 },
      { id: 4, role: "assistant", content: "That model is not available.", state: "done", failed: true, dbId: 13 },
    ];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: lastAnswer, persisted: priorHistory() });
    h.deps.streamingConvsRef.current.add(CONV);
    let drained = false;
    let sid = "";
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.includes("/truncate")) return new Response(null, { status: 204 });
        if (url === "/api/chat") {
          sid = (JSON.parse(String(init?.body)) as { submission_id?: string }).submission_id ?? "";
          return json({ queued: true, input: { id: "q2", client_input_id: "c-q2", mode: "queued", state: "queued", position: 1 } }, 202);
        }
        if (url.includes("/queue")) return json({ items: [] });
        if (url.includes("/api/conversations/")) {
          return json({
            history: [...priorHistory(), ...(drained ? [{ id: 14, role: "user", type: "text", content: { text: stored } }] : [])],
          });
        }
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    drained = true;
    await act(async () => {
      await result.current.retryLastUserMessage();
    });
    expect(sid).not.toBe("");
    await vi.waitFor(() => expect(retryHoldPending("pw", sid)).toBe(false), { timeout: 5000, interval: 10 });
  });
});

describe("the queue follower", () => {
  // A send the server queued asks the follower to look for it, but another
  // stream is attached (a focus reattach reading the running turn), so the
  // follower stands aside. When that stream ends, the follow it runs must
  // still know the queued work was never seen: if it already drained and
  // finished, only a reload shows it.
  it("still reloads for queued work it was told of while a stream was attached", async () => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.includes("/queue")) return json({ items: [] });
        if (url.includes("/api/conversations/")) return json({ history: priorHistory() });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    // The hook's own callers (submitPrompt's finally) pass the hint; the
    // exported type only names the conversation.
    const follow = result.current.followQueueDrain as (c: string, o?: { unseen?: boolean }) => Promise<void>;
    h.deps.attachedConvIdsRef.current.add(CONV);
    await act(async () => {
      await follow(CONV, { unseen: true });
    });
    expect(h.loadConversationCalls).toEqual([]);
    // The attached stream ended; its own end runs the follower, unprompted.
    h.deps.attachedConvIdsRef.current.delete(CONV);
    await act(async () => {
      await result.current.followQueueDrain(CONV);
    });
    expect(h.loadConversationCalls).toEqual([CONV]);
  });
});

describe("the queue follower, when it cannot look", () => {
  // Told of queued work it has not shown, the follower's queue read fails.
  // The next follow (a stream end, recovery's hand-off) is not told of it,
  // so the failed one must pass it on, or a turn that drained and finished
  // meanwhile stays off screen.
  it("passes the unseen work on to the next follow", async () => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    let queueUp = false;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.includes("/queue")) return queueUp ? json({ items: [] }) : new Response("{}", { status: 503 });
        if (url.includes("/api/conversations/")) return json({ history: priorHistory() });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    const follow = result.current.followQueueDrain as (c: string, o?: { unseen?: boolean }) => Promise<void>;
    await act(async () => {
      await follow(CONV, { unseen: true });
    });
    expect(h.loadConversationCalls).toEqual([]);
    queueUp = true;
    await act(async () => {
      await follow(CONV);
    });
    expect(h.loadConversationCalls).toEqual([CONV]);
  });
});

describe("a held card send checked against a windowed history", () => {
  // The page loads only the newest turns of a long conversation; the card
  // answers older than that window come in `history_page.earlier.cards`. A
  // send that landed before many later turns is there, not in `history`.
  it("finds a copy older than the window", async () => {
    const later: HistoryEntry[] = [
      { id: 100, role: "user", type: "text", content: { text: "and the weekly report" } },
      { id: 101, role: "assistant", type: "text", content: { text: "Sent." } },
    ];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: [], persisted: later });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.includes("/queue")) return json({ items: [] });
        if (url.includes("/api/conversations/")) {
          return json({
            history: later,
            history_page: {
              has_more: true,
              next_before: 100,
              earlier: { cards: [{ id: 14, role: "user", type: "text", content: { text: stored } }] },
            },
          });
        }
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onUnsent = vi.fn();
    const onLanded = vi.fn();
    act(() =>
      result.current.resumeHeldCardSend(CONV, (t) => t === stored, "sub-1", onUnsent, () => true, { after: 13, pending: 0 }, onLanded),
    );
    await vi.waitFor(() => expect(onLanded.mock.calls.length + onUnsent.mock.calls.length).toBe(1), {
      timeout: 5000,
      interval: 10,
    });
    expect(onUnsent).not.toHaveBeenCalled();
  });
});

describe("a held card send a drain has claimed", () => {
  const claimedRow = (sid: string) => ({
    id: "q2",
    client_input_id: "c-q2",
    mode: "queued",
    state: "running",
    position: 1,
    message_preview: "[UI submission]",
    has_attachments: false,
    submission_id: sid,
    turn_id: "t2",
  });

  // The queue still lists the row while its turn runs, but that turn stored
  // the answer before it first asked the model: the card must not wait for
  // the turn to end (a reload mid-turn would reopen it as unsent).
  it("has landed once its stored copy is in, though the row is still listed", async () => {
    let withCopy = false;
    const history = () => [
      ...priorHistory(),
      ...(withCopy ? [{ id: 14, role: "user" as const, type: "text", content: { text: stored } }] : []),
    ];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    let historyReads = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.includes("/queue")) return json({ items: [claimedRow("sub-1")] });
        if (url.includes("/api/conversations/")) {
          historyReads += 1;
          // The turn commits the answer a moment after the claim.
          const body = json({ history: history() });
          withCopy = true;
          return body;
        }
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onUnsent = vi.fn();
    const onLanded = vi.fn();
    act(() =>
      result.current.resumeHeldCardSend(CONV, (t) => t === stored, "sub-1", onUnsent, () => true, { after: 13, pending: 0 }, onLanded),
    );
    await vi.waitFor(() => expect(onLanded).toHaveBeenCalledTimes(1), { timeout: 5000, interval: 10 });
    expect(historyReads).toBeGreaterThan(1);
    expect(onUnsent).not.toHaveBeenCalled();
  });

  // A claim alone is not proof: a restart puts a claimed row whose input
  // never committed back in the queue.
  it("is still held while the claimed row's copy is not in", async () => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.includes("/queue")) return json({ items: [claimedRow("sub-1")] });
        if (url.includes("/api/conversations/")) return json({ history: priorHistory() });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onUnsent = vi.fn();
    const onLanded = vi.fn();
    act(() =>
      result.current.resumeHeldCardSend(CONV, (t) => t === stored, "sub-1", onUnsent, () => true, { after: 13, pending: 0 }, onLanded),
    );
    await act(async () => {
      await new Promise((r) => setTimeout(r, 300));
    });
    expect(onLanded).not.toHaveBeenCalled();
    expect(onUnsent).not.toHaveBeenCalled();
  });
});

describe("a password resend after an answer whose turn failed before it asked the model", () => {
  // The first answer's turn failed before it stored anything (a model that
  // could not be resolved, say), so its row never got an id and the server
  // may hold no copy of it. The resend drained and stored one copy, which
  // reads exactly like the first answer: it must not be reported unsent.
  it("is not reported unsent when one copy is in", async () => {
    const failedFirst: Message[] = [
      ...prior(),
      { id: 3, role: "user", content: answer, state: "done" },
      // As every failure path leaves it: the error in the reply's text.
      { id: 4, role: "assistant", content: "That model is not available right now.", state: "done", failed: true },
    ];
    const persisted: HistoryEntry[] = [
      ...priorHistory(),
      { id: 12, role: "user", type: "text", content: { text: stored } },
      { id: 13, role: "assistant", type: "text", content: { text: "Connected." } },
    ];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: failedFirst, persisted });
    h.deps.streamingConvsRef.current.add(CONV);
    let sid = "";
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url === "/api/chat") {
          sid = (JSON.parse(String(init?.body)) as { submission_id?: string }).submission_id ?? "";
          return json({ queued: true, input: { id: "q2", client_input_id: "c-q2", mode: "queued", state: "queued", position: 1 } }, 202);
        }
        if (url.includes("/queue")) return json({ items: [] });
        if (url.includes("/api/conversations/")) return json({ history: persisted });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onUnsent = vi.fn();
    const onHeld = vi.fn();
    await act(async () => {
      await result.current.submitPrompt(answer, {
        fromCard: true,
        onUnsent,
        onHeld,
        stillHeld: () => true,
        sameAnswer: (t) => t === stored || t === answer,
      });
    });
    expect(sid).not.toBe("");
    // The queue is empty when the watch next looks: the resend drained.
    await act(async () => {
      await new Promise((r) => setTimeout(r, 300));
    });
    expect(onUnsent).not.toHaveBeenCalled();
    expect(onHeld).toHaveBeenCalledWith(CONV, sid, { after: 11, pending: 0, unsure: 1 });
  });
});

describe("a card send held while recovery owned the chat", () => {
  // The response was lost and the server could not be reached, so the card
  // held and recovery took the chat. When recovery lets go, the chat asks
  // again and finds the answer waiting in the queue: it has not run, so the
  // card must not read it as its answer, and it must still hear when the
  // row is removed.
  it("is held and watched, not shown as sent, when it turns out to be queued", async () => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    let ours = "";
    let inflightCalls = 0;
    let stillQueued = true;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url === "/api/chat") {
          ours = (JSON.parse(String(init?.body)) as { submission_id?: string }).submission_id ?? "";
          throw new TypeError("network error");
        }
        if (url.includes("/inflight")) {
          inflightCalls += 1;
          return inflightCalls === 1 ? new Response("down", { status: 503 }) : json({ inflight: false });
        }
        if (url.includes("/queue")) {
          return json({
            items:
              stillQueued && inflightCalls > 1
                ? [
                    {
                      id: "q2",
                      client_input_id: "c-q2",
                      mode: "queued",
                      state: "queued",
                      position: 1,
                      message_preview: "[UI submission]",
                      has_attachments: false,
                      submission_id: ours,
                    },
                  ]
                : [],
          });
        }
        if (url.includes("/api/conversations/")) return json({ history: priorHistory() });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onHeld = vi.fn();
    const onUnsent = vi.fn();
    await act(async () => {
      await result.current.submitPrompt(answer, { fromCard: true, onUnsent, onHeld, onLanded: vi.fn(), stillHeld: () => true });
    });
    expect(onHeld).toHaveBeenCalledTimes(1);
    // Recovery lets go; the chat finds the row and watches it.
    await vi.waitFor(() => expect(h.store.get(CONV)?.some((m) => m.role === "user" && m.content === answer)).toBe(false), {
      timeout: 8000,
      interval: 20,
    });
    stillQueued = false;
    await act(async () => {
      await result.current.followQueueDrain(CONV);
    });
    await vi.waitFor(() => expect(onUnsent).toHaveBeenCalledTimes(1), { timeout: 8000, interval: 20 });
  }, 20000);
});
