import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { buildSubmissionMessage, storedFormKey } from "./genui/model";
import type { HistoryEntry, Message } from "./history";
import { useTurnStream } from "./useTurnStream";
import { closedStream, createTurnStreamHarness } from "./turnStreamTestHarness";

// A card answer with a password field is stored with that field vaulted
// (vaultUISubmissionSecrets): "$secret:<field>" in place of the value, the
// JSON re-encoded. These tests pin how the chat tells a resend of such an
// answer (an edited password, the rest unchanged) apart from the earlier
// answers it looks like once vaulted.

const CONV = "conv-v";

const sse = (id: number, event: string, data: unknown) =>
  `id: ${id}\nevent: ${event}\ndata: ${JSON.stringify(data)}\n\n`;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

const prior = (): Message[] => [
  { id: 1, role: "user", content: "connect the portal", state: "done" },
  { id: 2, role: "assistant", content: "Fill in the card.", state: "done" },
];

const priorHistory = (): HistoryEntry[] => [
  { id: 10, role: "user", type: "text", content: { text: "connect the portal" } },
  { id: 11, role: "assistant", type: "text", content: { text: "Fill in the card." } },
];

// The card's test for a copy of an answer it sent (GenerativeCard's
// sameAnswer): both sides compared as the server stores them.
const PASSWORDS = new Set(["password"]);
const sameAnswerAs = (sent: string) => {
  const stored = storedFormKey(sent, PASSWORDS);
  return (content: string) => content === sent || storedFormKey(content, PASSWORDS) === stored;
};

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("a password card answer sent from this tab", () => {
  // The first answer runs as a direct turn here; the server echoes the copy
  // it stored (password vaulted). Then the user edits only the password and
  // resends while busy, and that POST's response is lost. The server never
  // got it: the queue has no row for it, and the history holds only the
  // first answer. The card must be told "not sent", not held as sent.
  it("does not count the earlier answer's stored copy as the lost resend", async () => {
    const firstSent = buildSubmissionMessage("pw", "go", { user: "ann", password: "hunter2" });
    const firstStored = buildSubmissionMessage("pw", "go", { password: "$secret:password", user: "ann" });
    const resend = buildSubmissionMessage("pw", "go", { user: "ann", password: "hunter3" });
    const persisted: HistoryEntry[] = [
      ...priorHistory(),
      { id: 12, role: "user", type: "text", content: { text: firstStored } },
      { id: 13, role: "assistant", type: "text", content: { text: "Connected." } },
    ];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: prior(), persisted });
    let posts = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url === "/api/chat") {
          posts += 1;
          if (posts === 1) {
            return new Response(
              closedStream([
                sse(1, "turn.started", { turn_id: "t1" }),
                sse(2, "user.message", { text: firstStored }),
                sse(3, "text.delta", { text: "Connected." }),
                sse(4, "turn.completed", {}),
              ]),
              { status: 200, headers: { "content-type": "text/event-stream" } },
            );
          }
          throw new TypeError("network error");
        }
        if (url.includes("/queue")) return json({ items: [] });
        if (url.includes("/inflight")) return json({ inflight: false });
        if (url.includes("/api/conversations/")) return json({ history: persisted });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    await act(async () => {
      expect(await result.current.submitPrompt(firstSent, { fromCard: true, onUnsent: vi.fn() })).toBe(true);
    });
    // The local row now reads as the server stored it.
    expect((h.store.get(CONV) ?? []).filter((m) => m.role === "user").map((m) => m.content)).toEqual([
      "connect the portal",
      firstStored,
    ]);

    // A turn is running (another tab's, say): the resend takes the queue path.
    h.deps.streamingConvsRef.current.add(CONV);
    const onUnsent = vi.fn();
    const onHeld = vi.fn();
    let sent: boolean | undefined;
    await act(async () => {
      sent = await result.current.submitPrompt(resend, { fromCard: true, onUnsent, onHeld, stillHeld: () => true });
    });
    expect(sent).toBe(false);
    expect(onHeld).not.toHaveBeenCalled();
  });
});

describe("a held password resend resumed on a page that loaded after it drained", () => {
  // The tab that sent it closed while it was queued; it drained; this page
  // loaded the transcript with its stored copy already in it. That copy
  // reads exactly like the answer before it (only the password changed),
  // so counting copies cannot see it land. The watch carries the last stored
  // message the sending tab knew of: a copy newer than that is this send.
  it("reports the send landed, not unsent", async () => {
    const stored = buildSubmissionMessage("pw", "go", { password: "$secret:password", user: "ann" });
    const persisted: HistoryEntry[] = [
      ...priorHistory(),
      { id: 12, role: "user", type: "text", content: { text: stored } },
      { id: 13, role: "assistant", type: "text", content: { text: "Wrong password." } },
      { id: 14, role: "user", type: "text", content: { text: stored } },
      { id: 15, role: "assistant", type: "text", content: { text: "Connected." } },
    ];
    const { historyToMessages } = await import("./history");
    const h = createTurnStreamHarness({ conversationId: CONV, initial: historyToMessages(persisted), persisted });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.includes("/queue")) return json({ items: [] });
        if (url.includes("/api/conversations/")) return json({ history: persisted });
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
    expect(onUnsent).not.toHaveBeenCalled();
  });

  it("still reports a send removed from the queue unsent", async () => {
    const stored = buildSubmissionMessage("pw", "go", { password: "$secret:password", user: "ann" });
    const persisted: HistoryEntry[] = [
      ...priorHistory(),
      { id: 12, role: "user", type: "text", content: { text: stored } },
      { id: 13, role: "assistant", type: "text", content: { text: "Wrong password." } },
    ];
    const { historyToMessages } = await import("./history");
    const h = createTurnStreamHarness({ conversationId: CONV, initial: historyToMessages(persisted), persisted });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.includes("/queue")) return json({ items: [] });
        if (url.includes("/api/conversations/")) return json({ history: persisted });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onUnsent = vi.fn();
    const onLanded = vi.fn();
    act(() =>
      result.current.resumeHeldCardSend(CONV, (t) => t === stored, "sub-1", onUnsent, () => true, { after: 13, pending: 0 }, onLanded),
    );
    await vi.waitFor(() => expect(onUnsent).toHaveBeenCalledTimes(1), { timeout: 5000, interval: 10 });
    expect(onLanded).not.toHaveBeenCalled();
  });
});

describe("a password resend sent before the first answer's turn ended", () => {
  // The first answer's turn is still running in this tab: its row is on
  // screen as typed (the server's echo of its stored copy has not arrived)
  // and has no stored id yet. The user edits only the password and resends;
  // the server queues it.
  const firstSent = buildSubmissionMessage("pw", "go", { user: "ann", password: "hunter2" });
  const firstStored = buildSubmissionMessage("pw", "go", { password: "$secret:password", user: "ann" });
  const resend = buildSubmissionMessage("pw", "go", { user: "ann", password: "hunter3" });
  const running = (): Message[] => [
    ...prior().map((m, i) => ({ ...m, dbId: 10 + i })),
    { id: 3, role: "user", content: firstSent, state: "done" },
    // The turn has asked the model (its reply is streaming), so it stored
    // the first answer first.
    { id: 4, role: "assistant", content: "Connecting", state: "streaming" },
  ];

  // That resend drained after the first answer's turn; a later page load
  // finds both stored, identical once vaulted. The hold this tab stored
  // must still let that page see the resend landed.
  it("lets a page loaded after both ran see the resend landed", async () => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: running(), persisted: priorHistory() });
    h.deps.streamingConvsRef.current.add(CONV);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url === "/api/chat") {
          return json(
            {
              queued: true,
              input: { id: "q2", client_input_id: "c-q2", mode: "queued", state: "queued", position: 1 },
              conversation_id: CONV,
            },
            202,
          );
        }
        if (url.includes("/queue")) return json({ items: [] });
        if (url.includes("/inflight")) return json({ inflight: true, turn_id: "t1" });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result, unmount } = renderHook(() => useTurnStream(h.deps));
    const onHeld = vi.fn();
    await act(async () => {
      expect(
        await result.current.submitPrompt(resend, {
          fromCard: true,
          onUnsent: vi.fn(),
          onHeld,
          stillHeld: () => true,
          sameAnswer: sameAnswerAs(resend),
        }),
      ).toBe(true);
    });
    expect(onHeld).toHaveBeenCalledTimes(1);
    const [conv, sid, baseline] = onHeld.mock.calls[0];
    unmount();
    vi.unstubAllGlobals();

    // The later page load: both answers stored, the queue empty.
    const both: HistoryEntry[] = [
      ...priorHistory(),
      { id: 12, role: "user", type: "text", content: { text: firstStored } },
      { id: 13, role: "assistant", type: "text", content: { text: "Wrong password." } },
      { id: 14, role: "user", type: "text", content: { text: firstStored } },
      { id: 15, role: "assistant", type: "text", content: { text: "Connected." } },
    ];
    const { historyToMessages } = await import("./history");
    const later = createTurnStreamHarness({ conversationId: CONV, initial: historyToMessages(both), persisted: both });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.includes("/queue")) return json({ items: [] });
        if (url.includes("/api/conversations/")) return json({ history: both });
        return new Response("{}", { status: 404 });
      }),
    );
    const reloaded = renderHook(() => useTurnStream(later.deps));
    const onUnsent = vi.fn();
    const onLanded = vi.fn();
    act(() =>
      reloaded.result.current.resumeHeldCardSend(conv, sameAnswerAs(resend), sid, onUnsent, () => true, baseline, onLanded),
    );
    await vi.waitFor(() => expect(onLanded.mock.calls.length + onUnsent.mock.calls.length).toBe(1), {
      timeout: 5000,
      interval: 10,
    });
    expect(onUnsent).not.toHaveBeenCalled();
    expect(onLanded).toHaveBeenCalledTimes(1);
  });

  // The resend's POST is lost instead, and the server never got it: the
  // history holds only the first answer's stored copy, which this tab shows
  // as typed. That copy is the first answer's, not the resend's.
  it("does not hold a lost resend as sent on the strength of the first answer's copy", async () => {
    const stored: HistoryEntry[] = [
      ...priorHistory(),
      { id: 12, role: "user", type: "text", content: { text: firstStored } },
    ];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: running(), persisted: stored });
    h.deps.streamingConvsRef.current.add(CONV);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url === "/api/chat") throw new TypeError("network error");
        if (url.includes("/queue")) return json({ items: [] });
        if (url.includes("/api/conversations/")) return json({ history: stored });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    const onHeld = vi.fn();
    let sent: boolean | undefined;
    await act(async () => {
      sent = await result.current.submitPrompt(resend, {
        fromCard: true,
        onUnsent: vi.fn(),
        onHeld,
        stillHeld: () => true,
        sameAnswer: sameAnswerAs(resend),
      });
    });
    expect(sent).toBe(false);
    expect(onHeld).not.toHaveBeenCalled();
  });
});
