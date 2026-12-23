import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useEffect } from "react";
import { MemoryManagerDialog } from "@/app/chat/ui/MemoryManagerDialog";
import { useChatMemories } from "@/app/chat/ui/useChatMemories";
import MemoriesPage from "@/app/settings/memories/page";
import type { ConsolidationAction, UserMemory } from "@/app/shared/lib/memoriesApi";

// The suggestions, filters, expiry, settings and clean-up, on both managers:
// chat's Memories dialog and Settings → Memories.

type Call = { url: string; method: string; body?: { ids?: string[]; actions?: ConsolidationAction[]; valid_to?: number } };

let stored: UserMemory[];
let calls: Call[];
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
  if (url === "/api/projects") return Response.json({ projects: [] });
  if (url === "/api/memories/prefs") {
    if (method === "PUT") prefs = { ...prefs, ...body };
    return Response.json(prefs);
  }
  if (url === "/api/memories") return Response.json({ memories: stored, injection_cap: 50 });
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

function Dialog() {
  const mem = useChatMemories();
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
    expect(sent("POST", "/api/memories/s1/accept")[0].body).toEqual({});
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
