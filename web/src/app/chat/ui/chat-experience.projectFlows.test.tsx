import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ChatExperience, type ConversationSummary } from "./chat-experience";
import { ChatToastProvider } from "./ChatToasts";
import { clearChatSession } from "./chatSessionStore";
import { resetSidebarStoreForTests } from "@/app/shared/sidebar/store";
import { withoutHistoryWindow } from "./historyWindow.testing";

// jsdom has no layout, so the real virtualizer mounts no transcript rows; the
// file-state tests below assert on rendered replies, so every row renders.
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

// Full-mount coverage for the sharing decisions on the rail (#24–#28, #52):
// every way a SHARED chat loses its audience asks first with the shared-file
// count; moving a private chat into a shared project never shares it but says
// so, with the one-click share; New project lands on the new project's home.

const SHARED_PROJECT = {
  id: "p-team",
  owner_email: "user@example.com",
  name: "Quant",
  team_id: "Elcano",
  mcp_servers: [],
  created_at: 1,
  updated_at: 2,
};
const PERSONAL_PROJECT = {
  id: "p-mine",
  owner_email: "user@example.com",
  name: "Scratch",
  mcp_servers: [],
  created_at: 1,
  updated_at: 1,
};

const CONVS: ConversationSummary[] = [
  {
    id: "conv-a",
    title: "Alpha chat",
    persona: "default",
    model: "vendor/one",
    pinned: false,
    updated_at: 1767225600,
  },
  {
    id: "conv-s",
    title: "Shared chat",
    persona: "default",
    model: "vendor/one",
    pinned: false,
    updated_at: 1767225500,
    project_id: "p-team",
    team_visible: true,
  },
];

function mockBackend() {
  const json = (body: unknown, status = 200) =>
    new Response(JSON.stringify(body), { status });
  const projects = [SHARED_PROJECT, PERSONAL_PROJECT];
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    const method = init?.method ?? "GET";
    if (method === "POST" && url === "/api/projects") {
      const body = JSON.parse(String(init?.body)) as { name: string; team_shared: boolean };
      const created = {
        ...PERSONAL_PROJECT,
        id: "p-new",
        name: body.name,
        team_id: body.team_shared ? "Elcano" : undefined,
      };
      projects.push(created);
      return json(created, 201);
    }
    if (method === "POST" && url.endsWith("/share-with-team"))
      return json({ team_visible: true, shared_files: 2, total_files: 2 });
    if (method !== "GET") return json({});
    if (url === "/api/conversations") return json({ conversations: CONVS });
    if (url === "/api/conversations?archived=true") return json({ conversations: [] });
    if (url === "/api/conversations/conv-a")
      return json({ conversation: CONVS[0], history: [] });
    if (url === "/api/conversations/conv-a/inflight") return json({ inflight: false });
    if (url === "/api/conversations/conv-s")
      return json({ conversation: CONVS[1], history: [] });
    if (url === "/api/conversations/conv-s/inflight") return json({ inflight: false });
    if (url === "/api/projects") return json({ projects });
    if (url === "/api/me")
      return json({ email: "user@example.com", role: "member", team_id: "Elcano", admin: false });
    if (url === "/api/conversations/conv-s/outputs")
      return json({ outputs: [], total: 3, shared_count: 3, team_visible: true });
    return json({}, 404);
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

async function mountChat() {
  render(
    <ChatToastProvider>
      <ChatExperience initialUserEmail="user@example.com" />
    </ChatToastProvider>,
  );
  await waitFor(() =>
    expect(screen.getByTitle("Click to rename")).toHaveTextContent("Alpha chat"),
  );
  // Projects loaded into the rail.
  await screen.findByRole("button", { name: "Open project Quant" });
}

// The + beside the pen: everything a person can start.
async function pickNew(testId: string) {
  fireEvent.click(screen.getByTestId("new-menu-button"));
  fireEvent.click(await screen.findByTestId(testId));
}

async function openRowMenu(title: string) {
  // A project chat sits under its (collapsed) project; reveal it first.
  if (!screen.queryByRole("button", { name: `Conversation options for ${title}` })) {
    fireEvent.click(screen.getByRole("button", { name: /^Project Quant \(/ }));
  }
  fireEvent.click(
    await screen.findByRole("button", { name: `Conversation options for ${title}` }),
  );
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
});

describe("shared chats warn before they lose their audience", () => {
  it("B34: archiving a shared chat asks first, with the shared-file count", async () => {
    const fetchMock = mockBackend();
    await mountChat();
    await openRowMenu("Shared chat");
    fireEvent.click(await screen.findByRole("menuitem", { name: /^Archive/ }));
    const dialog = await screen.findByRole("dialog", { name: "Archive “Shared chat”?" });
    await waitFor(() =>
      expect(dialog).toHaveTextContent(
        "Archiving stops sharing this chat with Elcano, along with its 3 shared files.",
      ),
    );
    // Nothing was archived yet.
    expect(fetchMock.mock.calls.some(([u]) => String(u).endsWith("/archive"))).toBe(false);
    fireEvent.click(await screen.findByRole("button", { name: "Archive chat" }));
    await waitFor(() =>
      expect(
        fetchMock.mock.calls.some(([u]) => String(u) === "/api/conversations/conv-s/archive"),
      ).toBe(true),
    );
  });

  it("archives a private chat straight away, as before", async () => {
    const fetchMock = mockBackend();
    await mountChat();
    await openRowMenu("Alpha chat");
    fireEvent.click(await screen.findByRole("menuitem", { name: /^Archive/ }));
    await waitFor(() =>
      expect(
        fetchMock.mock.calls.some(([u]) => String(u) === "/api/conversations/conv-a/archive"),
      ).toBe(true),
    );
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("B33: deleting a shared chat uses the team copy; a private one keeps today's", async () => {
    mockBackend();
    await mountChat();
    await openRowMenu("Shared chat");
    fireEvent.click(await screen.findByRole("menuitem", { name: /^Delete/ }));
    const dialog = await screen.findByRole("dialog", { name: "Delete “Shared chat”?" });
    await waitFor(() =>
      expect(dialog).toHaveTextContent(
        "The chat and its files are deleted. Elcano will lose access to this chat and its 3 shared files.",
      ),
    );
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    await openRowMenu("Alpha chat");
    fireEvent.click(await screen.findByRole("menuitem", { name: /^Delete/ }));
    expect(await screen.findByRole("dialog", { name: "Delete chat?" })).toBeInTheDocument();
  });

  it("B35: moving a shared chat to a personal project asks first", async () => {
    mockBackend();
    await mountChat();
    await openRowMenu("Shared chat");
    fireEvent.click(await screen.findByRole("menuitem", { name: "Move to project" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Scratch" }));
    const dialog = await screen.findByRole("dialog", { name: "Move to Scratch?" });
    await waitFor(() =>
      expect(dialog).toHaveTextContent(
        "Scratch isn’t shared with Elcano, so “Shared chat” will stop being shared, along with 3 shared files.",
      ),
    );
    expect(screen.getByRole("button", { name: "Move and stop sharing" })).toBeInTheDocument();
  });
});

describe("moving only moves (B11)", () => {
  it("says the chat is still Only you, and shares it from the toast", async () => {
    const fetchMock = mockBackend();
    await mountChat();
    await openRowMenu("Alpha chat");
    fireEvent.click(await screen.findByRole("menuitem", { name: "Move to project" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Quant" }));
    const toast = await screen.findByTestId("chat-toast");
    expect(toast).toHaveTextContent("Moved to Quant. Only you can see it.");
    // Moving never shared it.
    expect(
      fetchMock.mock.calls.some(([u]) => String(u).endsWith("/share-with-team")),
    ).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: "Share with your team" }));
    await waitFor(() =>
      expect(screen.getByTestId("chat-toast")).toHaveTextContent(
        "“Alpha chat” is shared with your team, with 2 files.",
      ),
    );
    expect(
      fetchMock.mock.calls.some(
        ([u]) => String(u) === "/api/conversations/conv-a/share-with-team",
      ),
    ).toBe(true);
  });
});

describe("New project (B27)", () => {
  it("opens from the rail's + menu and lands on the new project's home", async () => {
    const fetchMock = mockBackend();
    await mountChat();
    await pickNew("new-menu-project");
    const dialog = await screen.findByRole("dialog", { name: "New project" });
    fireEvent.change(screen.getByPlaceholderText("e.g. Knowertech: Q4 planning"), {
      target: { value: "Q4 planning" },
    });
    fireEvent.click(within(dialog).getByRole("radio", { name: /Elcano/ }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Create project" }));
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    const post = fetchMock.mock.calls.find(
      ([u, init]) => String(u) === "/api/projects" && init?.method === "POST",
    );
    expect(JSON.parse(String(post?.[1]?.body))).toMatchObject({
      name: "Q4 planning",
      team_shared: true,
    });
    expect(await screen.findByTestId("project-home")).toBeInTheDocument();
  });
});

describe("output share markers (B17)", () => {
  it("re-reads the per-file states when the project home closes", async () => {
    const fetchMock = mockBackend();
    await mountChat();
    const outputReads = () =>
      fetchMock.mock.calls.filter(
        ([u, init]) =>
          String(u) === "/api/conversations/conv-s/outputs" && (init?.method ?? "GET") === "GET",
      ).length;

    fireEvent.click(screen.getByRole("button", { name: /^Project Quant \(/ }));
    fireEvent.click(await screen.findByText("Shared chat"));
    await waitFor(() => expect(screen.getByTitle("Click to rename")).toHaveTextContent("Shared chat"));
    await waitFor(() => expect(outputReads()).toBeGreaterThanOrEqual(1));
    const before = outputReads();

    // Sources lives on the project home; its toggles change the markers.
    fireEvent.click(screen.getByRole("button", { name: "Open project Quant" }));
    await screen.findByTestId("project-home");
    fireEvent.click(screen.getByRole("button", { name: "Back to chat" }));
    await waitFor(() => expect(screen.queryByTestId("project-home")).toBeNull());
    await waitFor(() => expect(outputReads()).toBeGreaterThan(before));
  });
});

describe("output share markers never go stale (Codex round 7)", () => {
  it("drops the previous Shared / Not shared labels when a refresh fails", async () => {
    const fetchMock = mockBackend();
    const base = fetchMock.getMockImplementation()!;
    let outputsFail = false;
    fetchMock.mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = withoutHistoryWindow(String(input));
      if ((init?.method ?? "GET") === "GET") {
        if (url === "/api/conversations/conv-s")
          return new Response(
            JSON.stringify({
              conversation: CONVS[1],
              history: [
                { role: "user", type: "text", content: { text: "Make the report" } },
                { role: "assistant", type: "text", content: { text: "Here: [report](report.csv)" } },
              ],
            }),
          );
        if (url === "/api/conversations/conv-s/outputs") {
          if (outputsFail) return new Response("boom", { status: 500 });
          return new Response(
            JSON.stringify({
              outputs: [
                { path: "report.csv", name: "report.csv", size: 1, modified_at: 1, shared: true },
              ],
              total: 1,
              shared_count: 1,
              team_visible: true,
            }),
          );
        }
      }
      return base(input, init);
    });
    await mountChat();
    fireEvent.click(screen.getByRole("button", { name: /^Project Quant \(/ }));
    fireEvent.click(await screen.findByText("Shared chat"));
    expect(await screen.findByTestId("output-share-marker")).toHaveTextContent("Shared");

    // The next refresh (Sources closing) fails: the old label must not stay.
    outputsFail = true;
    fireEvent.click(screen.getByRole("button", { name: "Open project Quant" }));
    await screen.findByTestId("project-home");
    fireEvent.click(screen.getByRole("button", { name: "Back to chat" }));
    await waitFor(() => expect(screen.queryByTestId("project-home")).toBeNull());
    await waitFor(() => expect(screen.queryByTestId("output-share-marker")).toBeNull());
    expect(screen.getByRole("link", { name: "report" })).toBeInTheDocument();
  });
});

describe("a branch's own outputs override its withheld files (Codex round 7)", () => {
  it("renders a withheld path live once the branch has it as an output", async () => {
    const fetchMock = mockBackend();
    const base = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = withoutHistoryWindow(String(input));
      if ((init?.method ?? "GET") === "GET") {
        if (url === "/api/conversations/conv-a")
          return new Response(
            JSON.stringify({
              conversation: CONVS[0],
              branch_origin: {
                source_conversation_id: "src",
                source_owner_email: "sam@example.com",
                source_title: "Original",
                branched_at: 1759622400,
                copied_files: [],
                withheld_files: ["v1.json", "gone.json"],
                source_still_shared: true,
              },
              history: [
                { role: "user", type: "text", content: { text: "go" } },
                {
                  role: "assistant",
                  type: "text",
                  content: { text: "Mine: [v1](v1.json). Not here: [g](gone.json)" },
                },
              ],
            }),
          );
        if (url === "/api/conversations/conv-a/outputs")
          return new Response(
            JSON.stringify({
              outputs: [{ path: "v1.json", name: "v1.json", size: 1, modified_at: 1, shared: false }],
              total: 1,
              shared_count: 0,
              team_visible: false,
            }),
          );
      }
      return base(input, init);
    });
    await mountChat();
    expect(await screen.findByRole("link", { name: "v1" })).toHaveAttribute(
      "href",
      "/api/conversations/conv-a/workspace/v1.json",
    );
    const locked = screen.getAllByTestId("locked-file").map((l) => l.textContent);
    expect(locked).toEqual(["gone.json (not shared)"]);
  });
});

describe("a failed outputs refresh fails a branch closed (Codex round 15)", () => {
  it("drops the earlier list, so a once-live output locks again", async () => {
    const fetchMock = mockBackend();
    const base = fetchMock.getMockImplementation()!;
    let outputsFail = false;
    fetchMock.mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = withoutHistoryWindow(String(input));
      if ((init?.method ?? "GET") === "GET") {
        if (url === "/api/conversations/conv-a")
          return new Response(
            JSON.stringify({
              conversation: CONVS[0],
              branch_origin: {
                source_conversation_id: "src",
                source_owner_email: "sam@example.com",
                source_title: "Original",
                branched_at: 1759622400,
                copied_files: [],
                withheld_files: ["v1.json"],
                source_still_shared: true,
              },
              history: [
                { role: "user", type: "text", content: { text: "go" } },
                { role: "assistant", type: "text", content: { text: "Mine: [v1](v1.json)" } },
              ],
            }),
          );
        if (url === "/api/conversations/conv-a/outputs") {
          if (outputsFail) return new Response("boom", { status: 500 });
          return new Response(
            JSON.stringify({
              outputs: [{ path: "v1.json", name: "v1.json", size: 1, modified_at: 1, shared: false }],
              total: 1,
              shared_count: 0,
              team_visible: false,
            }),
          );
        }
      }
      return base(input, init);
    });
    await mountChat();
    expect(await screen.findByRole("link", { name: "v1" })).toBeInTheDocument();

    // Away and back: the refresh on return fails.
    outputsFail = true;
    fireEvent.click(screen.getByRole("button", { name: /^Project Quant \(/ }));
    fireEvent.click(await screen.findByText("Shared chat"));
    await waitFor(() => expect(screen.getByTitle("Click to rename")).toHaveTextContent("Shared chat"));
    fireEvent.click(screen.getByText("Alpha chat"));
    await waitFor(() => expect(screen.getByTitle("Click to rename")).toHaveTextContent("Alpha chat"));
    await waitFor(() =>
      expect(screen.getAllByTestId("locked-file").map((l) => l.textContent)).toEqual([
        "v1.json (not shared)",
      ]),
    );
    expect(screen.queryByRole("link", { name: "v1" })).toBeNull();
  });
});

describe("Move and share is one action (A1)", () => {
  it("puts the chat back when the share half is refused", async () => {
    const fetchMock = mockBackend();
    const base = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      if ((init?.method ?? "GET") === "POST" && String(input).endsWith("/share-with-team")) {
        return new Response("an archived chat can't be shared with your team; unarchive it first", {
          status: 409,
        });
      }
      return base(input, init);
    });
    await mountChat();
    fireEvent.click(screen.getByTestId("composer-more-button"));
    fireEvent.click(screen.getByTestId("composer-share-button"));
    fireEvent.click(await screen.findByRole("button", { name: "Move and share" }));

    const dialog = await screen.findByRole("dialog");
    await waitFor(() => expect(dialog).toHaveTextContent("It was moved back where it was."));
    const moves = fetchMock.mock.calls
      .filter(([u, i]) => String(u) === "/api/conversations/conv-a/project" && i?.method === "POST")
      .map(([, i]) => JSON.parse(String(i?.body)) as { project_id: string; expected_project_id?: string });
    expect(moves.map((m) => m.project_id)).toEqual(["p-team", ""]);
    // The undo is conditional on the chat still being where the move put it.
    expect(moves[1].expected_project_id).toBe("p-team");
  });

  it("leaves a newer move alone when the chat was moved again meanwhile", async () => {
    const fetchMock = mockBackend();
    const base = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = withoutHistoryWindow(String(input));
      if ((init?.method ?? "GET") === "POST" && url.endsWith("/share-with-team")) {
        return new Response("an archived chat can't be shared with your team; unarchive it first", {
          status: 409,
        });
      }
      if ((init?.method ?? "GET") === "POST" && url === "/api/conversations/conv-a/project") {
        const body = JSON.parse(String(init?.body)) as { expected_project_id?: string };
        // The undo finds the chat already moved elsewhere by another tab.
        if (body.expected_project_id !== undefined) return new Response("moved", { status: 409 });
      }
      return base(input, init);
    });
    await mountChat();
    fireEvent.click(screen.getByTestId("composer-more-button"));
    fireEvent.click(screen.getByTestId("composer-share-button"));
    fireEvent.click(await screen.findByRole("button", { name: "Move and share" }));
    const dialog = await screen.findByRole("dialog");
    await waitFor(() =>
      expect(dialog).toHaveTextContent("It was moved again meanwhile, so it was left where it is now."),
    );
    expect(dialog).not.toHaveTextContent("It was moved back where it was.");
  });
});

describe("Create shared project from the share dialog (A1b)", () => {
  it("keeps the project and says the move failed, one click from the project", async () => {
    const fetchMock = mockBackend();
    const base = fetchMock.getMockImplementation()!;
    // No project is shared with the team yet (A1b), and the move is refused.
    const created: unknown[] = [];
    fetchMock.mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = withoutHistoryWindow(String(input));
      const method = init?.method ?? "GET";
      if (method === "GET" && url === "/api/projects")
        return new Response(JSON.stringify({ projects: [PERSONAL_PROJECT, ...created] }));
      if (method === "POST" && url === "/api/conversations/conv-a/project")
        return new Response("boom", { status: 500 });
      const res = await base(input, init);
      if (method === "POST" && url === "/api/projects") created.push(await res.clone().json());
      return res;
    });
    render(
      <ChatToastProvider>
        <ChatExperience initialUserEmail="user@example.com" />
      </ChatToastProvider>,
    );
    await waitFor(() =>
      expect(screen.getByTitle("Click to rename")).toHaveTextContent("Alpha chat"),
    );
    await screen.findByRole("button", { name: "Open project Scratch" });

    fireEvent.click(screen.getByTestId("composer-more-button"));
    fireEvent.click(screen.getByTestId("composer-share-button"));
    fireEvent.click(await screen.findByRole("button", { name: "Create shared project" }));
    const dialog = await screen.findByRole("dialog", { name: "New project" });
    fireEvent.change(screen.getByPlaceholderText("e.g. Knowertech: Q4 planning"), {
      target: { value: "Desk" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Create project" }));
    await waitFor(() => expect(dialog).not.toBeInTheDocument());

    // Honest about the partial result — not "Created Desk and moved the chat in."
    expect(
      await screen.findByText(
        "Created Desk, but couldn’t move the chat into it. Move it from the chat’s menu.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByTestId("chat-toast")).toHaveAttribute("data-tone", "warning");
    expect(screen.queryByText(/moved the chat in/)).toBeNull();
    // The project is kept (never deleted behind the user's back)…
    expect(
      fetchMock.mock.calls.some(
        ([u, i]) => String(u).startsWith("/api/projects/") && i?.method === "DELETE",
      ),
    ).toBe(false);
    // …the user stays on the chat, and the toast opens the new project.
    expect(screen.queryByTestId("project-home")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Open Desk" }));
    expect(await screen.findByTestId("project-home")).toBeInTheDocument();
  });
});

describe("a create that lands after its dialog was dismissed (Codex round 15)", () => {
  it("moves nothing and leaves the dialog open now alone", async () => {
    const fetchMock = mockBackend();
    const base = fetchMock.getMockImplementation()!;
    let release: () => void = () => {};
    const held = new Promise<void>((r) => {
      release = r;
    });
    // No project is shared with the team yet, so the share dialog offers A1b.
    const created: unknown[] = [];
    fetchMock.mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = withoutHistoryWindow(String(input));
      const method = init?.method ?? "GET";
      if (method === "GET" && url === "/api/projects")
        return new Response(JSON.stringify({ projects: [PERSONAL_PROJECT, ...created] }));
      if (method === "POST" && url === "/api/projects") {
        await held;
        const res = await base(input, init);
        created.push(await res.clone().json());
        return res;
      }
      return base(input, init);
    });
    render(
      <ChatToastProvider>
        <ChatExperience initialUserEmail="user@example.com" />
      </ChatToastProvider>,
    );
    await waitFor(() =>
      expect(screen.getByTitle("Click to rename")).toHaveTextContent("Alpha chat"),
    );
    await screen.findByRole("button", { name: "Open project Scratch" });

    // The share dialog's "Create shared project" for this chat (move it in
    // and share it)…
    fireEvent.click(screen.getByTestId("composer-more-button"));
    fireEvent.click(screen.getByTestId("composer-share-button"));
    fireEvent.click(await screen.findByRole("button", { name: "Create shared project" }));
    const first = await screen.findByRole("dialog", { name: "New project" });
    fireEvent.change(within(first).getByPlaceholderText("e.g. Knowertech: Q4 planning"), {
      target: { value: "Desk" },
    });
    fireEvent.click(within(first).getByRole("button", { name: "Create project" }));
    // …dismissed while the create is in flight, and a plain New project opened.
    fireEvent.click(within(first).getByRole("button", { name: "Close new project" }));
    await waitFor(() => expect(first).not.toBeInTheDocument());
    await pickNew("new-menu-project");
    const second = await screen.findByRole("dialog", { name: "New project" });

    release();
    expect(await screen.findByText("Created Desk.")).toBeInTheDocument();
    expect(second).toBeInTheDocument();
    expect(
      fetchMock.mock.calls.some(
        ([u, i]) => String(u) === "/api/conversations/conv-a/project" && i?.method === "POST",
      ),
    ).toBe(false);
    expect(
      fetchMock.mock.calls.some(([u, i]) => String(u).endsWith("/share-with-team") && i?.method === "POST"),
    ).toBe(false);
  });
});

describe("bulk delete across teams", () => {
  it("names every team the selection's shared chats are shared with", async () => {
    const fetchMock = mockBackend();
    const base = fetchMock.getMockImplementation()!;
    const OPS_PROJECT = { ...SHARED_PROJECT, id: "p-ops", name: "Ops desk", team_id: "Ops" };
    const OPS_CHAT: ConversationSummary = {
      ...CONVS[1],
      id: "conv-o",
      title: "Ops chat",
      project_id: "p-ops",
    };
    fetchMock.mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = withoutHistoryWindow(String(input));
      if ((init?.method ?? "GET") === "GET") {
        if (url === "/api/projects")
          return new Response(
            JSON.stringify({ projects: [SHARED_PROJECT, PERSONAL_PROJECT, OPS_PROJECT] }),
          );
        if (url === "/api/conversations")
          return new Response(JSON.stringify({ conversations: [...CONVS, OPS_CHAT] }));
        if (url === "/api/conversations/conv-o/outputs")
          return new Response(
            JSON.stringify({ outputs: [], total: 2, shared_count: 2, team_visible: true }),
          );
      }
      return base(input, init);
    });
    await mountChat();
    // Select mode starts from the Chats menu; a project's chats are ticked
    // under their project like any other row.
    fireEvent.click(screen.getByTestId("recent-sort"));
    fireEvent.click(await screen.findByTestId("chats-menu-select"));
    fireEvent.click(screen.getByRole("button", { name: /^Project Quant \(/ }));
    fireEvent.click(await screen.findByText("Shared chat"));
    fireEvent.click(screen.getByRole("button", { name: /^Project Ops desk \(/ }));
    fireEvent.click(await screen.findByText("Ops chat"));
    fireEvent.click(screen.getByRole("button", { name: "Delete selected" }));

    await waitFor(() =>
      expect(screen.getByTestId("bulk-delete-shared-loss")).toHaveTextContent(
        "1 of these is shared with Elcano and 1 with Ops. They lose access to them and their 5 shared files.",
      ),
    );
  });
});

// The + menu and the tidy ⋯ menu, on the full page (docs/SIDEBAR.md).
describe("the + menu starts things", () => {
  it("lists a chat, a patrol and a background task, then a project", async () => {
    mockBackend();
    await mountChat();
    fireEvent.click(screen.getByTestId("new-menu-button"));
    const menu = await screen.findByRole("menu", { name: "New" });
    expect(within(menu).getAllByRole("menuitem").map((i) => i.getAttribute("data-testid"))).toEqual([
      "new-menu-chat",
      "new-menu-patrol",
      "new-menu-task",
      "new-menu-project",
    ]);
    // No sealed chats on this deployment: the item is not offered.
    expect(within(menu).queryByTestId("new-menu-sealed")).toBeNull();
  });

  it("New chat leaves the open chat for an empty one", async () => {
    mockBackend();
    await mountChat();
    await pickNew("new-menu-chat");
    await waitFor(() => expect(screen.queryByTitle("Click to rename")).toBeNull());
    expect(screen.queryByRole("menu", { name: "New" })).toBeNull();
  });
});

describe("a chat's ⋯ menu keeps one order", () => {
  const items = () => screen.getAllByRole("menuitem").map((el) => el.textContent?.trim());

  // The page's one read of the sidebar is shared by every test in the file;
  // these start it over, so the first can answer it.
  beforeEach(() => resetSidebarStoreForTests());
  afterEach(() => resetSidebarStoreForTests());

  it("an unfiled chat: where it lives, where fleet opens, make something, pass it on, put it away", async () => {
    const fetchMock = mockBackend();
    const base = fetchMock.getMockImplementation()!;
    // This account's saved sidebar loads (none saved: the default one).
    fetchMock.mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) =>
      String(input) === "/api/sidebar" && (init?.method ?? "GET") === "GET"
        ? new Response(JSON.stringify({ layout: null, rev: 0 }))
        : base(input, init),
    );
    await mountChat();
    await openRowMenu("Alpha chat");
    // Move to the top and Set as start page arrive once the account is known
    // to be able to save its sidebar.
    await waitFor(() =>
      expect(items()).toEqual([
        "Pin",
        "Move to the top",
        "Rename",
        "Move to project",
        "Labels",
        "Set as start page",
        "Add a patrol…",
        "Make a background task…",
        "Save as workflow…",
        "Share…",
        "Download chat…",
        "Transfer ownership…",
        "Archive",
        "Delete…",
      ]),
    );
  });

  it("a project's chat is never pinned, and an account whose sidebar did not load gets no sidebar items", async () => {
    // mockBackend has no saved sidebar to give (404): the quick sidebar
    // items would save over a layout the page never read, so they are held.
    mockBackend();
    await mountChat();
    await openRowMenu("Shared chat");
    await screen.findByRole("menuitem", { name: "Rename" });
    expect(items()).toEqual([
      "Rename",
      "Move to project",
      "Labels",
      "Add a patrol…",
      "Make a background task…",
      "Save as workflow…",
      "Share…",
      "Download chat…",
      "Transfer ownership…",
      "Archive",
      "Delete…",
    ]);
  });
});

// A project's "New chat" sends a translated "New conversation" as its title:
// a stand-in, so it never asks the server to keep it, and the chat is still
// named by its first exchange (docs/CONVERSATION-TITLES.md).
describe("a project's New chat", () => {
  it("does not ask the server to keep its stand-in title", async () => {
    const fetchMock = mockBackend();
    await mountChat();
    fireEvent.click(screen.getByRole("button", { name: "Project options for Scratch" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "New chat" }));
    await waitFor(() =>
      expect(
        fetchMock.mock.calls.some(([u, i]) => String(u) === "/api/conversations" && i?.method === "POST"),
      ).toBe(true),
    );
    const [, init] = fetchMock.mock.calls.find(
      ([u, i]) => String(u) === "/api/conversations" && i?.method === "POST",
    )!;
    expect(JSON.parse(String(init?.body))).toEqual({
      title: "New conversation",
      project_id: "p-mine",
    });
  });
});

// A chat that is created and then opened (a project's New chat, Branch)
// claims the view at the click (QA #2101 F1). The chat is created, set up
// (shared with the team, for "Shared with <team>") and listed before it opens,
// and all that time the chat open before stayed on screen with a live
// composer: a message typed right after the click went there.
const NEW_CONV = {
  id: "conv-new",
  title: "New conversation",
  persona: "default",
  model: "vendor/one",
  pinned: false,
  updated_at: 1767225700,
  project_id: "p-team",
};

// mockBackend, plus: the created chat (POST /api/conversations or a branch)
// is conv-new, /api/chat records its bodies, and the first request matching
// `hold` once armed waits for release().
function mockWithHeld(
  hold: (method: string, url: string) => boolean,
  extra: (method: string, url: string) => Response | undefined = () => undefined,
) {
  const fetchMock = mockBackend();
  const base = fetchMock.getMockImplementation()!;
  const chatBodies: Array<Record<string, unknown>> = [];
  let release: (() => void) | null = null;
  let armed = false;
  fetchMock.mockImplementation(async (input, init) => {
    const url = withoutHistoryWindow(String(input));
    const method = init?.method ?? "GET";
    if (method === "POST" && url === "/api/chat") {
      chatBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
      return new Response("", { status: 500 });
    }
    const respond = () => {
      const own = extra(method, url);
      if (own) return Promise.resolve(own);
      if (method === "POST" && (url === "/api/conversations" || url.endsWith("/branch"))) {
        return Promise.resolve(new Response(JSON.stringify(NEW_CONV), { status: 201 }));
      }
      if (url === "/api/conversations/conv-new") {
        return Promise.resolve(
          new Response(JSON.stringify({ conversation: NEW_CONV, history: [] }), { status: 200 }),
        );
      }
      return base(input, init);
    };
    if (armed && release === null && hold(method, url)) {
      return new Promise<Response>((resolve) => {
        release = () => resolve(respond());
      });
    }
    return respond();
  });
  return {
    fetchMock,
    chatBodies,
    arm: () => {
      armed = true;
    },
    held: () => release !== null,
    release: async () => {
      await act(async () => {
        release!();
      });
    },
  };
}

const composer = () => screen.getByRole("textbox", { name: /message/i });
const trySend = (text: string) => {
  fireEvent.change(composer(), { target: { value: text } });
  fireEvent.keyDown(composer(), { key: "Enter" });
};
const settle = () =>
  act(async () => {
    await new Promise((r) => setTimeout(r, 50));
  });

describe("a project's New chat opens before anything is sent", () => {
  it("sends nothing to the open chat while the new one is shared and listed", async () => {
    const backend = mockWithHeld(
      (method, url) => method === "POST" && url.endsWith("/share-with-team"),
    );
    await mountChat();
    fireEvent.click(screen.getByRole("button", { name: "Open project Quant" }));
    await screen.findByTestId("project-home");
    backend.arm();
    fireEvent.click(
      within(screen.getByTestId("project-home")).getByRole("button", { name: /^New chat/ }),
    );
    fireEvent.click(await screen.findByRole("menuitem", { name: /Shared with/ }));
    await waitFor(() => expect(backend.held()).toBe(true));

    // The share is in flight: what is typed and sent now goes nowhere —
    // not to Alpha, open before — and the pane says it is loading.
    trySend("typed right after the click");
    await settle();
    expect(backend.chatBodies).toEqual([]);
    expect(composer()).toHaveAttribute("readonly");
    expect(screen.getByText("Loading conversation...")).toBeInTheDocument();

    await backend.release();
    await waitFor(() => expect(screen.getByTitle("Click to rename")).toHaveTextContent("New conversation"));
    expect(composer()).not.toHaveAttribute("readonly");
    trySend("now it is open");
    await waitFor(() => expect(backend.chatBodies.length).toBe(1), { timeout: 5000 });
    expect(backend.chatBodies[0].conversation_id).toBe("conv-new");
  });

  it("sends nothing to the open chat while the list refresh is slow", async () => {
    const backend = mockWithHeld(
      (method, url) => method === "GET" && url === "/api/conversations",
    );
    await mountChat();
    backend.arm();
    fireEvent.click(screen.getByRole("button", { name: "Project options for Scratch" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "New chat" }));
    await waitFor(() => expect(backend.held()).toBe(true));

    trySend("typed right after the click");
    await settle();
    expect(backend.chatBodies).toEqual([]);
    expect(composer()).toHaveAttribute("readonly");

    await backend.release();
    await waitFor(() => expect(screen.getByTitle("Click to rename")).toHaveTextContent("New conversation"));
    trySend("now it is open");
    await waitFor(() => expect(backend.chatBodies.length).toBe(1), { timeout: 5000 });
    expect(backend.chatBodies[0].conversation_id).toBe("conv-new");
  });

  it("does not open over a New chat the user started meanwhile", async () => {
    const backend = mockWithHeld(
      (method, url) => method === "GET" && url === "/api/conversations",
    );
    await mountChat();
    backend.arm();
    fireEvent.click(screen.getByRole("button", { name: "Project options for Scratch" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "New chat" }));
    await waitFor(() => expect(backend.held()).toBe(true));

    // The user gives up waiting and starts an empty chat instead: its
    // composer is theirs at once.
    await pickNew("new-menu-chat");
    await waitFor(() => expect(screen.queryByTitle("Click to rename")).toBeNull());
    expect(composer()).not.toHaveAttribute("readonly");
    // …and the empty chat is on screen, not "Loading conversation..." while
    // the project chat's requests are still out.
    expect(screen.queryByText("Loading conversation...")).toBeNull();
    expect(screen.getByRole("heading", { name: "What can I help with?" })).toBeInTheDocument();

    await backend.release();
    await settle();
    // The project chat exists (it is listed) but is not opened over them.
    expect(
      backend.fetchMock.mock.calls.some(
        ([u]) => withoutHistoryWindow(String(u)) === "/api/conversations/conv-new",
      ),
    ).toBe(false);
    expect(screen.queryByTitle("Click to rename")).toBeNull();
    expect(screen.queryByText("Loading conversation...")).toBeNull();
    expect(composer()).not.toHaveAttribute("readonly");
  });

  it("does not share a chat the user stopped waiting for", async () => {
    const backend = mockWithHeld(
      (method, url) => method === "POST" && url === "/api/conversations",
    );
    await mountChat();
    fireEvent.click(screen.getByRole("button", { name: "Open project Quant" }));
    await screen.findByTestId("project-home");
    backend.arm();
    fireEvent.click(
      within(screen.getByTestId("project-home")).getByRole("button", { name: /^New chat/ }),
    );
    fireEvent.click(await screen.findByRole("menuitem", { name: /Shared with/ }));
    await waitFor(() => expect(backend.held()).toBe(true));

    // Created while the user moves on to an empty chat of their own.
    await pickNew("new-menu-chat");
    const listReads = () =>
      backend.fetchMock.mock.calls.filter(([u]) => withoutHistoryWindow(String(u)) === "/api/conversations").length;
    const readsBefore = listReads();
    await backend.release();
    await waitFor(() => expect(listReads()).toBeGreaterThan(readsBefore));
    await settle();

    // Listed as created, Only you: not shared, no toast, not opened.
    const calls = backend.fetchMock.mock.calls.map(([u, i]) => `${i?.method ?? "GET"} ${withoutHistoryWindow(String(u))}`);
    expect(calls.filter((c) => c.endsWith("/share-with-team"))).toEqual([]);
    expect(calls).not.toContain("GET /api/conversations/conv-new");
    expect(screen.queryByText(/New chat shared with/)).toBeNull();
    expect(screen.queryByTitle("Click to rename")).toBeNull();
  });

  it("gives the open chat back when the create fails", async () => {
    const backend = mockWithHeld(
      (method, url) => method === "POST" && url === "/api/conversations",
      (method, url) =>
        method === "POST" && url === "/api/conversations"
          ? new Response("nope", { status: 500 })
          : undefined,
    );
    await mountChat();
    backend.arm();
    fireEvent.click(screen.getByRole("button", { name: "Project options for Scratch" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "New chat" }));
    await waitFor(() => expect(backend.held()).toBe(true));
    expect(composer()).toHaveAttribute("readonly");

    await backend.release();
    await waitFor(() => expect(screen.queryByText("Loading conversation...")).toBeNull());
    expect(screen.getByTitle("Click to rename")).toHaveTextContent("Alpha chat");
    expect(composer()).not.toHaveAttribute("readonly");
    trySend("still for Alpha");
    await waitFor(() => expect(backend.chatBodies.length).toBe(1), { timeout: 5000 });
    expect(backend.chatBodies[0].conversation_id).toBe("conv-a");
  });
});

describe("Branch opens the branch before anything is sent", () => {
  it("sends nothing to the chat branched from while the branch is created", async () => {
    const backend = mockWithHeld(
      (method, url) => method === "POST" && url === "/api/conversations/conv-a/branch",
      (method, url) =>
        method === "GET" && url === "/api/conversations/conv-a"
          ? new Response(
              JSON.stringify({
                conversation: CONVS[0],
                history: [
                  { id: 1, type: "text", role: "user", content: { text: "Hi." } },
                  { id: 2, type: "text", role: "assistant", content: { text: "Hello from Alpha." } },
                ],
              }),
              { status: 200 },
            )
          : undefined,
    );
    await mountChat();
    await screen.findByText("Hello from Alpha.");
    backend.arm();
    fireEvent.click(await screen.findByRole("button", { name: /^Branch/ }));
    await waitFor(() => expect(backend.held()).toBe(true));

    trySend("meant for the branch");
    await settle();
    expect(backend.chatBodies).toEqual([]);
    expect(composer()).toHaveAttribute("readonly");

    // The branch is named in the interface language, not left to the
    // server's English default.
    const branch = backend.fetchMock.mock.calls.find(([u, init]) => String(u).endsWith("/branch") && init?.method === "POST");
    expect(JSON.parse(String(branch?.[1]?.body))).toEqual({ branch_point_message_id: 2, title: `${CONVS[0].title} (branch)` });

    await backend.release();
    await waitFor(() => expect(screen.getByTitle("Click to rename")).toHaveTextContent("New conversation"));
    trySend("meant for the branch");
    await waitFor(() => expect(backend.chatBodies.length).toBe(1), { timeout: 5000 });
    expect(backend.chatBodies[0].conversation_id).toBe("conv-new");
  });
});
