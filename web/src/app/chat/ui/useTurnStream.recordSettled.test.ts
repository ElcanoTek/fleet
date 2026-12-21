import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useTurnStream } from "./useTurnStream";
import { hydrateResolvedApproval, type Message } from "./history";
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
