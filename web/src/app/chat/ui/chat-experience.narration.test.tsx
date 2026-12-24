import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ChatExperience } from "./chat-experience";
import { ChatToastProvider } from "./ChatToasts";
import { clearChatSession } from "./chatSessionStore";
import { withoutHistoryWindow } from "./historyWindow.testing";

// jsdom has no layout, so the real virtualizer mounts no transcript rows.
vi.mock("@tanstack/react-virtual", () => ({
  useVirtualizer: (opts: { count: number; getItemKey: (i: number) => string | number }) => ({
    getVirtualItems: () =>
      Array.from({ length: opts.count }, (_, i) => ({
        index: i,
        key: opts.getItemKey(i),
        start: i * 180,
        size: 180,
        end: (i + 1) * 180,
        lane: 0,
      })),
    getTotalSize: () => opts.count * 180,
    measureElement: () => {},
    scrollToIndex: () => {},
    getOffsetForIndex: () => [0, "start"],
  }),
}));

// The default chat view while the agent works (owner + designer review,
// 2026-10-20). A tool-using turn streams the model's narration ahead of each
// call; the default view used to render it as the reply — sentences glued
// together, internals on show, and the working status gone from the first
// word on. It now shows the status line until the answer arrives, and "Show
// details" carries the narration as "Working notes". Driven through the real
// ChatExperience with a stream the test feeds frame by frame, so each
// assertion is what a person sees at that moment of the turn.

const CONV = "conv-narration";
const NARRATION_1 = "Let me look up the deal first.";
const NARRATION_2 = "Found it. Now I'll check its targeting.";
const ANSWER = "The deal is live and targets the US only.";

type Frame = { event: string; data: unknown };

function controlledStream() {
  const encoder = new TextEncoder();
  let controller!: ReadableStreamDefaultController<Uint8Array>;
  let id = 0;
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      controller = c;
    },
  });
  return {
    body,
    async push(...frames: Frame[]) {
      await act(async () => {
        for (const f of frames) {
          id += 1;
          controller.enqueue(
            encoder.encode(`id: ${id}\nevent: ${f.event}\ndata: ${JSON.stringify(f.data)}\n\n`),
          );
        }
        // Let the pump read, parse and apply (text.delta honors a 250 ms
        // minimum-thinking delay on the first chunk).
        await new Promise((r) => setTimeout(r, 300));
      });
    },
    async close() {
      await act(async () => {
        controller.close();
        await new Promise((r) => setTimeout(r, 50));
      });
    },
  };
}

function mockBackend(stream: ReturnType<typeof controlledStream>) {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = withoutHistoryWindow(String(input));
      const method = init?.method ?? "GET";
      if (method === "POST" && url === "/api/chat") {
        return new Response(stream.body, {
          status: 200,
          headers: { "content-type": "text/event-stream", "X-Fleet-Conversation-Id": CONV },
        });
      }
      if (url === "/api/conversations") return json({ conversations: [] });
      if (url === "/api/conversations?archived=true") return json({ conversations: [] });
      if (url.endsWith("/inflight")) return json({ inflight: false });
      if (url.includes("/queue")) return json({ items: [] });
      return json({}, 404);
    }),
  );
}

async function sendPrompt() {
  render(
    <ChatToastProvider>
      <ChatExperience initialUserEmail="user@example.com" />
    </ChatToastProvider>,
  );
  const composer = await screen.findByRole("textbox", { name: /message/i });
  fireEvent.change(composer, { target: { value: "Is deal 42 live?" } });
  fireEvent.keyDown(composer, { key: "Enter" });
  await screen.findByTestId("assistant-working-status");
}

const status = () => screen.getByTestId("assistant-working-status");
const detailsToggle = () => {
  if (!screen.queryByTestId("composer-more-popover")) {
    fireEvent.click(screen.getByTestId("composer-more-button"));
  }
  return screen.getByTestId("composer-details-toggle");
};

beforeEach(() => {
  vi.stubGlobal(
    "matchMedia",
    vi.fn(() => ({
      matches: false,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
    })),
  );
  Element.prototype.scrollIntoView = vi.fn();
  vi.spyOn(console, "error").mockImplementation(() => {});
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  clearChatSession();
  try {
    window.localStorage.clear();
  } catch {
    // storage unavailable: nothing to reset
  }
});

describe("the default view while the agent works", () => {
  it("shows a status line, not the narration, and keeps the narration for Show details", async () => {
    const stream = controlledStream();
    mockBackend(stream);
    await sendPrompt();
    expect(status()).toHaveTextContent("Thinking");

    // The model narrates, then calls a tool: the status line stays up and
    // names the step; the narration never shows as the reply.
    await stream.push({ event: "text.delta", data: { text: NARRATION_1 } });
    expect(screen.queryByText(NARRATION_1)).toBeNull();
    expect(status()).toHaveTextContent("Thinking");
    await stream.push({
      event: "tool.call",
      data: { id: "call-1", name: "bash", input: '{"command":"lookup 42"}' },
    });
    expect(status()).toHaveTextContent("Running shell");
    expect(screen.queryByText(NARRATION_1)).toBeNull();

    // The next step's narration arrives already separated by the server.
    await stream.push(
      { event: "tool.result", data: { id: "call-1", name: "bash", text: "ok", is_err: false } },
      { event: "text.delta", data: { text: `\n\n${NARRATION_2}` } },
      { event: "tool.call", data: { id: "call-2", name: "bash", input: '{"command":"targeting 42"}' } },
    );
    expect(screen.queryByText(/Found it/)).toBeNull();
    expect(status()).toHaveTextContent("Running shell");

    // Show details: the narration is there, as two paragraphs, not
    // "first.Found it."
    fireEvent.click(detailsToggle());
    const notes = (await screen.findByText("Working notes")).closest("div") as HTMLElement;
    expect(within(notes).getByText(NARRATION_1)).toBeInTheDocument();
    expect(within(notes).getByText(NARRATION_2)).toBeInTheDocument();
    expect(notes.textContent).not.toContain("first.Found");
    fireEvent.click(detailsToggle());

    // The answer streams and is replaced by the persisted final text.
    await stream.push(
      { event: "tool.result", data: { id: "call-2", name: "bash", text: "US", is_err: false } },
      { event: "text.delta", data: { text: `\n\n${ANSWER}` } },
      { event: "text.replace", data: { text: ANSWER } },
      { event: "turn.completed", data: { model: "vendor/one", cost_usd: 0 } },
    );
    await stream.close();
    expect(await screen.findByText(ANSWER)).toBeInTheDocument();
    expect(screen.queryByTestId("assistant-working-status")).toBeNull();
    expect(screen.queryByText(NARRATION_1)).toBeNull();
    expect(screen.queryByText(NARRATION_2)).toBeNull();
  });

  it("says what the tools are on, counts the steps done, and keeps the last one between steps", async () => {
    const stream = controlledStream();
    mockBackend(stream);
    await sendPrompt();
    const bridged = (id: string, name: string, args: unknown) => ({ event: "tool.call", data: { id, name: "tool_call", input: JSON.stringify({ name, arguments: args }) } });
    const done = (id: string, name: string) => ({ event: "tool.result", data: { id, name, text: "ok", is_err: false } });
    const text = () => status().textContent;
    await stream.push(bridged("a", "mcp_explorer_search_emails", { query: "Amazon" }));
    expect(text()).toBe("Searching inbox for “Amazon”");
    await stream.push(bridged("b", "mcp_explorer_search_emails", { query: "Target" }), { event: "tool.call", data: { id: "c", name: "view_file", input: '{"path":"/workspace/x/plan.md"}' } });
    expect(text()).toBe("Searching inbox (2) · Reading file");
    await stream.push(bridged("d", "mcp_fastio_helpers_find", { query: "q" }));
    expect(text()).toBe("Searching inbox (2) +2 more");
    await stream.push(done("a", "tool_call"));
    expect(screen.getByTestId("assistant-working-steps")).toHaveTextContent("· 1 step");
    await stream.push(done("b", "tool_call"), done("d", "tool_call"), done("c", "view_file"));
    // Between steps: the newest call, not "Thinking", and no folder names.
    expect(text()).toBe("Searching Fast.io for “q”· 4 steps");

    // Show details has the calls themselves, so the count goes.
    fireEvent.click(detailsToggle());
    expect(screen.queryByTestId("assistant-working-steps")).toBeNull();
    fireEvent.click(detailsToggle());
    await stream.push({ event: "text.replace", data: { text: ANSWER } }, { event: "turn.completed", data: { model: "vendor/one", cost_usd: 0 } });
    await stream.close();
    expect(screen.queryByTestId("assistant-working-steps")).toBeNull();
  });

  it("lists at most the last three finished steps, only with details off, until the answer shows", async () => {
    const stream = controlledStream();
    mockBackend(stream);
    await sendPrompt();
    const list = () => screen.queryByTestId("assistant-recent-steps");
    const lines = () => within(list()!).getAllByRole("listitem").map((li) => li.textContent);
    const call = (id: string, name: string, input = "{}") => ({ event: "tool.call", data: { id, name, input } });
    const done = (id: string, name: string, is_err = false) => ({ event: "tool.result", data: { id, name, text: "raw output", is_err } });
    await stream.push(call("a", "bash"));
    expect(list()).toBeNull();
    await stream.push(
      done("a", "bash"),
      call("b", "run_python"), done("b", "run_python"),
      call("e", "web_fetch"), done("e", "web_fetch", true),
      call("c", "web_search", '{"query":"Amazon"}'), done("c", "web_search"),
      call("d", "view_file", '{"path":"/workspace/protocols/fastio-mcp.md"}'), done("d", "view_file"),
      call("f", "xlsx_workbook", '{"action":"set_cell","path":"out/qa_test.xlsx"}'),
    );
    // The oldest step has gone, the failed one was never a step, and nothing
    // of the output or the folders shows.
    expect(lines()).toEqual(["Running Python", "Searching the web for “Amazon”", "Reading fastio-mcp.md"]);
    expect(status().textContent).toBe("Updating qa_test.xlsx· 4 steps");
    for (const li of within(list()!).getAllByRole("listitem")) expect(li).toHaveClass("motion-reduce:animate-none");

    fireEvent.click(detailsToggle());
    expect(list()).toBeNull();
    fireEvent.click(detailsToggle());
    expect(list()).not.toBeNull();

    await stream.push(done("f", "xlsx_workbook"), { event: "text.delta", data: { text: `${"The deal is live. ".repeat(20)}Done.` } });
    await waitFor(() => expect(list()).toBeNull());
    await stream.push({ event: "text.replace", data: { text: ANSWER } }, { event: "turn.completed", data: { model: "vendor/one", cost_usd: 0 } });
    await stream.close();
    expect(await screen.findByText(ANSWER)).toBeInTheDocument();
    expect(list()).toBeNull();
  });

  it("says Answering now… instead of the last tool once asked to", async () => {
    const stream = controlledStream();
    mockBackend(stream);
    await sendPrompt();
    await stream.push(
      { event: "tool.call", data: { id: "a", name: "bash", input: "{}" } },
      { event: "tool.result", data: { id: "a", name: "bash", text: "ok", is_err: false } },
      { event: "tool.call", data: { id: "b", name: "view_file", input: "{}" } },
    );
    expect(status()).toHaveTextContent("Reading file· 1 step");
    await stream.push({ event: "turn.progress", data: { finishing: true } });
    expect(status().textContent).toBe("Answering now…");
  });

  it("streams a long answer as before, without waiting for the turn to end", async () => {
    const stream = controlledStream();
    mockBackend(stream);
    await sendPrompt();
    const long = `${"The deal is live. ".repeat(20)}Targeting is US only.`;
    await stream.push({ event: "text.delta", data: { text: long } });
    await waitFor(() => expect(screen.getByText(/Targeting is US only\./)).toBeInTheDocument());
    expect(screen.queryByTestId("assistant-working-status")).toBeNull();
  });

  it("keeps a stopped turn's whole partial transcript, narration included", async () => {
    const stream = controlledStream();
    mockBackend(stream);
    await sendPrompt();
    await stream.push(
      { event: "text.delta", data: { text: NARRATION_1 } },
      { event: "tool.call", data: { id: "call-1", name: "bash", input: "{}" } },
      { event: "tool.result", data: { id: "call-1", name: "bash", text: "ok", is_err: false } },
      { event: "text.delta", data: { text: `\n\n${NARRATION_2}` } },
      { event: "turn.cancelled", data: { model: "vendor/one" } },
    );
    await stream.close();
    expect(await screen.findByText(NARRATION_1)).toBeInTheDocument();
    expect(screen.getByText(NARRATION_2)).toBeInTheDocument();
  });
});
