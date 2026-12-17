import { afterEach, describe, expect, it, vi } from "vitest";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { ProjectHome } from "./ProjectHome";
import { ProjectSources } from "./ProjectSources";
import { ChatToastProvider } from "./ChatToasts";
import { buildGettingStarted, type GettingStartedInput } from "./ProjectGettingStarted";
import type { Project } from "./ProjectsModal";
import type { ConversationSummary } from "./chat-experience";
import type { SourcesGroup } from "./teamSharing";

// Fleet Projects sharing on the project home: the header pill, the
// getting-started card's four variants, "Share project first", the row pill's
// quick switch, New chat's menu, "Shared by your team", and Sources grouped by
// chat. The team's name always comes from data ("quant" here), never copy.

const SHARED: Project = {
  id: "p1",
  owner_email: "alice@x.com",
  name: "Quant",
  instructions: "",
  team_id: "quant",
  mcp_servers: [],
  created_at: 1767225600,
  updated_at: 1767225600,
};
const PERSONAL: Project = { ...SHARED, team_id: undefined };

const chat = (id: string, title: string, over: Partial<ConversationSummary> = {}) =>
  ({
    id,
    title,
    persona: "p",
    model: "m",
    pinned: false,
    updated_at: 1767225600,
    project_id: "p1",
    ...over,
  }) as ConversationSummary;

type Call = { url: string; method: string; body?: unknown };

function mockApi(routes: Record<string, unknown>, writes: Record<string, unknown> = {}) {
  const calls: Call[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      calls.push({
        url,
        method,
        body: init?.body ? JSON.parse(String(init.body)) : undefined,
      });
      const table = method === "GET" ? routes : writes;
      const path = url.split("?")[0];
      for (const [suffix, body] of Object.entries(table)) {
        if (path.endsWith(suffix)) {
          return new Response(JSON.stringify(body), { status: 200 });
        }
      }
      return new Response(JSON.stringify({}), { status: 200 });
    }),
  );
  return calls;
}

const FRESH = { "/my-state": { kept_personal: false, has_shared_chat: false, sources_open: {} } };
const DONE = { "/my-state": { kept_personal: false, has_shared_chat: true, sources_open: {} } };

function renderHome(over: Partial<Parameters<typeof ProjectHome>[0]> = {}) {
  const props = {
    project: SHARED,
    chats: [chat("c1", "Spread study"), chat("c2", "Vol surface")],
    userEmail: "alice@x.com",
    isOwner: true,
    onBack: vi.fn(),
    onOpenChat: vi.fn(),
    onOpenTeamChat: vi.fn(),
    onNewChat: vi.fn(),
    onSaveInstructions: vi.fn(async () => true),
    onUpdateSettings: vi.fn(async () => true),
    onOpenSettings: vi.fn(),
    onOpenShareDialog: vi.fn(),
    onChatsChanged: vi.fn(),
    myTeam: "quant",
    ...over,
  };
  const utils = render(
    <ChatToastProvider>
      <ProjectHome {...props} />
    </ChatToastProvider>,
  );
  return { props, ...utils };
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

// ── Header ──────────────────────────────────────────────────────────────────

describe("project home header pill", () => {
  it("says Only you for a personal project", async () => {
    mockApi(DONE);
    renderHome({ project: PERSONAL });
    expect(await screen.findByTestId("project-visibility-pill")).toHaveTextContent("Only you");
  });

  it("opens the spec's popover for a shared project, with settings for owners", async () => {
    mockApi(DONE);
    const { props } = renderHome();
    fireEvent.click(await screen.findByRole("button", { name: /Shared with quant/ }));
    const pop = screen.getByRole("dialog", { name: "Who sees this project" });
    expect(pop).toHaveTextContent(
      "quant sees the instructions, Team learnings, and any chat shared with them.",
    );
    expect(pop).toHaveTextContent(
      "Each chat stays Only you until its owner shares it. Its files go with it.",
    );
    expect(pop).not.toHaveTextContent("one at a time");
    expect(pop).toHaveTextContent(
      "Chats here use the instructions, then Team learnings, then each person’s own memory. They don’t expire.",
    );
    // Settings are one surface (ProjectSettingsDialog), rendered by the
    // parent: the pill's link asks for it rather than opening its own copy.
    expect(props.onOpenSettings).not.toHaveBeenCalled();
    fireEvent.click(within(pop).getByRole("button", { name: "Project settings" }));
    expect(props.onOpenSettings).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("dialog", { name: "Settings for Quant" })).toBeNull();
  });

  it("offers no settings link to a member", async () => {
    mockApi(DONE);
    renderHome({ isOwner: false });
    fireEvent.click(await screen.findByRole("button", { name: /Shared with quant/ }));
    const pop = screen.getByRole("dialog", { name: "Who sees this project" });
    expect(within(pop).queryByRole("button", { name: "Project settings" })).toBeNull();
  });
});

// ── Getting-started card ────────────────────────────────────────────────────

describe("getting-started variants", () => {
  const base: GettingStartedInput = {
    projectName: "Bento",
    projectTeam: "elc",
    myTeam: "elc",
    isOwner: true,
    hasInstructions: false,
    myChatCount: 2,
    myPrivateChatCount: 2,
  };

  it("B6: owner, shared project", () => {
    const m = buildGettingStarted(base);
    expect(m.title).toBe("Get elc working here");
    expect(m.lead).toBe("Chats start as Only you. Share the ones elc should read and build on.");
    expect(m.steps.map((s) => s.label)).toEqual([
      "Project shared with elc",
      "Add instructions",
      "Share a chat with elc",
    ]);
    expect(m.steps[0].done).toBe(true);
    expect(m.steps[1].action?.label).toBe("Add");
    expect(m.steps[2].sub).toBe("Switch any chat below from Only you to elc.");
    expect(m.canKeepPersonal).toBe(false);
  });

  it("B15: step 3 names the chat from Share project first, with Share it", () => {
    const m = buildGettingStarted({ ...base, readyChat: { id: "c1", title: "Style guide" } });
    expect(m.steps[2].sub).toBe("“Style guide” is ready to share.");
    expect(m.steps[2].action).toMatchObject({ label: "Share it", kind: "share-ready-chat" });
  });

  it("B8: member, shared project", () => {
    const m = buildGettingStarted({ ...base, isOwner: false, myChatCount: 0, myPrivateChatCount: 0 });
    expect(m.title).toBe("Get started in Bento");
    expect(m.steps.map((s) => s.label)).toEqual([
      "Start a chat here, or branch one",
      "Share it with elc",
    ]);
    expect(m.steps[0].action?.label).toBe("New chat");
    expect(m.steps[1].sub).toBe("Available after step 1");
  });

  it("B12: owner, personal project, with Keep personal", () => {
    const m = buildGettingStarted({ ...base, projectTeam: "" });
    expect(m.title).toBe("Work on this with elc");
    expect(m.steps.map((s) => s.label)).toEqual([
      "Share Bento with elc",
      "Add instructions",
      "Share a chat with elc",
    ]);
    expect(m.steps[0].action).toMatchObject({ label: "Share project", kind: "share-project" });
    expect(m.steps[2].sub).toBe("Available after step 1");
    expect(m.canKeepPersonal).toBe(true);
  });

  it("B25: no team — guidance and no share step", () => {
    const m = buildGettingStarted({ ...base, projectTeam: "", myTeam: "", myChatCount: 0 });
    expect(m.title).toBe("Get started in Bento");
    expect(m.lead).toMatch(/^Sharing needs a team\. Admins: add yourself in Settings → Admin → Users/);
    expect(m.steps.map((s) => s.label)).toEqual(["Add instructions", "Start a chat"]);
    expect(m.canKeepPersonal).toBe(false);
  });

  it("ticks steps off from live data", () => {
    const m = buildGettingStarted({ ...base, hasInstructions: true });
    expect(m.steps[1].done).toBe(true);
    expect(m.steps[1].action).toBeUndefined();
  });
});

describe("getting-started card on the page", () => {
  it("shows until the person has shared a chat here, and X hides it for now", async () => {
    mockApi(FRESH);
    renderHome();
    const card = await screen.findByTestId("getting-started");
    expect(card).toHaveTextContent("GET STARTED");
    expect(card).toHaveTextContent("1 of 3");
    fireEvent.click(within(card).getByRole("button", { name: "Dismiss getting started" }));
    expect(screen.queryByTestId("getting-started")).toBeNull();
  });

  it("stays away once my-state says the person shared a chat", async () => {
    mockApi(DONE);
    renderHome();
    await screen.findByText("Spread study");
    await waitFor(() => expect(screen.queryByTestId("getting-started")).toBeNull());
  });

  it("Keep personal remembers the choice for this project", async () => {
    const calls = mockApi(FRESH, {
      "/my-state": { kept_personal: true, has_shared_chat: false, sources_open: {} },
    });
    renderHome({ project: PERSONAL });
    const card = await screen.findByTestId("getting-started");
    fireEvent.click(within(card).getByRole("button", { name: "Keep personal" }));
    expect(screen.queryByTestId("getting-started")).toBeNull();
    await waitFor(() =>
      expect(calls.find((c) => c.method === "PUT" && c.url.endsWith("/my-state"))?.body).toEqual({
        kept_personal: true,
      }),
    );
    expect(await screen.findByTestId("chat-toast")).toHaveTextContent(
      "Got it. Quant stays personal, and the card won’t come back.",
    );
  });

  it("Share project shares the project in one click", async () => {
    mockApi(FRESH);
    const { props } = renderHome({ project: PERSONAL });
    const card = await screen.findByTestId("getting-started");
    fireEvent.click(within(card).getByRole("button", { name: "Share project" }));
    await waitFor(() =>
      expect(props.onUpdateSettings).toHaveBeenCalledWith({ team_shared: true }),
    );
    expect(await screen.findByTestId("chat-toast")).toHaveTextContent(
      "Quant is shared with quant. Chats stay Only you.",
    );
  });
});

// ── Share project first (B14 / B15) ─────────────────────────────────────────

describe("Share project first", () => {
  const shareFirst = { conversationId: "c1", title: "Spread study" };

  it("opens with the confirm up; Cancel changes nothing", async () => {
    mockApi(FRESH);
    const { props } = renderHome({ project: PERSONAL, shareFirst });
    const dialog = await screen.findByRole("dialog", { name: "Share Quant with quant?" });
    expect(dialog).toHaveTextContent(
      "quant will see Quant’s instructions and Team learnings. Each chat stays Only you until you share it.",
    );
    expect(dialog).toHaveTextContent("Next, you can share “Spread study”.");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog", { name: "Share Quant with quant?" })).toBeNull();
    expect(props.onUpdateSettings).not.toHaveBeenCalled();
  });

  it("confirming shares the project, then the card names the chat and Share it shares it", async () => {
    const calls = mockApi(FRESH, {
      "/share-with-team": { team_visible: true, shared_files: 2, total_files: 3 },
    });
    const { props, rerender } = renderHome({ project: PERSONAL, shareFirst });
    const dialog = await screen.findByRole("dialog", { name: "Share Quant with quant?" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Share with your team" }));
    await waitFor(() =>
      expect(props.onUpdateSettings).toHaveBeenCalledWith({ team_shared: true }),
    );
    expect(await screen.findByTestId("chat-toast")).toHaveTextContent(
      "Quant is shared with quant. Now share your chat from the card.",
    );

    // The parent's project list refreshes with the team on it.
    rerender(
      <ChatToastProvider>
        <ProjectHome {...props} project={SHARED} shareFirst={shareFirst} />
      </ChatToastProvider>,
    );
    const card = await screen.findByTestId("getting-started");
    expect(card).toHaveTextContent("“Spread study” is ready to share.");
    fireEvent.click(within(card).getByRole("button", { name: "Share it" }));
    await waitFor(() =>
      expect(
        calls.find((c) => c.url.endsWith("/conversations/c1/share-with-team"))?.body,
      ).toEqual({ visible: true }),
    );
    await waitFor(() =>
      expect(screen.getByTestId("chat-toast")).toHaveTextContent(
        "“Spread study” is shared with quant, with 2 files.",
      ),
    );
    expect(screen.getByRole("button", { name: "Manage" })).toBeInTheDocument();
  });
});

// ── Your chats ──────────────────────────────────────────────────────────────

describe("Your chats", () => {
  it("New chat offers Only you / Shared with <team>, and shares the shared one after creating it", async () => {
    const calls = mockApi(DONE, {
      "/share-with-team": { team_visible: true, shared_files: 0, total_files: 0 },
    });
    const { props } = renderHome();
    fireEvent.click(await screen.findByRole("button", { name: /^New chat/ }));
    const menu = screen.getByRole("menu", { name: "New chat" });
    expect(menu).toHaveTextContent("Only youPrivate until you share it");
    expect(menu).toHaveTextContent("Shared with quantquant can read it and branch it");
    fireEvent.click(within(menu).getByRole("menuitem", { name: /Shared with quant/ }));
    expect(props.onNewChat).toHaveBeenCalledTimes(1);
    const afterCreate = (props.onNewChat as ReturnType<typeof vi.fn>).mock.calls[0][0];
    expect(typeof afterCreate).toBe("function");
    await act(async () => {
      await afterCreate("new1");
    });
    expect(
      calls.find((c) => c.url.endsWith("/conversations/new1/share-with-team"))?.body,
    ).toEqual({ visible: true });
    expect(
      await screen.findByText("New chat shared with quant. Files it creates will be shared too."),
    ).toBeInTheDocument();
  });

  // The Live chip and the link glyph say what they mean in the row's name;
  // an aria-label on their plain <span>s was one a screen reader may skip
  // (src/app/ariaLabelNeedsRole.test.ts).
  it("names a live, link-shared chat's row with what its chip and glyph mean", async () => {
    mockApi(DONE);
    renderHome({ chats: [chat("c1", "Spread study", { multiplayer: true, share_token: "tok" })] });
    const row = (await screen.findByText("Spread study")).closest(
      "[data-testid=project-chat-row]",
    ) as HTMLElement;
    const open = within(row).getByRole("button", { name: /^Spread study/ });
    expect(open).toHaveAccessibleName(
      /^Spread study ?Multiplayer mode — teammates can join and chat live ?Shared by link — anyone with the link$/,
    );
    expect(within(open).getByText("Live")).toHaveAttribute("aria-hidden", "true");
  });

  it("has no New chat menu without a team", async () => {
    mockApi(DONE);
    const { props } = renderHome({ project: PERSONAL, myTeam: "" });
    fireEvent.click(await screen.findByRole("button", { name: /^New chat/ }));
    expect(screen.queryByRole("menu")).toBeNull();
    expect(props.onNewChat).toHaveBeenCalledWith();
  });

  it("the row pill switches a chat to the team and confirms the files", async () => {
    const calls = mockApi(DONE, {
      "/share-with-team": { team_visible: true, shared_files: 3, total_files: 4 },
    });
    const { props } = renderHome();
    const row = (await screen.findByText("Spread study")).closest(
      "[data-testid=project-chat-row]",
    ) as HTMLElement;
    fireEvent.click(within(row).getByRole("button", { name: "Who can see this chat: Only you" }));
    fireEvent.click(screen.getByRole("menuitem", { name: /^quant/ }));
    await waitFor(() =>
      expect(screen.getByTestId("chat-toast")).toHaveTextContent(
        "“Spread study” is shared with quant, with 3 files.",
      ),
    );
    expect(
      calls.find((c) => c.url.endsWith("/conversations/c1/share-with-team"))?.body,
    ).toEqual({ visible: true });
    expect(props.onChatsChanged).toHaveBeenCalled();
  });

  it("switching back to Only you asks first, with the shared-file count", async () => {
    const calls = mockApi(
      { ...DONE, "/conversations/c1/outputs": { outputs: [], total: 4, shared_count: 3, team_visible: true } },
      { "/share-with-team": { team_visible: false, shared_files: 3, total_files: 4 } },
    );
    renderHome({ chats: [chat("c1", "Spread study", { team_visible: true })] });
    fireEvent.click(await screen.findByRole("button", { name: "Who can see this chat: quant" }));
    fireEvent.click(screen.getByRole("menuitem", { name: /^Only you/ }));
    const confirm = await screen.findByTestId("row-unshare-confirm");
    await waitFor(() =>
      expect(confirm).toHaveTextContent("3 shared files will stop being shared too."),
    );
    expect(calls.some((c) => c.method === "POST")).toBe(false);
    fireEvent.click(within(confirm).getByRole("button", { name: "Stop sharing" }));
    await waitFor(() =>
      expect(
        calls.find((c) => c.url.endsWith("/conversations/c1/share-with-team"))?.body,
      ).toEqual({ visible: false }),
    );
    await waitFor(() =>
      expect(screen.getByTestId("chat-toast")).toHaveTextContent(
        "“Spread study” is Only you again, and 3 shared files stopped being shared.",
      ),
    );
  });

  // Going back to Only you turns Multiplayer off, so a reply a participant
  // started stops (enforceMultiplayerRevocation): the confirm names them,
  // from the server's started_by, and reads it out when it opens (QA #2102).
  it("switching back to Only you names the participant whose running reply stops", async () => {
    mockApi({
      ...DONE,
      "/conversations/c1/outputs": { outputs: [], total: 0, shared_count: 0, team_visible: true },
      "/api/conversations/inflight": { conversations: [{ id: "c1", started_by: "bob@x.com" }] },
    });
    renderHome({ chats: [chat("c1", "Spread study", { team_visible: true, multiplayer: true })] });
    fireEvent.click(await screen.findByRole("button", { name: "Who can see this chat: quant" }));
    fireEvent.click(screen.getByRole("menuitem", { name: /^Only you/ }));
    const confirm = await screen.findByTestId("row-unshare-confirm");
    // A polite live region, there from the start, so the line is read out
    // when the server's answer lands.
    const line = within(confirm).getByTestId("row-unshare-replying");
    expect(line).toHaveAttribute("aria-live", "polite");
    await waitFor(() =>
      expect(line).toHaveTextContent(
        "This chat is still replying to bob@x.com, and that reply stops when they lose access.",
      ),
    );
    expect(document.getElementById(confirm.getAttribute("aria-describedby") ?? "")).toContainElement(line);
    cleanup();

    // The owner's own reply keeps running: nothing about it.
    mockApi({
      ...DONE,
      "/conversations/c1/outputs": { outputs: [], total: 0, shared_count: 0, team_visible: true },
      "/api/conversations/inflight": { conversations: [{ id: "c1", started_by: "alice@x.com" }] },
    });
    renderHome({ chats: [chat("c1", "Spread study", { team_visible: true, multiplayer: true })] });
    fireEvent.click(await screen.findByRole("button", { name: "Who can see this chat: quant" }));
    fireEvent.click(screen.getByRole("menuitem", { name: /^Only you/ }));
    const again = await screen.findByTestId("row-unshare-confirm");
    await waitFor(() => expect(within(again).getByRole("button", { name: "Stop sharing" })).toBeEnabled());
    expect(within(again).getByTestId("row-unshare-replying")).toBeEmptyDOMElement();
  });

  it("a count read for an earlier opening never settles a re-opened confirm", async () => {
    const held: Array<(r: Response) => void> = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.endsWith("/conversations/c1/outputs"))
          return new Promise<Response>((resolve) => held.push(resolve));
        if (url.endsWith("/my-state"))
          return new Response(JSON.stringify(DONE["/my-state"]), { status: 200 });
        return new Response(JSON.stringify({}), { status: 200 });
      }),
    );
    renderHome({ chats: [chat("c1", "Spread study", { team_visible: true })] });
    const openConfirm = async () => {
      fireEvent.click(await screen.findByRole("button", { name: "Who can see this chat: quant" }));
      fireEvent.click(screen.getByRole("menuitem", { name: /^Only you/ }));
      return screen.findByTestId("row-unshare-confirm");
    };
    let confirm = await openConfirm();
    fireEvent.click(within(confirm).getByRole("button", { name: "Keep sharing" }));
    confirm = await openConfirm();
    await waitFor(() => expect(held).toHaveLength(2));
    // The FIRST opening's read lands now: the fresh confirm keeps counting.
    await act(async () => {
      held[0](
        new Response(JSON.stringify({ outputs: [], total: 9, shared_count: 9, team_visible: true }), {
          status: 200,
        }),
      );
    });
    expect(confirm).toHaveTextContent("Counting its shared files…");
    expect(within(confirm).getByRole("button", { name: "Stop sharing" })).toBeDisabled();
    await act(async () => {
      held[1](
        new Response(JSON.stringify({ outputs: [], total: 4, shared_count: 2, team_visible: true }), {
          status: 200,
        }),
      );
    });
    expect(confirm).toHaveTextContent("2 shared files will stop being shared too.");
    expect(within(confirm).getByRole("button", { name: "Stop sharing" })).toBeEnabled();
  });

  it("More sharing options opens the share dialog", async () => {
    mockApi(DONE);
    const { props } = renderHome();
    const row = (await screen.findByText("Vol surface")).closest(
      "[data-testid=project-chat-row]",
    ) as HTMLElement;
    fireEvent.click(within(row).getByRole("button", { name: /Who can see this chat/ }));
    fireEvent.click(screen.getByRole("menuitem", { name: /More sharing options/ }));
    expect(props.onOpenShareDialog).toHaveBeenCalledWith("c2");
  });
});

// ── Shared by your team ─────────────────────────────────────────────────────

describe("Shared by your team", () => {
  it("marks chats the viewer branched, and always opens the owner's chat", async () => {
    mockApi({
      ...DONE,
      "/team-conversations": {
        conversations: [
          {
            id: "t1",
            title: "Basis trade",
            user_email: "bob@x.com",
            updated_at: 1,
            viewer_branch: { conversation_id: "mine1", branched_at: 1, changed_since: false },
          },
        ],
      },
    });
    const { props } = renderHome();
    const row = (await screen.findByText("Basis trade")).closest("button") as HTMLElement;
    expect(row).toHaveTextContent("You branched this");
    fireEvent.click(row);
    expect(props.onOpenTeamChat).toHaveBeenCalledWith("t1");
  });
});

// ── Sources ─────────────────────────────────────────────────────────────────

const GROUPS: SourcesGroup[] = [
  {
    conversation_id: "c1",
    title: "Spread study",
    owner_email: "alice@x.com",
    mine: true,
    team_visible: true,
    is_branch: false,
    last_active_at: 300,
    file_count: 2,
    shared_count: 1,
    files: [
      { path: "out/a.csv", name: "a.csv", size: 2048, modified_at: 100, shared: true, output: true, your_copy: false },
      { path: "out/b.csv", name: "b.csv", size: 10, modified_at: 200, shared: false, output: true, your_copy: false },
      { path: "scratch.txt", name: "scratch.txt", size: 1, modified_at: 50, shared: true, output: false, your_copy: false },
    ],
  },
  {
    conversation_id: "c2",
    title: "Vol surface",
    owner_email: "alice@x.com",
    mine: true,
    team_visible: false,
    is_branch: false,
    last_active_at: 100,
    file_count: 1,
    shared_count: 1,
    files: [
      { path: "v.json", name: "v.json", size: 10, modified_at: 10, shared: true, output: true, your_copy: false },
    ],
  },
  {
    conversation_id: "t1",
    title: "Basis trade",
    owner_email: "bob@x.com",
    mine: false,
    team_visible: true,
    is_branch: false,
    last_active_at: 200,
    file_count: 1,
    shared_count: 1,
    files: [
      { path: "x.xlsx", name: "x.xlsx", size: 10, modified_at: 10, shared: true, output: true, your_copy: false },
    ],
  },
  {
    conversation_id: "br1",
    title: "Basis trade (branch)",
    owner_email: "alice@x.com",
    mine: true,
    team_visible: false,
    is_branch: true,
    branched_at: 1767225600,
    last_active_at: 50,
    file_count: 1,
    shared_count: 1,
    files: [
      { path: "x.xlsx", name: "x.xlsx", size: 10, modified_at: 10, shared: true, output: true, your_copy: true },
    ],
  },
];

describe("Sources", () => {
  const groupEl = (id: string) =>
    document.querySelector(`[data-testid=sources-group][data-conversation-id="${id}"]`) as HTMLElement;
  const findGroup = (id: string) =>
    waitFor(() => {
      const g = groupEl(id);
      expect(g).not.toBeNull();
      return g;
    });

  it("groups by chat: From your team first, then Your chats; the most recent group is open", async () => {
    mockApi({ ...DONE, "/files": { groups: GROUPS, truncated: false } });
    renderHome();
    const panel = await screen.findByTestId("project-sources");
    await within(panel).findByText("From your team");
    const order = [...panel.querySelectorAll("[data-testid=sources-group]")].map((g) =>
      g.getAttribute("data-conversation-id"),
    );
    expect(order).toEqual(["t1", "c1", "c2", "br1"]);
    expect(within(panel).getByText("Your chats")).toBeInTheDocument();
    expect(groupEl("t1")).toHaveTextContent("Shared by bob@x.com");
    expect(groupEl("c1")).toHaveTextContent("2 files · 1 shared");
    expect(groupEl("c2")).toHaveTextContent("Only you");
    // Only the most recently active group is open by default.
    expect(within(groupEl("c1")).getByRole("button", { expanded: true })).toBeInTheDocument();
    expect(within(groupEl("c2")).getByRole("button", { expanded: false })).toBeInTheDocument();
  });

  it("lists newest first, marks shared files, and toggles only outputs of a shared chat", async () => {
    const calls = mockApi(
      { ...DONE, "/files": { groups: GROUPS, truncated: false } },
      {
        "/outputs/share": {
          outputs: [
            { path: "out/a.csv", name: "a.csv", size: 1, modified_at: 1, shared: true },
            { path: "out/b.csv", name: "b.csv", size: 1, modified_at: 1, shared: true },
          ],
          total: 2,
          shared_count: 2,
          team_visible: true,
        },
      },
    );
    renderHome();
    await screen.findByText("b.csv");
    const files = within(groupEl("c1")).getAllByTestId("sources-file");
    expect(files.map((f) => f.textContent?.split(/\d/)[0])).toEqual(["b.csv", "a.csv", "scratch.txt"]);
    expect(files[1]).toHaveTextContent("· Shared");
    expect(files[0]).not.toHaveTextContent("· Shared");
    // Non-outputs are download-only.
    expect(within(files[2]).queryByRole("button", { pressed: true })).toBeNull();
    expect(within(files[2]).queryByRole("button", { pressed: false })).toBeNull();

    fireEvent.click(within(files[0]).getByRole("button", { name: /b\.csv is only you/ }));
    await waitFor(() =>
      expect(calls.find((c) => c.url.endsWith("/conversations/c1/outputs/share"))?.body).toEqual({
        path: "out/b.csv",
        shared: true,
      }),
    );
    await waitFor(() => expect(groupEl("c1")).toHaveTextContent("2 files · 2 shared"));
  });

  it("applies the requested state to a toggled file the response no longer lists", async () => {
    mockApi(
      { ...DONE, "/files": { groups: GROUPS, truncated: false } },
      {
        // b.csv vanished mid-write: the reply lists only a.csv.
        "/outputs/share": {
          outputs: [{ path: "out/a.csv", name: "a.csv", size: 1, modified_at: 1, shared: true }],
          total: 1,
          shared_count: 1,
          team_visible: true,
        },
      },
    );
    renderHome();
    await screen.findByText("b.csv");
    const row = () => within(groupEl("c1")).getAllByTestId("sources-file")[0];
    fireEvent.click(within(row()).getByRole("button", { name: /b\.csv is only you/ }));
    await waitFor(() => expect(row()).toHaveTextContent("· Shared"));
    expect(within(row()).getByRole("button", { pressed: true })).toBeInTheDocument();
  });

  it("disables every file toggle while one write is in flight", async () => {
    let release: (r: Response) => void = () => {};
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input).split("?")[0];
        if (url.endsWith("/outputs/share") && init?.method === "POST") {
          return new Promise<Response>((resolve) => {
            release = resolve;
          });
        }
        const body = url.endsWith("/files")
          ? { groups: GROUPS, truncated: false }
          : url.endsWith("/my-state")
            ? DONE["/my-state"]
            : {};
        return new Response(JSON.stringify(body), { status: 200 });
      }),
    );
    renderHome();
    await screen.findByText("b.csv");
    const toggles = () =>
      within(groupEl("c1"))
        .getAllByTestId("sources-file")
        .flatMap((f) => within(f).queryAllByRole("button", { pressed: true }).concat(
          within(f).queryAllByRole("button", { pressed: false }),
        ));
    expect(toggles()).toHaveLength(2);
    fireEvent.click(within(groupEl("c1")).getByRole("button", { name: /b\.csv is only you/ }));
    await waitFor(() => toggles().forEach((b) => expect(b).toBeDisabled()));
    release(
      new Response(
        JSON.stringify({
          outputs: [
            { path: "out/a.csv", name: "a.csv", size: 1, modified_at: 1, shared: true },
            { path: "out/b.csv", name: "b.csv", size: 1, modified_at: 1, shared: true },
          ],
          total: 2,
          shared_count: 2,
          team_visible: true,
        }),
        { status: 200 },
      ),
    );
    await waitFor(() => toggles().forEach((b) => expect(b).toBeEnabled()));
  });

  it("a private chat's group is download-only, with the note", async () => {
    mockApi({
      "/my-state": { kept_personal: false, has_shared_chat: true, sources_open: { c2: true } },
      "/files": { groups: GROUPS, truncated: false },
    });
    renderHome();
    await waitFor(() => expect(within(groupEl("c2")).getByText("v.json")).toBeInTheDocument());
    expect(groupEl("c2")).toHaveTextContent("Share this chat and its files go with it.");
    expect(within(groupEl("c2")).queryByRole("button", { pressed: true })).toBeNull();
    expect(within(groupEl("c2")).getByRole("link", { name: "Download v.json" })).toBeInTheDocument();
  });

  it("labels branch copies Your copy", async () => {
    mockApi({
      "/my-state": { kept_personal: false, has_shared_chat: true, sources_open: { br1: true } },
      "/files": { groups: GROUPS, truncated: false },
    });
    renderHome();
    await waitFor(() => expect(groupEl("br1")).toHaveTextContent("Your copy"));
  });

  it("remembers a group opened or closed, per person per project", async () => {
    const calls = mockApi({ ...DONE, "/files": { groups: GROUPS, truncated: false } });
    renderHome();
    await screen.findByText("b.csv");
    fireEvent.click(within(groupEl("c2")).getByRole("button", { expanded: false }));
    expect(await within(groupEl("c2")).findByText("v.json")).toBeInTheDocument();
    await waitFor(() =>
      expect(
        calls.find((c) => c.method === "PUT" && c.url.endsWith("/my-state"))?.body,
      ).toEqual({ sources_open: { c2: true } }),
    );
  });

  it("sends only the toggled group, never the whole cached map", async () => {
    const calls = mockApi({
      "/my-state": {
        kept_personal: false,
        has_shared_chat: true,
        sources_open: { c1: true, br1: true },
      },
      "/files": { groups: GROUPS, truncated: false },
    });
    renderHome();
    await screen.findByText("b.csv");
    fireEvent.click(within(groupEl("c2")).getByRole("button", { expanded: false }));
    expect(await within(groupEl("c2")).findByText("v.json")).toBeInTheDocument();
    await waitFor(() =>
      expect(
        calls.find((c) => c.method === "PUT" && c.url.endsWith("/my-state"))?.body,
      ).toEqual({ sources_open: { c2: true } }),
    );
    // The other remembered groups stay open locally.
    expect(within(groupEl("c1")).getByText("b.csv")).toBeInTheDocument();
  });

  it("sourcesFocus opens that chat's group", async () => {
    mockApi({ ...DONE, "/files": { groups: GROUPS, truncated: false } });
    renderHome({ sourcesFocus: "c2" });
    expect(await within(await findGroup("c2")).findByText("v.json")).toBeInTheDocument();
  });

  // A direct `<a download>` navigation, never a fetch into a Blob: the
  // browser streams the file to disk, so a large output is never buffered in
  // the tab.
  it("downloads a teammate's file through the team-files route", async () => {
    const calls = mockApi({ ...DONE, "/files": { groups: GROUPS, truncated: false } });
    renderHome({ sourcesFocus: "t1" });
    const link = await within(await findGroup("t1")).findByRole("link", {
      name: "Download x.xlsx",
    });
    expect(link).toHaveAttribute("href", "/api/conversations/t1/team-files/x.xlsx");
    expect(link).toHaveAttribute("download", "x.xlsx");
    expect(calls.some((c) => c.url.includes("/team-files/"))).toBe(false);
  });

  it("downloads an own file through the owner's workspace route", async () => {
    mockApi({ ...DONE, "/files": { groups: GROUPS, truncated: false } });
    renderHome({ sourcesFocus: "c2" });
    const link = await within(await findGroup("c2")).findByRole("link", {
      name: "Download v.json",
    });
    expect(link.getAttribute("href")).toMatch(/^\/api\/conversations\/c2\//);
    expect(link).toHaveAttribute("download", "v.json");
  });
});

describe("Sources — a listing read before a toggle landed", () => {
  it("is dropped and read again rather than repainting the old state", async () => {
    const after = GROUPS.map((g) =>
      g.conversation_id === "c1"
        ? {
            ...g,
            shared_count: 2,
            files: g.files.map((f) => (f.path === "out/b.csv" ? { ...f, shared: true } : f)),
          }
        : g,
    );
    let listing = 0;
    let releaseStale: (() => void) | undefined;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/files")) {
          listing += 1;
          if (listing === 2) {
            // The reload started before the toggle, and lands after it.
            await new Promise<void>((resolve) => {
              releaseStale = resolve;
            });
            return new Response(JSON.stringify({ groups: GROUPS }), { status: 200 });
          }
          return new Response(JSON.stringify({ groups: listing === 1 ? GROUPS : after }), {
            status: 200,
          });
        }
        if (url.endsWith("/outputs/share") && init?.method === "POST")
          return new Response(
            JSON.stringify({
              outputs: [
                { path: "out/a.csv", name: "a.csv", size: 1, modified_at: 1, shared: true },
                { path: "out/b.csv", name: "b.csv", size: 1, modified_at: 1, shared: true },
              ],
              total: 2,
              shared_count: 2,
              team_visible: true,
            }),
            { status: 200 },
          );
        return new Response("{}", { status: 200 });
      }),
    );
    const props = {
      projectId: "p1",
      teamName: "quant",
      focus: null,
      sourcesOpen: { c1: true },
      onSourcesOpenChange: () => {},
    };
    const { rerender } = render(<ProjectSources {...props} reloadKey={0} />);
    await screen.findByText("b.csv");
    rerender(<ProjectSources {...props} reloadKey={1} />);
    await waitFor(() => expect(releaseStale).toBeDefined());
    const group = document.querySelector(
      `[data-testid=sources-group][data-conversation-id="c1"]`,
    ) as HTMLElement;
    fireEvent.click(within(group).getByRole("button", { name: /b\.csv is only you/ }));
    await waitFor(() => expect(group).toHaveTextContent("2 files · 2 shared"));
    await act(async () => {
      releaseStale?.();
    });
    // The stale listing (b.csv unshared) is not applied; a fresh read is.
    await waitFor(() => expect(listing).toBe(3));
    await waitFor(() =>
      expect(
        document.querySelector(`[data-testid=sources-group][data-conversation-id="c1"]`),
      ).toHaveTextContent("2 files · 2 shared"),
    );
    expect(
      document.querySelector(`[data-testid=sources-group][data-conversation-id="c1"]`),
    ).not.toHaveTextContent("1 shared");
  });
});

describe("Sources — focus past the group cap", () => {
  const OLD: SourcesGroup = {
    ...GROUPS[1],
    conversation_id: "c9",
    title: "Old chat",
    last_active_at: 1,
    files: [
      { path: "old.csv", name: "old.csv", size: 1, modified_at: 1, shared: true, output: true, your_copy: false },
    ],
  };
  const sourcesProps = {
    projectId: "p1",
    teamName: "quant",
    sourcesOpen: {},
  };
  const groupOf = (id: string) =>
    document.querySelector(
      `[data-testid=sources-group][data-conversation-id="${id}"]`,
    ) as HTMLElement | null;

  it("asks the server for the focused chat and opens the group it lists", async () => {
    const urls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        urls.push(url);
        // The server lists the old chat only because it was asked for it.
        const groups = url.endsWith("/files?focus=c9") ? [...GROUPS, OLD] : GROUPS;
        return new Response(JSON.stringify({ groups, truncated: true }), { status: 200 });
      }),
    );
    const onSourcesOpenChange = vi.fn();
    render(
      <ProjectSources
        {...sourcesProps}
        reloadKey={0}
        focus={{ conversationId: "c9", nonce: 1 }}
        onSourcesOpenChange={onSourcesOpenChange}
      />,
    );
    await waitFor(() => expect(groupOf("c9")).not.toBeNull());
    expect(urls).toContain("/api/projects/p1/files?focus=c9");
    expect(await within(groupOf("c9")!).findByText("old.csv")).toBeInTheDocument();
    await waitFor(() => expect(onSourcesOpenChange).toHaveBeenCalledWith({ c9: true }));
  });

  it("stops waiting when the focused chat is not in the listing", async () => {
    let listing = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => {
        listing += 1;
        // The first read for this focus does not have it (no files yet); a
        // later reload does — it must not jump there out of the blue.
        const groups = listing === 1 ? GROUPS : [...GROUPS, OLD];
        return new Response(JSON.stringify({ groups }), { status: 200 });
      }),
    );
    const onSourcesOpenChange = vi.fn();
    const props = {
      ...sourcesProps,
      focus: { conversationId: "c9", nonce: 1 },
      onSourcesOpenChange,
    };
    const { rerender } = render(<ProjectSources {...props} reloadKey={0} />);
    // The listing renders normally — no endless "Loading…".
    expect(await screen.findByText("a.csv")).toBeInTheDocument();
    expect(screen.queryByText("Loading…")).toBeNull();
    rerender(<ProjectSources {...props} reloadKey={1} />);
    await waitFor(() => expect(groupOf("c9")).not.toBeNull());
    expect(within(groupOf("c9")!).queryByText("old.csv")).toBeNull();
    expect(groupOf("c9")!.className).not.toContain("color-primary");
    expect(onSourcesOpenChange).not.toHaveBeenCalled();
  });
});
