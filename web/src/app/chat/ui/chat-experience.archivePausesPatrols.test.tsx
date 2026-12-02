import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ChatExperience, type ConversationSummary } from "./chat-experience";
import { clearChatSession } from "./chatSessionStore";
import type { ChatSchedule, HistoryEntry } from "./history";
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

// Archiving a chat pauses its patrols and timers and writes a notice into it
// (store.SetArchived). The archive answers 204, and the server's
// patrol.updated only reaches a tab following a turn in flight, so an idle
// open chat kept showing its patrols as armed until the next slot or a
// reload. The page now re-reads the open chat once the archive lands.

const CONV: ConversationSummary = {
  id: "conv-a",
  title: "Patrol chat",
  persona: "assistant",
  model: "vendor/one",
  pinned: false,
  updated_at: 1767225600,
};

const NOTICE =
  "Archiving this chat paused its schedule (a patrol or timer). Resume it from the Patrol bar after unarchiving.";

function patrol(status: ChatSchedule["status"]): ChatSchedule {
  return {
    id: "sched-1",
    conversation_id: "conv-a",
    kind: "patrol",
    title: "Deal patrol",
    prompt: "check",
    cron: "0 8 * * 1-5",
    timezone: "UTC",
    status,
    run_count: 3,
    next_run_at: Math.floor(Date.now() / 1000) + 3600,
  };
}

// mockBackend keeps the one piece of server state the archive changes: until
// the POST lands the patrol is active and the chat has no notice; after it
// the patrol is paused and the notice follows the last reply, as
// store.SetArchived leaves them.
function mockBackend() {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  let archived = false;
  const history: HistoryEntry[] = [
    { id: 1, type: "text", role: "user", content: { text: "Watch the deals." } },
    { id: 2, type: "text", role: "assistant", content: { text: "Watching them." } },
  ];
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    if (init?.method === "POST" && url === "/api/conversations/conv-a/archive") {
      archived = true;
      return new Response(null, { status: 204 });
    }
    if (init?.method && init.method !== "GET") return json({}, 500);
    if (url === "/api/conversations") return json({ conversations: archived ? [] : [CONV] });
    if (url === "/api/conversations?archived=true") {
      return json({ conversations: archived ? [{ ...CONV, archived_at: 1767225700 }] : [] });
    }
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
    if (url === "/api/conversations/conv-a") {
      return json({
        conversation: archived ? { ...CONV, archived_at: 1767225700 } : CONV,
        history: archived
          ? [...history, { id: 3, type: "notice", role: "system", content: { kind: "archive_paused_schedules", text: NOTICE } }]
          : history,
        schedules: [patrol(archived ? "paused" : "active")],
      });
    }
    if (url === "/api/conversations/conv-a/inflight") return json({ inflight: false });
    return json({}, 404);
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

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
  window.history.replaceState(null, "", "/");
});

describe("archiving the open chat", () => {
  it("shows its patrols paused and the archive's notice without a reload", async () => {
    const fetchMock = mockBackend();
    render(<ChatExperience initialUserEmail="user@example.com" />);

    const bar = await screen.findByTestId("patrol-banner");
    await waitFor(() => expect(within(bar).getByText("Pause")).toBeInTheDocument());
    expect(await screen.findByText("Watching them.")).toBeInTheDocument();
    expect(screen.queryByText(NOTICE)).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Conversation options for Patrol chat" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Archive" }));

    await waitFor(
      () => expect(within(screen.getByTestId("patrol-banner")).getByText("Resume")).toBeInTheDocument(),
      { timeout: 4000 },
    );
    expect(within(screen.getByTestId("patrol-banner")).queryByText("Pause")).not.toBeInTheDocument();
    expect(await screen.findByText(NOTICE)).toBeInTheDocument();
    expect(
      fetchMock.mock.calls.some(
        ([u, init]) => String(u) === "/api/conversations/conv-a/archive" && init?.method === "POST",
      ),
    ).toBe(true);
  });
});
