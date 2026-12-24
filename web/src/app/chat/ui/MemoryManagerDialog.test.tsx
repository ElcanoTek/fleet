import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useEffect } from "react";
import { MemoryManagerDialog, MemoryPromoteDialog, type PromoteTarget } from "./MemoryManagerDialog";
import { useChatMemories } from "./useChatMemories";
import type { UserMemory } from "@/app/shared/lib/memoriesApi";

// The memory manager moved out of chat-experience.tsx (#2008): the dialog
// over the real useChatMemories hook, against a mocked /api/memories.

const memory = (over: Partial<UserMemory>): UserMemory => ({
  id: "m1",
  content: "Deal names may contain typos.",
  source: "manual",
  kind: "fact",
  created_at: 1,
  updated_at: 1,
  ...over,
});

type Call = { url: string; method: string; body: unknown };

let stored: UserMemory[];
let calls: Call[];
// When set, adding a team learning waits for it before it is answered.
let holdTeamAdd: Promise<void> | undefined;
// When set, editing a team learning waits for it before it is answered.
let holdTeamEdit: Promise<void> | undefined;
// The Quant project's team learnings, as the server holds them.
type Learning = { id: string; content: string; user_email: string };
let team: Learning[];

function mockBackend(opts: { failWrites?: boolean } = {}) {
  calls = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      calls.push({ url, method, body });
      if (method !== "GET" && opts.failWrites) return new Response("db locked", { status: 500 });
      if (url === "/api/memories" && method === "GET") return Response.json({ memories: stored });
      if (url === "/api/memories" && method === "POST") {
        stored = [...stored, memory({ id: "m-new", content: body.content, kind: body.kind })];
        return Response.json({});
      }
      const m = /^\/api\/memories\/([^/]+)$/.exec(url);
      if (m && method === "PATCH") {
        stored = stored.map((x) => (x.id === m[1] ? { ...x, ...body } : x));
        return Response.json({});
      }
      if (m && method === "DELETE") {
        stored = stored.filter((x) => x.id !== m[1]);
        return new Response(null, { status: 204 });
      }
      if (url === "/api/projects/p1/memories" && method === "GET") return Response.json({ memories: team });
      const learning = /^\/api\/projects\/([^/]+)\/memories\/([^/]+)$/.exec(url);
      if (learning && method === "PATCH") {
        if (holdTeamEdit) await holdTeamEdit;
        if (learning[1] === "p1") team = team.map((x) => (x.id === learning[2] ? { ...x, ...body } : x));
        return Response.json({});
      }
      if (/^\/api\/projects\/[^/]+\/memories$/.test(url) && method === "POST") {
        if (holdTeamAdd && body.content) await holdTeamAdd;
        stored = stored.filter((x) => x.id !== body.from_memory_id);
        if (url === "/api/projects/p1/memories" && body.content) {
          team = [...team, { id: `l${team.length + 1}`, content: body.content, user_email: "me@example.com" }];
        }
        return Response.json({});
      }
      return Response.json({}, { status: 404 });
    }),
  );
}

function Harness({
  projects = [],
  inProject = false,
  onMemoryEdited,
  onMemoryDeleted,
}: {
  projects?: PromoteTarget[];
  inProject?: boolean;
  onMemoryEdited?: (id: string, content: string) => void;
  onMemoryDeleted?: (id: string) => void;
}) {
  const mem = useChatMemories();
  const { openMemoryManager } = mem;
  useEffect(() => {
    openMemoryManager();
    // Mount-once: open the manager as the composer's Memories item does.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  return (
    <>
      <button type="button" onClick={() => openMemoryManager()}>
        Open memories
      </button>
      {mem.memoryManagerOpen ? (
        <MemoryManagerDialog
          mem={mem}
          activeMemoryView={mem.memoryView}
          activeProjectForMemory={inProject ? { id: "p1", name: "Quant", teamShared: true } : null}
          activeProjectOwner={inProject ? "me@example.com" : ""}
          teamSharedProjects={projects}
          userEmail="me@example.com"
          onMemoryEdited={onMemoryEdited}
          onMemoryDeleted={onMemoryDeleted}
        />
      ) : null}
      {mem.promoteMemoryId ? (
        <MemoryPromoteDialog
          id={mem.promoteMemoryId}
          teamSharedProjects={projects}
          promoteMemoryToProject={mem.promoteMemoryToProject}
          onCancel={() => mem.setPromoteMemoryId(null)}
        />
      ) : null}
    </>
  );
}

const dialog = () => screen.getByRole("dialog", { name: "Memories" });

beforeEach(() => {
  stored = [memory({})];
  holdTeamAdd = undefined;
  holdTeamEdit = undefined;
  team = [{ id: "l1", content: "Quote spreads in bps.", user_email: "me@example.com" }];
  mockBackend();
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("MemoryManagerDialog", () => {
  it("lists the memories and adds one", async () => {
    render(<Harness />);
    expect(await screen.findByText("Deal names may contain typos.")).toBeInTheDocument();

    fireEvent.change(within(dialog()).getByRole("textbox"), { target: { value: "  Prefers tables.  " } });
    fireEvent.change(within(dialog()).getByLabelText("Kind"), { target: { value: "preference" } });
    fireEvent.click(within(dialog()).getByRole("button", { name: "Add memory" }));

    expect(await screen.findByText("Prefers tables.")).toBeInTheDocument();
    expect(calls.find((c) => c.method === "POST")).toEqual({
      url: "/api/memories",
      method: "POST",
      body: { content: "Prefers tables.", kind: "preference" },
    });
    expect(within(dialog()).getByRole("textbox")).toHaveValue("");
  });

  it("edits a memory in place", async () => {
    render(<Harness />);
    await screen.findByText("Deal names may contain typos.");

    fireEvent.click(within(dialog()).getByRole("button", { name: "Edit" }));
    const box = within(dialog()).getByRole("textbox");
    expect(box).toHaveValue("Deal names may contain typos.");
    // The field is above the list, so the press has to take the user to it.
    expect(box).toHaveFocus();
    expect(box).toHaveAccessibleName("Memory text");
    fireEvent.change(box, { target: { value: "Deal names are spelled loosely." } });
    fireEvent.click(within(dialog()).getByRole("button", { name: "Save changes" }));

    expect(await screen.findByText("Deal names are spelled loosely.")).toBeInTheDocument();
    expect(calls.find((c) => c.method === "PATCH")).toEqual({
      url: "/api/memories/m1",
      method: "PATCH",
      body: { content: "Deal names are spelled loosely.", kind: "fact" },
    });
  });

  it("tells the chat what was edited and deleted, once the server has it", async () => {
    const edited = vi.fn();
    const deleted = vi.fn();
    render(<Harness onMemoryEdited={edited} onMemoryDeleted={deleted} />);
    await screen.findByText("Deal names may contain typos.");
    fireEvent.click(within(dialog()).getByRole("button", { name: "Edit" }));
    fireEvent.change(within(dialog()).getByRole("textbox"), { target: { value: "Names are loose." } });
    fireEvent.click(within(dialog()).getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(edited).toHaveBeenCalledWith("m1", "Names are loose."));

    mockBackend({ failWrites: true });
    fireEvent.click(within(dialog()).getByRole("button", { name: "Delete" }));
    fireEvent.click(within(dialog()).getByRole("button", { name: "Confirm delete" }));
    await within(dialog()).findByText("db locked");
    expect(deleted).not.toHaveBeenCalled();
    mockBackend();
    fireEvent.click(within(dialog()).getByRole("button", { name: "Delete" }));
    fireEvent.click(within(dialog()).getByRole("button", { name: "Confirm delete" }));
    await waitFor(() => expect(deleted).toHaveBeenCalledWith("m1"));
  });

  it("shows the latest list when an older load answers last", async () => {
    const answers: ((r: Response) => void)[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) =>
      String(input) === "/api/memories"
        ? new Promise<Response>((resolve) => answers.push(resolve))
        : Promise.resolve(Response.json({}, { status: 404 })),
    ));
    render(<Harness />);
    fireEvent.click(screen.getByRole("button", { name: "Open memories" }));
    await waitFor(() => expect(answers).toHaveLength(2));
    answers[1](Response.json({ memories: [memory({ content: "The newer answer." })] }));
    expect(await screen.findByText("The newer answer.")).toBeInTheDocument();
    answers[0](Response.json({ memories: [memory({ content: "The older answer." })] }));
    await new Promise((r) => setTimeout(r, 0));
    expect(screen.queryByText("The older answer.")).toBeNull();
  });

  it("cancels an edit", async () => {
    stored = [memory({ kind: "preference" })];
    render(<Harness />);
    await screen.findByText("Deal names may contain typos.");
    fireEvent.click(within(dialog()).getByRole("button", { name: "Edit" }));
    fireEvent.click(within(dialog()).getByRole("button", { name: "Cancel edit" }));
    expect(within(dialog()).getByRole("textbox")).toHaveValue("");
    // The edited memory's kind is not left behind for the next new one.
    expect(within(dialog()).getByLabelText("Kind")).toHaveValue("fact");
    expect(within(dialog()).getByRole("button", { name: "Add memory" })).toBeInTheDocument();
  });

  it("pins and deletes a memory", async () => {
    render(<Harness />);
    await screen.findByText("Deal names may contain typos.");

    fireEvent.click(within(dialog()).getByRole("button", { name: "Pin" }));
    expect(await within(dialog()).findByRole("button", { name: "Unpin" })).toBeInTheDocument();
    expect(calls.find((c) => c.method === "PATCH")?.body).toEqual({ pinned: true });

    // Deleting is for good: the first press only asks, and leaving takes it back.
    fireEvent.click(within(dialog()).getByRole("button", { name: "Delete" }));
    fireEvent.blur(within(dialog()).getByRole("button", { name: "Confirm delete" }));
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
    fireEvent.click(within(dialog()).getByRole("button", { name: "Delete" }));
    fireEvent.click(within(dialog()).getByRole("button", { name: "Confirm delete" }));
    await waitFor(() => expect(screen.queryByText("Deal names may contain typos.")).not.toBeInTheDocument());
    expect(calls.some((c) => c.url === "/api/memories/m1" && c.method === "DELETE")).toBe(true);
  });

  it("moves a memory straight to the one team project", async () => {
    render(<Harness projects={[{ id: "p1", name: "Quant", team_id: "quant" }]} />);
    await screen.findByText("Deal names may contain typos.");

    fireEvent.click(within(dialog()).getByRole("button", { name: "Move to team learnings" }));
    await waitFor(() => expect(screen.queryByText("Deal names may contain typos.")).not.toBeInTheDocument());
    expect(calls.find((c) => c.url === "/api/projects/p1/memories")?.body).toEqual({ from_memory_id: "m1" });
  });

  it("asks which project when there are several", async () => {
    render(
      <Harness
        projects={[
          { id: "p1", name: "Quant", team_id: "quant" },
          { id: "p2", name: "Ops", team_id: "ops" },
        ]}
      />,
    );
    await screen.findByText("Deal names may contain typos.");

    fireEvent.click(within(dialog()).getByRole("button", { name: "Move to team learnings" }));
    const picker = await screen.findByRole("dialog", { name: "Move to team learnings" });
    fireEvent.click(within(picker).getByRole("button", { name: /Ops/ }));

    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Move to team learnings" })).not.toBeInTheDocument(),
    );
    expect(calls.find((c) => c.url === "/api/projects/p2/memories")?.body).toEqual({ from_memory_id: "m1" });
  });

  it("shows the server's reason when a write fails", async () => {
    render(<Harness />);
    await screen.findByText("Deal names may contain typos.");
    mockBackend({ failWrites: true });

    fireEvent.click(within(dialog()).getByRole("button", { name: "Delete" }));
    fireEvent.click(within(dialog()).getByRole("button", { name: "Confirm delete" }));
    expect(await within(dialog()).findByText("db locked")).toBeInTheDocument();
    expect(screen.getByText("Deal names may contain typos.")).toBeInTheDocument();
  });

  it("renders standard picker-modal shell and filters memories by search and status", async () => {
    stored = [
      memory({ id: "m1", content: "Deal names may contain typos.", pinned: true, injection: "always" }),
      memory({ id: "m2", content: "Always format dates as ISO-8601.", injection: "relevance" }),
      memory({ id: "m3", content: "Legacy archived note.", retired_at: 100 }),
    ];
    mockBackend();
    render(<Harness />);

    const dlg = await screen.findByTestId("memory-manager-dialog");
    expect(dlg.classList.contains("picker-modal")).toBe(true);
    expect(dlg.querySelector(".picker-modal__head")).toBeTruthy();
    expect(dlg.querySelector(".picker-modal__rail")).toBeTruthy();
    expect(dlg.querySelector(".picker-modal__body")).toBeTruthy();
    expect(dlg.querySelector(".picker-modal__foot")).toBeTruthy();
    expect(await within(dlg).findByText(/^2 active memories/)).toBeInTheDocument();
    expect(within(dlg).getByText("3 memories saved")).toBeInTheDocument();

    const searchBox = within(dlg).getByRole("searchbox", { name: "Search memories" });
    fireEvent.change(searchBox, { target: { value: "ISO-8601" } });
    expect(within(dlg).getByText("Always format dates as ISO-8601.")).toBeInTheDocument();
    expect(within(dlg).queryByText("Deal names may contain typos.")).toBeNull();

    fireEvent.change(searchBox, { target: { value: "" } });
    fireEvent.click(within(dlg).getByRole("button", { name: "Always included 1" }));
    expect(within(dlg).getByText("Deal names may contain typos.")).toBeInTheDocument();
    expect(within(dlg).queryByText("Always format dates as ISO-8601.")).toBeNull();

    fireEvent.click(within(dlg).getByRole("button", { name: "Retired 1" }));
    expect(within(dlg).getByText("Legacy archived note.")).toBeInTheDocument();
    expect(within(dlg).queryByText("Deal names may contain typos.")).toBeNull();
  });
});

// #2105 QA: My memory and Team learnings take turns in the dialog, so a
// learning being written, or an edit, was gone after a look at My memory.
describe("MemoryManagerDialog views", () => {
  it("keeps a team learning being written and an edit across a switch to My memory, until the dialog closes", async () => {
    render(<Harness inProject />);
    fireEvent.click(within(dialog()).getByRole("button", { name: "Team learnings" }));
    fireEvent.change(await within(dialog()).findByLabelText("New team learning"), { target: { value: "Desks quote in bps." } });
    fireEvent.click(await within(dialog()).findByRole("button", { name: /^Actions for “Quote spreads/ }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Edit" }));
    fireEvent.change(within(dialog()).getByLabelText("Edit team learning"), { target: { value: "Quote every spread in bps." } });

    fireEvent.click(within(dialog()).getByRole("button", { name: "My memory" }));
    await waitFor(() => expect(within(dialog()).queryByLabelText("New team learning")).toBeNull());
    fireEvent.click(within(dialog()).getByRole("button", { name: "Team learnings" }));
    expect(await within(dialog()).findByLabelText("New team learning")).toHaveValue("Desks quote in bps.");
    expect(await within(dialog()).findByLabelText("Edit team learning")).toHaveValue("Quote every spread in bps.");

    // Closed and opened again: a new dialog starts empty.
    fireEvent.click(within(dialog()).getByRole("button", { name: "Close memories" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Memories" })).toBeNull());
    fireEvent.click(screen.getByRole("button", { name: "Open memories" }));
    fireEvent.click(within(dialog()).getByRole("button", { name: "Team learnings" }));
    expect(await within(dialog()).findByLabelText("New team learning")).toHaveValue("");
    expect(within(dialog()).queryByLabelText("Edit team learning")).toBeNull();
  });

  it("comes back from My memory still saving a learning that is on its way, not ready to add it twice", async () => {
    let release = () => {};
    holdTeamAdd = new Promise((resolve) => (release = resolve));
    render(<Harness inProject />);
    fireEvent.click(within(dialog()).getByRole("button", { name: "Team learnings" }));
    fireEvent.change(await within(dialog()).findByLabelText("New team learning"), { target: { value: "Desks quote in bps." } });
    fireEvent.click(within(dialog()).getByRole("button", { name: "Add" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && c.url === "/api/projects/p1/memories")).toBe(true));

    fireEvent.click(within(dialog()).getByRole("button", { name: "My memory" }));
    await waitFor(() => expect(within(dialog()).queryByLabelText("New team learning")).toBeNull());
    fireEvent.click(within(dialog()).getByRole("button", { name: "Team learnings" }));
    expect(await within(dialog()).findByLabelText("New team learning")).toHaveValue("Desks quote in bps.");
    expect(within(dialog()).getByRole("button", { name: "Add" })).toBeDisabled();

    release();
    await waitFor(() => expect(within(dialog()).getByLabelText("New team learning")).toHaveValue(""));
    expect(calls.filter((c) => c.method === "POST" && c.url === "/api/projects/p1/memories")).toHaveLength(1);
  });

  it("keeps what was typed while a learning or an edit was saving, and never offers to save either twice", async () => {
    let release = () => {};
    const held = new Promise<void>((resolve) => (release = resolve));
    holdTeamAdd = held;
    holdTeamEdit = held;
    render(<Harness inProject />);
    const view = (name: string) => fireEvent.click(within(dialog()).getByRole("button", { name }));
    view("Team learnings");
    const fresh = await within(dialog()).findByLabelText("New team learning");
    fireEvent.change(fresh, { target: { value: "Desks quote in bps." } });
    view("Add");
    fireEvent.click(await within(dialog()).findByRole("button", { name: /^Actions for “Quote spreads/ }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Edit" }));
    fireEvent.change(within(dialog()).getByLabelText("Edit team learning"), { target: { value: "Quote every spread in bps." } });
    view("Save");
    await waitFor(() => expect(calls.filter((c) => c.method !== "GET")).toHaveLength(2));

    view("My memory");
    await waitFor(() => expect(within(dialog()).queryByLabelText("New team learning")).toBeNull());
    view("Team learnings");
    expect(await within(dialog()).findByRole("button", { name: "Saving…" })).toBeDisabled();
    fireEvent.change(within(dialog()).getByLabelText("New team learning"), { target: { value: "And in cents." } });
    fireEvent.change(within(dialog()).getByLabelText("Edit team learning"), { target: { value: "Quote every spread in bps, always." } });

    release();
    await waitFor(() => expect(within(dialog()).getByRole("button", { name: "Save" })).toBeEnabled());
    expect(within(dialog()).getByLabelText("New team learning")).toHaveValue("And in cents.");
    expect(within(dialog()).getByLabelText("Edit team learning")).toHaveValue("Quote every spread in bps, always.");
    expect(calls.filter((c) => c.method !== "GET")).toHaveLength(2);
  });

  it("lists what an add and an edit left when they land after a look at My memory", async () => {
    let release = () => {};
    const held = new Promise<void>((resolve) => (release = resolve));
    holdTeamAdd = held;
    holdTeamEdit = held;
    render(<Harness inProject />);
    const view = (name: string) => fireEvent.click(within(dialog()).getByRole("button", { name }));
    view("Team learnings");
    fireEvent.change(await within(dialog()).findByLabelText("New team learning"), { target: { value: "Desks quote in bps." } });
    view("Add");
    fireEvent.click(await within(dialog()).findByRole("button", { name: /^Actions for “Quote spreads/ }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Edit" }));
    fireEvent.change(within(dialog()).getByLabelText("Edit team learning"), { target: { value: "Quote every spread in bps." } });
    view("Save");
    await waitFor(() => expect(calls.filter((c) => c.method !== "GET")).toHaveLength(2));

    // The list read when Team learnings opens again is from before both.
    view("My memory");
    await waitFor(() => expect(within(dialog()).queryByLabelText("New team learning")).toBeNull());
    view("Team learnings");
    expect(await within(dialog()).findByLabelText("Edit team learning")).toBeInTheDocument();
    expect(within(dialog()).queryByText("Desks quote in bps.")).toBeNull();

    release();
    expect(await within(dialog()).findByText("Desks quote in bps.")).toBeInTheDocument();
    expect(await within(dialog()).findByText("Quote every spread in bps.")).toBeInTheDocument();
    expect(within(dialog()).queryByText("Quote spreads in bps.")).toBeNull();
    expect(within(dialog()).queryByLabelText("Edit team learning")).toBeNull();
  });
});
