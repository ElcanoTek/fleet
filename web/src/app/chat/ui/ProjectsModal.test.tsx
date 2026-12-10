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
import { ProjectsModal } from "./ProjectsModal";

// Projects modal, team-sharing path (#1157, narrowed by ADR-0057). "Share with
// my team" is a dead end for a caller with no team — the write 400s upstream —
// so the modal reads /api/me. It used to offer to CREATE a team inline,
// with copy telling teammates to "join the same name", which the server
// refuses (409, joining is admin-granted). The teamless state is now
// display-only and points at whichever surface actually applies to the caller:
// an admin can fix it themselves, a member has to ask.

function mockFetch(
  impl: (url: string, init?: RequestInit) => Response | Promise<Response>,
) {
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
      Promise.resolve(impl(String(input), init)),
    ),
  );
}

const meBody = (team: string, admin = false) =>
  new Response(
    JSON.stringify({
      email: "ann@x.com",
      role: admin ? "admin" : "member",
      team_id: team,
      admin,
    }),
    { status: 200 },
  );
const noProjects = () => new Response(JSON.stringify({ projects: [] }), { status: 200 });

function renderModal(initialCreate = true) {
  render(
    <ProjectsModal
      userEmail="ann@x.com"
      onClose={() => {}}
      onStartChat={() => {}}
      initialCreate={initialCreate}
    />,
  );
}

const PROJECT = {
  id: "p1",
  owner_email: "ann@x.com",
  name: "Quant",
  instructions: "",
  team_id: "platform",
  mcp_servers: [],
  created_at: 1767225600,
  updated_at: 1767225600,
};

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("ProjectsModal team sharing", () => {
  it("never invites a teamless member to type a team name", async () => {
    const puts: string[] = [];
    mockFetch((url, init) => {
      if (url === "/api/me") {
        if (init?.method === "PUT") puts.push(String(init.body));
        return meBody("");
      }
      return noProjects();
    });

    renderModal();

    // Nothing to type, nothing to get wrong: no team field, no checkbox that
    // could only 400, and no write from this surface at all.
    expect(
      await screen.findByText(/Ask an admin to add you in Settings → Admin → Users/),
    ).toBeInTheDocument();
    expect(screen.queryByLabelText("Team name")).toBeNull();
    expect(screen.queryByRole("checkbox")).toBeNull();
    expect(puts).toEqual([]);
  });

  it("sends a teamless ADMIN to the surfaces they can actually use", async () => {
    mockFetch((url) => (url === "/api/me" ? meBody("", true) : noProjects()));

    renderModal();

    // Most fleet users are admins; telling them to ask someone else would be
    // worse than useless.
    expect(
      await screen.findByText(
        /Add yourself to one in Settings → Admin → Users, or create one in Settings → Team/,
      ),
    ).toBeInTheDocument();
  });

  it("shows the named share checkbox straight away for a user with a team", async () => {
    mockFetch((url) => (url === "/api/me" ? meBody("platform") : noProjects()));

    renderModal();

    expect(await screen.findByRole("checkbox")).not.toBeChecked();
    expect(screen.getByText(/Share with my team \(platform\)/)).toBeInTheDocument();
    expect(screen.queryByLabelText("Team name")).toBeNull();
    // …and a way to manage the team, rather than a dead end.
    expect(screen.getByRole("link", { name: "Manage your team" })).toBeInTheDocument();
  });
});

// Item 13, projects-modal half: both of this surface's confirms were
// window.confirm() — unstyled, titled with the browser's origin, and unable to
// name the project. The copy is unchanged; only the dialog moved into the app.
describe("ProjectsModal confirms", () => {
  it("asks in the app before deleting a project, and only then deletes", async () => {
    const calls: string[] = [];
    mockFetch((url, init) => {
      if (url === "/api/me") return meBody("platform");
      if (init?.method === "DELETE") {
        calls.push(url);
        return new Response("{}", { status: 200 });
      }
      return new Response(JSON.stringify({ projects: [PROJECT] }), { status: 200 });
    });

    renderModal(false);
    fireEvent.click(await screen.findByRole("button", { name: "Delete" }));

    const dialog = await screen.findByRole("dialog", { name: "Delete Quant?" });
    expect(dialog).toHaveTextContent("Its team learnings are lost");
    expect(calls).toEqual([]);

    fireEvent.click(within(dialog).getByRole("button", { name: "Delete project" }));
    await waitFor(() => expect(calls).toEqual(["/api/projects/p1"]));
  });

  it("keeps the project when the delete confirm is cancelled", async () => {
    const calls: string[] = [];
    mockFetch((url, init) => {
      if (url === "/api/me") return meBody("platform");
      if (init?.method === "DELETE") {
        calls.push(url);
        return new Response("{}", { status: 200 });
      }
      return new Response(JSON.stringify({ projects: [PROJECT] }), { status: 200 });
    });

    renderModal(false);
    fireEvent.click(await screen.findByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog", { name: "Delete Quant?" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));

    // Named, not bare: the projects panel underneath is itself a role="dialog"
    // now that every modal sits on the shared DialogShell, so "no dialog at
    // all" would be asserting that the modal closed too.
    expect(screen.queryByRole("dialog", { name: "Delete Quant?" })).toBeNull();
    expect(calls).toEqual([]);
  });

  it("asks before a save that stops sharing the project with the team", async () => {
    const patches: string[] = [];
    mockFetch((url, init) => {
      if (url === "/api/me") return meBody("platform");
      if (init?.method === "PATCH") {
        patches.push(String(init.body));
        return new Response(JSON.stringify(PROJECT), { status: 200 });
      }
      return new Response(JSON.stringify({ projects: [PROJECT] }), { status: 200 });
    });

    renderModal(false);
    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
    // The editor opens with the project's current sharing state ticked.
    const share = await screen.findByRole("checkbox");
    expect(share).toBeChecked();
    fireEvent.click(share);
    fireEvent.click(screen.getByRole("button", { name: "Save changes" }));

    const dialog = await screen.findByRole("dialog", {
      name: "Stop sharing this project with your team?",
    });
    expect(patches).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Stop sharing" }));
    await waitFor(() => expect(patches).toHaveLength(1));
    expect(JSON.parse(patches[0]).team_shared).toBe(false);
  });
});

describe("ProjectsModal hands off to the app's project dialogs", () => {
  it("opens the New project dialog and per-project settings instead of its inline form", async () => {
    mockFetch((url) =>
      url.startsWith("/api/projects")
        ? new Response(JSON.stringify({ projects: [PROJECT] }), { status: 200 })
        : meBody("platform"),
    );
    const onNewProject = vi.fn();
    const onEditProject = vi.fn();
    render(
      <ProjectsModal
        userEmail="ann@x.com"
        onClose={() => {}}
        onStartChat={() => {}}
        onNewProject={onNewProject}
        onEditProject={onEditProject}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "New project" }));
    expect(onNewProject).toHaveBeenCalledTimes(1);
    // The inline create form did not open.
    expect(screen.queryByPlaceholderText("Project name")).toBeNull();

    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
    expect(onEditProject).toHaveBeenCalledWith("p1");
  });
});

// #2105 QA: the project rows take turns being open, and one learning draft
// served them all, so a learning typed under one project showed, and was
// added, under the next one opened.
describe("ProjectsModal team learnings", () => {
  it("keeps what was typed while a learning was being added", async () => {
    let release = () => {};
    const held = new Promise<void>((resolve) => (release = resolve));
    let posts = 0;
    let reads = 0;
    mockFetch(async (url, init) => {
      if (url === "/api/me") return meBody("platform");
      if (url === "/api/projects") return new Response(JSON.stringify({ projects: [PROJECT] }), { status: 200 });
      if (init?.method === "POST") {
        posts += 1;
        await held;
        return new Response("{}", { status: 200 });
      }
      reads += 1;
      return new Response(JSON.stringify({ memories: [] }), { status: 200 });
    });
    renderModal(false);
    const learning = () => screen.getByPlaceholderText("Add a learning the whole project should know…") as HTMLInputElement;
    fireEvent.click(await screen.findByRole("button", { name: "Quant" }));
    fireEvent.change(learning(), { target: { value: "Quote spreads in bps." } });
    fireEvent.click(screen.getByRole("button", { name: "Add" }));
    await waitFor(() => expect(posts).toBe(1));
    fireEvent.change(learning(), { target: { value: "Quote spreads in basis points." } });
    const before = reads;
    release();
    // Added: the learnings are read again, and what was typed since stays.
    await waitFor(() => expect(reads).toBe(before + 1));
    expect(learning().value).toBe("Quote spreads in basis points.");
  });


  it("does not offer Add twice, nor show one project's learnings under another, while a learning is added", async () => {
    let release = () => {};
    const held = new Promise<void>((resolve) => (release = resolve));
    let posts = 0;
    const learnings: Record<string, { id: string; content: string }[]> = {
      p1: [{ id: "m1", content: "Quote spreads in bps." }],
      p2: [{ id: "m2", content: "Page the on-call first." }],
    };
    // Reads answered, per project; while readsHeld is set, reads wait for it.
    const answered: Record<string, number> = { p1: 0, p2: 0 };
    let readsHeld: Promise<void> | null = null;
    mockFetch(async (url, init) => {
      if (url === "/api/me") return meBody("platform");
      if (url === "/api/projects") {
        return new Response(JSON.stringify({ projects: [PROJECT, { ...PROJECT, id: "p2", name: "Ops" }] }), { status: 200 });
      }
      const id = url.split("/")[3];
      if (init?.method === "POST") {
        posts += 1;
        await held;
        learnings[id].push({ id: "m3", content: "Check the fill rate." });
        return new Response("{}", { status: 200 });
      }
      if (readsHeld) await readsHeld;
      answered[id] += 1;
      return new Response(JSON.stringify({ memories: [...learnings[id]] }), { status: 200 });
    });
    renderModal(false);
    const learning = () => screen.getByPlaceholderText("Add a learning the whole project should know…") as HTMLInputElement;
    const add = () => screen.getByRole("button", { name: "Add" }) as HTMLButtonElement;

    fireEvent.click(await screen.findByRole("button", { name: "Quant" }));
    expect(await screen.findByText("Quote spreads in bps.")).toBeInTheDocument();
    fireEvent.change(learning(), { target: { value: "Check the fill rate." } });
    fireEvent.click(add());
    await waitFor(() => expect(posts).toBe(1));
    expect(add().disabled).toBe(true);
    fireEvent.click(add());

    fireEvent.click(screen.getByRole("button", { name: "Ops" }));
    expect(await screen.findByText("Page the on-call first.")).toBeInTheDocument();
    const quantReads = answered.p1;
    release();
    // Quant's learnings, read again after the add, never show under Ops.
    await waitFor(() => expect(answered.p1).toBe(quantReads + 1));
    await act(async () => {});
    expect(screen.queryByText("Check the fill rate.")).toBeNull();
    expect(screen.getByText("Page the on-call first.")).toBeInTheDocument();
    expect(posts).toBe(1);

    // That read was in when Ops was looked at: opening Quant again shows it
    // straight away, while Quant is read once more.
    let releaseReads = () => {};
    readsHeld = new Promise<void>((resolve) => (releaseReads = resolve));
    fireEvent.click(screen.getByRole("button", { name: "Quant" }));
    expect(screen.getByText("Check the fill rate.")).toBeInTheDocument();
    readsHeld = null;
    releaseReads();
    await waitFor(() => expect(answered.p1).toBe(quantReads + 2));
  });

  it("shows none of the last project's learnings, nor their Remove, while another project's are read", async () => {
    let release = () => {};
    const held = new Promise<void>((resolve) => (release = resolve));
    const deletes: string[] = [];
    const learnings: Record<string, { id: string; content: string }[]> = {
      p1: [{ id: "m1", content: "Quote spreads in bps." }],
      p2: [{ id: "m2", content: "Page the on-call first." }],
    };
    mockFetch(async (url, init) => {
      if (url === "/api/me") return meBody("platform");
      if (url === "/api/projects") {
        return new Response(JSON.stringify({ projects: [PROJECT, { ...PROJECT, id: "p2", name: "Ops" }] }), { status: 200 });
      }
      if (init?.method === "DELETE") {
        deletes.push(url);
        return new Response("{}", { status: 200 });
      }
      const id = url.split("/")[3];
      if (id === "p2") await held;
      return new Response(JSON.stringify({ memories: learnings[id] }), { status: 200 });
    });
    renderModal(false);
    fireEvent.click(await screen.findByRole("button", { name: "Quant" }));
    expect(await screen.findByText("Quote spreads in bps.")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Ops" }));
    expect(screen.queryByText("Quote spreads in bps.")).toBeNull();
    expect(screen.queryByRole("button", { name: "Remove" })).toBeNull();
    expect(screen.getByText("Loading…")).toBeInTheDocument();

    release();
    expect(await screen.findByText("Page the on-call first.")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(deletes).toEqual(["/api/projects/p2/memories/m2"]));
  });

  it("keeps a learning being written with its own project, and adds it there", async () => {
    const posts: { url: string; body: unknown }[] = [];
    mockFetch((url, init) => {
      if (url === "/api/me") return meBody("platform");
      if (url === "/api/projects") {
        return new Response(JSON.stringify({ projects: [PROJECT, { ...PROJECT, id: "p2", name: "Ops" }] }), { status: 200 });
      }
      if (init?.method === "POST") {
        posts.push({ url, body: JSON.parse(String(init.body)) });
        return new Response("{}", { status: 200 });
      }
      return new Response(JSON.stringify({ memories: [] }), { status: 200 });
    });
    renderModal(false);
    const learning = () => screen.getByPlaceholderText("Add a learning the whole project should know…") as HTMLInputElement;

    fireEvent.click(await screen.findByRole("button", { name: "Quant" }));
    fireEvent.change(learning(), { target: { value: "Quote spreads in bps." } });
    fireEvent.click(screen.getByRole("button", { name: "Ops" }));
    expect(learning().value).toBe("");
    fireEvent.change(learning(), { target: { value: "Page the on-call first." } });
    fireEvent.click(screen.getByRole("button", { name: "Add" }));
    await waitFor(() => expect(posts).toHaveLength(1));
    expect(posts[0]).toEqual({ url: "/api/projects/p2/memories", body: { content: "Page the on-call first." } });
    await waitFor(() => expect(learning().value).toBe(""));

    fireEvent.click(screen.getByRole("button", { name: "Quant" }));
    expect(learning().value).toBe("Quote spreads in bps.");
  });
});
