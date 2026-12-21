import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useTurnStream } from "./useTurnStream";
import { hydrateResolvedApproval, type Approval, type Message } from "./history";
import { closedStream, createTurnStreamHarness } from "./turnStreamTestHarness";

// A call fleet recorded as run without asking (a notify-mode record, or
// Autonomous mode's receipt) that was then refused before it ran, or ran and
// failed, or ran with an outcome that leaves open whether it took effect: the
// live card and the reloaded one stop saying it ran as a success
// (tool.action_record_settled, the resolved row's is_err, not_run and
// execution_unknown), and both stay a record, since no one decided it.

const CONV = "conv-record-settled";
const NOT_RUN = "Not run: the run ended before this call started, so it did nothing.";
const RECORD = "Ran without asking: Autonomous mode is on for this chat.";
const REFUSED = (refusal: string) => `Approved without asking. ${refusal}`;
const UNKNOWN = "Ran without asking, outcome unknown: Autonomous mode is on for this chat.";
const UNWRITTEN = "Not run without asking: its record could not be written.";

function sse(frames: Array<{ event: string; data: unknown }>): string {
  return frames
    .map((f, i) => `id: ${i + 1}\nevent: ${f.event}\ndata: ${JSON.stringify(f.data)}\n\n`)
    .join("");
}

async function replay(frames: Array<{ event: string; data: unknown }>): Promise<Message> {
  const h = createTurnStreamHarness({
    conversationId: CONV,
    overrides: { loadConversation: async () => {} },
  });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === "/api/chat") {
        return new Response(closedStream([sse(frames)]), {
          status: 200,
          headers: { "content-type": "text/event-stream", "X-Fleet-Conversation-Id": CONV },
        });
      }
      if (url.includes("/queue")) return Response.json({ items: [] });
      if (url.includes("/inflight")) return Response.json({ inflight: false });
      return Response.json({});
    }),
  );
  const { result } = renderHook(() => useTurnStream(h.deps));
  await act(async () => {
    await result.current.submitPrompt("deploy the page");
  });
  const assistant = (h.store.get(CONV) ?? []).findLast((m) => m.role === "assistant");
  if (!assistant) throw new Error("no assistant message");
  return assistant;
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const recorded = {
  event: "tool.action_recorded",
  data: {
    approval_id: "ap-1",
    tool: "mcp_pages_deploy_page",
    summary: { tool: "mcp_pages_deploy_page" },
    result_text: RECORD,
  },
};

// A record as fleet writes it now: before its call runs, saying it is running.
const RUNNING = "Running without asking: Autonomous mode is on for this chat.";
const recordedRunning = {
  event: "tool.action_recorded",
  data: { ...recorded.data, result_text: RUNNING, record_running: true },
};

// A reload in the middle of a turn reads the turn's record before the turn's
// call is in history, so the record lands on the message before; the stream's
// replay then announces it again on the turn's own reply. There is one card,
// and the replay's later events reach it: it ends saying what became of the
// call, with no copy left saying the call is running.
async function reattachReplay(
  initial: Message[],
  frames: Array<{ event: string; data: unknown }>,
): Promise<Message[]> {
  const h = createTurnStreamHarness({
    conversationId: CONV,
    initial,
    overrides: { loadConversation: async () => {} },
  });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/inflight")) return Response.json({ inflight: true, turn_id: "t-replay" });
      if (url.includes("/stream")) {
        return new Response(closedStream([sse(frames)]), {
          status: 200,
          headers: { "content-type": "text/event-stream" },
        });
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

describe("a record a reload read in the middle of its turn", () => {
  const before = (approval: ReturnType<typeof hydrateResolvedApproval>): Message[] => [
    { id: 1, role: "user", content: "deploy the page", state: "done" },
    { id: 2, role: "assistant", content: "Deploying.", state: "done", approvals: [approval] },
  ];
  const hydrated = hydrateResolvedApproval({
    approval_id: "ap-1",
    tool: "mcp_pages_deploy_page",
    summary: {},
    status: "approved",
    result_text: RUNNING,
    record_running: true,
    recorded: true,
  });
  const copies = (messages: Message[]) =>
    messages.flatMap((m) => (m.approvals ?? []).filter((a) => a.id === "ap-1").map((a) => ({ message: m.id, a })));

  it("is one card, and says it ran once the replay says so", async () => {
    const messages = await reattachReplay(before(hydrated), [
      { event: "turn.started", data: { turn_id: "t-replay" } },
      { event: "tool.call", data: { id: "c1", name: "mcp_pages_deploy_page", input: "{}" } },
      recordedRunning,
      { event: "tool.result", data: { id: "c1", name: "mcp_pages_deploy_page", text: "{\"ok\":true}", is_err: false } },
      { event: "tool.action_record_ran", data: { approval_id: "ap-1", tool: "mcp_pages_deploy_page", result_text: RECORD } },
      { event: "turn.completed", data: { model: "vendor/one" } },
    ]);
    const found = copies(messages);
    expect(found).toHaveLength(1);
    expect(found[0].a).toMatchObject({ status: "approved", recorded: true, resultText: RECORD });
    expect(found[0].a.recordRunning).toBeUndefined();
    // On the turn's own reply, not the message before.
    expect(found[0].message).not.toBe(2);
  });

  it("is one card, and says it failed once the replay says so", async () => {
    const messages = await reattachReplay(before(hydrated), [
      { event: "turn.started", data: { turn_id: "t-replay" } },
      recordedRunning,
      { event: "tool.action_record_settled", data: { approval_id: "ap-1", tool: "mcp_pages_deploy_page", is_err: true, result_text: RECORD } },
      { event: "turn.completed", data: { model: "vendor/one" } },
    ]);
    const found = copies(messages);
    expect(found).toHaveLength(1);
    expect(found[0].a).toMatchObject({ status: "failed", recorded: true });
  });

  it("keeps what the reload read when the replay reaches only the announcement", async () => {
    const settled = hydrateResolvedApproval({
      approval_id: "ap-1",
      tool: "mcp_pages_deploy_page",
      summary: {},
      status: "approved",
      result_text: RECORD,
      is_err: false,
      recorded: true,
    });
    const messages = await reattachReplay(before(settled), [
      { event: "turn.started", data: { turn_id: "t-replay" } },
      recordedRunning,
    ]);
    const found = copies(messages);
    expect(found).toHaveLength(1);
    expect(found[0].a).toMatchObject({ status: "approved", resultText: RECORD });
    expect(found[0].a.recordRunning).toBeUndefined();
  });

  it("is one pending card when the replay announces a card the reload read", async () => {
    const pending = {
      id: "ap-p",
      tool: "mcp_pages_deploy_page",
      summary: { tool: "mcp_pages_deploy_page" },
      status: "pending" as const,
    };
    const messages = await reattachReplay(
      [
        { id: 1, role: "user", content: "deploy the page", state: "done" },
        { id: 2, role: "assistant", content: "", state: "done", approvals: [pending] },
      ],
      [
        { event: "turn.started", data: { turn_id: "t-replay" } },
        {
          event: "tool.approval_required",
          data: { approval_id: "ap-p", tool: "mcp_pages_deploy_page", summary: { tool: "mcp_pages_deploy_page" } },
        },
      ],
    );
    expect(messages.flatMap((m) => m.approvals ?? []).filter((a) => a.id === "ap-p")).toHaveLength(1);
  });

  it("is one memory proposal when the replay proposes one the reload read", async () => {
    const messages = await reattachReplay(
      [
        { id: 1, role: "user", content: "remember this", state: "done" },
        {
          id: 2,
          role: "assistant",
          content: "",
          state: "done",
          memoryProposals: [{ id: "mp-1", content: "likes short replies", status: "pending" }],
        },
      ],
      [
        { event: "turn.started", data: { turn_id: "t-replay" } },
        { event: "memory.proposed", data: { proposal_id: "mp-1", content: "likes short replies" } },
      ],
    );
    expect(messages.flatMap((m) => m.memoryProposals ?? []).filter((p) => p.id === "mp-1")).toHaveLength(1);
  });

  // The buffer the replay comes from keeps a bounded tail: when the
  // announcement has gone from it, the replay starts with later events, and
  // they reach the card where the reload put it.
  it("says it ran when the replay starts after the announcement", async () => {
    const messages = await reattachReplay(before(hydrated), [
      { event: "turn.started", data: { turn_id: "t-replay" } },
      { event: "tool.action_record_ran", data: { approval_id: "ap-1", tool: "mcp_pages_deploy_page", result_text: RECORD } },
      { event: "turn.completed", data: { model: "vendor/one" } },
    ]);
    const found = copies(messages);
    expect(found).toHaveLength(1);
    expect(found[0].message).toBe(2);
    expect(found[0].a).toMatchObject({ status: "approved", recorded: true, resultText: RECORD });
    expect(found[0].a.recordRunning).toBeUndefined();
  });

  // The first turn of a conversation: no reply exists, so the reload parks
  // the record on an empty reply made to hold it, which goes once the
  // announcement moves the record (no "finished without a written reply").
  it("leaves no empty reply behind on a conversation's first turn", async () => {
    const messages = await reattachReplay(
      [
        { id: 1, role: "user", content: "deploy the page", state: "done" },
        { id: 2, role: "assistant", content: "", state: "done", approvals: [hydrated], cardHolder: true },
      ],
      [
        { event: "turn.started", data: { turn_id: "t-replay" } },
        recordedRunning,
        { event: "tool.action_record_ran", data: { approval_id: "ap-1", tool: "mcp_pages_deploy_page", result_text: RECORD } },
        { event: "text.delta", data: { text: "Deployed." } },
        { event: "turn.completed", data: { model: "vendor/one" } },
      ],
    );
    expect(messages.some((m) => m.id === 2)).toBe(false);
    expect(messages.filter((m) => m.role === "assistant")).toHaveLength(1);
    const found = copies(messages);
    expect(found).toHaveLength(1);
    expect(found[0].a).toMatchObject({ resultText: RECORD });
  });
});

// A reload in the middle of a turn that superseded the tool's older card and
// staged a new one: the reload reads the new card pending, and the replay
// delivers the supersede before the new card's announcement.
describe("a card a reload read in the middle of the turn that superseded the one before it", () => {
  const older: Approval = { id: "ap-a", tool: "send_email", summary: { tool: "send_email" }, status: "rejected", resultText: "Superseded" };
  const newer: Approval = { id: "ap-b", tool: "send_email", summary: { tool: "send_email" }, status: "pending", toolCallId: "call-b" };
  const read: Message[] = [
    { id: 1, role: "user", content: "draft it", state: "done" },
    { id: 2, role: "assistant", content: "Drafted.", state: "done", approvals: [older, newer] },
    { id: 3, role: "user", content: "change the subject", state: "done" },
  ];
  const announced = {
    event: "tool.approval_required",
    data: { approval_id: "ap-b", tool: "send_email", summary: { tool: "send_email" } },
  };
  const cardsB = (messages: Message[]) => messages.flatMap((m) => (m.approvals ?? []).filter((a) => a.id === "ap-b"));

  it("stays pending when the supersede names the cards it rejected", async () => {
    const messages = await reattachReplay(read, [
      { event: "turn.started", data: { turn_id: "t-replay" } },
      { event: "tool.approval_superseded", data: { tool: "send_email", count: 1, approval_ids: ["ap-a"] } },
      announced,
    ]);
    expect(cardsB(messages)).toEqual([newer]);
  });

  it("stays pending when an older server's supersede names only the tool", async () => {
    const messages = await reattachReplay(read, [
      { event: "turn.started", data: { turn_id: "t-replay" } },
      { event: "tool.approval_superseded", data: { tool: "send_email", count: 1 } },
      announced,
    ]);
    expect(cardsB(messages)).toEqual([newer]);
  });

  it("is rejected when a later supersede names it", async () => {
    const messages = await reattachReplay(read, [
      { event: "turn.started", data: { turn_id: "t-replay" } },
      { event: "tool.approval_superseded", data: { tool: "send_email", count: 1, approval_ids: ["ap-a"] } },
      announced,
      { event: "tool.approval_superseded", data: { tool: "send_email", count: 1, approval_ids: ["ap-b"] } },
    ]);
    expect(cardsB(messages)).toMatchObject([{ status: "rejected" }]);
  });
});

describe("a recorded call that is still running", () => {
  it("is a running record, not a success, until its call returns", async () => {
    const m = await replay([
      { event: "tool.call", data: { id: "c1", name: "mcp_pages_deploy_page", input: "{}" } },
      recordedRunning,
      { event: "turn.completed", data: { model: "vendor/one" } },
    ]);
    const card = m.approvals?.find((a) => a.id === "ap-1");
    expect(card).toMatchObject({ status: "execution_unknown", recorded: true, recordRunning: true, resultText: RUNNING });
  });

  it("says it ran once its call succeeded", async () => {
    const m = await replay([
      { event: "tool.call", data: { id: "c1", name: "mcp_pages_deploy_page", input: "{}" } },
      recordedRunning,
      { event: "tool.result", data: { id: "c1", name: "mcp_pages_deploy_page", text: "{\"ok\":true}", is_err: false } },
      { event: "tool.action_record_ran", data: { approval_id: "ap-1", tool: "mcp_pages_deploy_page", result_text: RECORD } },
      { event: "turn.completed", data: { model: "vendor/one" } },
    ]);
    const card = m.approvals?.find((a) => a.id === "ap-1");
    expect(card).toMatchObject({ status: "approved", recorded: true, resultText: RECORD });
    expect(card?.recordRunning).toBeUndefined();
  });

  it("says it failed, with the row's new text, once its call failed", async () => {
    const m = await replay([
      { event: "tool.call", data: { id: "c1", name: "mcp_pages_deploy_page", input: "{}" } },
      recordedRunning,
      { event: "tool.result", data: { id: "c1", name: "mcp_pages_deploy_page", text: "upstream 400", is_err: true } },
      { event: "tool.action_record_settled", data: { approval_id: "ap-1", tool: "mcp_pages_deploy_page", is_err: true, result_text: RECORD } },
      { event: "turn.completed", data: { model: "vendor/one" } },
    ]);
    const card = m.approvals?.find((a) => a.id === "ap-1");
    expect(card).toMatchObject({ status: "failed", recorded: true, resultText: RECORD });
    expect(card?.recordRunning).toBeUndefined();
  });

  it("says its outcome is unknown once its call returned one", async () => {
    const m = await replay([
      { event: "tool.call", data: { id: "c1", name: "mcp_pages_deploy_page", input: "{}" } },
      recordedRunning,
      {
        event: "tool.action_record_settled",
        data: { approval_id: "ap-1", tool: "mcp_pages_deploy_page", execution_unknown: true, result_text: UNKNOWN },
      },
      { event: "turn.completed", data: { model: "vendor/one" } },
    ]);
    const card = m.approvals?.find((a) => a.id === "ap-1");
    expect(card).toMatchObject({ status: "execution_unknown", recorded: true, resultText: UNKNOWN });
    expect(card?.recordRunning).toBeUndefined();
  });

  it("reloads as running, and a record from before records said so as ran", () => {
    const running = hydrateResolvedApproval({
      approval_id: "ap-1",
      tool: "mcp_pages_deploy_page",
      summary: {},
      status: "approved",
      result_text: RUNNING,
      record_running: true,
      recorded: true,
    });
    expect(running).toMatchObject({ status: "execution_unknown", recorded: true, recordRunning: true });
    const old = hydrateResolvedApproval({
      approval_id: "ap-2",
      tool: "mcp_pages_deploy_page",
      summary: {},
      status: "approved",
      result_text: RECORD,
      is_err: false,
      recorded: true,
    });
    expect(old).toMatchObject({ status: "approved", recorded: true });
    expect(old.recordRunning).toBeUndefined();
  });
});

describe("a recorded call refused before it ran, or that failed, or whose outcome is unknown", () => {
  it("turns the live record into a not-run record when the turn ended first", async () => {
    const m = await replay([
      { event: "tool.call", data: { id: "c1", name: "mcp_pages_deploy_page", input: "{}" } },
      recorded,
      { event: "tool.result", data: { id: "c1", name: "mcp_pages_deploy_page", text: NOT_RUN, is_err: true, not_run: true } },
      {
        event: "tool.action_record_settled",
        data: { approval_id: "ap-1", tool: "mcp_pages_deploy_page", result_text: REFUSED(NOT_RUN), is_err: true, not_run: true },
      },
      { event: "turn.cancelled", data: { model: "vendor/one" } },
    ]);
    const card = m.approvals?.find((a) => a.id === "ap-1");
    expect(card).toMatchObject({ status: "failed", recorded: true, notRun: true, resultText: REFUSED(NOT_RUN) });
  });

  it("turns the live record into a failed record when its arguments were refused", async () => {
    const refusal = "invalid arguments: unexpected end of JSON input";
    const m = await replay([
      { event: "tool.call", data: { id: "c1", name: "mcp_pages_deploy_page", input: "{" } },
      recorded,
      { event: "tool.result", data: { id: "c1", name: "mcp_pages_deploy_page", text: refusal, is_err: true } },
      {
        event: "tool.action_record_settled",
        data: { approval_id: "ap-1", tool: "mcp_pages_deploy_page", result_text: REFUSED(refusal), is_err: true },
      },
      { event: "turn.completed", data: { model: "vendor/one" } },
    ]);
    const card = m.approvals?.find((a) => a.id === "ap-1");
    expect(card).toMatchObject({ status: "failed", recorded: true, resultText: REFUSED(refusal) });
    expect(card?.notRun).toBeUndefined();
  });

  it("turns the live record into a failed record, keeping its text, when the call ran and failed", async () => {
    const m = await replay([
      { event: "tool.call", data: { id: "c1", name: "mcp_pages_deploy_page", input: "{}" } },
      recorded,
      { event: "tool.result", data: { id: "c1", name: "mcp_pages_deploy_page", text: "upstream 500", is_err: true } },
      { event: "tool.action_record_settled", data: { approval_id: "ap-1", tool: "mcp_pages_deploy_page", is_err: true } },
      { event: "turn.completed", data: { model: "vendor/one" } },
    ]);
    const card = m.approvals?.find((a) => a.id === "ap-1");
    expect(card).toMatchObject({ status: "failed", recorded: true, resultText: RECORD });
    expect(card?.notRun).toBeUndefined();
  });

  it("turns the live record into an unknown outcome, neither a success nor a failure", async () => {
    const m = await replay([
      { event: "tool.call", data: { id: "c1", name: "mcp_pages_deploy_page", input: "{}" } },
      recorded,
      { event: "tool.result", data: { id: "c1", name: "mcp_pages_deploy_page", text: "connection reset", is_err: true } },
      {
        event: "tool.action_record_settled",
        data: { approval_id: "ap-1", tool: "mcp_pages_deploy_page", execution_unknown: true, result_text: UNKNOWN },
      },
      { event: "turn.completed", data: { model: "vendor/one" } },
    ]);
    const card = m.approvals?.find((a) => a.id === "ap-1");
    expect(card).toMatchObject({ status: "execution_unknown", recorded: true, resultText: UNKNOWN });
    expect(card?.notRun).toBeUndefined();
  });

  it("reloads an unknown outcome as one, and a record that could not be written as not run", () => {
    const unknown = hydrateResolvedApproval({
      approval_id: "ap-1",
      tool: "mcp_pages_deploy_page",
      summary: {},
      status: "approved",
      result_text: UNKNOWN,
      execution_unknown: true,
      recorded: true,
    });
    expect(unknown).toMatchObject({ status: "execution_unknown", recorded: true });
    expect(unknown.notRun).toBeUndefined();
    const unwritten = hydrateResolvedApproval({
      approval_id: "ap-2",
      tool: "mcp_pages_deploy_page",
      summary: {},
      status: "rejected",
      result_text: UNWRITTEN,
      recorded: true,
    });
    expect(unwritten).toMatchObject({ status: "rejected", recorded: true, notRun: true });
    // A person's decline is not that.
    const declined = hydrateResolvedApproval({
      approval_id: "ap-3",
      tool: "mcp_pages_deploy_page",
      summary: {},
      status: "rejected",
      result_text: "Declined by user.",
    });
    expect(declined.notRun).toBeUndefined();
  });

  it("reloads the record as not run, or as failed, and still as a record", () => {
    const notRun = hydrateResolvedApproval({
      approval_id: "ap-1",
      tool: "mcp_pages_deploy_page",
      summary: {},
      status: "approved",
      result_text: REFUSED(NOT_RUN),
      is_err: true,
      not_run: true,
      recorded: true,
    });
    expect(notRun).toMatchObject({ status: "failed", notRun: true, recorded: true });
    // A row from a server without the flag: the not-run text still says so.
    const byText = hydrateResolvedApproval({
      approval_id: "ap-2",
      tool: "mcp_pages_deploy_page",
      summary: {},
      status: "approved",
      result_text: NOT_RUN,
      is_err: true,
    });
    expect(byText.notRun).toBe(true);
    const failed = hydrateResolvedApproval({
      approval_id: "ap-3",
      tool: "mcp_pages_deploy_page",
      summary: {},
      status: "approved",
      result_text: RECORD,
      is_err: true,
      recorded: true,
    });
    expect(failed).toMatchObject({ status: "failed", recorded: true });
    expect(failed.notRun).toBeUndefined();
  });
});
