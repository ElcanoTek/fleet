import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import AdminUsersPage from "./page";
import { panelBeside } from "@/test/panelBeside";
import { setBootstrapForTest } from "@/app/lib/bootstrap";
import {
  parseOwnedSharedProjects,
} from "./DeleteRefusal";

// Settings → Admin → Users: one table joining GET /api/admin/users
// (provisioned accounts) with GET /api/admin/stats (usage per email), with all
// account management (PATCH role/team, PUT password, DELETE, POST create)
// living in the kebab popover + the reveal add-form. Ported behaviors from the
// old UsersPanel tests, adapted to the popover UI.

vi.mock("@/app/lib/navigation", () => ({
  useRouter: () => ({ replace: vi.fn() }),
}));

// Admin gate: visibility-only; force "admin" so the page renders. (The real
// hook probes an admin endpoint; authorization stays server-side regardless.)
vi.mock("../../useIsAdmin", () => ({
  useIsAdmin: () => "admin",
}));

const USERS = [
  {
    email: "alice@x.com",
    role: "admin",
    team_id: "blue",
    created_at: 1,
    updated_at: 1,
  },
  {
    email: "bob@x.com",
    role: "member",
    team_id: "",
    created_at: 1,
    updated_at: 1,
  },
];

const NOW = Math.floor(Date.now() / 1000);
const STATS = [
  {
    email: "alice@x.com",
    conversation_count: 3,
    task_count: 2,
    pinned_count: 2,
    last_activity: NOW - 7200,
    total_cost_usd: 4.96,
    total_turns: 3,
    frustrated_messages: 5,
    struggle_signals: 1,
    advanced_switches: 0,
  },
];

function mockFetch(
  impl: (url: string, init?: RequestInit) => Response | Promise<Response>,
) {
  vi.stubGlobal(
    "fetch",
    vi.fn((url: string | URL | Request, init?: RequestInit) =>
      Promise.resolve(impl(String(url), init)),
    ),
  );
}

// Default routing: the two list endpoints; per-test overrides layer mutations
// on top.
function listImpl(users: unknown[] = USERS, stats: unknown[] = STATS) {
  return (url: string): Response => {
    if (url === "/api/admin/users") {
      return new Response(JSON.stringify({ users }), { status: 200 });
    }
    if (url === "/api/admin/stats") {
      return new Response(JSON.stringify({ users: stats }), { status: 200 });
    }
    throw new Error(`unexpected ${url}`);
  };
}

const openKebab = (email: string) => {
  fireEvent.click(screen.getByRole("button", { name: `Edit ${email}` }));
};

// The users table itself — the row-edit panel renders outside it (fixed
// position, after the table in the DOM), so scoping to the table is how "in
// the row" is told apart from "in the panel".
const usersTable = () => screen.getByRole("table");

describe("AdminUsersPage", () => {
  beforeEach(() => {
    mockFetch(listImpl());
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it("joins provisioned users with usage stats; missing stats show em dashes", async () => {
    render(<AdminUsersPage />);
    expect(await screen.findByText("alice@x.com")).toBeInTheDocument();
    expect(screen.getByText("bob@x.com")).toBeInTheDocument();

    // Alice has stats: convs + tasks + last active.
    const aliceRow = screen
      .getByText("alice@x.com")
      .closest("tr") as HTMLElement;
    expect(within(aliceRow).getByText("3")).toBeInTheDocument(); // convs
    expect(within(aliceRow).getByText("2")).toBeInTheDocument(); // tasks
    expect(within(aliceRow).queryByText("$4.96")).toBeNull();
    expect(
      within(aliceRow).getByText(/last active 2h ago/),
    ).toBeInTheDocument();
    expect(within(aliceRow).getByText(/team: blue/)).toBeInTheDocument();
    // Role badge: admin → accent "Admin".
    expect(within(aliceRow).getByText("Admin")).toBeInTheDocument();
    // Frustrated/Struggles/Switched up moved to /analytics and are not shown here.
    expect(screen.queryByTestId("frustrated-alice@x.com")).toBeNull();

    // Bob is provisioned but has no stats: numeric cells show "—".
    const bobRow = screen.getByText("bob@x.com").closest("tr") as HTMLElement;
    expect(within(bobRow).getAllByText("—").length).toBe(2);
    expect(within(bobRow).getByText(/last active —/)).toBeInTheDocument();
  });

  it("renders a stats-only email read-only (no kebab)", async () => {
    mockFetch(
      listImpl(USERS, [
        ...STATS,
        {
          email: "ghost@x.com",
          conversation_count: 7,
          pinned_count: 0,
          last_activity: NOW - 60,
          total_cost_usd: 0.26,
          total_turns: 3,
        },
      ]),
    );
    render(<AdminUsersPage />);
    expect(await screen.findByText("ghost@x.com")).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Edit ghost@x.com" }),
    ).toBeNull();
    // Provisioned rows keep their kebab.
    expect(
      screen.getByRole("button", { name: "Edit alice@x.com" }),
    ).toBeInTheDocument();
  });

  it("disables Save until the popover is dirty, then PATCHes the change", async () => {
    const calls: { url: string; body: string }[] = [];
    mockFetch((url, init) => {
      if (url === "/api/admin/users/bob%40x.com" && init?.method === "PATCH") {
        calls.push({ url, body: String(init?.body) });
        return new Response(
          JSON.stringify({
            email: "bob@x.com",
            role: "viewer",
            team_id: "blue",
            created_at: 1,
            updated_at: 2,
          }),
          { status: 200 },
        );
      }
      return listImpl()(url);
    });

    render(<AdminUsersPage />);
    await screen.findByText("bob@x.com");

    openKebab("bob@x.com");
    const saveButton = screen.getByRole("button", { name: "Save" });
    expect(saveButton).toBeDisabled(); // no edits yet

    // Edit role + team, then save.
    fireEvent.click(
      within(screen.getByRole("group", { name: "Chat permissions" })).getByRole(
        "radio",
        { name: "Viewer" },
      ),
    );
    fireEvent.change(screen.getByLabelText("Team for bob@x.com"), {
      target: { value: "blue" },
    });
    expect(saveButton).toBeEnabled();
    fireEvent.click(saveButton);

    await waitFor(() => expect(calls.length).toBe(1));
    expect(JSON.parse(calls[0].body)).toEqual({
      role: "viewer",
      team_id: "blue",
    });
    // Popover closed; the returned row is reflected (Viewer badge) + feedback.
    expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
    await waitFor(() => expect(screen.getByText("Saved")).toBeInTheDocument());
    expect(screen.getAllByText("Viewer").length).toBeGreaterThan(0);
  });

  // #1157: the popover used to resend the row's unchanged role alongside the
  // team, which upstream reads as a self-demotion — an ADMIN_EMAILS bootstrap
  // admin (users.role = "member") could then never set their own team. The
  // PATCH now carries only the fields that actually changed.
  it("PATCHes only the changed field when editing a team", async () => {
    const calls: { url: string; body: string }[] = [];
    mockFetch((url, init) => {
      if (url === "/api/admin/users/bob%40x.com" && init?.method === "PATCH") {
        calls.push({ url, body: String(init?.body) });
        return new Response(
          JSON.stringify({
            email: "bob@x.com",
            role: "member",
            team_id: "platform",
            created_at: 1,
            updated_at: 2,
          }),
          { status: 200 },
        );
      }
      return listImpl()(url);
    });

    render(<AdminUsersPage />);
    await screen.findByText("bob@x.com");

    openKebab("bob@x.com");
    // A5: the field is a picker over the teams that exist, not free text —
    // "blue" is alice's team, chosen rather than retyped (and mistyped).
    fireEvent.change(screen.getByLabelText("Team for bob@x.com"), {
      target: { value: "blue" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(calls.length).toBe(1));
    expect(JSON.parse(calls[0].body)).toEqual({ team_id: "blue" });
  });

  // A5: a genuinely new team is still reachable, but only deliberately —
  // "New team…" opens a name field. Typing a near-miss of an existing name is
  // now a choice, not the default outcome of a typo.
  it("creates a new team only through the explicit New team… option", async () => {
    const calls: { body: string }[] = [];
    mockFetch((url, init) => {
      if (url === "/api/admin/users/bob%40x.com" && init?.method === "PATCH") {
        calls.push({ body: String(init.body) });
        return new Response(
          JSON.stringify({
            email: "bob@x.com",
            role: "member",
            team_id: "platform",
            created_at: 1,
            updated_at: 2,
          }),
          { status: 200 },
        );
      }
      return listImpl()(url);
    });

    render(<AdminUsersPage />);
    await screen.findByText("bob@x.com");

    openKebab("bob@x.com");
    const select = screen.getByLabelText("Team for bob@x.com");
    // Existing teams are offered; the free-text field is not there until asked
    // for.
    expect(
      within(select as HTMLSelectElement)
        .getAllByRole("option")
        .map((o) => o.textContent),
    ).toEqual(["— No team", "blue", "New team…"]);
    expect(
      screen.queryByLabelText("Team for bob@x.com: new team name"),
    ).toBeNull();

    fireEvent.change(select, { target: { value: "__new__" } });
    fireEvent.change(
      screen.getByLabelText("Team for bob@x.com: new team name"),
      { target: { value: "platform" } },
    );
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(calls.length).toBe(1));
    expect(JSON.parse(calls[0].body)).toEqual({ team_id: "platform" });
  });

  it("closes the popover on Escape without saving", async () => {
    render(<AdminUsersPage />);
    await screen.findByText("bob@x.com");

    openKebab("bob@x.com");
    expect(screen.getByRole("button", { name: "Save" })).toBeInTheDocument();
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
  });

  // One Escape closes one layer (docs/WEB-UI-RULES.md, "Keyboard and focus"):
  // the popover uses the one it closes on, so the sidebar (NavRail's drawers)
  // and the Customize panel beside the page stay.
  it("closes the popover on the Escape the Customize panel beside the page passed on, and the panel stays", async () => {
    render(<AdminUsersPage />);
    await screen.findByText("bob@x.com");
    const panel = panelBeside();

    openKebab("bob@x.com");
    const pop = screen.getByRole("dialog", { name: "Edit bob@x.com" });
    expect(fireEvent.keyDown(pop, { key: "Escape" })).toBe(false);
    expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
    expect(panel.closed()).toBe(false);
  });

  // The popover used to keep itself open by swallowing every click with an
  // onClick on its <div> — a handler on an element with no role. It now
  // renders as a labelled dialog that takes focus, and the document-level
  // close decides "outside" by containment instead.
  it("opens the row-edit popover as a focused dialog and keeps it open on inside clicks", async () => {
    render(<AdminUsersPage />);
    await screen.findByText("bob@x.com");

    openKebab("bob@x.com");
    const pop = screen.getByRole("dialog", { name: "Edit bob@x.com" });
    expect(document.activeElement).toBe(pop);

    // A click on a control inside the popover must not close it.
    fireEvent.click(within(pop).getByLabelText("Team for bob@x.com"));
    expect(screen.getByRole("button", { name: "Save" })).toBeInTheDocument();

    // A click anywhere outside still closes it — and focus goes back to the
    // kebab that opened it, not to the top of the document.
    fireEvent.click(document.body);
    expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
    expect(document.activeElement).toBe(
      screen.getByRole("button", { name: "Edit bob@x.com" }),
    );
  });

  // Regression guard: the focus-return effect fired on EVERY close, so
  // dismissing the popover by clicking another control pulled focus back out of
  // that control. Dead-space dismissal (the case above) must still restore.
  it("leaves focus on the control that dismissed the popover", async () => {
    render(<AdminUsersPage />);
    await screen.findByText("bob@x.com");

    openKebab("bob@x.com");
    expect(screen.getByRole("dialog", { name: "Edit bob@x.com" })).toBeInTheDocument();

    const search = screen.getByPlaceholderText(/search/i);
    search.focus();
    fireEvent.click(search);

    expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
    expect(document.activeElement).toBe(search);
  });

  it("moves focus into the team-rename field when the rename opens", async () => {
    render(<AdminUsersPage />);
    await screen.findByText("alice@x.com");

    // The rename control only appears once a single team is filtered to.
    fireEvent.change(screen.getByLabelText("Filter by team"), {
      target: { value: "blue" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Rename team" }));
    expect(document.activeElement).toBe(
      screen.getByLabelText("New name for team blue"),
    );
  });

  it("names the shared projects a team rename also relabelled", async () => {
    // The server relabels team-shared PROJECTS as well as members and returns
    // both counts; reporting only members hid the wider half of the rename.
    mockFetch((url, init) => {
      if (url === "/api/admin/teams/rename" && init?.method === "POST") {
        return new Response(
          JSON.stringify({ users_updated: 3, projects_updated: 2 }),
          { status: 200 },
        );
      }
      return listImpl()(url);
    });
    render(<AdminUsersPage />);
    await screen.findByText("alice@x.com");

    fireEvent.change(screen.getByLabelText("Filter by team"), {
      target: { value: "blue" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Rename team" }));
    fireEvent.change(screen.getByLabelText("New name for team blue"), {
      target: { value: "green" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Rename" }));

    expect(
      await screen.findByText(/3 members, 2 shared projects/),
    ).toBeInTheDocument();
  });

  it("surfaces a 403 as an admin-only message", async () => {
    mockFetch(() => new Response("forbidden", { status: 403 }));
    render(<AdminUsersPage />);
    expect(
      await screen.findByText("You are not an admin."),
    ).toBeInTheDocument();
  });

  it("shows the empty state when no users exist", async () => {
    mockFetch(listImpl([], []));
    render(<AdminUsersPage />);
    expect(
      await screen.findByText(/No users provisioned yet/),
    ).toBeInTheDocument();
  });

  it("shows one badge for admins and an ops badge for a Background tasks scope", async () => {
    mockFetch(
      listImpl([
        {
          ...USERS[0],
          ops_center_admin: true,
          ops_center_role: "admin",
          ops_scope: "none",
        },
        { ...USERS[1], ops_center_role: "readonly", ops_scope: "view" },
      ]),
    );
    render(<AdminUsersPage />);
    await screen.findByText("alice@x.com");
    const aliceRow = screen
      .getByText("alice@x.com")
      .closest("tr") as HTMLElement;
    expect(within(aliceRow).getAllByText("Admin")).toHaveLength(1);
    expect(within(aliceRow).queryByText(/^ops: /)).toBeNull();

    const bobRow = screen.getByText("bob@x.com").closest("tr") as HTMLElement;
    expect(
      within(bobRow).getByTitle("Background tasks viewer (read-only)"),
    ).toBeInTheDocument();
    expect(within(bobRow).getByText("ops: viewer")).toBeInTheDocument();
  });

  it("presents Fleet Admin once and grants both permission planes", async () => {
    const calls: { body: string }[] = [];
    mockFetch((url, init) => {
      if (url === "/api/admin/users/bob%40x.com" && init?.method === "PATCH") {
        calls.push({ body: String(init.body) });
        return new Response(
          JSON.stringify({
            ...USERS[1],
            role: "admin",
            ops_center_admin: true,
            ops_center_role: "admin",
          }),
          { status: 200 },
        );
      }
      return listImpl()(url);
    });

    render(<AdminUsersPage />);
    await screen.findByText("bob@x.com");
    openKebab("bob@x.com");

    const chat = screen.getByRole("group", { name: "Chat permissions" });
    const ops = screen.getByRole("group", { name: "Background tasks permissions" });
    const admin = screen.getByRole("group", { name: "Fleet Admin permissions" });
    const permissionGroups = within(
      screen.getByRole("dialog", { name: "Edit bob@x.com" }),
    ).getAllByRole("group");
    expect(permissionGroups.map((group) => group.getAttribute("aria-label"))).toEqual([
      "Fleet Admin permissions",
      "Chat permissions",
      "Background tasks permissions",
    ]);
    expect(
      within(chat)
        .getAllByRole("radio")
        .map((radio) => radio.getAttribute("aria-label")),
    ).toEqual(["Viewer", "Contributor"]);
    expect(
      within(ops)
        .getAllByRole("radio")
        .map((radio) => radio.getAttribute("aria-label")),
    ).toEqual(["None", "Viewer", "Contributor"]);
    expect(
      within(admin).getByText(
        "Full access to Chat and Background tasks.",
      ),
    ).toBeVisible();
    expect(
      within(chat).getByText(
        "Read-only Chat access: can view but cannot create or change content.",
      ),
    ).toBeVisible();
    expect(
      within(chat).getByText(
        "Can actively use Chat, including creating and updating content.",
      ),
    ).toBeVisible();
    expect(within(ops).getByText("No access to Background tasks.")).toBeVisible();
    expect(
      within(ops).getByText(
        "Can see background tasks and their logs but can't change them.",
      ),
    ).toBeVisible();
    expect(
      within(ops).getByText("Can see, create, and run background tasks."),
    ).toBeVisible();
    expect(within(chat).queryByRole("radio", { name: "Admin" })).toBeNull();
    expect(within(ops).queryByRole("radio", { name: "Admin" })).toBeNull();
    expect(within(admin).getAllByRole("checkbox")).toHaveLength(1);

    const adminCheckbox = within(admin).getByRole("checkbox", {
      name: "Fleet Admin",
    });
    fireEvent.click(adminCheckbox);
    expect(adminCheckbox.closest("label")?.className).toContain("gradient");
    expect(
      within(chat).getByRole("radio", { name: "Contributor" }).closest("label")
        ?.className,
    ).toContain("gradient");
    expect(
      within(ops).getByRole("radio", { name: "Contributor" }).closest("label")
        ?.className,
    ).toContain("gradient");
    expect(within(chat).getByRole("radio", { name: "Contributor" })).toBeChecked();
    expect(within(ops).getByRole("radio", { name: "Contributor" })).toBeChecked();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(calls).toHaveLength(1));
    // Fleet Admin is the role: full Background tasks access needs no scope.
    expect(JSON.parse(calls[0].body)).toEqual({ role: "admin" });
    const bobRow = screen.getByText("bob@x.com").closest("tr") as HTMLElement;
    await waitFor(() =>
      expect(within(bobRow).getAllByText("Admin")).toHaveLength(1),
    );
    expect(within(bobRow).queryByText("ops: admin")).toBeNull();
  });

  it("unchecking Fleet Admin defaults to Chat Contributor and Ops None", async () => {
    const adminUser = {
      ...USERS[0],
      ops_center_admin: true,
      ops_center_role: "admin",
    };
    const calls: { body: string }[] = [];
    mockFetch((url, init) => {
      if (url === "/api/admin/users/alice%40x.com" && init?.method === "PATCH") {
        calls.push({ body: String(init.body) });
        return new Response(
          JSON.stringify({
            ...adminUser,
            role: "member",
            ops_center_admin: false,
            ops_center_role: "",
          }),
          { status: 200 },
        );
      }
      return listImpl([adminUser, USERS[1]])(url);
    });

    render(<AdminUsersPage />);
    await screen.findByText("alice@x.com");
    openKebab("alice@x.com");

    const admin = screen.getByRole("group", { name: "Fleet Admin permissions" });
    const chat = screen.getByRole("group", { name: "Chat permissions" });
    const ops = screen.getByRole("group", { name: "Background tasks permissions" });
    fireEvent.click(within(admin).getByRole("checkbox", { name: "Fleet Admin" }));

    expect(
      within(admin).getByRole("checkbox", { name: "Fleet Admin" }),
    ).not.toBeChecked();
    expect(
      within(chat).getByRole("radio", { name: "Contributor" }),
    ).toBeChecked();
    expect(within(ops).getByRole("radio", { name: "None" })).toBeChecked();

    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(JSON.parse(calls[0].body)).toEqual({ role: "member", ops_scope: "none" });
  });

  it("leaves unified Admin safely when a narrower Chat role is selected", async () => {
    const adminUser = {
      ...USERS[0],
      ops_center_admin: true,
      ops_center_role: "admin",
    };
    const calls: { body: string }[] = [];
    mockFetch((url, init) => {
      if (url === "/api/admin/users/alice%40x.com" && init?.method === "PATCH") {
        calls.push({ body: String(init.body) });
        return new Response(
          JSON.stringify({
            ...adminUser,
            role: "viewer",
            ops_center_admin: false,
            ops_center_role: "",
          }),
          { status: 200 },
        );
      }
      return listImpl([adminUser, USERS[1]])(url);
    });

    render(<AdminUsersPage />);
    await screen.findByText("alice@x.com");
    openKebab("alice@x.com");

    const admin = screen.getByRole("group", { name: "Fleet Admin permissions" });
    expect(
      within(admin).getByRole("checkbox", { name: "Fleet Admin" }),
    ).toBeChecked();
    fireEvent.click(
      within(screen.getByRole("group", { name: "Chat permissions" })).getByRole(
        "radio",
        { name: "Viewer" },
      ),
    );
    expect(
      within(admin).getByRole("checkbox", { name: "Fleet Admin" }),
    ).not.toBeChecked();
    expect(
      within(screen.getByRole("group", { name: "Background tasks permissions" })).getByRole(
        "radio",
        { name: "None" },
      ),
    ).toBeChecked();

    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(JSON.parse(calls[0].body)).toEqual({
      role: "viewer",
      ops_scope: "none",
    });
  });

  it("creates a user with Chat, Background tasks, and team assignments", async () => {
    const calls: { body: string }[] = [];
    mockFetch((url, init) => {
      if (url === "/api/admin/users" && init?.method === "POST") {
        calls.push({ body: String(init?.body) });
        return new Response(
          JSON.stringify({
            email: "carol@x.com",
            role: "viewer",
            team_id: "platform",
            created_at: 3,
            updated_at: 3,
            ops_center_role: "client",
            ops_scope: "run",
          }),
          { status: 201 },
        );
      }
      return listImpl()(url);
    });

    render(<AdminUsersPage />);
    await screen.findByText("alice@x.com");

    // Reveal the form (the toggle reads "Add user" while closed).
    fireEvent.click(screen.getByRole("button", { name: /add user/i }));

    const addButton = screen.getByRole("button", { name: /^add user$/i });
    expect(addButton).toBeDisabled(); // empty form

    fireEvent.change(screen.getByLabelText("New user email"), {
      target: { value: "carol@x.com" },
    });
    fireEvent.change(screen.getByLabelText("New user password"), {
      target: { value: "carol-pw-123" },
    });
    const admin = screen.getByRole("group", {
      name: "New user Fleet Admin permissions",
    });
    const chat = screen.getByRole("group", {
      name: "New user Chat permissions",
    });
    const ops = screen.getByRole("group", {
      name: "New user Background tasks permissions",
    });
    expect(within(admin).getAllByRole("checkbox")).toHaveLength(1);
    expect(
      within(chat)
        .getAllByRole("radio")
        .map((radio) => radio.getAttribute("aria-label")),
    ).toEqual(["Viewer", "Contributor"]);
    expect(
      within(ops)
        .getAllByRole("radio")
        .map((radio) => radio.getAttribute("aria-label")),
    ).toEqual(["None", "Viewer", "Contributor"]);
    expect(
      within(chat).getByText(
        "Read-only Chat access: can view but cannot create or change content.",
      ),
    ).toBeVisible();
    expect(
      within(ops).getByText("Can see, create, and run background tasks."),
    ).toBeVisible();
    fireEvent.click(within(chat).getByRole("radio", { name: "Viewer" }));
    fireEvent.click(within(ops).getByRole("radio", { name: "Contributor" }));
    fireEvent.change(screen.getByLabelText("New user team"), {
      target: { value: "__new__" },
    });
    fireEvent.change(screen.getByLabelText("New user team: new team name"), {
      target: { value: "platform" },
    });
    expect(addButton).toBeEnabled();
    fireEvent.click(addButton);

    await waitFor(() => expect(calls.length).toBe(1));
    expect(JSON.parse(calls[0].body)).toEqual({
      email: "carol@x.com",
      password: "carol-pw-123",
      role: "viewer",
      ops_scope: "run",
      team_id: "platform",
    });
    // New row appears (the email also shows in the "created" footer, so expect
    // both) and the password is shown once.
    expect(
      (await screen.findAllByText("carol@x.com")).length,
    ).toBeGreaterThanOrEqual(2);
    expect(screen.getByText("carol-pw-123")).toBeInTheDocument();
  });

  it("creates a unified admin from the Add user permission fields", async () => {
    const calls: { body: string }[] = [];
    mockFetch((url, init) => {
      if (url === "/api/admin/users" && init?.method === "POST") {
        calls.push({ body: String(init.body) });
        return new Response(
          JSON.stringify({
            email: "dana@x.com",
            role: "admin",
            team_id: "",
            created_at: 3,
            updated_at: 3,
            ops_center_admin: true,
            ops_center_role: "admin",
          }),
          { status: 201 },
        );
      }
      return listImpl()(url);
    });

    render(<AdminUsersPage />);
    await screen.findByText("alice@x.com");
    fireEvent.click(screen.getByRole("button", { name: /add user/i }));
    fireEvent.change(screen.getByLabelText("New user email"), {
      target: { value: "dana@x.com" },
    });
    fireEvent.change(screen.getByLabelText("New user password"), {
      target: { value: "dana-pw-123" },
    });
    fireEvent.click(
      within(
        screen.getByRole("group", { name: "New user Fleet Admin permissions" }),
      ).getByRole("checkbox", { name: "Fleet Admin" }),
    );
    fireEvent.click(screen.getByRole("button", { name: /^add user$/i }));

    await waitFor(() => expect(calls).toHaveLength(1));
    expect(JSON.parse(calls[0].body)).toEqual({
      email: "dana@x.com",
      password: "dana-pw-123",
      role: "admin",
      team_id: "",
    });
  });

  it("requires a second click to delete, then removes the row", async () => {
    const deletes: string[] = [];
    mockFetch((url, init) => {
      if (url === "/api/admin/users/bob%40x.com" && init?.method === "DELETE") {
        deletes.push(url);
        return new Response(null, { status: 204 });
      }
      return listImpl()(url);
    });

    render(<AdminUsersPage />);
    await screen.findByText("bob@x.com");

    openKebab("bob@x.com");
    fireEvent.click(screen.getByRole("button", { name: "Delete user" })); // arms
    expect(deletes.length).toBe(0);
    fireEvent.click(screen.getByRole("button", { name: /confirm delete/i })); // fires
    await waitFor(() => expect(deletes.length).toBe(1));
    await waitFor(() =>
      expect(screen.queryByText("bob@x.com")).not.toBeInTheDocument(),
    );
  });

  it("removes the row and shows what is left when a delete completes with steps left", async () => {
    mockFetch((url, init) => {
      if (url === "/api/admin/users/bob%40x.com" && init?.method === "DELETE") {
        return new Response(
          JSON.stringify({ warnings: ["deleting the user API keys acting as bob@x.com failed (disk full)"] }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return listImpl()(url);
    });

    render(<AdminUsersPage />);
    await screen.findByText("bob@x.com");

    openKebab("bob@x.com");
    fireEvent.click(screen.getByRole("button", { name: "Delete user" }));
    fireEvent.click(screen.getByRole("button", { name: /confirm delete/i }));
    expect(
      await screen.findByText("bob@x.com was deleted, but some steps did not finish:"),
    ).toBeInTheDocument();
    expect(
      screen.getByText("deleting the user API keys acting as bob@x.com failed (disk full)"),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /confirm delete/i })).toBeNull();
  });

  it("resets a password only on the confirming second click and shows the value once", async () => {
    const puts: { url: string; body: string }[] = [];
    mockFetch((url, init) => {
      if (
        url === "/api/admin/users/bob%40x.com/password" &&
        init?.method === "PUT"
      ) {
        puts.push({ url, body: String(init?.body) });
        return new Response(null, { status: 204 });
      }
      return listImpl()(url);
    });

    render(<AdminUsersPage />);
    await screen.findByText("bob@x.com");

    openKebab("bob@x.com");
    // First click arms (the current password is still valid); no PUT yet.
    fireEvent.click(screen.getByRole("button", { name: "Reset password" }));
    expect(puts.length).toBe(0);
    expect(screen.getByRole("button", { name: "Confirm reset" })).toBeInTheDocument();
    // Second click fires: the popover closes and the mutation lands.
    fireEvent.click(screen.getByRole("button", { name: "Confirm reset" }));
    expect(screen.queryByRole("button", { name: "Confirm reset" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Reset password" })).toBeNull();
    await waitFor(() => expect(puts.length).toBe(1));
    const sent = JSON.parse(puts[0].body) as { password: string };
    expect(sent.password.length).toBe(16);
    // The generated password is surfaced once under the row.
    expect(await screen.findByText(sent.password)).toBeInTheDocument();
  });

  // Where central Auth manages accounts, people, roles, teams and passwords
  // change in Auth: the page is the view-only usage list and links there (the
  // server refuses every account write too).
  it("is view-only and points at Auth when Auth manages accounts", async () => {
    setBootstrapForTest({ centralAuth: { adminUrl: "https://auth.example.com/admin" } });
    try {
      render(<AdminUsersPage />);
      await screen.findByText("bob@x.com");
      expect(screen.getByText(/People, roles and teams are managed in Auth/)).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: /^Edit / })).toBeNull();
      expect(screen.queryByRole("button", { name: "Add user" })).toBeNull();
      expect(screen.queryByLabelText("New user email")).toBeNull();
      fireEvent.change(screen.getByLabelText("Filter by team"), { target: { value: "blue" } });
      expect(screen.queryByRole("button", { name: "Rename team" })).toBeNull();
      expect(screen.getByRole("link", { name: "Open Auth" })).toHaveAttribute("href", "https://auth.example.com/admin");
      // Usage is still shown.
      expect(screen.getByText("alice@x.com")).toBeInTheDocument();
    } finally {
      setBootstrapForTest(null);
    }
  });

  it("surfaces the backend self-delete guard message in the panel", async () => {
    mockFetch((url, init) => {
      if (
        url === "/api/admin/users/alice%40x.com" &&
        init?.method === "DELETE"
      ) {
        return new Response("refusing to delete your own account", {
          status: 400,
        });
      }
      return listImpl()(url);
    });

    render(<AdminUsersPage />);
    await screen.findByText("alice@x.com");

    openKebab("alice@x.com");
    fireEvent.click(screen.getByRole("button", { name: "Delete user" }));
    fireEvent.click(screen.getByRole("button", { name: /confirm delete/i }));
    const panel = await screen.findByRole("dialog", {
      name: "Edit alice@x.com",
    });
    expect(
      within(panel).getByText("refusing to delete your own account"),
    ).toBeInTheDocument();
    // Row is NOT removed. (Scoped to the table: the still-open panel names
    // the account too.)
    expect(within(usersTable()).getByText("alice@x.com")).toBeInTheDocument();
  });

  // ── QA #21: the fail-closed delete refusal ──
  //
  // DELETE /admin/users/{email} 409s when the account still owns team-shared
  // projects (docs/TEAM-SHARING.md "Ownership transfer"). The body is a
  // paragraph naming them — a missing step, not a failure — so it has to land
  // in the panel where Confirm delete was clicked, wrap, and offer the next
  // step. Rendered in the row it was one unwrapped line that widened the whole
  // table into a horizontal scroll.
  const OWNS_REFUSAL =
    "this account still owns team-shared projects (test 2 - shared) — " +
    "transfer them to another member first, then delete the account";

  const refuseDelete = (email: string, body: string) =>
    mockFetch((url, init) => {
      if (
        url === `/api/admin/users/${encodeURIComponent(email)}` &&
        init?.method === "DELETE"
      ) {
        return new Response(body, { status: 409 });
      }
      return listImpl()(url);
    });

  const confirmDelete = async (email: string) => {
    render(<AdminUsersPage />);
    await screen.findByText(email);
    openKebab(email);
    fireEvent.click(screen.getByRole("button", { name: "Delete user" }));
    fireEvent.click(screen.getByRole("button", { name: /confirm delete/i }));
    const panel = await screen.findByRole("dialog", { name: `Edit ${email}` });
    // Every caller refuses the delete; wait for the refusal itself, which
    // lands a render after the panel (a synchronous read raced it under load).
    await within(panel).findByRole("alert");
    return panel;
  };

  it("shows the delete refusal in the editor panel, never in the row", async () => {
    refuseDelete("bob@x.com", OWNS_REFUSAL);
    const panel = await confirmDelete("bob@x.com");

    // In the panel, under Confirm delete — the panel stays open on refusal.
    const notice = within(panel).getByRole("alert");
    expect(notice).toHaveTextContent(/still owns team-shared projects/);
    // …and NOT in the table (the row rendering is gone, so the table cannot
    // be widened by a server sentence).
    expect(
      within(usersTable()).queryByText(/still owns team-shared projects/),
    ).toBeNull();
    // The row keeps no leftover "Saving…" state either.
    const bobRow = within(usersTable())
      .getByText("bob@x.com")
      .closest("tr") as HTMLElement;
    expect(within(bobRow).queryByText("Saving…")).toBeNull();
  });

  it("wraps the refusal so a long sentence cannot run off the panel", async () => {
    refuseDelete("bob@x.com", OWNS_REFUSAL);
    const panel = await confirmDelete("bob@x.com");
    // jsdom does no layout, so the wrap contract is asserted as the class that
    // implements it: every line of the notice can break mid-token.
    const message = within(panel).getByText(OWNS_REFUSAL);
    expect(message.className).toContain("[overflow-wrap:anywhere]");
  });

  // The refusal a current server sends: JSON carrying {id, name} per project,
  // which is what lets each link land ON the transfer control rather than on
  // the Projects surface with a manual step left over.
  const ownsRefusalBody = (projects: { id: string; name: string }[]) =>
    JSON.stringify({
      error:
        "this account still owns team-shared projects (" +
        projects.map((p) => p.name).join(", ") +
        ") — transfer them to another member first, then delete the account",
      owns_shared_projects: projects,
    });

  it("offers one inline transfer per named project", async () => {
    refuseDelete(
      "bob@x.com",
      ownsRefusalBody([
        { id: "11111111-1111-1111-1111-111111111111", name: "alpha" },
        { id: "22222222-2222-2222-2222-222222222222", name: "beta" },
      ]),
    );
    const panel = await confirmDelete("bob@x.com");

    // Buttons, not links: an admin is usually neither the project's owner nor
    // a member of its team, so every membership-gated surface 404s for them
    // and a link would land nowhere. The two routes that DO authorize an
    // admin are called from this panel.
    expect(
      within(panel).getByRole("button", { name: "Transfer alpha" }),
    ).toBeInTheDocument();
    expect(
      within(panel).getByRole("button", { name: "Transfer beta" }),
    ).toBeInTheDocument();
    expect(within(panel).queryAllByRole("link").length).toBe(0);
    // The prose still reads as the server wrote it.
    expect(within(panel).getByRole("alert")).toHaveTextContent(
      /still owns team-shared projects \(alpha, beta\)/,
    );
  });

  it("hands a project over and retries the delete", async () => {
    const projectID = "11111111-1111-1111-1111-111111111111";
    let transferred = false;
    mockFetch((url, init) => {
      if (
        url === "/api/admin/users/bob%40x.com" &&
        init?.method === "DELETE"
      ) {
        // Blocked until the handover lands, then it goes through — which is
        // the whole point of offering the transfer here.
        if (transferred) return new Response(null, { status: 204 });
        return new Response(
          ownsRefusalBody([{ id: projectID, name: "alpha" }]),
          { status: 409 },
        );
      }
      if (url === `/api/projects/${projectID}/members`) {
        return new Response(
          JSON.stringify({ members: ["bob@x.com", "carol@x.com"] }),
          { status: 200 },
        );
      }
      if (url === `/api/projects/${projectID}/transfer`) {
        transferred = true;
        return new Response(JSON.stringify({ id: projectID }), { status: 200 });
      }
      return listImpl()(url);
    });

    const panel = await confirmDelete("bob@x.com");
    fireEvent.click(within(panel).getByRole("button", { name: "Transfer alpha" }));

    // The panel also holds the account's Team select, so scope by the label.
    const select = await within(panel).findByLabelText(/Hand alpha to/);
    // The current owner is never offered: handing it back is a no-op that
    // leaves the delete blocked.
    expect(
      within(select).queryByRole("option", { name: "bob@x.com" }),
    ).toBeNull();
    fireEvent.change(select, { target: { value: "carol@x.com" } });
    fireEvent.click(within(panel).getByRole("button", { name: "Transfer" }));

    // The retry removes the row, so the refusal is gone from the table.
    await waitFor(() => {
      expect(within(usersTable()).queryByText("bob@x.com")).toBeNull();
    });
  });

  it("falls back to naming the projects when the body carries no ids", async () => {
    // A server predating the structured body. The refusal must still explain
    // itself, but without ids there is no route to call, so it names the
    // manual step instead of offering a control that cannot work.
    refuseDelete(
      "bob@x.com",
      "this account still owns team-shared projects (alpha, beta) — " +
        "transfer them to another member first, then delete the account",
    );
    const panel = await confirmDelete("bob@x.com");

    expect(within(panel).getByRole("alert")).toHaveTextContent(
      /Transfer alpha and beta from the project.s settings dialog/,
    );
    expect(
      within(panel).queryByRole("button", { name: /^Transfer alpha$/ }),
    ).toBeNull();
  });

  it("keeps the refusal when many projects push it past the generic length cap", async () => {
    // The generic error-body rule stops at 200 chars (an anti-HTML-page
    // guard); the refusal grows with the project list, so an account owning
    // several would otherwise lose the whole sentence to "Delete failed
    // (409)." — the one thing the admin needed to read.
    const names = ["alpha", "beta", "gamma", "delta", "epsilon", "zeta"].map(
      (n) => `${n} — quarterly research workspace`,
    );
    const body =
      `this account still owns team-shared projects (${names.join(", ")}) — ` +
      "transfer them to another member first, then delete the account";
    expect(body.length).toBeGreaterThan(200);
    refuseDelete("bob@x.com", body);
    const panel = await confirmDelete("bob@x.com");
    expect(within(panel).getByRole("alert")).toHaveTextContent(
      /still owns team-shared projects/,
    );
    // Plain-text body: every name still reaches the admin, which is the
    // point of the larger allowance.
    for (const n of names) {
      expect(within(panel).getByRole("alert")).toHaveTextContent(n);
    }
  });

  it("shows no transfer links for a refusal that names no project", async () => {
    refuseDelete("bob@x.com", "Delete failed (500).");
    const panel = await confirmDelete("bob@x.com");
    expect(within(panel).getByRole("alert")).toHaveTextContent(
      "Delete failed (500).",
    );
    expect(within(panel).queryAllByRole("link").length).toBe(0);
  });

  it("keeps row-level status text wrap-safe and width-capped", async () => {
    // Save/reset failures still report in the row (they finish after the panel
    // closes), so they carry the same wrap contract: a long server sentence
    // must break and must not widen the column.
    const long =
      "PATCH refused: " + "unbreakable-token-".repeat(7) + "end-of-sentence";
    mockFetch((url, init) => {
      if (url === "/api/admin/users/bob%40x.com" && init?.method === "PATCH") {
        return new Response(long, { status: 400 });
      }
      return listImpl()(url);
    });

    render(<AdminUsersPage />);
    await screen.findByText("bob@x.com");
    openKebab("bob@x.com");
    fireEvent.change(screen.getByLabelText("Team for bob@x.com"), {
      target: { value: "blue" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    const status = await screen.findByText(long);
    expect(status.className).toContain("[overflow-wrap:anywhere]");
    expect(status.className).toContain("whitespace-normal");
    expect(status.className).toMatch(/max-w-\[/);
  });
});

describe("parseOwnedSharedProjects", () => {
  it("reads the names out of the 409 sentence", () => {
    expect(parseOwnedSharedProjects(
      "this account still owns team-shared projects (alpha, beta gamma) — " +
        "transfer them to another member first, then delete the account",
    )).toEqual(["alpha", "beta gamma"]);
  });

  it("returns nothing for any other error text", () => {
    expect(parseOwnedSharedProjects("Delete failed (500).")).toEqual([]);
    expect(parseOwnedSharedProjects("user not found")).toEqual([]);
  });
});

it("search narrows the table and the summary reflects it", async () => {
  mockFetch(listImpl(USERS));
  render(<AdminUsersPage />);
  await screen.findByText(USERS[0].email);
  expect(screen.getByText(USERS[1].email)).toBeInTheDocument();

  fireEvent.change(screen.getByLabelText("Search users"), {
    target: { value: USERS[1].email.slice(0, 3) },
  });
  expect(screen.queryByText(USERS[0].email)).not.toBeInTheDocument();
  expect(screen.getByText(USERS[1].email)).toBeInTheDocument();
  expect(screen.getByText(/1 of 2 accounts?/)).toBeInTheDocument();
});

it("role filter narrows to admins", async () => {
  mockFetch(listImpl(USERS));
  render(<AdminUsersPage />);
  await screen.findByText(USERS[0].email);
  fireEvent.change(screen.getByLabelText("Filter by chat role"), {
    target: { value: "admin" },
  });
  // USERS[0] is the admin fixture; the viewer row disappears
  expect(screen.getByText(USERS[0].email)).toBeInTheDocument();
  expect(screen.queryByText(USERS[1].email)).not.toBeInTheDocument();
});
