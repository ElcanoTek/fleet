import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ChatExperience, type ConversationSummary, type MCPServerInfo } from "./chat-experience";
import { ChatToastProvider } from "./ChatToasts";
import { clearChatSession } from "./chatSessionStore";
import { withoutHistoryWindow } from "./historyWindow.testing";
import { LINK_GROUP_RETRY_MS } from "./linkAccountGroup";

// A new-chat link's ?group=<account group id> (docs/ACCOUNT-GROUPS.md,
// "Opening a chat with a group"): the fresh chat the link opens starts with
// that group switched on, as if its chip had been pressed before the first
// message, so the first POST /api/chat carries the group's connectors and
// accounts. It waits for the catalog, applies once, only to that chat, and
// never errors the page.

const CONVS: ConversationSummary[] = [
  { id: "conv-a", title: "Alpha chat", persona: "assistant", model: "vendor/one", pinned: false, updated_at: 1767225600 },
];

const SERVERS: MCPServerInfo[] = [
  { name: "ix", description: "", tools: [], tool_count: 1, enabled: true, accounts: ["raptive", "twc"] },
  { name: "mg", description: "", tools: [], tool_count: 1, enabled: false, accounts: ["raptive"] },
  { name: "pm", description: "", tools: [], tool_count: 1, enabled: false },
] as MCPServerInfo[];

const GROUPS = {
  label: "Clients",
  groups: [
    {
      id: "raptive",
      name: "Raptive",
      accounts: [
        { server: "ix", account: "raptive", status: "ok" },
        { server: "mg", account: "raptive", status: "ok" },
        { server: "tl", account: "raptive", status: "connector_missing" },
      ],
    },
    { id: "gone", name: "Gone", accounts: [{ server: "tl", account: "gone", status: "connector_missing" }] },
  ],
};

type Catalog = { servers: MCPServerInfo[]; account_groups?: typeof GROUPS };
type Held = { url: string; resolve: (body: Catalog) => void };

let held: Held[] = [];
let previews = 0;

function mockBackend({ hold = true, catalog = (): Catalog => ({ servers: SERVERS, account_groups: GROUPS }) } = {}) {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  const chatBodies: Record<string, unknown>[] = [];
  const convPosts: string[] = [];
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    if (url === "/api/chat" && init?.method === "POST") {
      chatBodies.push(JSON.parse(String(init.body ?? "{}")) as Record<string, unknown>);
      return json({ error: "stub" }, 500);
    }
    if (init?.method && init.method !== "GET") {
      convPosts.push(url);
      return json({}, 500);
    }
    if (url === "/api/mcp-servers") {
      previews++;
      if (!hold) return json(catalog());
      return new Promise<Response>((resolve) => {
        held.push({ url, resolve: (body) => resolve(json(body)) });
      });
    }
    if (url === "/api/conversations/conv-a/mcp-servers") return json({ servers: SERVERS, account_groups: GROUPS });
    if (url === "/api/conversations") return json({ conversations: CONVS });
    if (url === "/api/conversations?archived=true") return json({ conversations: [] });
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
    if (url === "/api/conversations/conv-a") return json({ conversation: CONVS[0], history: [] });
    if (url === "/api/conversations/conv-a/inflight") return json({ inflight: false });
    return json({}, 404);
  });
  vi.stubGlobal("fetch", fetchMock);
  return { fetchMock, chatBodies, convPosts };
}

/** Answers every preview read in flight; the newest is the one that applies. */
async function releasePreviews(body: Catalog) {
  await waitFor(() => expect(held.length).toBeGreaterThan(0));
  const all = held.splice(0);
  await act(async () => {
    for (const d of all) d.resolve(body);
  });
}

function renderChat() {
  return render(
    <ChatToastProvider>
      <ChatExperience initialUserEmail="user@example.com" />
    </ChatToastProvider>,
  );
}

async function openTools() {
  fireEvent.click(await screen.findByRole("button", { name: "Tools" }));
  return screen.findByTestId("chat-tools-popover");
}

async function closeTools() {
  fireEvent.click(screen.getByRole("button", { name: "Tools" }));
  await waitFor(() => expect(screen.queryByTestId("chat-tools-popover")).toBeNull());
}

const chip = (id: string) => screen.getByTestId(`chat-tools-account-group-${id}`);

beforeEach(() => {
  held = [];
  previews = 0;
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
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  clearChatSession();
  window.history.replaceState(null, "", "/");
});

describe("new-chat link with ?group=", () => {
  it("switches the group on in the fresh chat once the catalog lands, and the first message carries it", async () => {
    window.history.replaceState(null, "", "/chat?draft=Book%20intake%20ELC07451&group=raptive");
    const { fetchMock, chatBodies } = mockBackend();
    renderChat();

    const composer = await screen.findByDisplayValue("Book intake ELC07451");
    // Stripped with the draft, before the catalog has answered.
    expect(window.location.search).toBe("");
    await releasePreviews({ servers: SERVERS, account_groups: GROUPS });

    await openTools();
    await waitFor(() => expect(chip("raptive")).toHaveAttribute("aria-pressed", "true"));
    expect(screen.getByTestId("mcp-seat-ix")).toHaveTextContent(/^raptive$/);
    expect(screen.getByTestId("mcp-seat-mg")).toHaveTextContent(/^raptive$/);
    // The most recent conversation is not opened over the new chat.
    expect(fetchMock.mock.calls.some(([u]) => withoutHistoryWindow(String(u)) === "/api/conversations/conv-a")).toBe(false);

    await closeTools();
    expect(composer).toHaveValue("Book intake ELC07451");
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    await waitFor(() => expect(chatBodies).toHaveLength(1));
    expect(chatBodies[0]).toMatchObject({
      enabled_optional: expect.arrayContaining(["ix", "mg"]),
      mcp_accounts: { ix: "raptive", mg: "raptive" },
    });
    expect(chatBodies[0].enabled_optional).not.toContain("pm");
  });

  it("opens a plain new chat for the group without a draft or persona", async () => {
    window.history.replaceState(null, "", "/chat?group=Raptive");
    mockBackend({ hold: false });
    renderChat();
    await openTools();
    await waitFor(() => expect(chip("raptive")).toHaveAttribute("aria-pressed", "true"));
    expect(window.location.search).toBe("");
    expect(screen.queryByTestId("chat-toast")).toBeNull();
  });

  it("waits for a group source that lists the group on a later read", async () => {
    window.history.replaceState(null, "", "/chat?group=raptive");
    mockBackend();
    renderChat();
    // The first read: the source has not answered yet, no groups.
    await releasePreviews({ servers: SERVERS });
    const before = previews;
    // The next read, after the first wait, lists it.
    await waitFor(() => expect(held.length).toBeGreaterThan(0), { timeout: LINK_GROUP_RETRY_MS[0] + 2000 });
    expect(previews).toBe(before + 1);
    await releasePreviews({ servers: SERVERS, account_groups: GROUPS });
    await openTools();
    await waitFor(() => expect(chip("raptive")).toHaveAttribute("aria-pressed", "true"));
  });

  it("applies once: a later new chat starts without the group", async () => {
    window.history.replaceState(null, "", "/chat?group=raptive");
    mockBackend({ hold: false });
    renderChat();
    await openTools();
    await waitFor(() => expect(chip("raptive")).toHaveAttribute("aria-pressed", "true"));
    await closeTools();

    fireEvent.click(screen.getAllByRole("button", { name: /New chat/ })[0]);
    await waitFor(() => expect(previews).toBeGreaterThan(1));
    await openTools();
    await waitFor(() => expect(chip("raptive")).toHaveAttribute("aria-pressed", "false"));
  });

  it("never touches a conversation the link opens with ?c=", async () => {
    window.history.replaceState(null, "", "/chat?c=conv-a&group=raptive");
    const { convPosts } = mockBackend({ hold: false });
    renderChat();
    await waitFor(() => expect(screen.getByTitle("Click to rename")).toHaveTextContent("Alpha chat"));
    expect(window.location.search).toBe("");
    await openTools();
    await waitFor(() => expect(chip("raptive")).toHaveAttribute("aria-pressed", "false"));
    expect(convPosts.filter((u) => u.endsWith("/mcp-servers"))).toEqual([]);
  });

  it("opens the chat normally with a notice for a value that is not a group id", async () => {
    window.history.replaceState(null, "", "/chat?draft=Hello&group=%3Cscript%3E");
    mockBackend({ hold: false });
    renderChat();
    await screen.findByDisplayValue("Hello");
    expect(window.location.search).toBe("");
    expect(await screen.findByTestId("chat-toast")).toHaveTextContent(
      "The account group in this link isn't available here, so this chat opened without it.",
    );
    expect(screen.getByTestId("chat-toast")).not.toHaveTextContent("script");
    // Not what the link asked for: it keeps its time behind a dialog.
    expect(screen.getByTestId("chat-toast")).toHaveAttribute("data-tone", "warning");
    // The boot read and the new chat's: an invalid id is not waited for.
    expect(previews).toBe(2);
    await openTools();
    expect(chip("raptive")).toHaveAttribute("aria-pressed", "false");
  });

  it("gives up on an id the catalog never lists, with a notice", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    window.history.replaceState(null, "", "/chat?group=nobody");
    mockBackend({ hold: false });
    renderChat();
    await openTools();
    for (const ms of LINK_GROUP_RETRY_MS) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(ms);
      });
    }
    expect(await screen.findByTestId("chat-toast")).toHaveTextContent(/isn't available here/);
    expect(previews).toBe(2 + LINK_GROUP_RETRY_MS.length);
    expect(chip("raptive")).toHaveAttribute("aria-pressed", "false");
  });

  it("says so when nothing in the group can be used here", async () => {
    window.history.replaceState(null, "", "/chat?group=gone");
    mockBackend({ hold: false });
    renderChat();
    expect(await screen.findByTestId("chat-toast")).toHaveTextContent(
      "Gone has nothing that can be switched on here, so this chat opened without it.",
    );
    await openTools();
    expect(chip("gone")).toHaveAttribute("aria-pressed", "false");
  });
});
