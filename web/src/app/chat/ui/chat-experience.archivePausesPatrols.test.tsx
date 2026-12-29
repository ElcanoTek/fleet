import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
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
// reload. The page now re-reads the open chat once the archive lands, and a
// chat archived mid-turn (whose bar the event does pause) once its turn has
// settled, so the notice shows there too. A re-read dropped because a turn
// attached while it was in flight is retried once that turn settles, and one
// that fails is retried after a short wait.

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
const PROMPT = "Is deal 42 live?";
const ANSWER = "Deal 42 is live.";

type Frame = { event: string; data: unknown };

// controlledStream is a POST /chat answer the test feeds frame by frame.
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

// mockBackend keeps the server state the archive changes: until the POST
// lands the patrol is active and the chat has no notice; after it the patrol
// is paused and the notice follows what the chat held then, as
// store.SetArchived leaves them. With a stream, a sent message starts a turn
// whose user entry is committed at once and whose reply is committed when
// the test calls turnDone (before the stream's turn.completed, as the server
// does). holdNextRead keeps the next read of the chat in flight, answered
// with what the chat held when it was asked, until its release is called;
// failNextRead answers the next read with a 500.
function mockBackend(stream?: ReturnType<typeof controlledStream>) {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  let archived = false;
  let held: Promise<void> | null = null;
  let failRead = false;
  const history: HistoryEntry[] = [
    { id: 1, type: "text", role: "user", content: { text: "Watch the deals." } },
    { id: 2, type: "text", role: "assistant", content: { text: "Watching them." } },
  ];
  const append = (e: Omit<HistoryEntry, "id">) => history.push({ ...e, id: history.length + 1 } as HistoryEntry);
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    if (init?.method === "POST" && url === "/api/conversations/conv-a/archive") {
      archived = true;
      append({ type: "notice", role: "system", content: { kind: "archive_paused_schedules", text: NOTICE } });
      return new Response(null, { status: 204 });
    }
    if (stream && init?.method === "POST" && url === "/api/chat") {
      append({ type: "text", role: "user", content: { text: PROMPT } });
      return new Response(stream.body, {
        status: 200,
        headers: { "content-type": "text/event-stream", "X-Fleet-Conversation-Id": "conv-a" },
      });
    }
    if (init?.method && init.method !== "GET") return json({}, 500);
    if (url === "/api/conversations") return json({ conversations: archived ? [] : [CONV] });
    if (url === "/api/conversations?archived=true") {
      return json({ conversations: archived ? [{ ...CONV, archived_at: 1767225700 }] : [] });
    }
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
    if (url === "/api/conversations/conv-a") {
      if (failRead) {
        failRead = false;
        return json({ error: "database is restarting" }, 500);
      }
      const body = {
        conversation: archived ? { ...CONV, archived_at: 1767225700 } : CONV,
        history: [...history],
        schedules: [patrol(archived ? "paused" : "active")],
        // Which row the tab's own send became (?sent=).
        sent: Object.fromEntries(
          new URL(String(input), "http://x").searchParams.getAll("sent").map((id) => [
            id,
            { state: "completed", message_id: history.find((e) => e.content.text === PROMPT)?.id },
          ]),
        ),
      };
      if (held) {
        const wait = held;
        held = null;
        await wait;
      }
      return json(body);
    }
    if (url === "/api/conversations/conv-a/inflight") return json({ inflight: false });
    if (url.includes("/queue")) return json({ items: [] });
    return json({}, 404);
  });
  vi.stubGlobal("fetch", fetchMock);
  const turnDone = () => append({ type: "text", role: "assistant", content: { text: ANSWER } });
  const holdNextRead = () => {
    let release!: () => void;
    held = new Promise<void>((r) => {
      release = r;
    });
    return release;
  };
  const failNextRead = () => {
    failRead = true;
  };
  return { fetchMock, turnDone, holdNextRead, failNextRead };
}

async function sendMessage() {
  const composer = await screen.findByRole("textbox", { name: /message/i });
  fireEvent.change(composer, { target: { value: PROMPT } });
  fireEvent.keyDown(composer, { key: "Enter" });
  await screen.findByTestId("assistant-working-status");
}

async function finishTurn(stream: ReturnType<typeof controlledStream>, turnDone: () => void) {
  turnDone();
  await stream.push(
    { event: "text.delta", data: { text: ANSWER } },
    { event: "turn.completed", data: { model: "vendor/one", cost_usd: 0 } },
  );
  await stream.close();
}

async function archiveFromRail() {
  fireEvent.click(screen.getByRole("button", { name: "Conversation options for Patrol chat" }));
  fireEvent.click(await screen.findByRole("menuitem", { name: "Archive" }));
}

const barShows = (label: string) =>
  within(screen.getByTestId("patrol-banner")).queryByText(label);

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
    const { fetchMock } = mockBackend();
    render(<ChatExperience initialUserEmail="user@example.com" />);

    const bar = await screen.findByTestId("patrol-banner");
    await waitFor(() => expect(within(bar).getByText("Pause")).toBeInTheDocument());
    expect(await screen.findByText("Watching them.")).toBeInTheDocument();
    expect(screen.queryByText(NOTICE)).not.toBeInTheDocument();

    await archiveFromRail();

    await waitFor(() => expect(barShows("Resume")).toBeInTheDocument(), { timeout: 4000 });
    expect(barShows("Pause")).not.toBeInTheDocument();
    expect(await screen.findByText(NOTICE)).toBeInTheDocument();
    expect(
      fetchMock.mock.calls.some(
        ([u, init]) => String(u) === "/api/conversations/conv-a/archive" && init?.method === "POST",
      ),
    ).toBe(true);
  });

  it("shows the notice once a turn that was streaming when it was archived settles", async () => {
    const stream = controlledStream();
    const { turnDone } = mockBackend(stream);
    render(<ChatExperience initialUserEmail="user@example.com" />);
    await waitFor(() => expect(barShows("Pause")).toBeInTheDocument(), { timeout: 4000 });
    expect(await screen.findByText("Watching them.")).toBeInTheDocument();

    await sendMessage();

    await archiveFromRail();
    // The server tells the tab following the turn (emitPatrolUpdate).
    await stream.push({
      event: "patrol.updated",
      data: { schedules: [patrol("paused")], auto_approve: false, approval_mode: "manual" },
    });
    await waitFor(() => expect(barShows("Resume")).toBeInTheDocument());
    expect(screen.queryByText(NOTICE)).not.toBeInTheDocument();

    await finishTurn(stream, turnDone);

    expect(await screen.findByText(NOTICE, {}, { timeout: 4000 })).toBeInTheDocument();
    expect(screen.getByText(ANSWER)).toBeInTheDocument();
    expect(barShows("Resume")).toBeInTheDocument();
  });

  it("retries the re-read when a turn attaches while it is in flight", async () => {
    const stream = controlledStream();
    const { fetchMock, turnDone, holdNextRead } = mockBackend(stream);
    render(<ChatExperience initialUserEmail="user@example.com" />);
    await waitFor(() => expect(barShows("Pause")).toBeInTheDocument(), { timeout: 4000 });
    expect(await screen.findByText("Watching them.")).toBeInTheDocument();
    const reads = () =>
      fetchMock.mock.calls.filter(([u, init]) => {
        const url = withoutHistoryWindow(String(u));
        return url === "/api/conversations/conv-a" && (init?.method ?? "GET") === "GET";
      }).length;
    const readsBefore = reads();

    // The chat is idle when the archive lands, so the re-read goes out at
    // once; a message sent before it answers attaches a stream, and the
    // answer is then dropped.
    const release = holdNextRead();
    await archiveFromRail();
    await waitFor(() => expect(reads()).toBe(readsBefore + 1));
    await sendMessage();
    await act(async () => {
      release();
      await new Promise((r) => setTimeout(r, 50));
    });
    // Archiving with no turn running reached no stream, so this turn's
    // stream carries no patrol.updated: the bar is still stale.
    expect(barShows("Pause")).toBeInTheDocument();
    expect(screen.queryByText(NOTICE)).not.toBeInTheDocument();

    await finishTurn(stream, turnDone);

    await waitFor(() => expect(barShows("Resume")).toBeInTheDocument(), { timeout: 4000 });
    expect(await screen.findByText(NOTICE)).toBeInTheDocument();
    expect(screen.getByText(ANSWER)).toBeInTheDocument();
  });

  it("retries a re-read that fails", async () => {
    const { fetchMock, failNextRead } = mockBackend();
    render(<ChatExperience initialUserEmail="user@example.com" />);
    await waitFor(() => expect(barShows("Pause")).toBeInTheDocument(), { timeout: 4000 });
    expect(await screen.findByText("Watching them.")).toBeInTheDocument();
    const reads = () =>
      fetchMock.mock.calls.filter(([u, init]) => {
        const url = withoutHistoryWindow(String(u));
        return url === "/api/conversations/conv-a" && (init?.method ?? "GET") === "GET";
      }).length;
    const readsBefore = reads();

    failNextRead();
    await archiveFromRail();
    await waitFor(() => expect(reads()).toBe(readsBefore + 1));
    expect(barShows("Pause")).toBeInTheDocument();

    // The first retry is due 2 s after the failure.
    await waitFor(() => expect(barShows("Resume")).toBeInTheDocument(), { timeout: 5000 });
    expect(await screen.findByText(NOTICE)).toBeInTheDocument();
    expect(reads()).toBe(readsBefore + 2);
  });
});
