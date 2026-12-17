import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ChatExperience, type ConversationSummary } from "./chat-experience";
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

// Deleting a chat stops a reply still being written in it (#2324: the owner's
// delete gives the running turn the owner's Stop before the rows go). Every
// delete confirmation says so when one of the chats it deletes is still
// replying, and says nothing about replies otherwise (QA #2102): the single
// delete (private and team-shared), the delete of the selected chats, and
// "Delete temporary chats". Each asks the server which of the owner's chats
// are replying (GET /conversations/inflight, one request whatever the
// selection) when it opens, so a reply this page is not following counts
// too, the server's answer wins over what this page follows, and when the
// server gives no answer, what this page follows stands in. The line is a
// live region that is there from the start, so a screen reader reads it out
// when the answer lands after the dialog opened.

const conv = (id: string, title: string, extra: Partial<ConversationSummary> = {}): ConversationSummary => ({
  id,
  title,
  persona: "assistant",
  model: "vendor/one",
  pinned: false,
  updated_at: 1767225600,
  ...extra,
});

const SINGLE = "This chat is still replying; deleting it stops the reply.";
const ONE_OF = "One of these chats is still replying; deleting it stops that reply.";

// What the server's GET /conversations/inflight lists: the caller's chats
// with a reply running, or a status code for a refusal (or a promise of
// either, to hold the answer back). `followed` is the chat this page started
// a reply in, "" for none.
type Running = Array<{ id: string; started_by?: string }>;
type RunningAnswer = (followed: string) => Running | number | Promise<Running | number>;
// The real server: the chat this page started a reply in is replying.
const serverTruth: RunningAnswer = (followed) => (followed ? [{ id: followed, started_by: "user@example.com" }] : []);
const runningOnly =
  (rows: Running): RunningAnswer =>
  () =>
    rows;

// mockBackend opens the first chat; a message sent in it starts a turn whose
// stream stays open, so the chat is still replying for the rest of the test.
function mockBackend(conversations: ConversationSummary[], running: RunningAnswer = serverTruth) {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  const open = new ReadableStream<Uint8Array>({ start() {} });
  let followed = "";
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    if (init?.method === "POST" && url === "/api/chat") {
      followed = conversations[0].id;
      return new Response(open, {
        status: 200,
        headers: { "content-type": "text/event-stream", "X-Fleet-Conversation-Id": conversations[0].id },
      });
    }
    if (init?.method && init.method !== "GET") return json({}, 500);
    if (url === "/api/conversations") return json({ conversations });
    if (url === "/api/conversations?archived=true") return json({ conversations: [] });
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
    if (url === "/api/conversations/inflight") {
      const answer = await running(followed);
      return typeof answer === "number" ? json({}, answer) : json({ conversations: answer });
    }
    const read = /^\/api\/conversations\/([^/?]+)$/.exec(url);
    if (read) {
      const c = conversations.find((x) => x.id === read[1]);
      if (!c) return json({}, 404);
      return json({
        conversation: c,
        history: [{ id: 1, type: "text", role: "assistant", content: { text: `Hello from ${c.title}.` } }],
        schedules: [],
      });
    }
    if (/\/outputs$/.test(url)) return json({ outputs: [], total: 0, shared_count: 0, team_visible: true });
    // The page's own reattach probe for one chat.
    const probe = /^\/api\/conversations\/([^/?]+)\/inflight$/.exec(url);
    if (probe) return json({ inflight: probe[1] === followed });
    if (url.includes("/queue")) return json({ items: [] });
    return json({}, 404);
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

async function mountChat(firstTitle: string) {
  render(<ChatExperience initialUserEmail="user@example.com" />);
  expect(await screen.findByText(`Hello from ${firstTitle}.`)).toBeInTheDocument();
}

// Sends a message in the open chat; its reply keeps streaming.
async function startReply() {
  const composer = await screen.findByRole("textbox", { name: /message/i });
  fireEvent.change(composer, { target: { value: "Summarize the deals." } });
  fireEvent.keyDown(composer, { key: "Enter" });
  await screen.findByTestId("assistant-working-status");
}

async function pickRowAction(title: string, item: string) {
  fireEvent.click(screen.getByRole("button", { name: `Conversation options for ${title}` }));
  fireEvent.click(await screen.findByRole("menuitem", { name: item }));
}

async function pickChatsMenuItem(testId: string) {
  fireEvent.click(screen.getByTestId("recent-sort"));
  fireEvent.click(await screen.findByTestId(testId));
}

const railRow = (id: string) =>
  document.querySelector<HTMLElement>(`[data-conversation-id="${id}"] [data-rail-row]`)!;

async function cancel(dialog: HTMLElement) {
  const name = dialog.getAttribute("aria-label") ?? "";
  fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
  await waitFor(() => expect(screen.queryByRole("dialog", { name })).not.toBeInTheDocument());
}

// The text a screen reader reads as the dialog's description when it opens.
function description(dialog: HTMLElement): string {
  return (dialog.getAttribute("aria-describedby") ?? "")
    .split(/\s+/)
    .filter(Boolean)
    .map((id) => document.getElementById(id)?.textContent ?? "")
    .join(" ");
}

const runningReads = (fetchMock: ReturnType<typeof mockBackend>) =>
  fetchMock.mock.calls.filter(([input]) => String(input) === "/api/conversations/inflight").length;

// The confirmation has heard from the server which chats are replying: the
// one read was sent, and its answer has landed.
async function asked(fetchMock: ReturnType<typeof mockBackend>) {
  await waitFor(() => expect(runningReads(fetchMock)).toBe(1));
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0));
  });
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

describe("deleting a chat that is still replying", () => {
  it("says the reply stops, and says nothing about replies for a chat that is not replying", async () => {
    const fetchMock = mockBackend([conv("conv-a", "Alpha chat"), conv("conv-b", "Beta chat")]);
    await mountChat("Alpha chat");

    // Idle: nothing about a reply.
    await pickRowAction("Alpha chat", "Delete…");
    let dialog = await screen.findByRole("dialog", { name: "Delete chat?" });
    await within(dialog).findByRole("button", { name: "Delete" });
    expect(within(dialog).getByTestId("delete-chat-replying")).toBeEmptyDOMElement();
    await cancel(dialog);

    await startReply();
    fetchMock.mockClear();
    await pickRowAction("Alpha chat", "Delete…");
    dialog = await screen.findByRole("dialog", { name: "Delete chat?" });
    expect(await within(dialog).findByTestId("delete-chat-replying")).toHaveTextContent(SINGLE);
    // Read out when the dialog opens, not only its title.
    expect(description(dialog)).toContain(SINGLE);
    await cancel(dialog);

    // Another chat, not replying.
    fetchMock.mockClear();
    await pickRowAction("Beta chat", "Delete…");
    dialog = await screen.findByRole("dialog", { name: "Delete chat?" });
    await asked(fetchMock);
    expect(within(dialog).getByTestId("delete-chat-replying")).toBeEmptyDOMElement();
    expect(description(dialog)).toContain("Are you sure you want to delete \"Beta chat\"?");
  });

  it("says so in the confirmation for a chat shared with the team too", async () => {
    const fetchMock = mockBackend([conv("conv-a", "Alpha chat", { team_visible: true }), conv("conv-b", "Beta chat", { team_visible: true })]);
    await mountChat("Alpha chat");
    await startReply();

    await pickRowAction("Alpha chat", "Delete…");
    let dialog = await screen.findByRole("dialog", { name: "Delete “Alpha chat”?" });
    await waitFor(() => expect(within(dialog).getByTestId("delete-chat-replying")).toHaveTextContent(SINGLE));
    expect(dialog).toHaveTextContent(`Teammates who branched it keep their copies. ${SINGLE}`);
    expect(description(dialog)).toContain(`will lose access to this chat. Teammates who branched it keep their copies. ${SINGLE}`);
    await cancel(dialog);

    fetchMock.mockClear();
    await pickRowAction("Beta chat", "Delete…");
    dialog = await screen.findByRole("dialog", { name: "Delete “Beta chat”?" });
    await waitFor(() => expect(dialog).toHaveTextContent("Teammates who branched it keep their copies."));
    await asked(fetchMock);
    expect(within(dialog).getByTestId("delete-chat-replying")).toBeEmptyDOMElement();
  });

  it("names a reply this page is not following: another device's, or a teammate's", async () => {
    mockBackend(
      [conv("conv-a", "Alpha chat"), conv("conv-b", "Beta chat", { team_visible: true, multiplayer: true })],
      runningOnly([{ id: "conv-b", started_by: "ana@example.com" }]),
    );
    await mountChat("Alpha chat");

    await pickRowAction("Beta chat", "Delete…");
    const dialog = await screen.findByRole("dialog", { name: "Delete “Beta chat”?" });
    expect(await within(dialog).findByTestId("delete-chat-replying")).toHaveTextContent(SINGLE);
  });

  it("takes the server's word that a chat this page shows replying is idle", async () => {
    const fetchMock = mockBackend([conv("conv-a", "Alpha chat"), conv("conv-b", "Beta chat")], runningOnly([]));
    await mountChat("Alpha chat");
    await startReply();
    fetchMock.mockClear();

    await pickRowAction("Alpha chat", "Delete…");
    const dialog = await screen.findByRole("dialog", { name: "Delete chat?" });
    await asked(fetchMock);
    await within(dialog).findByRole("button", { name: "Delete" });
    expect(within(dialog).getByTestId("delete-chat-replying")).toBeEmptyDOMElement();
  });

  it("reads the line out when the server's answer lands after the dialog opened", async () => {
    let answer: (rows: Running) => void = () => {};
    const held = new Promise<Running>((resolve) => {
      answer = resolve;
    });
    mockBackend([conv("conv-a", "Alpha chat"), conv("conv-b", "Beta chat")], () => held);
    await mountChat("Alpha chat");

    await pickRowAction("Beta chat", "Delete…");
    const dialog = await screen.findByRole("dialog", { name: "Delete chat?" });
    // Before the answer: the polite live region is already there, empty,
    // and the delete waits, saying why.
    const line = within(dialog).getByTestId("delete-chat-replying");
    expect(line).toHaveAttribute("aria-live", "polite");
    expect(line).toBeEmptyDOMElement();
    expect(within(dialog).getByRole("button", { name: "Checking…" })).toBeDisabled();

    answer([{ id: "conv-b" }]);
    await waitFor(() => expect(line).toHaveTextContent(SINGLE));
    // The same element, so a screen reader reads its new text out.
    expect(within(dialog).getByTestId("delete-chat-replying")).toBe(line);
    expect(await within(dialog).findByRole("button", { name: "Delete" })).toBeEnabled();
  });

  it("falls back to the reply this page follows when the server gives no answer", async () => {
    mockBackend([conv("conv-a", "Alpha chat"), conv("conv-b", "Beta chat")], () => 503);
    await mountChat("Alpha chat");
    await startReply();

    await pickRowAction("Alpha chat", "Delete…");
    const dialog = await screen.findByRole("dialog", { name: "Delete chat?" });
    await within(dialog).findByRole("button", { name: "Delete" });
    expect(within(dialog).getByTestId("delete-chat-replying")).toHaveTextContent(SINGLE);
  });
});

describe("deleting the selected chats", () => {
  it("counts the selected chats still replying, and says nothing when none is", async () => {
    const fetchMock = mockBackend([conv("conv-a", "Alpha chat"), conv("conv-b", "Beta chat"), conv("conv-c", "Gamma chat")]);
    await mountChat("Alpha chat");
    await startReply();

    await pickChatsMenuItem("chats-menu-select");
    await screen.findByRole("button", { name: "Exit selection" });
    fireEvent.click(railRow("conv-a"));
    fireEvent.click(railRow("conv-b"));
    fireEvent.click(screen.getByRole("button", { name: "Delete selected" }));
    let dialog = await screen.findByRole("dialog", { name: "Delete 2 conversations?" });
    expect(await within(dialog).findByTestId("bulk-delete-replying")).toHaveTextContent(ONE_OF);
    expect(description(dialog)).toContain(ONE_OF);
    await cancel(dialog);

    // A selection of one reads as the single delete.
    fireEvent.click(railRow("conv-b"));
    fireEvent.click(screen.getByRole("button", { name: "Delete selected" }));
    dialog = await screen.findByRole("dialog", { name: "Delete 1 conversation?" });
    expect(await within(dialog).findByTestId("bulk-delete-replying")).toHaveTextContent(SINGLE);
    await cancel(dialog);

    // None of the selection is replying.
    fireEvent.click(railRow("conv-a"));
    fireEvent.click(railRow("conv-b"));
    fireEvent.click(railRow("conv-c"));
    fetchMock.mockClear();
    fireEvent.click(screen.getByRole("button", { name: "Delete selected" }));
    dialog = await screen.findByRole("dialog", { name: "Delete 2 conversations?" });
    await asked(fetchMock);
    expect(within(dialog).getByTestId("bulk-delete-replying")).toBeEmptyDOMElement();
  });

  it("counts a selected chat replying on another device, by the server's answer", async () => {
    mockBackend(
      [conv("conv-a", "Alpha chat"), conv("conv-b", "Beta chat"), conv("conv-c", "Gamma chat")],
      runningOnly([{ id: "conv-c" }]),
    );
    await mountChat("Alpha chat");

    await pickChatsMenuItem("chats-menu-select");
    await screen.findByRole("button", { name: "Exit selection" });
    fireEvent.click(railRow("conv-b"));
    fireEvent.click(railRow("conv-c"));
    fireEvent.click(screen.getByRole("button", { name: "Delete selected" }));
    const dialog = await screen.findByRole("dialog", { name: "Delete 2 conversations?" });
    expect(await within(dialog).findByTestId("bulk-delete-replying")).toHaveTextContent(ONE_OF);
  });
});

describe("deleting the temporary chats", () => {
  it("says a temporary chat still replying stops, and nothing when none is", async () => {
    const fetchMock = mockBackend([conv("conv-a", "Alpha chat"), conv("conv-b", "Beta chat"), conv("conv-c", "Gamma chat", { pinned: true })]);
    await mountChat("Alpha chat");

    await pickChatsMenuItem("delete-temporary-chats");
    let dialog = await screen.findByRole("dialog", { name: "Delete all temporary chats?" });
    await within(dialog).findByRole("button", { name: "Delete all" });
    expect(within(dialog).getByTestId("delete-temporary-replying")).toBeEmptyDOMElement();
    await cancel(dialog);

    await startReply();
    fetchMock.mockClear();
    await pickChatsMenuItem("delete-temporary-chats");
    dialog = await screen.findByRole("dialog", { name: "Delete all temporary chats?" });
    expect(dialog).toHaveTextContent("2 temporary conversations will be deleted.");
    expect(await within(dialog).findByTestId("delete-temporary-replying")).toHaveTextContent(ONE_OF);
    expect(description(dialog)).toContain(ONE_OF);
    // One read answers for every chat it deletes.
    await asked(fetchMock);
    expect(fetchMock.mock.calls.some(([input]) => /\/api\/conversations\/[^/]+\/inflight$/.test(String(input)))).toBe(false);
  });

  it("does not count a reply in a chat the delete keeps", async () => {
    const fetchMock = mockBackend([conv("conv-a", "Alpha chat", { pinned: true }), conv("conv-b", "Beta chat")]);
    await mountChat("Alpha chat");
    await startReply();
    fetchMock.mockClear();

    await pickChatsMenuItem("delete-temporary-chats");
    const dialog = await screen.findByRole("dialog", { name: "Delete all temporary chats?" });
    expect(dialog).toHaveTextContent("1 temporary conversation will be deleted.");
    await asked(fetchMock);
    await within(dialog).findByRole("button", { name: "Delete all" });
    expect(within(dialog).getByTestId("delete-temporary-replying")).toBeEmptyDOMElement();
  });
});

// Archiving a Multiplayer chat turns Multiplayer off: its participants lose
// access, and a reply one of them started stops with it
// (enforceMultiplayerRevocation). The owner's own reply keeps running. The
// archive confirmation names the participant whose reply stops, from the
// server's started_by.
describe("archiving a Multiplayer chat", () => {
  const STOPS_ANA = "This chat is still replying to ana@example.com, and that reply stops when they lose access.";

  it("names the participant whose reply stops", async () => {
    mockBackend(
      [conv("conv-a", "Alpha chat"), conv("conv-b", "Team room", { team_visible: true, multiplayer: true, user_email: "user@example.com" })],
      runningOnly([{ id: "conv-b", started_by: "ana@example.com" }]),
    );
    await mountChat("Alpha chat");

    await pickRowAction("Team room", "Archive");
    const dialog = await screen.findByRole("dialog", { name: "Archive “Team room”?" });
    expect(await within(dialog).findByTestId("archive-chat-replying")).toHaveTextContent(STOPS_ANA);
    expect(description(dialog)).toContain(`Archiving stops sharing this chat with`);
    expect(description(dialog)).toContain(STOPS_ANA);
  });

  it("says nothing about a reply of the owner's own, which keeps running", async () => {
    const fetchMock = mockBackend(
      [conv("conv-a", "Alpha chat"), conv("conv-b", "Team room", { team_visible: true, multiplayer: true })],
      runningOnly([{ id: "conv-b", started_by: "user@example.com" }]),
    );
    await mountChat("Alpha chat");

    await pickRowAction("Team room", "Archive");
    const dialog = await screen.findByRole("dialog", { name: "Archive “Team room”?" });
    await asked(fetchMock);
    await waitFor(() => expect(within(dialog).getByRole("button", { name: "Archive chat" })).toBeEnabled());
    expect(within(dialog).getByTestId("archive-chat-replying")).toBeEmptyDOMElement();
  });

  it("asks first for a Multiplayer chat not shared with a team, which used to archive at once", async () => {
    const fetchMock = mockBackend(
      [conv("conv-a", "Alpha chat"), conv("conv-b", "Open room", { multiplayer: true, multiplayer_participants: ["ana@example.com"] })],
      runningOnly([{ id: "conv-b", started_by: "ana@example.com" }]),
    );
    await mountChat("Alpha chat");

    await pickRowAction("Open room", "Archive");
    const dialog = await screen.findByRole("dialog", { name: "Archive “Open room”?" });
    expect(dialog).toHaveTextContent(
      "Archiving turns Multiplayer off, so the people taking part in this chat lose access to it. If you unarchive it, it comes back as Only you.",
    );
    expect(await within(dialog).findByTestId("archive-chat-replying")).toHaveTextContent(STOPS_ANA);
    // Nothing was archived before the person confirmed.
    expect(fetchMock.mock.calls.some(([input, init]) => String(input).endsWith("/archive") && init?.method === "POST")).toBe(false);
  });
});
