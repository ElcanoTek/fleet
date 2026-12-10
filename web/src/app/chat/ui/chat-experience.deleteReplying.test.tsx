import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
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
// delete confirmation says so when the page is following a reply in one of
// the chats it deletes, and says nothing about replies otherwise (QA #2102):
// the single delete (private and team-shared), the delete of the selected
// chats, and "Delete temporary chats".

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

// mockBackend opens the first chat; a message sent in it starts a turn whose
// stream stays open, so the chat is still replying for the rest of the test.
function mockBackend(conversations: ConversationSummary[]) {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  const open = new ReadableStream<Uint8Array>({ start() {} });
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    if (init?.method === "POST" && url === "/api/chat") {
      return new Response(open, {
        status: 200,
        headers: { "content-type": "text/event-stream", "X-Fleet-Conversation-Id": conversations[0].id },
      });
    }
    if (init?.method && init.method !== "GET") return json({}, 500);
    if (url === "/api/conversations") return json({ conversations });
    if (url === "/api/conversations?archived=true") return json({ conversations: [] });
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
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
    if (url.endsWith("/inflight")) return json({ inflight: false });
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
    mockBackend([conv("conv-a", "Alpha chat"), conv("conv-b", "Beta chat")]);
    await mountChat("Alpha chat");

    // Idle: nothing about a reply.
    await pickRowAction("Alpha chat", "Delete…");
    let dialog = await screen.findByRole("dialog", { name: "Delete chat?" });
    expect(within(dialog).queryByTestId("delete-chat-replying")).toBeNull();
    await cancel(dialog);

    await startReply();
    await pickRowAction("Alpha chat", "Delete…");
    dialog = await screen.findByRole("dialog", { name: "Delete chat?" });
    expect(within(dialog).getByTestId("delete-chat-replying")).toHaveTextContent(SINGLE);
    await cancel(dialog);

    // Another chat, not replying.
    await pickRowAction("Beta chat", "Delete…");
    dialog = await screen.findByRole("dialog", { name: "Delete chat?" });
    expect(within(dialog).queryByTestId("delete-chat-replying")).toBeNull();
  });

  it("says so in the confirmation for a chat shared with the team too", async () => {
    mockBackend([conv("conv-a", "Alpha chat", { team_visible: true }), conv("conv-b", "Beta chat", { team_visible: true })]);
    await mountChat("Alpha chat");
    await startReply();

    await pickRowAction("Alpha chat", "Delete…");
    let dialog = await screen.findByRole("dialog", { name: "Delete “Alpha chat”?" });
    await waitFor(() => expect(within(dialog).getByTestId("delete-chat-replying")).toHaveTextContent(SINGLE));
    expect(dialog).toHaveTextContent(`Teammates who branched it keep their copies. ${SINGLE}`);
    await cancel(dialog);

    await pickRowAction("Beta chat", "Delete…");
    dialog = await screen.findByRole("dialog", { name: "Delete “Beta chat”?" });
    await waitFor(() => expect(dialog).toHaveTextContent("Teammates who branched it keep their copies."));
    expect(within(dialog).queryByTestId("delete-chat-replying")).toBeNull();
  });
});

describe("deleting the selected chats", () => {
  it("counts the selected chats still replying, and says nothing when none is", async () => {
    mockBackend([conv("conv-a", "Alpha chat"), conv("conv-b", "Beta chat"), conv("conv-c", "Gamma chat")]);
    await mountChat("Alpha chat");
    await startReply();

    await pickChatsMenuItem("chats-menu-select");
    await screen.findByRole("button", { name: "Exit selection" });
    fireEvent.click(railRow("conv-a"));
    fireEvent.click(railRow("conv-b"));
    fireEvent.click(screen.getByRole("button", { name: "Delete selected" }));
    let dialog = await screen.findByRole("dialog", { name: "Delete 2 conversations?" });
    expect(within(dialog).getByTestId("bulk-delete-replying")).toHaveTextContent(ONE_OF);
    await cancel(dialog);

    // A selection of one reads as the single delete.
    fireEvent.click(railRow("conv-b"));
    fireEvent.click(screen.getByRole("button", { name: "Delete selected" }));
    dialog = await screen.findByRole("dialog", { name: "Delete 1 conversation?" });
    expect(within(dialog).getByTestId("bulk-delete-replying")).toHaveTextContent(SINGLE);
    await cancel(dialog);

    // None of the selection is replying.
    fireEvent.click(railRow("conv-a"));
    fireEvent.click(railRow("conv-b"));
    fireEvent.click(railRow("conv-c"));
    fireEvent.click(screen.getByRole("button", { name: "Delete selected" }));
    dialog = await screen.findByRole("dialog", { name: "Delete 2 conversations?" });
    expect(within(dialog).queryByTestId("bulk-delete-replying")).toBeNull();
  });
});

describe("deleting the temporary chats", () => {
  it("says a temporary chat still replying stops, and nothing when none is", async () => {
    mockBackend([conv("conv-a", "Alpha chat"), conv("conv-b", "Beta chat"), conv("conv-c", "Gamma chat", { pinned: true })]);
    await mountChat("Alpha chat");

    await pickChatsMenuItem("delete-temporary-chats");
    let dialog = await screen.findByRole("dialog", { name: "Delete all temporary chats?" });
    expect(within(dialog).queryByTestId("delete-temporary-replying")).toBeNull();
    await cancel(dialog);

    await startReply();
    await pickChatsMenuItem("delete-temporary-chats");
    dialog = await screen.findByRole("dialog", { name: "Delete all temporary chats?" });
    expect(dialog).toHaveTextContent("2 temporary conversations will be deleted.");
    expect(within(dialog).getByTestId("delete-temporary-replying")).toHaveTextContent(ONE_OF);
  });

  it("does not count a reply in a chat the delete keeps", async () => {
    mockBackend([conv("conv-a", "Alpha chat", { pinned: true }), conv("conv-b", "Beta chat")]);
    await mountChat("Alpha chat");
    await startReply();

    await pickChatsMenuItem("delete-temporary-chats");
    const dialog = await screen.findByRole("dialog", { name: "Delete all temporary chats?" });
    expect(dialog).toHaveTextContent("1 temporary conversation will be deleted.");
    expect(within(dialog).queryByTestId("delete-temporary-replying")).toBeNull();
  });
});
