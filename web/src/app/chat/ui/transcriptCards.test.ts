import { describe, expect, it } from "vitest";
import { hydrateResolvedApproval, type Approval, type MemoryProposal, type Message } from "./history";
import { attachLeftoverApprovals, attachTranscriptCards } from "./historyWindow";
import {
  patchApproval,
  patchMemoryProposal,
  placeApproval,
  placeMemoryProposal,
  supersedeApprovals,
} from "./transcriptCards";

// One card per approval and per memory proposal, wherever the transcript got
// it from (transcriptCards.ts): a reload in the middle of a turn reads the
// turn's cards, then the stream replays the turn and announces them again.

const card = (id: string, over: Partial<Approval> = {}): Approval => ({
  id,
  tool: "mcp_pages_deploy_page",
  summary: { tool: "mcp_pages_deploy_page" },
  status: "pending",
  ...over,
});
const copies = (messages: Message[], id: string) =>
  messages.flatMap((m) => (m.approvals ?? []).filter((a) => a.id === id).map((a) => ({ message: m.id, a })));
const SUPERSEDED = "Superseded by a newer call.";

describe("placeApproval", () => {
  it("moves the copy on screen to the turn's reply, as it is", () => {
    const read = card("ap", { status: "approved", recorded: true, resultText: "Ran without asking: x" });
    const out = placeApproval(
      [
        { id: 1, role: "user", content: "deploy", state: "done" },
        { id: 2, role: "assistant", content: "Before.", state: "done", approvals: [read] },
        { id: 3, role: "assistant", content: "", state: "streaming" },
      ],
      3,
      card("ap", { recordRunning: true, recorded: true }),
    );
    expect(copies(out, "ap")).toEqual([{ message: 3, a: read }]);
  });

  // The row is written in steps before it is announced: a record is inserted
  // pending and then marked running, a staged card is inserted before it is
  // grouped and given its described card. A reload between the steps reads a
  // pending, incomplete copy; the announcement carries the finished row.
  it("lets the announcement finish a copy nobody has decided, keeping what only the copy holds", () => {
    const readEarly = card("ap", { toolCallId: "call-1", decisionError: "Try again." });
    const reply: Message = { id: 3, role: "assistant", content: "", state: "streaming" };
    const before: Message[] = [{ id: 2, role: "assistant", content: "", state: "done", approvals: [readEarly] }, reply];
    const RUNNING = "Running without asking: x";
    const asRecord = placeApproval(
      before,
      3,
      card("ap", { status: "execution_unknown", recorded: true, recordRunning: true, resultText: RUNNING }),
    );
    expect(copies(asRecord, "ap")).toEqual([
      {
        message: 3,
        a: card("ap", {
          status: "execution_unknown",
          recorded: true,
          recordRunning: true,
          resultText: RUNNING,
          toolCallId: "call-1",
          decisionError: "Try again.",
        }),
      },
    ]);
    const staged = placeApproval(before, 3, card("ap", { groupId: "g-1", expiresAt: 1_900_000_000 }));
    expect(copies(staged, "ap")[0].a).toMatchObject({ groupId: "g-1", expiresAt: 1_900_000_000, toolCallId: "call-1" });
  });

  it("moves a copy someone decided as it is: answered, settled, or running", () => {
    for (const decided of [
      card("ap", { executing: true }),
      card("ap", { status: "approved", resultText: "Done." }),
      card("ap", { status: "rejected", resultText: "Cancelled." }),
    ]) {
      const out = placeApproval(
        [
          { id: 2, role: "assistant", content: "", state: "done", approvals: [decided] },
          { id: 3, role: "assistant", content: "", state: "streaming" },
        ],
        3,
        card("ap", { groupId: "g-1" }),
      );
      expect(copies(out, "ap")).toEqual([{ message: 3, a: decided }]);
    }
  });

  it("lets a memory proposal's announcement finish a pending copy, and keeps an answered one", () => {
    const reply: Message = { id: 3, role: "assistant", content: "", state: "streaming" };
    const on = (p: MemoryProposal): Message[] => [{ id: 2, role: "assistant", content: "", state: "done", memoryProposals: [p] }, reply];
    const announced: MemoryProposal = { id: "mp", content: "deploys on Fridays", status: "pending", kind: "preference" };
    const pending = placeMemoryProposal(on({ id: "mp", content: "deploys on Fridays", status: "pending" }), 3, announced);
    expect(pending[1].memoryProposals).toEqual([announced]);
    const saved: MemoryProposal = { id: "mp", content: "deploys on Fridays", status: "saved" };
    expect(placeMemoryProposal(on(saved), 3, announced)[1].memoryProposals).toEqual([saved]);
  });

  it("leaves the transcript as it is when the reply is not in it", () => {
    const msgs: Message[] = [
      { id: 1, role: "user", content: "x", state: "done" },
      { id: 2, role: "assistant", content: "y", state: "done", approvals: [card("ap")] },
    ];
    expect(placeApproval(msgs, 999, card("ap"))).toBe(msgs);
  });

  // The first turn of a conversation has no reply to fall back on, so the
  // reload parks the turn's cards on an empty reply made to hold them. The
  // replay moves them to the turn's own reply; the holder, left empty, would
  // read "The assistant finished without a written reply."
  it("removes the empty reply a reload made to hold the cards once the last one moves", () => {
    const loaded: Message[] = [{ id: 1, role: "user", content: "deploy it", state: "done" }];
    const running = card("ap", { status: "approved", recorded: true, recordRunning: true });
    const memory: MemoryProposal = { id: "mp", content: "deploys on Fridays", status: "pending" };
    const held = attachTranscriptCards(loaded, [running], [memory], { moreNotLoaded: false, placeholderId: () => 100 });
    expect(held.messages[1]).toMatchObject({ id: 100, cardHolder: true });
    let msgs: Message[] = [...held.messages, { id: 101, role: "assistant", content: "", state: "streaming" }];
    msgs = placeApproval(msgs, 101, running);
    // The proposal is still on the holder, so the holder stays.
    expect(msgs.map((m) => m.id)).toEqual([1, 100, 101]);
    msgs = placeMemoryProposal(msgs, 101, memory);
    expect(msgs.map((m) => m.id)).toEqual([1, 101]);
    expect(msgs[1]).toMatchObject({ approvals: [running], memoryProposals: [memory] });
  });

  it("keeps an empty reply that was a reply", () => {
    const msgs = placeApproval(
      [
        { id: 1, role: "user", content: "deploy", state: "done" },
        { id: 2, role: "assistant", content: "", state: "done", approvals: [card("ap")] },
        { id: 3, role: "assistant", content: "", state: "streaming" },
      ],
      3,
      card("ap"),
    );
    expect(msgs.map((m) => m.id)).toEqual([1, 2, 3]);
  });

  // A paginated reload of a turn whose record is still running: the replay
  // moves the record and settles it; loading the first message later adds no
  // second copy.
  it("leaves one record after a paginated reload once the first message loads", () => {
    const running = hydrateResolvedApproval({
      approval_id: "ap-1",
      tool: "mcp_pages_deploy_page",
      tool_call_id: "call-1",
      summary: {},
      status: "approved",
      result_text: "Running without asking: x",
      record_running: true,
      recorded: true,
    });
    const loaded: Message[] = [
      { id: 10, role: "assistant", content: "older reply", state: "done" },
      { id: 11, role: "user", content: "deploy it", state: "done" },
    ];
    const held = attachTranscriptCards(loaded, [running], [], { moreNotLoaded: true, placeholderId: () => 100 });
    let msgs: Message[] = [...held.messages, { id: 12, role: "assistant", content: "", state: "streaming" }];
    msgs = placeApproval(msgs, 12, running);
    msgs = patchApproval(msgs, "ap-1", (a) => ({ ...a, recordRunning: undefined, resultText: "Ran without asking: x" }));
    msgs = attachLeftoverApprovals([{ id: 1, role: "user", content: "hi", state: "done" }, ...msgs], held.deferred);
    const found = copies(msgs, "ap-1");
    expect(found).toHaveLength(1);
    expect(found[0]).toMatchObject({ message: 12, a: { resultText: "Ran without asking: x" } });
    expect(found[0].a.recordRunning).toBeUndefined();
  });
});

describe("supersedeApprovals", () => {
  const transcript = (...approvals: Approval[]): Message[] => [
    { id: 1, role: "user", content: "deploy", state: "done" },
    { id: 2, role: "assistant", content: "", state: "done", approvals },
  ];

  it("rejects exactly the cards the server names", () => {
    const out = supersedeApprovals(
      transcript(card("older"), card("newer"), card("other-tool", { tool: "send_email" })),
      { tool: "mcp_pages_deploy_page", approvalIds: ["older", "other-tool"] },
      SUPERSEDED,
    );
    const byId = Object.fromEntries((out[1].approvals ?? []).map((a) => [a.id, a]));
    expect(byId.older).toMatchObject({ status: "rejected", resultText: SUPERSEDED });
    expect(byId.older.beforeToolSupersede).toBeUndefined();
    // Not named, though the same tool's and pending: a card staged after the
    // supersede, which a reload has on screen while the replay re-delivers it.
    expect(byId.newer).toMatchObject({ status: "pending" });
    expect(byId["other-tool"]).toMatchObject({ status: "rejected" });
  });

  it("falls back to the tool for an older server, minus the kept batch and a running card", () => {
    const out = supersedeApprovals(
      transcript(card("older"), card("kept"), card("running", { executing: true }), card("mail", { tool: "send_email" })),
      { tool: "mcp_pages_deploy_page", keptIds: ["kept"] },
      SUPERSEDED,
    );
    const byId = Object.fromEntries((out[1].approvals ?? []).map((a) => [a.id, a]));
    expect(byId.older).toMatchObject({ status: "rejected", resultText: SUPERSEDED, beforeToolSupersede: card("older") });
    expect(byId.kept.status).toBe("pending");
    expect(byId.running.status).toBe("pending");
    expect(byId.mail.status).toBe("pending");
  });

  it("returns the transcript as it is when no card changes", () => {
    const msgs = transcript(card("a", { status: "approved" }));
    expect(supersedeApprovals(msgs, { tool: "mcp_pages_deploy_page" }, SUPERSEDED)).toBe(msgs);
    expect(supersedeApprovals(msgs, { tool: "mcp_pages_deploy_page", approvalIds: ["a"] }, SUPERSEDED)).toBe(msgs);
  });

  // An older server's supersede names only the tool, so a replay cancels the
  // pending card a reload read for the turn that superseded the one before
  // it. The card's own announcement follows: the supersede came before the
  // card existed, and the card is put back, approvable.
  it("a card an older server's supersede cancelled by tool is put back by its announcement", () => {
    const pending = card("ap-b", { toolCallId: "call-b", expiresAt: 1_900_000_000 });
    let msgs = transcript(card("ap-a", { status: "rejected", resultText: "Superseded" }), pending);
    msgs = [...msgs, { id: 3, role: "assistant", content: "", state: "streaming" }];
    msgs = supersedeApprovals(msgs, { tool: "mcp_pages_deploy_page" }, SUPERSEDED);
    expect(copies(msgs, "ap-b")[0].a.status).toBe("rejected");
    msgs = placeApproval(msgs, 3, card("ap-b"));
    expect(copies(msgs, "ap-b")).toEqual([{ message: 3, a: pending }]);
  });

  it("a card the server named stays rejected when its announcement is replayed", () => {
    let msgs: Message[] = [...transcript(card("ap-a")), { id: 3, role: "assistant", content: "", state: "streaming" }];
    msgs = supersedeApprovals(msgs, { tool: "mcp_pages_deploy_page", approvalIds: ["ap-a"] }, SUPERSEDED);
    msgs = placeApproval(msgs, 3, card("ap-a"));
    expect(copies(msgs, "ap-a")).toEqual([{ message: 3, a: card("ap-a", { status: "rejected", resultText: SUPERSEDED }) }]);
  });
});

describe("patchApproval and patchMemoryProposal", () => {
  it("update a card wherever it is, and return a transcript they leave alone as it was", () => {
    const memory: MemoryProposal = { id: "mp", content: "likes charts", status: "pending" };
    const msgs: Message[] = [
      { id: 2, role: "assistant", content: "", state: "done", approvals: [card("ap")] },
      { id: 4, role: "assistant", content: "", state: "done", memoryProposals: [memory] },
    ];
    const approved = patchApproval(msgs, "ap", (a) => ({ ...a, status: "approved" }));
    expect(approved[0].approvals?.[0].status).toBe("approved");
    expect(approved[1]).toBe(msgs[1]);
    const dismissed = patchMemoryProposal(msgs, "mp", (p) => ({ ...p, status: "dismissed" }));
    expect(dismissed[1].memoryProposals?.[0].status).toBe("dismissed");
    expect(dismissed[0]).toBe(msgs[0]);
    expect(patchApproval(msgs, "missing", (a) => ({ ...a, status: "approved" }))).toBe(msgs);
    expect(patchMemoryProposal(msgs, "missing", (p) => ({ ...p, status: "saved" }))).toBe(msgs);
  });
});
