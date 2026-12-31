import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { ConversationSidebar } from "./ConversationSidebar";
import type { ConversationSummary } from "./chat-experience";
import type { Project } from "./ProjectsModal";
import { DEFAULT_BRANDING } from "@/app/lib/useClientConfig";
import { _resetReadyRepliesForTests } from "@/app/shared/lib/readyReplies";
import { BUILTIN_LAYOUT, keepAtTop } from "@/app/shared/sidebar/layout";
import { loadSidebar, resetSidebarStoreForTests } from "@/app/shared/sidebar/store";

// The notice waits for the role that may save a layout (docs/SIDEBAR.md).
vi.mock("@/app/shared/lib/account", () => ({
  fetchMe: () => Promise.resolve({ email: "me@example.com", role: "member", team_id: "", admin: false }),
}));

// The "Ready" mark where the person looks for it (docs/READY-REPLIES.md): on
// the chat's row, and on the project that hides the chat while it is folded.

const NOW = Math.floor(Date.now() / 1000);
const chat = (id: string, over: Partial<ConversationSummary> = {}): ConversationSummary => ({
  id, title: `Chat ${id}`, persona: "p", model: "m", pinned: false, updated_at: NOW, ...over,
});
const PROJECT: Project = {
  id: "p1", owner_email: "me@example.com", name: "Dell", mcp_servers: [], created_at: NOW, updated_at: NOW,
};
const noop = () => {};
const asyncNoop = async () => {};

let ready: Record<string, number>;
let layout: unknown;

async function renderSidebar(conversations: ConversationSummary[], over: Record<string, unknown> = {}) {
  const props = {
    sidebarOpen: true, setSidebarOpen: noop,
    collapse: { collapsed: false, setCollapsed: noop, toggle: noop, hydrated: true },
    branding: DEFAULT_BRANDING,
    serverConfig: { lockdownAvailable: false, lockdownOnly: false, lockdownAllowedModels: [], uploadMaxBytes: 1 },
    userEmail: "me@example.com", onSignOut: noop, clearConversation: noop,
    sidebarQuery: "", setSidebarQuery: noop, searchRef: { current: null },
    filterLabels: [], setFilterLabels: noop, isLoadingHistory: false,
    conversations, filteredConversations: conversations,
    activeConversationId: null, focusedConversationId: null, renameSignal: null,
    loadConversation: asyncNoop, streamingConvs: new Set<string>(),
    togglePin: asyncNoop, toggleArchive: asyncNoop, renameConversation: async () => true,
    downloadConversation: asyncNoop, promoteConversation: asyncNoop, savePromptFromConversation: noop,
    setPendingDeleteConversation: noop, setConversationLabels: noop, openShareDialog: noop,
    archivedConversations: [], showArchived: false, setShowArchived: noop, setConfirmBulkDelete: noop,
    selectMode: false, selectedIds: new Set<string>(), onToggleSelection: noop,
    onEnterSelectMode: noop, onExitSelectMode: noop, onBulkDelete: noop, onBulkPin: noop, onBulkAddLabel: noop,
    searchShortcut: "Ctrl+K", onCreateProject: noop, onOpenProjectHome: noop, onPinProject: noop,
    onNewChatInProject: noop, onRenameProject: noop, onDeleteProject: noop,
    projects: [PROJECT], onMoveToProject: noop,
    ...over,
  } as unknown as Parameters<typeof ConversationSidebar>[0];
  await act(async () => void render(<ConversationSidebar {...props} />));
}

const row = (id: string) => document.querySelector<HTMLElement>(`[data-conversation-id="${id}"]`)!;
const project = () => document.querySelector<HTMLElement>('[data-project-id="p1"]')!;
const statusOf = (el: HTMLElement) => within(el).queryByTestId("row-status")?.getAttribute("data-status") ?? null;

beforeEach(() => {
  resetSidebarStoreForTests();
  ready = {};
  layout = null;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string) =>
      new Response(JSON.stringify(String(url) === "/api/ready-replies"
        ? { ready: Object.fromEntries(Object.entries(ready).map(([id, at]) => [id, { finished_at: at, last_message_id: 1 }])) }
        : String(url) === "/api/sidebar"
          ? { layout, rev: 1 }
          : {}), { status: 200 }),
    ),
  );
});
afterEach(() => {
  cleanup();
  _resetReadyRepliesForTests();
  vi.unstubAllGlobals();
});

describe("the Ready mark", () => {
  it("is on the chat whose reply finished: bold, and said to a screen reader", async () => {
    ready = { a: Date.now() };
    await renderSidebar([chat("a"), chat("b")]);
    expect(statusOf(row("a"))).toBe("ready");
    expect(within(row("a")).getByText("Chat a")).toHaveClass("font-semibold");
    expect(within(row("a")).getByRole("button", { name: "Chat a" })).toHaveAccessibleDescription(
      /^Reply finished: .+\. Clears when you open the chat\.$/,
    );
    expect(statusOf(row("b"))).toBeNull();
    expect(within(row("b")).getByText("Chat b")).not.toHaveClass("font-semibold");
  });

  it("gives way to a reply being written and to a card that waits", async () => {
    ready = { a: Date.now(), b: Date.now() };
    await renderSidebar([chat("a"), chat("b", { pending_approval_count: 1 })], { streamingConvs: new Set(["a"]) });
    expect(statusOf(row("a"))).toBe("working");
    expect(statusOf(row("b"))).toBe("needs-approval");
    expect(within(row("b")).getByText("Chat b")).not.toHaveClass("font-semibold");
  });

  it("shows on a folded project, and moves to the chat's row once it is open", async () => {
    ready = { a: Date.now(), b: Date.now() };
    await renderSidebar([chat("a", { project_id: "p1" }), chat("b", { project_id: "p1" }), chat("c", { project_id: "p1" })]);
    expect(statusOf(project())).toBe("ready");
    expect(within(project()).getByText("Dell")).toHaveClass("font-semibold");
    expect(within(project()).getByText("2 chats have replies you have not opened")).toHaveClass("sr-only");
    fireEvent.click(within(project()).getByTestId("project-fold"));
    expect(within(project()).getByText("Dell")).not.toHaveClass("font-semibold");
    expect(statusOf(row("a"))).toBe("ready");
    expect(statusOf(row("c"))).toBeNull();
  });

  it("a folded project says a card waits first", async () => {
    ready = { a: Date.now() };
    await renderSidebar([chat("a", { project_id: "p1" }), chat("b", { project_id: "p1", pending_approval_count: 2 })]);
    expect(statusOf(project())).toBe("needs-approval");
    expect(screen.getByText("Waiting for your approval (2)")).toHaveClass("sr-only");
  });

  it("is on a chat kept at the top, which no list below shows", async () => {
    ready = { a: Date.now() };
    layout = keepAtTop(BUILTIN_LAYOUT, { kind: "chat", ref: "a", title: "Chat a" });
    await act(async () => void (await loadSidebar()));
    await renderSidebar([chat("a"), chat("b")]);
    const top = screen.getByTestId("rail-shortcut-row");
    expect(statusOf(top)).toBe("ready");
    expect(within(top).getByText(/^Reply finished: /)).toHaveClass("sr-only");
  });

  it("with Status on rows off, is only said to a screen reader, everywhere", async () => {
    ready = { a: Date.now(), b: Date.now(), c: Date.now() };
    layout = { ...keepAtTop(BUILTIN_LAYOUT, { kind: "chat", ref: "a", title: "Chat a" }), status_off: true };
    await act(async () => void (await loadSidebar()));
    await renderSidebar([chat("a"), chat("b"), chat("c", { project_id: "p1" })]);
    for (const el of [screen.getByTestId("rail-shortcut-row"), row("b"), project()]) expect(statusOf(el)).toBeNull();
    expect(within(row("b")).getByText("Chat b")).not.toHaveClass("font-semibold");
    expect(within(project()).getByText("Dell")).not.toHaveClass("font-semibold");
    expect(within(screen.getByTestId("rail-shortcut-row")).getByText(/^Reply finished: /)).toHaveClass("sr-only");
    expect(within(project()).getByText("1 chat has a reply you have not opened")).toHaveClass("sr-only");
  });
});

describe("the Ready mark, when it is new", () => {
  const NOTICE = "ready-mark-notice";
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"], now: Date.UTC(2027, 0, 10) });
    window.localStorage.clear();
  });
  afterEach(() => vi.useRealTimers());
  const show = async () => {
    await act(async () => void (await loadSidebar()));
    await renderSidebar([chat("a"), chat("b")]);
  };

  it("is explained the first time one shows, and Undo turns off that mark alone", async () => {
    ready = { a: 1 };
    await show();
    const notice = screen.getByTestId(NOTICE);
    expect(notice).toHaveTextContent("New: Ready marks a chat whose reply finished while you were elsewhere.");
    fireEvent.click(within(notice).getByRole("button", { name: "Undo" }));
    expect(screen.queryByTestId(NOTICE)).toBeNull();
    expect(statusOf(row("a"))).toBeNull();
    expect(within(row("a")).getByText("Chat a")).not.toHaveClass("font-semibold");
    expect(within(row("a")).getByRole("button", { name: "Chat a" })).not.toHaveAccessibleDescription(/Reply finished/);
  });

  it("Got it keeps the mark and closes the notice for good", async () => {
    ready = { a: 1 };
    await show();
    fireEvent.click(screen.getByRole("button", { name: "Got it" }));
    expect(statusOf(row("a"))).toBe("ready");
    cleanup();
    await show();
    expect(statusOf(row("a"))).toBe("ready");
    expect(screen.queryByTestId(NOTICE)).toBeNull();
  });

  it("says nothing while no chat is marked, or no status is drawn", async () => {
    await show();
    expect(screen.queryByTestId(NOTICE)).toBeNull();
    cleanup();
    resetSidebarStoreForTests();
    _resetReadyRepliesForTests();
    ready = { a: 1 };
    layout = { ...BUILTIN_LAYOUT, status_off: true };
    await show();
    expect(screen.queryByTestId(NOTICE)).toBeNull();
  });
});
