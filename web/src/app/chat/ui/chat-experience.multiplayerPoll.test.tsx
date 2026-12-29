import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import {
  ChatExperience,
  MULTIPLAYER_POLL_MS,
  OUTSIDE_TURN_POLL_TIMEOUT_MS,
  type ConversationSummary,
} from "./chat-experience";
import { clearChatSession } from "./chatSessionStore";
import type { HistoryEntry } from "./history";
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

// QA #2101: a teammate's turn in an open Multiplayer chat showed only after a
// reload. The idle tab now asks for turns it did not start, and re-reads the
// chat once for one that finished between two polls.
function mockBackend(multiplayer: boolean) {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  const conv: ConversationSummary = {
    id: "conv-a",
    title: "Room",
    persona: "assistant",
    model: "vendor/one",
    pinned: false,
    updated_at: 1767225600,
    multiplayer,
  };
  const state = { turn: "", inflight: false, failNextRead: false, stallNextInflight: false };
  const history: HistoryEntry[] = [
    { id: 1, type: "text", role: "user", content: { text: "Hello room." } },
    { id: 2, type: "text", role: "assistant", content: { text: "Hello." } },
  ];
  // What the server says is stored (GET .../inflight and the chat read).
  const mark = () => ({ last_id: history[history.length - 1].id, rows: history.length, id_sum: history.reduce((n, e) => n + (e.id ?? 0), 0) });
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    if (init?.method && init.method !== "GET") return json({}, 500);
    if (url === "/api/conversations") return json({ conversations: [conv] });
    if (url === "/api/conversations?archived=true") return json({ conversations: [] });
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
    if (url === "/api/conversations/conv-a") {
      if (state.failNextRead) {
        state.failNextRead = false;
        return json({ error: "temporary error" }, 503);
      }
      return json({ conversation: conv, history: [...history], history_mark: mark(), schedules: [] });
    }
    if (url === "/api/conversations/conv-a/inflight") {
      if (state.stallNextInflight) {
        state.stallNextInflight = false;
        return await new Promise<Response>((_, reject) => {
          init?.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")), {
            once: true,
          });
        });
      }
      return json({
        ...(state.turn
          ? { inflight: state.inflight, turn_id: state.turn, last_event_id: 9 }
          : { inflight: false }),
        history_mark: mark(),
        open_cards: { approvals: [], running: [], memories: [] },
      });
    }
    if (url.startsWith("/api/conversations/conv-a/stream")) {
      const sse = [
        'id: 1\nevent: turn.started\ndata: {"turn_id":"turn-carol"}\n\n',
        'id: 2\nevent: user.message\ndata: {"text":"Carol live.","sender_email":"carol@example.com"}\n\n',
        'id: 3\nevent: text.delta\ndata: {"text":"Hi Carol."}\n\n',
        'id: 4\nevent: turn.completed\ndata: {"turn_id":"turn-carol"}\n\n',
      ].join("");
      // A turn that is over is stored.
      if (state.inflight) {
        const said = { text: "Carol live.", sender_email: "carol@example.com" };
        if (!history.some((r) => (r.content as { text?: string }).text === said.text)) history.push({ id: 6, type: "text", role: "user", content: said });
        history.push({ id: 7, type: "text", role: "assistant", content: { text: "Hi Carol." } });
      }
      state.inflight = false;
      return new Response(sse, {
        status: 200,
        headers: { "Content-Type": "text/event-stream" },
      });
    }
    if (url.includes("/queue")) return json({ items: [] });
    return json({}, 404);
  });
  vi.stubGlobal("fetch", fetchMock);
  const reads = () =>
    fetchMock.mock.calls.filter(([u]) => withoutHistoryWindow(String(u)) === "/api/conversations/conv-a").length;
  const teammateTurn = () => {
    state.turn = "turn-bob";
    state.inflight = false;
    history.push(
      { id: 3, type: "text", role: "user", content: { text: "Bob here.", sender_email: "bob@example.com" } },
      { id: 4, type: "text", role: "assistant", content: { text: "Hi Bob." } },
    );
  };
  const liveTurnAfterMissed = () => {
    teammateTurn();
    state.turn = "turn-carol";
    state.inflight = true;
  };
  const liveTurnStored = () => {
    state.turn = "turn-carol";
    state.inflight = true;
    history.push({ id: 5, type: "text", role: "user", content: { text: "Carol live." } });
  };
  const failNextRead = () => {
    state.failNextRead = true;
  };
  const stallNextInflight = () => {
    state.stallNextInflight = true;
  };
  return { reads, teammateTurn, liveTurnAfterMissed, liveTurnStored, failNextRead, stallNextInflight };
}

let visibility: DocumentVisibilityState = "visible";
function setVisibility(next: DocumentVisibilityState) {
  visibility = next;
  document.dispatchEvent(new Event("visibilitychange"));
}

async function advance(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

async function openChat() {
  render(<ChatExperience initialUserEmail="user@example.com" />);
  expect(await screen.findByText("Hello.")).toBeInTheDocument();
}

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  visibility = "visible";
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => visibility });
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
  vi.useRealTimers();
  delete (document as { visibilityState?: unknown }).visibilityState;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  clearChatSession();
  window.history.replaceState(null, "", "/");
});

describe("an open Multiplayer chat follows a teammate's turn", () => {
  it("shows a turn that ran between two polls, and reads the chat once for it", async () => {
    const backend = mockBackend(true);
    await openChat();
    const before = backend.reads();
    backend.teammateTurn();
    await advance(MULTIPLAYER_POLL_MS);
    await waitFor(() => expect(screen.getByText("Hi Bob.")).toBeInTheDocument());
    expect(screen.getByText("Bob here.")).toBeInTheDocument();
    await advance(MULTIPLAYER_POLL_MS * 3);
    expect(backend.reads()).toBe(before + 1);
  });

  it("asks nothing while the tab is hidden", async () => {
    const backend = mockBackend(true);
    await openChat();
    const before = backend.reads();
    setVisibility("hidden");
    backend.teammateTurn();
    await advance(MULTIPLAYER_POLL_MS * 4);
    expect(backend.reads()).toBe(before);
  });

  it("leaves an ordinary chat alone", async () => {
    const backend = mockBackend(false);
    await openChat();
    const before = backend.reads();
    backend.teammateTurn();
    await advance(MULTIPLAYER_POLL_MS * 4);
    expect(backend.reads()).toBe(before);
  });

  it("retries on the next poll when a history read fails transiently", async () => {
    const backend = mockBackend(true);
    await openChat();
    const before = backend.reads();
    backend.teammateTurn();
    backend.failNextRead();
    await advance(MULTIPLAYER_POLL_MS);
    expect(backend.reads()).toBe(before + 1);
    expect(screen.queryByText("Hi Bob.")).not.toBeInTheDocument();
    await advance(MULTIPLAYER_POLL_MS);
    await waitFor(() => expect(screen.getByText("Hi Bob.")).toBeInTheDocument());
    expect(backend.reads()).toBe(before + 2);
    await advance(MULTIPLAYER_POLL_MS * 3);
    expect(backend.reads()).toBe(before + 2);
  });

  it("reconciles a missed finished turn before attaching to a newer live turn", async () => {
    const backend = mockBackend(true);
    await openChat();
    backend.liveTurnAfterMissed();
    await advance(MULTIPLAYER_POLL_MS);
    await waitFor(() => expect(screen.getByText("Hi Carol.")).toBeInTheDocument());
    expect(screen.getByText("Bob here.")).toBeInTheDocument();
    expect(screen.getByText("Hi Bob.")).toBeInTheDocument();
    expect(screen.getByText("Carol live.")).toBeInTheDocument();
  });

  it("follows both, finished and live, with a message on screen that failed to send", async () => {
    const backend = mockBackend(true);
    await openChat();
    const composer = screen.getByRole("textbox", { name: /message/i });
    fireEvent.change(composer, { target: { value: "Never arrived." } });
    fireEvent.keyDown(composer, { key: "Enter" });
    await advance(3_000);
    expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();

    backend.teammateTurn();
    await advance(MULTIPLAYER_POLL_MS);
    await waitFor(() => expect(screen.getByText("Hi Bob.")).toBeInTheDocument());
    expect(screen.getAllByText("Never arrived.")).toHaveLength(1);

    // Carol's turn is running, its prompt stored: the reply streams in under
    // that prompt, which is not repeated.
    backend.liveTurnStored();
    await advance(MULTIPLAYER_POLL_MS);
    await waitFor(() => expect(screen.getByText("Hi Carol.")).toBeInTheDocument());
    expect(screen.getAllByText("Carol live.")).toHaveLength(1);
    expect(screen.getAllByText("Never arrived.")).toHaveLength(1);
    await waitFor(() => expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument());
  });

  it("aborts a stalled poll request so a later poll can deliver the turn", async () => {
    const backend = mockBackend(true);
    await openChat();
    backend.teammateTurn();
    backend.stallNextInflight();
    await advance(MULTIPLAYER_POLL_MS);
    expect(screen.queryByText("Hi Bob.")).not.toBeInTheDocument();
    await advance(OUTSIDE_TURN_POLL_TIMEOUT_MS + MULTIPLAYER_POLL_MS);
    await waitFor(() => expect(screen.getByText("Hi Bob.")).toBeInTheDocument());
  });
});
