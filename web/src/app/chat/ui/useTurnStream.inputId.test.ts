import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { buildSubmissionMessage } from "./genui/model";
import type { HistoryEntry, Message } from "./history";
import { useTurnStream } from "./useTurnStream";
import { closedStream, createTurnStreamHarness } from "./turnStreamTestHarness";

// One input_id per card answer (#785). The server dedupes POST /api/chat on
// (conversation, input_id): a resend under the id of a send it already holds
// is answered with that send's record (200 JSON, nothing run), and a send it
// settled as never run reads "cancelled". The card hands the chat the id of
// its answer; the chat sends under it, sends again under a fresh one only
// when the server said the first never ran, and asks the server's record of
// it (GET .../queue/inputs/{id}) instead of reading the transcript.

const CONV = "conv-i";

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

// A fake of the server's input record, as chat.go keeps it: a POST under an
// id it already holds is a replay; one under a new id is a new input.
function fakeServer(opts: { known?: Record<string, string>; runAs?: (id: string) => Response } = {}) {
  const inputs = new Map<string, string>(Object.entries(opts.known ?? {}));
  const posted: string[] = [];
  let runs = 0;
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const m = /\/queue\/inputs\/([^/?]+)$/.exec(url);
    if (m) {
      const state = inputs.get(decodeURIComponent(m[1]));
      return state ? json({ input: { state } }) : new Response("no input with this input_id", { status: 404 });
    }
    if (url === "/api/chat") {
      const body = JSON.parse(String(init?.body)) as { input_id?: string };
      const id = body.input_id ?? "";
      posted.push(id);
      const state = inputs.get(id);
      if (state) {
        return json({ queued: true, input: { id: "q-" + id, client_input_id: id, mode: "direct", state, position: 0 } });
      }
      runs += 1;
      inputs.set(id, "completed");
      return (
        opts.runAs?.(id) ??
        new Response(
          closedStream([
            sse(1, "turn.started", { turn_id: "t-" + id }),
            sse(2, "user.message", { text: stored }),
            sse(3, "text.delta", { text: "Connected." }),
            sse(4, "turn.completed", {}),
          ]),
          { status: 200, headers: { "content-type": "text/event-stream" } },
        )
      );
    }
    if (url.includes("/queue")) return json({ items: [] });
    if (url.includes("/inflight")) return json({ inflight: false });
    if (url.includes("/api/conversations/")) return json({ history: priorHistory() });
    return new Response("{}", { status: 404 });
  });
  return {
    fetch,
    inputs,
    posted,
    get runs() {
      return runs;
    },
  };
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("a card answer resent under its own input_id", () => {
  // The first send's stream was lost after the server took it, and its turn
  // ran. Try again resends the same answer under the same id: the server
  // answers with the record of the first, and nothing runs twice.
  it("does not run twice after a lost stream", async () => {
    const server = fakeServer({ known: { "in-1": "completed" } });
    vi.stubGlobal("fetch", server.fetch);
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onLanded = vi.fn();
    const onUnsent = vi.fn();
    await act(async () => {
      expect(await result.current.submitPrompt(answer, { fromCard: true, inputId: "in-1", onLanded, onUnsent })).toBe(true);
    });
    expect(server.posted).toEqual(["in-1"]);
    expect(server.runs).toBe(0);
    expect(onLanded).toHaveBeenCalledTimes(1);
    expect(onUnsent).not.toHaveBeenCalled();
    // No second bubble for an answer that already ran.
    expect((h.store.get(CONV) ?? []).filter((m) => m.role === "user" && m.content === answer)).toHaveLength(0);
  });

  // Still waiting in the queue, or its turn still running: held, watched by
  // the same id, and not run again.
  it("is held, not run again, while the server still has it waiting", async () => {
    const server = fakeServer({ known: { "in-1": "running" } });
    vi.stubGlobal("fetch", server.fetch);
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onHeld = vi.fn();
    const onLanded = vi.fn();
    await act(async () => {
      expect(
        await result.current.submitPrompt(answer, { fromCard: true, inputId: "in-1", onHeld, onLanded, onUnsent: vi.fn() }),
      ).toBe(true);
    });
    expect(server.runs).toBe(0);
    expect(onHeld).toHaveBeenCalledWith(CONV, "in-1");
    expect(onLanded).not.toHaveBeenCalled();
    server.inputs.set("in-1", "completed");
    await vi.waitFor(() => expect(onLanded).toHaveBeenCalledTimes(1), { timeout: 5000, interval: 10 });
  });

  // The server settled the first send as never run (removed from the queue,
  // stopped, or its turn failed before it stored the input): sending under
  // that id again would be answered "cancelled" forever, so the chat sends
  // it once more under a fresh id, and tells the card the new one.
  it("runs again under a fresh id after the server said it never ran", async () => {
    const server = fakeServer({ known: { "in-1": "cancelled" } });
    vi.stubGlobal("fetch", server.fetch);
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onInputId = vi.fn();
    const onLanded = vi.fn();
    const onUnsent = vi.fn();
    await act(async () => {
      expect(
        await result.current.submitPrompt(answer, { fromCard: true, inputId: "in-1", onInputId, onLanded, onUnsent }),
      ).toBe(true);
    });
    expect(server.posted).toHaveLength(2);
    expect(server.posted[0]).toBe("in-1");
    expect(server.posted[1]).not.toBe("in-1");
    expect(server.runs).toBe(1);
    expect(onInputId).toHaveBeenCalledWith(server.posted[1]);
    expect(onLanded).toHaveBeenCalledTimes(1);
    expect(onUnsent).not.toHaveBeenCalled();
  });

  // The same while a turn is running: the resend takes the queue path.
  it("runs again under a fresh id from the queue path too", async () => {
    const server = fakeServer({ known: { "in-1": "cancelled" } });
    const queued = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const res = await server.fetch(input, init);
      // A new input behind the running turn is queued, not run.
      if (String(input) === "/api/chat" && res.headers.get("content-type")?.includes("event-stream")) {
        return json({ queued: true, input: { id: "q2", client_input_id: "c-q2", mode: "queued", state: "queued", position: 1 } }, 202);
      }
      return res;
    });
    vi.stubGlobal("fetch", queued);
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    h.deps.streamingConvsRef.current.add(CONV);
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onInputId = vi.fn();
    const onHeld = vi.fn();
    await act(async () => {
      expect(
        await result.current.submitPrompt(answer, { fromCard: true, inputId: "in-1", onInputId, onHeld, onUnsent: vi.fn() }),
      ).toBe(true);
    });
    expect(server.posted).toHaveLength(2);
    expect(server.posted[1]).not.toBe("in-1");
    expect(onInputId).toHaveBeenCalledWith(server.posted[1]);
    expect(onHeld).toHaveBeenLastCalledWith(CONV, server.posted[1]);
  });
});

// agy on 08e92e55, P1 useTurnStream.ts:1216: a first answer whose turn
// stored it and then stopped on turn.model_required was counted as maybe not
// stored, so a later resend that drained and ran was never seen to land.
describe("a resend after an answer whose turn stopped for a model choice", () => {
  it("lands once the server says it ran", async () => {
    const transcript: Message[] = [
      ...prior(),
      { id: 3, role: "user", content: answer, state: "done" },
      {
        id: 4,
        role: "assistant",
        content: "Pick a model to continue.",
        state: "done",
        failed: true,
        modelRequired: { reason: "retry_exhausted", failedModel: "m", statusCode: 503, message: "Pick a model to continue." },
      },
    ];
    const server = fakeServer();
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        if (String(input) === "/api/chat") {
          const id = (JSON.parse(String(init?.body)) as { input_id?: string }).input_id ?? "";
          server.posted.push(id);
          // Queued behind the running turn; it drains and runs.
          server.inputs.set(id, "completed");
          return json({ queued: true, input: { id: "q2", client_input_id: "c-q2", mode: "queued", state: "queued", position: 1 } }, 202);
        }
        return server.fetch(input, init);
      }),
    );
    const h = createTurnStreamHarness({ conversationId: CONV, initial: transcript, persisted: priorHistory() });
    h.deps.streamingConvsRef.current.add(CONV);
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onLanded = vi.fn();
    const onUnsent = vi.fn();
    await act(async () => {
      await result.current.submitPrompt(answer, { fromCard: true, onHeld: vi.fn(), onLanded, onUnsent, stillHeld: () => true });
    });
    await vi.waitFor(() => expect(onLanded).toHaveBeenCalledTimes(1), { timeout: 5000, interval: 10 });
    expect(onUnsent).not.toHaveBeenCalled();
  });
});

// agy on 08e92e55, P2 GenerativeCard.tsx:1472: a direct card turn that
// failed before it stored the answer was taken as landed.
describe("a direct card send whose turn failed before it stored the answer", () => {
  it("is reported unsent once the server says it never ran", async () => {
    const server = fakeServer({
      runAs: (id) => {
        // Failed before CommitUser: the server settles the input cancelled.
        server.inputs.set(id, "cancelled");
        return new Response(
          closedStream([sse(1, "turn.started", { turn_id: "t1" }), sse(2, "turn.error", { message: "The model is not available." })]),
          { status: 200, headers: { "content-type": "text/event-stream" } },
        );
      },
    });
    vi.stubGlobal("fetch", server.fetch);
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onLanded = vi.fn();
    const onUnsent = vi.fn();
    const onHeld = vi.fn();
    await act(async () => {
      await result.current.submitPrompt(answer, { fromCard: true, onLanded, onUnsent, onHeld });
    });
    expect(onHeld).toHaveBeenCalledWith(CONV, server.posted[0]);
    await vi.waitFor(() => expect(onUnsent).toHaveBeenCalledTimes(1), { timeout: 5000, interval: 10 });
    expect(onLanded).not.toHaveBeenCalled();
  });
});

// agy on 08e92e55, P2 useTurnStream.ts:4932: a card send the server started
// as a direct turn although this tab thought one was running (a stale busy
// flag) streams through the reattach path, which never ended its hold.
describe("a card send that started a turn behind a stale busy flag", () => {
  it("records where to ask about it and lands once the server says it ran", async () => {
    const server = fakeServer();
    vi.stubGlobal("fetch", server.fetch);
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    h.deps.streamingConvsRef.current.add(CONV);
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onHeld = vi.fn();
    const onLanded = vi.fn();
    await act(async () => {
      await result.current.submitPrompt(answer, { fromCard: true, onHeld, onLanded, onUnsent: vi.fn() });
    });
    expect(server.posted).toHaveLength(1);
    expect(onHeld).toHaveBeenCalledWith(CONV, server.posted[0]);
    await vi.waitFor(() => expect(onLanded).toHaveBeenCalledTimes(1), { timeout: 5000, interval: 10 });
  });
});

// agy on 08e92e55, P2 useTurnStream.ts:4785: a held send resumed after a
// reload was settled only by the queue follower, which gives up after about
// eleven seconds; a send queued longer than that was never settled.
describe("a held send resumed while it waits a long time in the queue", () => {
  it("is still settled when it runs minutes later", async () => {
    vi.useFakeTimers();
    const server = fakeServer({ known: { "sub-1": "queued" } });
    vi.stubGlobal("fetch", server.fetch);
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onLanded = vi.fn();
    const onUnsent = vi.fn();
    act(() => result.current.resumeHeldCardSend(CONV, "sub-1", onUnsent, () => true, onLanded));
    await vi.advanceTimersByTimeAsync(5 * 60_000);
    expect(onLanded).not.toHaveBeenCalled();
    server.inputs.set("sub-1", "completed");
    await vi.advanceTimersByTimeAsync(5 * 60_000);
    expect(onLanded).toHaveBeenCalledTimes(1);
    expect(onUnsent).not.toHaveBeenCalled();
  });
});

// agy on 08e92e55, P2 useTurnStream.ts:3881: a reload the queue follower
// asked for could stand aside (a stream attached while it was in flight),
// and the follower still counted the work as shown.
describe("the queue follower, when its reload does not apply", () => {
  it("leaves the unseen work to the next follow", async () => {
    const server = fakeServer();
    vi.stubGlobal("fetch", server.fetch);
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const loads: boolean[] = [];
    let apply = false;
    const deps = {
      ...h.deps,
      loadConversation: async (_c: string, o?: { onApplied?: () => void }) => {
        loads.push(apply);
        if (apply) o?.onApplied?.();
      },
    };
    const { result } = renderHook(() => useTurnStream(deps));
    const follow = result.current.followQueueDrain as (c: string, o?: { unseen?: boolean }) => Promise<void>;
    await act(async () => {
      await follow(CONV, { unseen: true });
    });
    expect(loads).toEqual([false]);
    // The attached stream ended; its own end runs the follower, unprompted.
    apply = true;
    await act(async () => {
      await follow(CONV);
    });
    expect(loads).toEqual([false, true]);
  });
});

// Codex on 73fcd9f2: a send reminted after the server said its id never ran
// re-read the open conversation, so a user who switched chats while the
// first POST was in flight had the card's answer posted to the other chat.
describe("a reminted send after the user switched conversations", () => {
  it("is not sent to the conversation now open", async () => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const server = fakeServer({ known: { "in-1": "cancelled" } });
    const targets: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        if (String(input) === "/api/chat") {
          targets.push((JSON.parse(String(init?.body)) as { conversation_id?: string }).conversation_id ?? "");
          // The user opens another chat while the replay is on its way.
          h.deps.activeConversationIdRef.current = "conv-other";
        }
        return server.fetch(input, init);
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onInputId = vi.fn();
    let sent: boolean | undefined;
    await act(async () => {
      sent = await result.current.submitPrompt(answer, { fromCard: true, inputId: "in-1", onInputId, onUnsent: vi.fn() });
    });
    expect(targets).toEqual([CONV]);
    expect(server.runs).toBe(0);
    // Reported not sent: the card offers Try again in its own chat.
    expect(sent).toBe(false);
  });
});

// Codex on 73fcd9f2: a hold stored by the frontend before this change names
// its queue row by submission_id, which that frontend generated apart from
// the input_id. Asked as an input_id it reads as never received.
describe("a held send resumed from a hold the previous frontend stored", () => {
  const row = (sid: string, input: string) => ({
    id: "q2",
    client_input_id: input,
    mode: "queued",
    state: "queued",
    position: 1,
    message_preview: "[UI submission]",
    has_attachments: false,
    submission_id: sid,
  });

  it("finds its input_id through the queue and follows that", async () => {
    const server = fakeServer({ known: { "in-real": "queued" } });
    let listed = true;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (/\/queue$/.test(url)) return json({ items: listed ? [row("sub-old", "in-real")] : [] });
        return server.fetch(input, init);
      }),
    );
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onUnsent = vi.fn();
    const onLanded = vi.fn();
    act(() => result.current.resumeHeldCardSend(CONV, "sub-old", onUnsent, () => true, onLanded, true));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 200));
    });
    expect(onUnsent).not.toHaveBeenCalled();
    listed = false;
    server.inputs.set("in-real", "completed");
    await vi.waitFor(() => expect(onLanded).toHaveBeenCalledTimes(1), { timeout: 5000, interval: 10 });
    expect(onUnsent).not.toHaveBeenCalled();
  });

  // Gone from the queue already: it ran or was removed, and its input_id is
  // no longer anywhere this page can read. Held (with Unlock), not "Not sent",
  // which would invite a duplicate.
  it("stays held when its row is no longer in the queue", async () => {
    const server = fakeServer();
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        if (/\/queue$/.test(String(input))) return json({ items: [] });
        return server.fetch(input, init);
      }),
    );
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onUnsent = vi.fn();
    const onLanded = vi.fn();
    act(() => result.current.resumeHeldCardSend(CONV, "sub-old", onUnsent, () => true, onLanded, true));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 300));
    });
    expect(onUnsent).not.toHaveBeenCalled();
    expect(onLanded).not.toHaveBeenCalled();
  });
});

// agy on f28b2499, P1 useTurnStream.ts:5500: a direct card turn that failed
// before it stored the answer was reported unsent, but its optimistic row
// still read as the card's answer, so the card stayed locked as sent.
describe("a direct card send whose turn never stored the answer, once settled", () => {
  it("reads as not sent in the transcript", async () => {
    const server = fakeServer({
      runAs: (id) => {
        server.inputs.set(id, "cancelled");
        return new Response(
          closedStream([sse(1, "turn.started", { turn_id: "t1" }), sse(2, "turn.error", { message: "The model is not available." })]),
          { status: 200, headers: { "content-type": "text/event-stream" } },
        );
      },
    });
    vi.stubGlobal("fetch", server.fetch);
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onUnsent = vi.fn();
    await act(async () => {
      await result.current.submitPrompt(answer, { fromCard: true, onLanded: vi.fn(), onUnsent, onHeld: vi.fn() });
    });
    await vi.waitFor(() => expect(onUnsent).toHaveBeenCalledTimes(1), { timeout: 5000, interval: 10 });
    const row = (h.store.get(CONV) ?? []).find((m) => m.role === "user" && m.content === answer);
    expect(row?.notSent).toBe(true);
  });
});

// agy on f28b2499, P2 useTurnStream.ts:5280: a card send on an idle chat
// whose response was lost, where /inflight could not name it (its turn had
// already finished), was reported not sent over an answer that ran.
describe("a card send on an idle chat whose response was lost", () => {
  it("is reported sent when the server says it ran", async () => {
    const server = fakeServer();
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        if (String(input) === "/api/chat") {
          // The server took it and ran it; the response never arrived.
          await server.fetch(input, init);
          throw new TypeError("Failed to fetch");
        }
        return server.fetch(input, init);
      }),
    );
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onLanded = vi.fn();
    const onUnsent = vi.fn();
    let sent: boolean | undefined;
    await act(async () => {
      sent = await result.current.submitPrompt(answer, { fromCard: true, onLanded, onUnsent, onHeld: vi.fn() });
    });
    expect(sent).toBe(true);
    expect(server.runs).toBe(1);
    await vi.waitFor(() => expect(onLanded).toHaveBeenCalledTimes(1), { timeout: 5000, interval: 10 });
    expect(onUnsent).not.toHaveBeenCalled();
  });
});

// agy on f28b2499, P2 useTurnStream.ts:4805/4269: a resend answered "never
// ran" published the settled id as held before it went out again, so another
// tab asked about that id, was told "not run", and released the new send.
describe("a resend under an id the server settled as never run", () => {
  it("never publishes the settled id as held (direct path)", async () => {
    const server = fakeServer({ known: { "in-1": "cancelled" } });
    vi.stubGlobal("fetch", server.fetch);
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onHeld = vi.fn();
    await act(async () => {
      await result.current.submitPrompt(answer, { fromCard: true, inputId: "in-1", onHeld, onInputId: vi.fn(), onUnsent: vi.fn() });
    });
    expect(server.posted).toHaveLength(2);
    expect(onHeld.mock.calls.map((c) => c[1])).not.toContain("in-1");
  });

  it("never publishes the settled id as held (queue path)", async () => {
    const server = fakeServer({ known: { "in-1": "cancelled" } });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const res = await server.fetch(input, init);
        if (String(input) === "/api/chat" && res.headers.get("content-type")?.includes("event-stream")) {
          return json({ queued: true, input: { id: "q2", client_input_id: "c-q2", mode: "queued", state: "queued", position: 1 } }, 202);
        }
        return res;
      }),
    );
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    h.deps.streamingConvsRef.current.add(CONV);
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onHeld = vi.fn();
    await act(async () => {
      await result.current.submitPrompt(answer, { fromCard: true, inputId: "in-1", onHeld, onInputId: vi.fn(), onUnsent: vi.fn() });
    });
    expect(server.posted).toHaveLength(2);
    expect(onHeld.mock.calls.map((c) => c[1])).not.toContain("in-1");
    expect(onHeld).toHaveBeenLastCalledWith(CONV, server.posted[1]);
  });
});

// agy on f28b2499, P2 useTurnStream.ts:4635: a resumed watch was remembered
// forever, so a later hold under the same id (Try again of that send, from
// another tab) was never watched in this tab.
describe("a held send resumed again after its first watch settled", () => {
  it("is watched again", async () => {
    const server = fakeServer({ known: { "in-1": "cancelled" } });
    vi.stubGlobal("fetch", server.fetch);
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const { result } = renderHook(() => useTurnStream(h.deps));
    const firstUnsent = vi.fn();
    act(() => result.current.resumeHeldCardSend(CONV, "in-1", firstUnsent, () => true, vi.fn()));
    await vi.waitFor(() => expect(firstUnsent).toHaveBeenCalledTimes(1), { timeout: 5000, interval: 10 });
    // Try again elsewhere sent it under the same id, and it ran.
    server.inputs.set("in-1", "completed");
    const onLanded = vi.fn();
    act(() => result.current.resumeHeldCardSend(CONV, "in-1", vi.fn(), () => true, onLanded));
    await vi.waitFor(() => expect(onLanded).toHaveBeenCalledTimes(1), { timeout: 5000, interval: 10 });
  });
});

// agy on f28b2499, P3 GenerativeCard.tsx:970: a held send that drained into
// a turn stayed held (with Unlock) until that whole turn ended, because the
// server reports its row "running" until then. The turn showing it stored
// its input ends the hold, as it does for a direct send.
describe("a held send that drained into the turn streaming here", () => {
  it("lands when that turn shows it stored its input", async () => {
    const server = fakeServer({ known: { "in-1": "running" } });
    const running = {
      id: "q2",
      client_input_id: "in-1",
      mode: "queued",
      state: "running",
      position: 0,
      message_preview: "[UI submission]",
      has_attachments: false,
      turn_id: "t-d",
    };
    let release: () => void = () => {};
    const gate = new Promise<void>((r) => {
      release = r;
    });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (/\/queue$/.test(url)) return json({ items: [running] });
        if (url.includes("/inflight")) return json({ inflight: true, turn_id: "t-d" });
        if (url.includes("/stream")) {
          const enc = new TextEncoder();
          const body = new ReadableStream<Uint8Array>({
            async start(c) {
              c.enqueue(enc.encode(sse(1, "turn.started", { turn_id: "t-d", input_id: "q2", queued: true })));
              c.enqueue(enc.encode(sse(2, "user.message", { text: stored })));
              c.enqueue(enc.encode(sse(3, "text.delta", { text: "Connecting" })));
              // The turn keeps running (an approval, a long tool call).
              await gate;
              c.enqueue(enc.encode(sse(4, "turn.completed", {})));
              c.close();
            },
          });
          return new Response(body, { status: 200, headers: { "content-type": "text/event-stream" } });
        }
        return server.fetch(input, init);
      }),
    );
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted: priorHistory() });
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onLanded = vi.fn();
    act(() => result.current.resumeHeldCardSend(CONV, "in-1", vi.fn(), () => true, onLanded));
    let attached: Promise<unknown> = Promise.resolve();
    await act(async () => {
      await result.current.refreshQueue(CONV);
      attached = result.current.reattachToConv(CONV);
      await new Promise((r) => setTimeout(r, 200));
    });
    // Still mid-turn: the server's record still says "running".
    expect(onLanded).toHaveBeenCalledTimes(1);
    release();
    await act(async () => {
      await attached;
    });
  });
});
