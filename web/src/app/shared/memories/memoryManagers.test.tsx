import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useEffect } from "react";
import { MemoryManagerDialog } from "@/app/chat/ui/MemoryManagerDialog";
import { useChatMemories } from "@/app/chat/ui/useChatMemories";
import { __resetClientConfigCacheForTests } from "@/app/lib/useClientConfig";
import MemoriesPage from "@/app/settings/memories/page";
import type { ChatMemoryUse, ConsolidationAction, UserMemory } from "@/app/shared/lib/memoriesApi";

// The suggestions, filters, expiry, settings and clean-up, on both managers:
// chat's Memories dialog and Settings → Memories.

type Call = { url: string; method: string; body?: { ids?: string[]; team_chats?: boolean; actions?: ConsolidationAction[]; valid_to?: number } };

let stored: UserMemory[];
let calls: Call[];
/** The user's team, and how the open chat uses their memories. */
let userTeam: string;
/** New chats start shared with the team (team_chats_shared_by_default). */
let sharedByDefault: boolean;
let chat: ChatMemoryUse | undefined;
let prefs: { auto_suggest: boolean; auto_save_preferences: boolean };
/** An answer that replaces the usual one, by "METHOD url". */
let override: Record<string, () => Response | Promise<Response>>;
const resolved = vi.fn();
const assign = vi.fn();

const memory = (id: string, over: Partial<UserMemory> = {}): UserMemory => ({
  id,
  content: `memory ${id}`,
  source: "manual",
  kind: "fact",
  created_at: 1,
  updated_at: 1,
  ...over,
});

const ACTIONS: ConsolidationAction[] = [
  { type: "retire", target_id: "a", reason: "Out of date", content_hashes: { a: "h1" }, previews: { a: "memory a" } },
  {
    type: "merge",
    source_ids: ["b", "c"],
    merged_content: "b and c together",
    merged_kind: "preference",
    reason: "Say the same",
    content_hashes: { b: "h2", c: "h3" },
    previews: { b: "memory b", c: "memory c" },
  },
];

function answer({ url, method, body }: Call): Response {
  if (url === "/api/client-config") return Response.json({ team_chats_shared_by_default: sharedByDefault });
  if (url === "/api/projects") return Response.json({ projects: [] });
  if (url === "/api/memories/prefs") {
    if (method === "PUT") prefs = { ...prefs, ...body };
    return Response.json(prefs);
  }
  if (url.split("?")[0] === "/api/memories") return Response.json({ memories: stored, injection_cap: 50, team: userTeam, chat });
  if (url === "/api/memories/team-chats") {
    stored = stored.map((m) => (body?.ids?.includes(m.id) ? { ...m, team_chats: body.team_chats } : m));
    return Response.json({ updated: body?.ids?.length });
  }
  if (url === "/api/memories/proposals/dismiss") {
    stored = stored.filter((m) => !body?.ids?.includes(m.id));
    return Response.json({ dismissed: body?.ids?.length });
  }
  if (url === "/api/memories/consolidate/preview") return Response.json({ actions: ACTIONS, reviewed: 200, total: 210 });
  if (url === "/api/memories/consolidate/apply") return Response.json({ retired: 0, merged: 1, pinned: 0, skipped: 0 });
  const [, id, accept] = /^\/api\/memories\/([^/]+)(\/accept)?$/.exec(url) ?? [];
  if (accept) {
    stored = stored.map((m) => (m.id === id ? { ...m, source: "chat" } : m));
    return Response.json({ memory: {}, supersede: "retired" });
  }
  if (id && method === "PATCH") {
    stored = stored.map((m) => (m.id === id ? { ...m, ...body, expired: false } : m));
    return Response.json({});
  }
  if (id && method === "DELETE") {
    stored = stored.filter((m) => m.id !== id);
    return new Response(null, { status: 204 });
  }
  return Response.json({}, { status: 404 });
}

function Dialog({ conversationId }: { conversationId?: string }) {
  const mem = useChatMemories(conversationId, sharedByDefault);
  const { openMemoryManager } = mem;
  useEffect(() => {
    openMemoryManager();
    // Mount-once: open the manager as the composer's Memories item does.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  return mem.memoryManagerOpen ? (
    <MemoryManagerDialog
      mem={mem}
      activeMemoryView={mem.memoryView}
      activeProjectForMemory={null}
      activeProjectOwner=""
      teamSharedProjects={[]}
      userEmail="me@example.com"
      onSuggestionsResolved={resolved}
    />
  ) : null;
}

beforeEach(() => {
  calls = [];
  userTeam = "";
  sharedByDefault = false;
  __resetClientConfigCacheForTests();
  chat = undefined;
  override = {};
  prefs = { auto_suggest: true, auto_save_preferences: false };
  stored = [memory("a", { injection: "always", kind: "constraint" }), memory("b", { injection: "relevance" }), memory("c", { injection: "relevance" })];
  vi.stubGlobal("location", { ...window.location, assign });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const call: Call = {
        url: String(input),
        method: init?.method ?? "GET",
        body: init?.body ? JSON.parse(String(init.body)) : undefined,
      };
      calls.push(call);
      return (override[`${call.method} ${call.url}`] ?? (() => answer(call)))();
    }),
  );
});

afterEach(() => {
  cleanup();
  resolved.mockReset();
  assign.mockReset();
  vi.unstubAllGlobals();
});

const sent = (method: string, url: string) => calls.filter((c) => c.method === method && c.url === url);
const press = (name: string) => fireEvent.click(screen.getByRole("button", { name }));
const rows = () => screen.queryAllByTestId("memory-row").map((r) => r.querySelector("p")?.textContent);

describe.each([
  ["the chat's dialog", Dialog],
  ["Settings → Memories", MemoriesPage],
])("%s", (_name, Manager) => {
  it("sums up what a chat is given, and filters by it and by kind", async () => {
    stored = [
      ...stored,
      memory("old", { expired: true, valid_to: 100 }),
      memory("gone", { retired_at: 5 }),
      memory("asked", { source: "proposed" }),
    ];
    render(<Manager />);
    expect(await screen.findByTestId("memory-summary")).toBeInTheDocument();
    await waitFor(() =>
      expect(screen.getByTestId("memory-summary")).toHaveTextContent(
        "3 active memories · up to 50 injected per chat: 1 always included, 2 matched by relevance · 1 expired memory",
      ),
    );
    expect(rows()).toEqual(["memory a", "memory b", "memory c"]);
    press("Always included 1");
    expect(rows()).toEqual(["memory a"]);
    press("Matched by relevance 2");
    expect(rows()).toEqual(["memory b", "memory c"]);
    press("Retired 1");
    expect(rows()).toEqual(["memory gone"]);
    press("All active 3");
    fireEvent.change(screen.getByLabelText("Filter by kind"), { target: { value: "constraint" } });
    expect(rows()).toEqual(["memory a"]);
  });

  it("lists what was picked up automatically, once there is some", async () => {
    render(<Manager />);
    await waitFor(() => expect(rows()).toHaveLength(3));
    expect(screen.queryByRole("button", { name: /^Auto-extracted/ })).toBeNull();
    cleanup();
    stored = [
      ...stored,
      memory("noticed", { source: "chat", origin: "auto" }),
      memory("asked", { source: "proposed", origin: "auto" }),
      memory("gone", { source: "chat", origin: "auto", retired_at: 5 }),
    ];
    render(<Manager />);
    fireEvent.click(await screen.findByRole("button", { name: "Auto-extracted 1" }));
    expect(rows()).toEqual(["memory noticed"]);
  });

  it("has no team controls for a user in no team", async () => {
    stored = [memory("a"), memory("b"), memory("asked", { source: "proposed" })];
    render(<Manager />);
    await waitFor(() => expect(rows()).toEqual(["memory a", "memory b"]));
    expect(screen.queryByText(/team chats/i)).toBeNull();
    expect(screen.queryByRole("checkbox", { name: "Use in team chats" })).toBeNull();
  });

  it("allows one memory in team chats, and stops", async () => {
    userTeam = "Quant";
    render(<Manager />);
    const row = async () => (await screen.findAllByTestId("memory-row"))[0];
    await screen.findByRole("button", { name: "Team chats 0" });
    fireEvent.click(within(await row()).getByRole("button", { name: "Use in team chats" }));
    await waitFor(() => expect(sent("PATCH", "/api/memories/a")[0]?.body).toEqual({ team_chats: true }));
    const stop = await screen.findByRole("button", { name: "Stop using in team chats" });
    expect(within(await row()).getByText("Team chats")).toBeInTheDocument();
    press("Team chats 1");
    expect(rows()).toEqual(["memory a"]);
    fireEvent.click(stop);
    await waitFor(() => expect(sent("PATCH", "/api/memories/a")[1]?.body).toEqual({ team_chats: false }));
  });

  it("allows the listed memories at once after saying who can read them, and takes it back", async () => {
    userTeam = "Quant";
    stored = [...stored, memory("gone", { retired_at: 5 }), memory("d", { team_chats: true }), memory("rule", { kind: "constraint" })];
    render(<Manager />);
    await screen.findByRole("button", { name: "Use 4 memories in team chats" });
    // What is filtered out is not touched.
    fireEvent.change(screen.getByLabelText("Filter by kind"), { target: { value: "fact" } });
    press("Use 2 memories in team chats");
    expect(screen.getByText(/others in your team can read, the assistant may repeat these memories/)).toBeInTheDocument();
    expect(sent("POST", "/api/memories/team-chats")).toEqual([]);
    press("Use 2 memories in team chats");
    await screen.findByRole("button", { name: "Team chats 3" });
    expect(sent("POST", "/api/memories/team-chats")[0].body).toEqual({ ids: ["b", "c"], team_chats: true });

    press("Team chats 3");
    press("Stop using 3 memories in team chats");
    await screen.findByRole("button", { name: "Team chats 0" });
    expect(sent("POST", "/api/memories/team-chats")[1].body).toEqual({ ids: ["b", "c", "d"], team_chats: false });
  });

  it("says so when the bulk change fails", async () => {
    userTeam = "Quant";
    override["POST /api/memories/team-chats"] = () => new Response("you are not in a team", { status: 400 });
    render(<Manager />);
    fireEvent.click(await screen.findByRole("button", { name: "Use 3 memories in team chats" }));
    press("Use 3 memories in team chats");
    expect(await screen.findByText(/you are not in a team/)).toHaveAttribute("role", "alert");
  });

  it("saves a suggestion for team chats when its box is ticked", async () => {
    userTeam = "Quant";
    stored = [memory("x", { source: "proposed" }), memory("y", { source: "proposed", team_chats: true })];
    render(<Manager />);
    const [plain, fromTeam] = await screen.findAllByRole("checkbox", { name: "Use in team chats" });
    expect(plain).not.toBeChecked();
    expect(fromTeam).toBeChecked();
    fireEvent.click(plain);
    fireEvent.click(fromTeam);
    const [saveX, saveY] = screen.getAllByRole("button", { name: "Save" });
    fireEvent.click(saveX);
    fireEvent.click(saveY);
    await waitFor(() => {
      expect(sent("POST", "/api/memories/x/accept")[0]?.body).toEqual({ team_chats: true });
      expect(sent("POST", "/api/memories/y/accept")[0]?.body).toEqual({ team_chats: false });
    });
  });

  it.each([
    [false, false],
    [true, true],
  ])("starts a new memory by the instance's default (%s), and saves what the box says", async (on, ticked) => {
    userTeam = "Quant";
    sharedByDefault = on;
    render(<Manager />);
    const box = await screen.findByRole("checkbox", { name: "Use in team chats" });
    await waitFor(() => (ticked ? expect(box).toBeChecked() : expect(box).not.toBeChecked()));
    const add = async (text: string) => {
      fireEvent.change(screen.getByPlaceholderText(/^Remember that deal names/), { target: { value: text } });
      press("Add memory");
      await waitFor(() => expect(screen.getByPlaceholderText(/^Remember that deal names/)).toHaveValue(""));
    };
    fireEvent.click(box);
    await add("changed");
    // The next one starts at the default again.
    await add("left alone");
    expect(sent("POST", "/api/memories").map((c) => c.body)).toEqual([
      { content: "changed", kind: "fact", team_chats: !ticked },
      { content: "left alone", kind: "fact", team_chats: ticked },
    ]);
  });

  it("ticks every suggestion where chats start shared", async () => {
    userTeam = "Quant";
    sharedByDefault = true;
    stored = [memory("x", { source: "proposed" })];
    render(<Manager />);
    // The suggestion's box and the form's.
    await waitFor(() => {
      const boxes = screen.getAllByRole("checkbox", { name: "Use in team chats" });
      expect(boxes).toHaveLength(2);
      for (const box of boxes) expect(box).toBeChecked();
    });
  });

  it("offers no box to a user in no team, nor while editing", async () => {
    sharedByDefault = true;
    const { unmount } = render(<Manager />);
    await waitFor(() => expect(rows()).toHaveLength(3));
    expect(screen.queryByRole("checkbox", { name: "Use in team chats" })).toBeNull();
    unmount();
    userTeam = "Quant";
    render(<Manager />);
    await screen.findByRole("checkbox", { name: "Use in team chats" });
    fireEvent.click(screen.getAllByRole("button", { name: "Edit" })[0]);
    expect(screen.queryByRole("checkbox", { name: "Use in team chats" })).toBeNull();
  });

  it("extends an expired memory by 30 days, or clears its expiry", async () => {
    stored = [memory("old", { expired: true, valid_to: 100 }), memory("older", { expired: true, valid_to: 50 })];
    render(<Manager />);
    fireEvent.click(await screen.findByRole("button", { name: "Expired 2" }));
    const [first] = screen.getAllByTestId("memory-row");
    expect(within(first).getByText("Expired")).toBeInTheDocument();
    expect(within(first).getByRole("button", { name: "Retire" })).toBeInTheDocument();
    const from = Math.floor(Date.now() / 1000) + 30 * 86400;
    fireEvent.click(within(first).getByRole("button", { name: "Extend (+30d)" }));
    await waitFor(() => expect(rows()).toEqual(["memory older"]));
    const validTo = sent("PATCH", "/api/memories/old")[0].body?.valid_to ?? 0;
    expect(validTo).toBeGreaterThanOrEqual(from);
    expect(validTo).toBeLessThan(from + 60);
    press("Clear expiry");
    await waitFor(() => expect(sent("PATCH", "/api/memories/older")[0]?.body).toEqual({ valid_to: 0 }));
  });

  it("keeps suggestions apart from the memories, and saves or skips each", async () => {
    stored = [
      ...stored,
      memory("s1", { source: "proposed", supersedes: "b" }),
      memory("s2", { source: "proposed", supersedes: "gone" }),
      memory("gone", { retired_at: 5 }),
    ];
    render(<Manager />);
    const box = await screen.findByTestId("memory-suggestions");
    expect(within(box).getByText("Suggestions (2)")).toBeInTheDocument();
    // Only what is still in use would be replaced.
    expect(within(box).getAllByText(/Replaces:/)).toHaveLength(1);
    expect(within(box).getByText("memory b")).toHaveClass("line-through");
    expect(rows()).not.toContain("memory s1");

    fireEvent.click(within(box).getAllByRole("button", { name: "Save" })[0]);
    await waitFor(() => expect(rows()).toContain("memory s1"));
    expect(sent("POST", "/api/memories/s1/accept")[0].body).toEqual({ team_chats: false });
    fireEvent.click(within(box).getByRole("button", { name: "Skip" }));
    await waitFor(() => expect(screen.queryByTestId("memory-suggestions")).toBeNull());
    expect(sent("DELETE", "/api/memories/s2")).toHaveLength(1);
  });

  it("dismisses every suggestion at once", async () => {
    stored = [...stored, memory("s1", { source: "proposed" }), memory("s2", { source: "proposed" })];
    render(<Manager />);
    fireEvent.click(await screen.findByRole("button", { name: "Dismiss all" }));
    await waitFor(() => expect(screen.queryByTestId("memory-suggestions")).toBeNull());
    expect(sent("POST", "/api/memories/proposals/dismiss").map((c) => c.body)).toEqual([{ ids: ["s1", "s2"] }]);
  });

  it("saves each setting, and offers automatic saving only with suggestions on", async () => {
    render(<Manager />);
    const suggest = await screen.findByRole("switch", { name: "Suggest memories from my chats" });
    const auto = screen.getByRole("switch", { name: "Auto-save my preferences & rules (with Undo)" });
    expect(suggest).toBeChecked();
    expect(auto).not.toBeChecked();
    expect(auto).toHaveAccessibleDescription(/typed yourself.*Undo.*never replaces or retires/);

    fireEvent.click(auto);
    await waitFor(() => expect(auto).toBeChecked());
    fireEvent.click(suggest);
    await waitFor(() => expect(suggest).not.toBeChecked());
    expect(auto).toBeDisabled();
    expect(sent("PUT", "/api/memories/prefs").map((c) => c.body)).toEqual([
      { auto_save_preferences: true },
      { auto_suggest: false },
    ]);
  });

  it("leaves a switch as it was when the server refuses the change", async () => {
    override["PUT /api/memories/prefs"] = () => new Response("", { status: 500 });
    render(<Manager />);
    const suggest = await screen.findByRole("switch", { name: "Suggest memories from my chats" });
    fireEvent.click(suggest);
    expect(await screen.findByText("Unable to save memory settings (500)")).toBeInTheDocument();
    expect(suggest).toBeChecked();
  });

  it("applies only the clean-up changes left ticked, then reloads", async () => {
    render(<Manager />);
    const box = await screen.findByTestId("memory-cleanup");
    fireEvent.click(within(box).getByRole("button", { name: "Clean up & consolidate" }));
    expect(within(box).getByText(/up to 30 seconds/)).toBeInTheDocument();
    const list = await within(box).findByRole("list", { name: "Proposed changes" });
    for (const text of ["Out of date", "memory b", "memory c", "b and c together"]) {
      expect(within(list).getByText(text)).toBeInTheDocument();
    }
    expect(within(box).getByText("Reviewed 200 of 210; the oldest were left out.")).toBeInTheDocument();
    expect(sent("POST", "/api/memories/consolidate/apply")).toHaveLength(0);

    const [retire, merge] = within(list).getAllByRole("checkbox");
    expect(merge).toBeChecked();
    fireEvent.click(retire);
    const loads = sent("GET", "/api/memories").length;
    fireEvent.click(within(box).getByRole("button", { name: "Apply 1 change" }));
    expect(await within(box).findByText("Retired 0, merged 1, pinned 0.")).toBeInTheDocument();
    // Sent back whole: the server needs the hashes.
    expect(sent("POST", "/api/memories/consolidate/apply")[0].body).toEqual({ actions: [ACTIONS[1]] });
    await waitFor(() => expect(sent("GET", "/api/memories").length).toBeGreaterThan(loads));
  });

  it("drops a clean-up cancelled while it was being prepared", async () => {
    let land = (_: Response) => {};
    override["POST /api/memories/consolidate/preview"] = () => new Promise((resolve) => (land = resolve));
    render(<Manager />);
    const box = await screen.findByTestId("memory-cleanup");
    fireEvent.click(within(box).getByRole("button", { name: "Clean up & consolidate" }));
    fireEvent.click(within(box).getByRole("button", { name: "Cancel" }));
    land(Response.json({ actions: ACTIONS, reviewed: 2, total: 2 }));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(within(box).queryByRole("list", { name: "Proposed changes" })).toBeNull();
    expect(within(box).getByRole("button", { name: "Clean up & consolidate" })).toBeEnabled();
  });

  it("says so when there is nothing to clean up, and when the review fails", async () => {
    override["POST /api/memories/consolidate/preview"] = () => new Response("", { status: 502 });
    render(<Manager />);
    const box = await screen.findByTestId("memory-cleanup");
    const start = () => fireEvent.click(within(box).getByRole("button", { name: "Clean up & consolidate" }));
    start();
    expect(await within(box).findByRole("alert")).toHaveTextContent("Unable to review your memories (502)");
    override["POST /api/memories/consolidate/preview"] = () => Response.json({ actions: [], reviewed: 3, total: 3 });
    start();
    expect(await within(box).findByText("Nothing to clean up.")).toBeInTheDocument();
  });
});

it("tells the open chat what was answered in its dialog", async () => {
  stored = [memory("s1", { source: "proposed" })];
  render(<Dialog />);
  fireEvent.click(await screen.findByRole("button", { name: "Skip" }));
  await waitFor(() => expect(resolved).toHaveBeenCalledWith(["s1"], { status: "dismissed" }));
});

it("goes to sign-in when the session expired under a setting", async () => {
  override["GET /api/memories/prefs"] = () => new Response("", { status: 401 });
  render(<Dialog />);
  await waitFor(() => expect(assign).toHaveBeenCalledWith("/login"));
});

describe("the chat's dialog, opened from a shared chat", () => {
  it.each<[string, ChatMemoryUse, number, RegExp]>([
    ["only the user has written", { shared: true, memories: "all" }, 1, /only you have written in it so far, so the assistant uses all your memories/],
    ["the team takes part", { shared: true, memories: "team_chats" }, 1, /uses only the 1 memory you allow in team chats/],
    ["two are allowed", { shared: true, memories: "team_chats" }, 2, /uses only the 2 memories you allow in team chats/],
    ["none is allowed", { shared: true, memories: "team_chats" }, 0, /you have not allowed any memory in team chats/],
    ["others can read it", { shared: true, memories: "none" }, 1, /not limited to your team, so the assistant uses none of your own memories/],
  ])("says what it uses when %s", async (_when, use, allowed, line) => {
    userTeam = "Quant";
    chat = use;
    stored = stored.map((m, i) => ({ ...m, team_chats: i < allowed }));
    render(<Dialog conversationId="c 1" />);
    expect(await screen.findByTestId("memory-chat-use")).toHaveTextContent(line);
    expect(sent("GET", "/api/memories?conversation_id=c%201")).toHaveLength(1);
  });

  it("starts a new memory ticked when the user's team is everyone who can read it", async () => {
    userTeam = "Quant";
    chat = { shared: true, memories: "all", team_only: true };
    render(<Dialog conversationId="c1" />);
    await waitFor(() => expect(screen.getByRole("checkbox", { name: "Use in team chats" })).toBeChecked());
  });

  it("says nothing in a chat only the user can read", async () => {
    chat = { shared: false, memories: "all" };
    render(<Dialog conversationId="c1" />);
    await waitFor(() => expect(rows()).toHaveLength(3));
    expect(screen.queryByTestId("memory-chat-use")).toBeNull();
  });
});
