import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useTurnStream } from "./useTurnStream";
import { hydrateResolvedApproval, historyToMessages, type Approval, type HistoryEntry, type MemoryProposal, type Message } from "./history";
import { attachTranscriptCards, withEarlierPage } from "./historyWindow";
import { closedStream, createTurnStreamHarness } from "./turnStreamTestHarness";

// A reload in the middle of a turn, at every point between the turn's events,
// then the turn's replay: each card ends up once, saying what the server
// holds (transcriptCards.ts, docs/APPROVAL-CARDS.md). The reload reads the
// server's rows as they were at that point; the replay delivers the whole
// turn from its first event.

const CONV = "conv-replay-orders";
type Frame = { event: string; data: unknown };

function sse(frames: Frame[]): string {
  return frames.map((f, i) => `id: ${i + 1}\nevent: ${f.event}\ndata: ${JSON.stringify(f.data)}\n\n`).join("");
}

async function reattachReplay(initial: Message[], frames: Frame[]): Promise<Message[]> {
  const h = createTurnStreamHarness({ conversationId: CONV, initial, overrides: { loadConversation: async () => {} } });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/inflight")) return Response.json({ inflight: true, turn_id: "t-replay" });
      if (url.includes("/stream")) {
        return new Response(closedStream([sse(frames)]), { status: 200, headers: { "content-type": "text/event-stream" } });
      }
      if (url.includes("/queue")) return Response.json({ items: [] });
      return Response.json({});
    }),
  );
  const { result } = renderHook(() => useTurnStream(h.deps));
  await act(async () => {
    await result.current.reattachToConv(CONV);
  });
  return h.store.get(CONV) ?? [];
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const TOOL = "mcp_pages_deploy_page";
const pend = (id: string, call: string): Approval => ({ id, tool: TOOL, summary: { tool: TOOL }, status: "pending", toolCallId: call });
const rej = (id: string, call: string): Approval =>
  hydrateResolvedApproval({
    approval_id: id,
    tool: TOOL,
    tool_call_id: call,
    summary: {},
    status: "rejected",
    result_text: "Superseded by a newer call to this tool.",
  });
const req = (id: string): Frame => ({ event: "tool.approval_required", data: { approval_id: id, tool: TOOL, summary: { tool: TOOL } } });
// A server that names the cards it rejected, or an older one that named only the tool.
const sup = (ids: string[] | undefined): Frame => ({
  event: "tool.approval_superseded",
  data: ids ? { tool: TOOL, count: ids.length, approval_ids: ids } : { tool: TOOL, count: 1 },
});
const turnStarted: Frame = { event: "turn.started", data: { turn_id: "t-replay" } };
const turnEnded: Frame[] = [
  { event: "text.delta", data: { text: "Approve q4." } },
  { event: "turn.completed", data: { model: "m" } },
];

// reload attaches the cards the server held to the transcript the reload read.
function reload(cards: Approval[], memory: MemoryProposal[] = [], firstTurn = false): Message[] {
  const loaded: Message[] = firstTurn
    ? [{ id: 1, role: "user", content: "deploy", state: "done" }]
    : [
        { id: 1, role: "user", content: "deploy q3", state: "done" },
        { id: 2, role: "assistant", content: "Needs approval.", state: "done" },
        { id: 3, role: "user", content: "no, q4", state: "done" },
      ];
  let n = 500;
  return attachTranscriptCards(loaded, cards, memory, { moreNotLoaded: false, placeholderId: () => n++ }).messages;
}
const statusOf = (msgs: Message[], id: string) => msgs.flatMap((m) => (m.approvals ?? []).filter((a) => a.id === id).map((a) => a.status));

describe("two supersedes in one turn, a reload at each point", () => {
  const points: Array<{ name: string; cards: Approval[] }> = [
    { name: "before the first supersede", cards: [pend("A0", "c0")] },
    { name: "after the first supersede", cards: [rej("A0", "c0")] },
    { name: "once A1 is staged", cards: [rej("A0", "c0"), pend("A1", "c1")] },
    { name: "after the second supersede", cards: [rej("A0", "c0"), rej("A1", "c1")] },
    { name: "once A2 is staged", cards: [rej("A0", "c0"), rej("A1", "c1"), pend("A2", "c2")] },
  ];
  for (const server of ["names the cards", "names only the tool"] as const) {
    for (const point of points) {
      it(`a supersede that ${server}, reloaded ${point.name}`, async () => {
        const named = server === "names the cards";
        const out = await reattachReplay(reload(point.cards), [
          turnStarted,
          sup(named ? ["A0"] : undefined),
          req("A1"),
          sup(named ? ["A1"] : undefined),
          req("A2"),
          ...turnEnded,
        ]);
        expect(statusOf(out, "A0")).toEqual(["rejected"]);
        expect(statusOf(out, "A1")).toEqual(["rejected"]);
        expect(statusOf(out, "A2")).toEqual(["pending"]);
      });
    }
  }
});

describe("a turn that records a call, supersedes a card and stages one, a reload at each point", () => {
  const RECORD_TOOL = "mcp_x_notify";
  const RUNNING = "Running without asking: notify.";
  const RAN = "Ran without asking: notify.";
  const running = hydrateResolvedApproval({
    approval_id: "R",
    tool: RECORD_TOOL,
    tool_call_id: "cr",
    summary: {},
    status: "approved",
    result_text: RUNNING,
    record_running: true,
    recorded: true,
  });
  const ran = hydrateResolvedApproval({
    approval_id: "R",
    tool: RECORD_TOOL,
    tool_call_id: "cr",
    summary: {},
    status: "approved",
    result_text: RAN,
    is_err: false,
    recorded: true,
  });
  // The record's row between its insert (pending) and its resolve as a
  // running record: what a reload in between reads.
  const unfinished: Approval = { id: "R", tool: RECORD_TOOL, summary: { tool: RECORD_TOOL }, status: "pending", toolCallId: "cr" };
  const points: Array<{ name: string; cards: Approval[] }> = [
    { name: "at the turn's start", cards: [pend("A0", "c0")] },
    { name: "while the record's row is still being written", cards: [pend("A0", "c0"), unfinished] },
    { name: "while the recorded call runs", cards: [pend("A0", "c0"), running] },
    { name: "once the recorded call ran", cards: [pend("A0", "c0"), ran] },
    { name: "after the supersede", cards: [rej("A0", "c0"), ran] },
    { name: "once A1 is staged", cards: [rej("A0", "c0"), ran, pend("A1", "c1")] },
  ];
  const frames: Frame[] = [
    turnStarted,
    { event: "tool.call", data: { id: "cr", name: RECORD_TOOL, input: "{}" } },
    {
      event: "tool.action_recorded",
      data: { approval_id: "R", tool: RECORD_TOOL, summary: { tool: RECORD_TOOL }, result_text: RUNNING, record_running: true },
    },
    { event: "tool.result", data: { id: "cr", name: RECORD_TOOL, text: "{}", is_err: false } },
    { event: "tool.action_record_ran", data: { approval_id: "R", tool: RECORD_TOOL, result_text: RAN } },
    { event: "tool.call", data: { id: "c1", name: TOOL, input: "{}" } },
    sup(["A0"]),
    req("A1"),
    ...turnEnded,
  ];
  for (const firstTurn of [false, true]) {
    for (const point of points) {
      it(`${firstTurn ? "on a conversation's first turn" : "on a later turn"}, reloaded ${point.name}`, async () => {
        // A first turn has no earlier card to supersede.
        const cards = firstTurn ? point.cards.filter((c) => c.id !== "A0") : point.cards;
        const replay = firstTurn ? frames.filter((f) => f.event !== "tool.approval_superseded") : frames;
        const out = await reattachReplay(reload(cards, [], firstTurn), replay);
        if (!firstTurn) expect(statusOf(out, "A0")).toEqual(["rejected"]);
        expect(statusOf(out, "A1")).toEqual(["pending"]);
        const records = out.flatMap((m) => (m.approvals ?? []).filter((a) => a.id === "R"));
        expect(records).toHaveLength(1);
        expect(records[0]).toMatchObject({ status: "approved", recorded: true, resultText: RAN });
        expect(records[0].recordRunning).toBeUndefined();
        if (firstTurn) expect(out.some((m) => m.cardHolder)).toBe(false);
      });
    }
  }
});

describe("a staged card a reload read before it was finished", () => {
  // stage creates the row, then groups it and stores its described card,
  // then announces it: the announcement finishes the copy the reload read.
  it("takes its group from the announcement", async () => {
    const out = await reattachReplay(reload([pend("A1", "c1")]), [
      turnStarted,
      { event: "tool.approval_required", data: { approval_id: "A1", tool: TOOL, summary: { tool: TOOL }, group_id: "g-1" } },
      ...turnEnded,
    ]);
    const copies = out.flatMap((m) => (m.approvals ?? []).filter((a) => a.id === "A1"));
    expect(copies).toEqual([expect.objectContaining({ status: "pending", groupId: "g-1", toolCallId: "c1" })]);
  });
});

describe("a memory proposal and an approval on the reply a reload made to hold them", () => {
  const mp: MemoryProposal = { id: "mp", content: "deploys Fridays", status: "pending" };
  const proposed: Frame = { event: "memory.proposed", data: { proposal_id: "mp", content: "deploys Fridays" } };
  for (const order of ["the proposal first", "the approval first"] as const) {
    it(`goes once both have moved, ${order}`, async () => {
      const out = await reattachReplay(reload([pend("A1", "c1")], [mp], true), [
        turnStarted,
        ...(order === "the proposal first" ? [proposed, req("A1")] : [req("A1"), proposed]),
        { event: "text.delta", data: { text: "Done." } },
        { event: "turn.completed", data: { model: "m" } },
      ]);
      expect(out.some((m) => m.cardHolder)).toBe(false);
      expect(out.filter((m) => m.role === "assistant")).toHaveLength(1);
    });
  }

  it("stays while it still holds the proposal", async () => {
    const out = await reattachReplay(reload([pend("A1", "c1")], [mp], true), [
      turnStarted,
      req("A1"),
      { event: "text.delta", data: { text: "Done." } },
      { event: "turn.completed", data: { model: "m" } },
    ]);
    const holder = out.find((m) => m.cardHolder);
    expect(holder?.memoryProposals).toEqual([mp]);
    expect(holder?.approvals ?? []).toEqual([]);
    expect(statusOf(out, "A1")).toEqual(["pending"]);
  });
});

describe("a memory saved without a click", () => {
  it("is noted once on the turn's reply, though it arrives after the reply is done", async () => {
    const saved: Frame = {
      event: "memory.auto_saved",
      data: { id: "m1", content: "never email clients", kind: "constraint", conversation_id: CONV, team_chats: true },
    };
    const out = await reattachReplay(reload([]), [
      turnStarted,
      { event: "text.delta", data: { text: "Done." } },
      { event: "turn.completed", data: { model: "m" } },
      saved,
      saved,
    ]);
    const noted = out.filter((m) => m.autoSavedMemories?.length);
    expect(noted).toHaveLength(1);
    expect(noted[0]).toMatchObject({ role: "assistant", content: "Done." });
    expect(noted[0].autoSavedMemories).toEqual([{ id: "m1", content: "never email clients", kind: "constraint", teamChats: true }]);
  });
});

describe("a connector that needs signing in again", () => {
  it("shows one card on the turn's reply, with the server's destination", async () => {
    const reauth: Frame = {
      event: "connector.reauth_required",
      data: { id: "r1", connector: "Microsoft 365", can_reconnect: true, shared: false, reconnect_path: "/settings/connections?reconnect=c-1" },
    };
    const out = await reattachReplay(reload([]), [
      turnStarted,
      reauth,
      reauth,
      { event: "text.delta", data: { text: "I could not read your mail." } },
      { event: "turn.completed", data: { model: "m" } },
    ]);
    const cards = out.filter((m) => m.connectorReauths?.length);
    expect(cards).toHaveLength(1);
    expect(cards[0]).toMatchObject({ role: "assistant", content: "I could not read your mail." });
    expect(cards[0].connectorReauths).toEqual([
      { id: "r1", connector: "Microsoft 365", shared: false, reconnectPath: "/settings/connections?reconnect=c-1" },
    ]);
  });
});

describe("a supersede naming a card held back for an older page", () => {
  const user = (id: number, text: string): HistoryEntry => ({ id, role: "user", type: "text", content: { text } }) as HistoryEntry;
  const call = (id: number, callId: string): HistoryEntry =>
    ({ id, role: "assistant", type: "tool_call", content: { id: callId, name: TOOL, input: "{}" } }) as HistoryEntry;
  const reply = (id: number, text: string): HistoryEntry => ({ id, role: "assistant", type: "text", content: { text } }) as HistoryEntry;
  for (const server of ["names the cards", "names only the tool"] as const) {
    it(`keeps the older card rejected and the new one pending, when the supersede ${server}`, async () => {
      // The loaded part starts after A0's call, so the reload holds A0 back.
      const loaded = historyToMessages([reply(30, "Needs approval."), user(31, "no, q4")]);
      let n = 900;
      const held = attachTranscriptCards(loaded, [rej("A0", "c0"), pend("A1", "c1")], [], { moreNotLoaded: true, placeholderId: () => n++ });
      expect(held.deferred.map((a) => a.id)).toEqual(["A0"]);
      let out = await reattachReplay(held.messages, [
        turnStarted,
        sup(server === "names the cards" ? ["A0"] : undefined),
        req("A1"),
        ...turnEnded,
      ]);
      const page = historyToMessages([user(10, "deploy q3"), call(11, "c0"), reply(12, "Staged.")]);
      out = withEarlierPage(out, page, held.deferred, { first: true });
      expect(statusOf(out, "A0")).toEqual(["rejected"]);
      expect(statusOf(out, "A1")).toEqual(["pending"]);
    });
  }
});

describe("a supersede that names the cards it rejected", () => {
  // The replay stops right after the supersede (the stream closed there), so
  // nothing re-announces the card staged after it: only the names keep that
  // card pending, where matching by tool would cancel it until a reload.
  it("leaves a pending card of the same tool it does not name pending", async () => {
    const out = await reattachReplay(reload([rej("A0", "c0"), pend("A1", "c1")]), [turnStarted, sup(["A0"])]);
    expect(statusOf(out, "A0")).toEqual(["rejected"]);
    expect(statusOf(out, "A1")).toEqual(["pending"]);
  });
});
