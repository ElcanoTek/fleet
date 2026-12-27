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
import { ChatShareControls, ShareDialog, teamShareState } from "./ShareDialog";
import { ChatToastProvider } from "./ChatToasts";
import type { ConversationSummary } from "./chat-experience";
import type { Project } from "./ProjectsModal";
import type { ConversationOutputs, OutputFile } from "./teamSharing";

// The share dialog (docs/TEAM-SHARING.md; spec "Share dialog"): one team
// block, always first, naming the team; one main button per state that
// completes the whole fix; one collapsed public-link row. A chat is shared
// with a team only inside a project shared with that team (ADR-0057), so
// every state below is a route to that rule, never around it.

const conversation = (
  over: Partial<ConversationSummary> = {},
): ConversationSummary => ({
  id: "c1",
  title: "Draft client recap",
  persona: "victoria",
  model: "m",
  pinned: false,
  updated_at: 1,
  ...over,
});

const project = (over: Partial<Project> = {}): Project => ({
  id: "p1",
  owner_email: "sam@x.com",
  name: "Knowertech",
  mcp_servers: [],
  created_at: 1,
  updated_at: 1,
  ...over,
});

const file = (over: Partial<OutputFile> = {}): OutputFile => ({
  path: "out/recap_draft_v2.pdf",
  name: "recap_draft_v2.pdf",
  size: 412 * 1024,
  modified_at: 1_759_650_000,
  shared: true,
  ...over,
});

const outputs = (files: OutputFile[]): ConversationOutputs => ({
  outputs: files,
  total: files.length,
  shared_count: files.filter((f) => f.shared).length,
  team_visible: false,
});

type DialogProps = Parameters<typeof ShareDialog>[0];

function dialogProps(over: Partial<DialogProps> = {}): DialogProps {
  return {
    conversation: conversation(),
    project: null,
    myTeam: "Elcano",
    busy: false,
    copied: false,
    buildShareUrl: (t: string) => `https://fleet.example/shared/${t}`,
    onCreateLink: vi.fn(),
    onCopyLink: vi.fn(),
    onStopLink: vi.fn(),
    onShareWithTeam: vi.fn(async () => ({
      team_visible: true,
      shared_files: 2,
      total_files: 2,
    })),
    onStopSharingWithTeam: vi.fn(async () => ({
      team_visible: false,
      shared_files: 2,
      total_files: 2,
    })),
    onMoveAndShare: vi.fn(async () => ({
      team_visible: true,
      shared_files: 0,
      total_files: 0,
    })),
    onCreateSharedProject: vi.fn(),
    onShareProjectFirst: vi.fn(),
    onManageInSources: vi.fn(),
    loadOutputs: vi.fn(async () => outputs([])),
    onClose: vi.fn(),
    ...over,
  };
}

function renderDialog(over: Partial<DialogProps> = {}) {
  const props = dialogProps(over);
  render(
    <ChatToastProvider>
      <ShareDialog {...props} />
    </ChatToastProvider>,
  );
  return props;
}

const teamBlock = () => screen.getByTestId("share-team-block");

const teamProject = project({ team_id: "Elcano" });
const inTeamProject = conversation({ project_id: "p1" });

afterEach(cleanup);

describe("teamShareState", () => {
  const base = { moveTargets: [] as Project[] };
  it("maps each situation to its frame", () => {
    expect(
      teamShareState({ ...base, conversation: conversation(), project: null, myTeam: "Elcano", moveTargets: [teamProject] }),
    ).toBe("A1");
    expect(
      teamShareState({ ...base, conversation: conversation(), project: null, myTeam: "Elcano" }),
    ).toBe("A1b");
    expect(
      teamShareState({ ...base, conversation: inTeamProject, project: project(), myTeam: "Elcano" }),
    ).toBe("A2");
    expect(
      teamShareState({ ...base, conversation: inTeamProject, project: project(), myTeam: "" }),
    ).toBe("A3a");
    expect(
      teamShareState({ ...base, conversation: inTeamProject, project: teamProject, myTeam: "Elcano" }),
    ).toBe("A4");
    expect(
      teamShareState({ ...base, conversation: conversation({ project_id: "p1", team_visible: true }), project: teamProject, myTeam: "Elcano" }),
    ).toBe("A5");
    expect(
      teamShareState({ ...base, conversation: conversation({ project_id: "p1", share_token: "tok" }), project: teamProject, myTeam: "Elcano" }),
    ).toBe("A6");
    expect(
      teamShareState({ ...base, conversation: inTeamProject, project: project({ team_id: "Reklaim" }), myTeam: "Elcano" }),
    ).toBe("other-team");
  });

  it("an unread team never blocks a team project", () => {
    expect(
      teamShareState({ ...base, conversation: inTeamProject, project: teamProject, myTeam: undefined }),
    ).toBe("A4");
  });

  it("a shared chat always offers stopping, even with no team now", () => {
    expect(
      teamShareState({ ...base, conversation: conversation({ team_visible: true }), project: null, myTeam: "" }),
    ).toBe("A5");
  });
});

describe("ShareDialog — layout", () => {
  it("titles the chat and says where it lives and who sees it", () => {
    renderDialog({ conversation: inTeamProject, project: teamProject });
    expect(
      screen.getByRole("heading", { name: "Share “Draft client recap”" }),
    ).toBeInTheDocument();
    const where = screen.getByTestId("share-dialog-where");
    expect(where).toHaveTextContent("In Knowertech");
    expect(where).toHaveTextContent("Only you");
  });

  it("says 'Not in a project' and 'Public link' when that is the truth", () => {
    renderDialog({ conversation: conversation({ share_token: "tok" }) });
    const where = screen.getByTestId("share-dialog-where");
    expect(where).toHaveTextContent("Not in a project");
    expect(where).toHaveTextContent("Public link");
  });

  it("the team block comes before the public-link row", () => {
    renderDialog({ conversation: inTeamProject, project: teamProject });
    const team = teamBlock();
    const outside = screen.getByRole("region", { name: "Share outside your team" });
    expect(
      team.compareDocumentPosition(outside) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  });

  it("says so rather than acting on nothing when the chat is gone", () => {
    renderDialog({ conversation: null });
    expect(screen.getByText("This chat is no longer available.")).toBeInTheDocument();
    expect(screen.queryByTestId("share-team-block")).toBeNull();
  });

  it("shows the server's refusal as an alert", () => {
    renderDialog({ error: "This chat's project isn't shared with your team." });
    expect(screen.getByRole("alert")).toHaveTextContent(
      "This chat's project isn't shared with your team.",
    );
  });
});

describe("ShareDialog — A1: no project, a team project exists", () => {
  it("explains the rule, offers the picker, and Move and share does both", async () => {
    const other = project({ id: "p2", name: "Bento", team_id: "Elcano" });
    const props = renderDialog({ teamSharedProjects: [teamProject, other] });
    expect(teamBlock()).toHaveAttribute("data-state", "A1");
    expect(
      within(teamBlock()).getByRole("heading", { name: "Share with your team" }),
    ).toBeInTheDocument();
    expect(
      screen.getByText(/Pick one and this chat will move into it\./),
    ).toBeInTheDocument();
    const picker = screen.getByLabelText("Project shared with your team");
    fireEvent.change(picker, { target: { value: "p2" } });
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Move and share" }));
    });
    expect(props.onMoveAndShare).toHaveBeenCalledWith(
      expect.objectContaining({ id: "c1" }),
      "p2",
    );
    // Every successful share confirms with the file toast.
    expect(await screen.findByTestId("chat-toast")).toHaveTextContent(
      "“Draft client recap” is shared with your team. Files it creates will be shared too.",
    );
  });

  it("lists only the caller's own team's projects", () => {
    renderDialog({
      teamSharedProjects: [
        teamProject,
        project({ id: "p3", name: "Elsewhere", team_id: "Reklaim" }),
      ],
    });
    const picker = screen.getByLabelText("Project shared with your team");
    expect(within(picker).getAllByRole("option").map((o) => o.textContent)).toEqual([
      "Knowertech",
    ]);
  });
});

describe("ShareDialog — A1b: no team project yet", () => {
  it("offers Create shared project and hands over the chat", () => {
    const props = renderDialog({ teamSharedProjects: [] });
    expect(teamBlock()).toHaveAttribute("data-state", "A1b");
    expect(screen.getByText(/Create one to move this chat into\./)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Create shared project" }));
    expect(props.onCreateSharedProject).toHaveBeenCalledWith(
      expect.objectContaining({ id: "c1" }),
    );
  });
});

describe("ShareDialog — A2: personal project", () => {
  it("names the project, and Share project first goes to it", () => {
    const props = renderDialog({ conversation: inTeamProject, project: project() });
    expect(teamBlock()).toHaveAttribute("data-state", "A2");
    expect(teamBlock()).toHaveTextContent(
      "Knowertech isn’t shared with your team, so its chats are private to you. Share the project first, then this chat.",
    );
    fireEvent.click(screen.getByRole("button", { name: "Share project first" }));
    expect(props.onShareProjectFirst).toHaveBeenCalledWith(
      expect.objectContaining({ id: "c1" }),
      "p1",
    );
  });
});

describe("ShareDialog — A3a: not on a team", () => {
  it("guides admins and members, and marks only the control unavailable", () => {
    renderDialog({ conversation: inTeamProject, project: project(), myTeam: "" });
    expect(teamBlock()).toHaveAttribute("data-state", "A3a");
    expect(
      within(teamBlock()).getByRole("heading", { name: "Share with your team" }),
    ).toBeInTheDocument();
    expect(screen.getByText(/You’re not on a team yet/)).toBeInTheDocument();
    expect(screen.getByText(/Admins:/)).toBeInTheDocument();
    expect(screen.getByText(/Everyone else:/)).toBeInTheDocument();
    const control = screen.getByRole("button", {
      name: "Share with a team (unavailable)",
    });
    expect(control).toBeDisabled();
    expect(control).toHaveAttribute("aria-disabled", "true");
    expect(control.className).toContain("border-dashed");
    expect(control.querySelector("svg")).not.toBeNull();
    // Never grey the whole block.
    expect(teamBlock().className).not.toContain("opacity");
  });

  it("shows a known non-admin only the ask-an-admin line", () => {
    renderDialog({ myTeam: "", isAdmin: false });
    expect(screen.queryByText(/Admins:/)).toBeNull();
    expect(screen.getByText(/Everyone else:/)).toBeInTheDocument();
  });
});

describe("ShareDialog — A4: team project, not shared", () => {
  it("with no outputs yet, says files it creates will be shared too", async () => {
    renderDialog({ conversation: inTeamProject, project: teamProject });
    expect(teamBlock()).toHaveAttribute("data-state", "A4");
    expect(
      screen.getByText(
        "Teammates find it on Knowertech’s home, read it, and branch it into their own chat.",
      ),
    ).toBeInTheDocument();
    await waitFor(() =>
      expect(screen.getByTestId("share-file-line")).toHaveTextContent(
        "Files it creates will be shared too.",
      ),
    );
  });

  it("shares with every file by default, without touching exclusions, and toasts the count", async () => {
    const props = renderDialog({
      conversation: inTeamProject,
      project: teamProject,
      loadOutputs: vi.fn(async () =>
        outputs([file(), file({ path: "pacing_notes.json", name: "pacing_notes.json" })]),
      ),
    });
    expect(await screen.findByText("Includes 2 files")).toBeInTheDocument();
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Share with your team" }));
    });
    expect(props.onShareWithTeam).toHaveBeenCalledWith(
      expect.objectContaining({ id: "c1" }),
      undefined,
    );
    const toastEl = await screen.findByTestId("chat-toast");
    expect(toastEl).toHaveTextContent(
      "“Draft client recap” is shared with your team, with 2 files.",
    );
    fireEvent.click(within(toastEl).getByRole("button", { name: "Manage" }));
    expect(props.onManageInSources).toHaveBeenCalledWith(
      expect.objectContaining({ id: "c1" }),
      "p1",
    );
  });

  it("Choose… lists files newest first with size and date; unchecked files are sent as exclusions", async () => {
    const props = renderDialog({
      conversation: inTeamProject,
      project: teamProject,
      loadOutputs: vi.fn(async () =>
        outputs([
          file(),
          file({ path: "pacing_notes.json", name: "pacing_notes.json", size: 38 * 1024 }),
        ]),
      ),
    });
    fireEvent.click(await screen.findByRole("button", { name: "Choose…" }));
    const group = screen.getByRole("group", { name: "Files to share" });
    const boxes = within(group).getAllByRole("checkbox");
    expect(boxes).toHaveLength(2);
    boxes.forEach((b) => expect(b).toBeChecked());
    expect(within(group).getByText(/412\.0 KB ·/)).toBeInTheDocument();
    // Each checkbox is named by its file, size and date: the name is on the
    // checkbox, not on its <label> (src/app/ariaLabelNeedsRole.test.ts).
    expect(boxes[1]).toHaveAccessibleName(/^pacing_notes\.json, 38\.0 KB, \S.*$/);
    expect(boxes[1]).toHaveAttribute("aria-label", expect.stringMatching(/^pacing_notes\.json, 38\.0 KB, \S/));
    expect(boxes[1].closest("label")).not.toHaveAttribute("aria-label");
    fireEvent.click(within(group).getByRole("checkbox", { name: /pacing_notes\.json/ }));
    expect(screen.getByText("Includes 1 file")).toBeInTheDocument();
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Share with your team" }));
    });
    expect(props.onShareWithTeam).toHaveBeenCalledWith(
      expect.objectContaining({ id: "c1" }),
      {
        listedPaths: [file().path, "pacing_notes.json"],
        unsharedPaths: ["pacing_notes.json"],
      },
    );
  });

  it("keeps an earlier exclusion unchecked when the checklist opens", async () => {
    renderDialog({
      conversation: inTeamProject,
      project: teamProject,
      loadOutputs: vi.fn(async () =>
        outputs([file(), file({ path: "old.csv", name: "old.csv", shared: false })]),
      ),
    });
    expect(await screen.findByText("Includes 1 file")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Choose…" }));
    expect(screen.getByRole("checkbox", { name: /old\.csv/ })).not.toBeChecked();
  });

  it("names the team on the button, never the project", () => {
    renderDialog({ conversation: inTeamProject, project: teamProject });
    expect(screen.queryByRole("button", { name: /Knowertech/ })).toBeNull();
  });
});

describe("ShareDialog — A5: shared", () => {
  const shared = conversation({ project_id: "p1", team_visible: true });
  const three = () =>
    outputs([
      file(),
      file({ path: "a.csv", name: "a.csv" }),
      file({ path: "b.csv", name: "b.csv" }),
      file({ path: "c.csv", name: "c.csv", shared: false }),
    ]);

  it("says what teammates can do, counts files, and links to Sources", async () => {
    const props = renderDialog({
      conversation: shared,
      project: teamProject,
      loadOutputs: vi.fn(async () => three()),
    });
    expect(
      within(teamBlock()).getByRole("heading", { name: "Shared with your team" }),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        "Teammates can read it and branch it, but can’t edit it. Only members of your team can open the link.",
      ),
    ).toBeInTheDocument();
    expect(await screen.findByTestId("share-file-line")).toHaveTextContent(
      "3 of 4 files shared",
    );
    fireEvent.click(screen.getByRole("button", { name: "Manage in Sources" }));
    expect(props.onManageInSources).toHaveBeenCalledWith(
      expect.objectContaining({ id: "c1" }),
      "p1",
    );
  });

  it("Copy link for your team copies the team link and confirms who can open it", async () => {
    const writeText = vi.fn(async () => {});
    Object.assign(navigator, { clipboard: { writeText } });
    renderDialog({ conversation: shared, project: teamProject });
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Copy link for your team" }));
    });
    expect(writeText).toHaveBeenCalledWith(
      `${window.location.origin}/chat?team=c1`,
    );
    const toast = await screen.findByTestId("chat-toast");
    expect(toast).toHaveTextContent("Link copied. Only members of your team can open it.");
    // A confirmation: its time runs on behind a dialog.
    expect(toast).not.toHaveAttribute("data-tone");
  });

  it("Copy link for your team says so when the clipboard refuses, with the link", async () => {
    const writeText = vi.fn(async () => {
      throw new Error("denied");
    });
    Object.assign(navigator, { clipboard: { writeText } });
    renderDialog({ conversation: shared, project: teamProject });
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Copy link for your team" }));
    });
    const toast = await screen.findByTestId("chat-toast");
    expect(toast).toHaveTextContent(
      `Couldn’t copy the link. Copy it from here: ${window.location.origin}/chat?team=c1`,
    );
    // It carries the link to copy by hand, so it keeps its time while a
    // dialog hides it (ChatToasts.tsx).
    expect(toast).toHaveAttribute("data-tone", "error");
  });

  it("A5b: Stop sharing confirms inline with the shared-file count", async () => {
    const props = renderDialog({
      conversation: shared,
      project: teamProject,
      loadOutputs: vi.fn(async () => three()),
    });
    await screen.findByTestId("share-file-line");
    fireEvent.click(screen.getByRole("button", { name: "Stop sharing" }));
    const confirm = screen.getByRole("alertdialog", { name: "Stop sharing" });
    expect(confirm).toHaveTextContent(
      "Stop sharing with your team? 3 shared files will stop being shared too.",
    );
    fireEvent.click(within(confirm).getByRole("button", { name: "Keep sharing" }));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(props.onStopSharingWithTeam).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "Stop sharing" }));
    // The confirm waits for the server to say whether a participant's reply
    // is running (runningReplies.ts), as it waits for the file count, and
    // says so.
    const stop = await within(screen.getByRole("alertdialog")).findByRole("button", {
      name: "Stop sharing",
    });
    await waitFor(() => expect(stop).toBeEnabled());
    await act(async () => {
      fireEvent.click(stop);
    });
    expect(props.onStopSharingWithTeam).toHaveBeenCalledWith(
      expect.objectContaining({ id: "c1" }),
    );
  });

  // Stopping sharing turns Multiplayer off, so a reply a participant started
  // stops (enforceMultiplayerRevocation). The confirm names them, from the
  // server's started_by, and its description carries it.
  it("A5b names the Multiplayer participant whose running reply stops (QA #2102)", async () => {
    let release: () => void = () => {};
    let held = Promise.resolve();
    const replyingTo = (startedBy: string) =>
      vi.fn(async (url: string) => {
        if (url === "/api/conversations/inflight") {
          await held;
          return new Response(JSON.stringify({ conversations: [{ id: "c1", started_by: startedBy }] }), { status: 200 });
        }
        return new Response(JSON.stringify({}), { status: 404 });
      });
    const room = conversation({ project_id: "p1", team_visible: true, multiplayer: true, user_email: "owner@example.com" });
    vi.stubGlobal("fetch", replyingTo("ana@example.com"));
    held = new Promise<void>((resolve) => {
      release = resolve;
    });
    try {
      renderDialog({
        conversation: room,
        project: teamProject,
        loadOutputs: vi.fn(async () => three()),
      });
      await screen.findByTestId("share-file-line");
      fireEvent.click(screen.getByRole("button", { name: "Stop sharing" }));
      const confirm = screen.getByRole("alertdialog", { name: "Stop sharing" });
      // Before the answer: the polite live region is there, empty, and the
      // confirm waits, saying why.
      const line = within(confirm).getByTestId("stop-sharing-replying");
      expect(line).toHaveAttribute("aria-live", "polite");
      expect(line).toBeEmptyDOMElement();
      expect(within(confirm).getByRole("button", { name: "Checking…" })).toBeDisabled();
      release();
      await waitFor(() =>
        expect(line).toHaveTextContent(
          "This chat is still replying to ana@example.com, and that reply stops when they lose access.",
        ),
      );
      const described = document.getElementById(confirm.getAttribute("aria-describedby") ?? "");
      expect(described).toContainElement(line);
      expect(described).toHaveTextContent("Stop sharing with your team? 3 shared files will stop being shared too.");
      cleanup();

      // The owner's own reply keeps running: nothing to say.
      held = Promise.resolve();
      vi.stubGlobal("fetch", replyingTo("owner@example.com"));
      renderDialog({
        conversation: room,
        project: teamProject,
        loadOutputs: vi.fn(async () => three()),
      });
      await screen.findByTestId("share-file-line");
      fireEvent.click(screen.getByRole("button", { name: "Stop sharing" }));
      const again = screen.getByRole("alertdialog", { name: "Stop sharing" });
      await waitFor(() => expect(within(again).getByRole("button", { name: "Stop sharing" })).toBeEnabled());
      expect(within(again).getByTestId("stop-sharing-replying")).toBeEmptyDOMElement();
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("A5b with no shared files says teammates lose access", async () => {
    renderDialog({ conversation: shared, project: teamProject });
    fireEvent.click(screen.getByRole("button", { name: "Stop sharing" }));
    await waitFor(() =>
      expect(screen.getByRole("alertdialog")).toHaveTextContent(
        "Stop sharing with your team? Teammates lose access right away.",
      ),
    );
  });

  it("A5b waits for the shared-file count before Stop sharing is enabled", async () => {
    let release: ((o: ConversationOutputs) => void) | undefined;
    const props = renderDialog({
      conversation: shared,
      project: teamProject,
      loadOutputs: vi.fn(
        () =>
          new Promise<ConversationOutputs>((resolve) => {
            release = resolve;
          }),
      ),
    });
    fireEvent.click(screen.getByRole("button", { name: "Stop sharing" }));
    const confirm = screen.getByRole("alertdialog");
    expect(confirm).toHaveTextContent("Stop sharing with your team? Counting shared files…");
    // Not the zero-file sentence while the count is unknown.
    expect(confirm).not.toHaveTextContent("Teammates lose access right away.");
    const stop = await within(confirm).findByRole("button", { name: "Stop sharing" });
    expect(stop).toBeDisabled();
    fireEvent.click(stop);
    expect(props.onStopSharingWithTeam).not.toHaveBeenCalled();
    await act(async () => {
      release?.(outputs([file(), file({ path: "b.csv", name: "b.csv" })]));
    });
    expect(confirm).toHaveTextContent("2 shared files will stop being shared too.");
    expect(within(confirm).getByRole("button", { name: "Stop sharing" })).toBeEnabled();
  });

  it("A5b with a failed count says files stop being shared, without a number, and still stops", async () => {
    const props = renderDialog({
      conversation: shared,
      project: teamProject,
      loadOutputs: vi.fn(async () => {
        throw new Error("boom");
      }),
    });
    fireEvent.click(screen.getByRole("button", { name: "Stop sharing" }));
    const confirm = screen.getByRole("alertdialog");
    await waitFor(() =>
      expect(confirm).toHaveTextContent(
        "Stop sharing with your team? Its shared files will stop being shared too.",
      ),
    );
    expect(confirm).not.toHaveTextContent("Teammates lose access right away.");
    await act(async () => {
      fireEvent.click(within(confirm).getByRole("button", { name: "Stop sharing" }));
    });
    expect(props.onStopSharingWithTeam).toHaveBeenCalled();
  });
});

describe("ShareDialog — A6: team project with a public link", () => {
  it("warns about links, still shares with the team, and leaves the link on", async () => {
    const props = renderDialog({
      conversation: conversation({ project_id: "p1", share_token: "tok" }),
      project: teamProject,
    });
    expect(teamBlock()).toHaveAttribute("data-state", "A6");
    expect(
      screen.getByText(
        "Teammates can’t branch from a link, and it won’t show on Knowertech’s home.",
      ),
    ).toBeInTheDocument();
    // The public link row opens on its own because a link exists.
    expect(screen.getByLabelText("Share link URL")).toHaveValue(
      "https://fleet.example/shared/tok",
    );
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Share with your team" })).toBeEnabled(),
    );
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Share with your team" }));
    });
    expect(props.onShareWithTeam).toHaveBeenCalled();
    expect(props.onStopLink).not.toHaveBeenCalled();
  });

  it("shows the file line and checklist, and sends the owner's exclusions", async () => {
    const props = renderDialog({
      conversation: conversation({ project_id: "p1", share_token: "tok" }),
      project: teamProject,
      loadOutputs: vi.fn(async () =>
        outputs([file(), file({ path: "pacing_notes.json", name: "pacing_notes.json" })]),
      ),
    });
    expect(await screen.findByText("Includes 2 files")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Choose…" }));
    const group = screen.getByRole("group", { name: "Files to share" });
    fireEvent.click(within(group).getAllByRole("checkbox")[1]);
    expect(screen.getByText("Includes 1 file")).toBeInTheDocument();
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Share with your team" }));
    });
    expect(props.onShareWithTeam).toHaveBeenCalledWith(
      expect.objectContaining({ id: "c1" }),
      {
        listedPaths: [file().path, "pacing_notes.json"],
        unsharedPaths: ["pacing_notes.json"],
      },
    );
  });
});

describe("ShareDialog — A4 outputs load state", () => {
  it("holds Share while the file list is loading", async () => {
    let release: ((o: ConversationOutputs) => void) | undefined;
    const props = renderDialog({
      conversation: inTeamProject,
      project: teamProject,
      loadOutputs: vi.fn(
        () =>
          new Promise<ConversationOutputs>((resolve) => {
            release = resolve;
          }),
      ),
    });
    const share = screen.getByRole("button", { name: "Share with your team" });
    expect(share).toBeDisabled();
    expect(screen.getByTestId("share-file-line")).toHaveTextContent("Listing this chat’s files…");
    fireEvent.click(share);
    expect(props.onShareWithTeam).not.toHaveBeenCalled();
    await act(async () => {
      release?.(outputs([file()]));
    });
    expect(screen.getByText("Includes 1 file")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Share with your team" })).toBeEnabled();
  });

  it("says so when the file list fails, and still lets the owner share", async () => {
    const props = renderDialog({
      conversation: inTeamProject,
      project: teamProject,
      loadOutputs: vi.fn(async () => {
        throw new Error("boom");
      }),
    });
    await waitFor(() =>
      expect(screen.getByTestId("share-file-line")).toHaveTextContent(
        "Couldn’t list this chat’s files. Sharing shares the files it presented; you can adjust them in Sources afterwards.",
      ),
    );
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Share with your team" }));
    });
    expect(props.onShareWithTeam).toHaveBeenCalledWith(
      expect.objectContaining({ id: "c1" }),
      undefined,
    );
  });
});

describe("ShareDialog — other team's project", () => {
  it("says so and offers the move into the caller's own team project", () => {
    renderDialog({
      conversation: inTeamProject,
      project: project({ team_id: "Reklaim Ops" }),
      teamSharedProjects: [project({ id: "p2", name: "Bento", team_id: "Elcano" })],
    });
    expect(teamBlock()).toHaveTextContent(
      "Knowertech is shared with Reklaim Ops, and you’re not in that team.",
    );
    expect(screen.getByRole("button", { name: "Move and share" })).toBeEnabled();
  });

  // One message with the project and the team in it, not pieces around two
  // chips that Spanish and Portuguese could not reorder (QA #2102).
  it.each([
    ["en", "Knowertech is shared with Reklaim Ops, and you’re not in that team. To share this chat with your team, move it to a project shared with your team."],
    ["es", "Knowertech se comparte con Reklaim Ops, y no perteneces a ese equipo. Para compartir este chat con tu equipo, muévelo a un proyecto compartido con él."],
    ["pt", "Knowertech é compartilhado com Reklaim Ops, e não pertence a essa equipe. Para compartilhar este chat com a sua equipe, mova-o para um projeto compartilhado com ela."],
  ])("says so in one sentence, in %s", async (language, sentence) => {
    window.history.replaceState(null, "", `/?lang=${language}`);
    vi.resetModules();
    try {
      const { ShareDialog: Localized } = await import("./ShareDialog");
      const { ChatToastProvider: Toasts } = await import("./ChatToasts");
      render(
        <Toasts>
          <Localized
            {...dialogProps({
              conversation: inTeamProject,
              project: project({ team_id: "Reklaim Ops" }),
              teamSharedProjects: [project({ id: "p2", name: "Bento", team_id: "Elcano" })],
            })}
          />
        </Toasts>,
      );
      expect(teamBlock()).toHaveTextContent(sentence);
    } finally {
      window.history.replaceState(null, "", "/");
      vi.resetModules();
    }
  });
});

describe("ShareDialog — the public link row", () => {
  it("is collapsed by default and creating a link is a deliberate click", () => {
    const props = renderDialog();
    const toggle = screen.getByRole("button", { name: /Share outside your team/ });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(toggle).toHaveTextContent("Public link. Transcript only, never files.");
    expect(screen.queryByRole("button", { name: "Create public link" })).toBeNull();
    fireEvent.click(toggle);
    fireEvent.click(screen.getByRole("button", { name: "Create public link" }));
    expect(props.onCreateLink).toHaveBeenCalled();
  });

  it("keeps the two-step revoke", () => {
    const props = renderDialog({ conversation: conversation({ share_token: "tok" }) });
    fireEvent.click(screen.getByRole("button", { name: "Stop the public link" }));
    expect(
      screen.getByText("Anyone holding the link loses access at once."),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Keep the link" }));
    expect(props.onStopLink).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Stop the public link" }));
    fireEvent.click(screen.getByRole("button", { name: "Stop the public link" }));
    expect(props.onStopLink).toHaveBeenCalled();
  });

  it("copies the public link", () => {
    const props = renderDialog({ conversation: conversation({ share_token: "tok" }) });
    fireEvent.click(screen.getByRole("button", { name: "Copy link" }));
    expect(props.onCopyLink).toHaveBeenCalledWith("https://fleet.example/shared/tok");
  });

  it("disables Create while a request is in flight", () => {
    renderDialog({ busy: true });
    fireEvent.click(screen.getByRole("button", { name: /Share outside your team/ }));
    expect(screen.getByRole("button", { name: "Creating…" })).toBeDisabled();
  });
});

describe("ChatShareControls — the chat header entry point", () => {
  it("shows Only you, and both chip and Share open the dialog", () => {
    const onOpen = vi.fn();
    render(<ChatShareControls conversation={{}} team="Elcano" onOpen={onOpen} />);
    const chip = screen.getByRole("button", { name: "Only you — open sharing" });
    fireEvent.click(chip);
    fireEvent.click(screen.getByRole("button", { name: "Share" }));
    expect(onOpen).toHaveBeenCalledTimes(2);
  });

  it("shows Shared with your team when shared, and Public link for a link", () => {
    const { rerender } = render(
      <ChatShareControls conversation={{ team_visible: true }} team="Elcano" onOpen={() => {}} />,
    );
    expect(
      screen.getByRole("button", { name: "Shared with your team — open sharing" }),
    ).toBeInTheDocument();
    rerender(
      <ChatShareControls conversation={{ share_token: "t" }} team="Elcano" onOpen={() => {}} />,
    );
    expect(
      screen.getByRole("button", { name: "Public link — open sharing" }),
    ).toBeInTheDocument();
  });

  it("falls back to 'your team' rather than guessing a name", async () => {
    render(<ChatShareControls conversation={{ team_visible: true }} onOpen={() => {}} />);
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Shared with your team — open sharing" }),
      ).toBeInTheDocument(),
    );
  });

  it("shows Multiplayer when multiplayer mode is active", () => {
    render(
      <ChatShareControls
        conversation={{ multiplayer: true, team_visible: true }}
        team="Reklaim"
        onOpen={() => {}}
      />,
    );
    expect(
      screen.getByRole("button", { name: "Multiplayer — open sharing" }),
    ).toBeInTheDocument();
  });
});

describe("ShareDialog — Multiplayer mode", () => {
  it("renders the Multiplayer mode section and allows adding/removing participants", async () => {
    const fetchMock = vi.fn(async (_url: string, init?: RequestInit) => {
      if (!init || !init.method || init.method === "GET") {
        return {
          ok: true,
          json: async () => ({
            multiplayer: true,
            team_visible: true,
            participants: [],
            excluded: [],
            roster: ["alice@reklaim.com", "bob@reklaim.com"],
            owner_email: "alice@reklaim.com",
            is_owner: true,
          }),
        };
      }
      const body = JSON.parse(String(init.body ?? "{}"));
      return {
        ok: true,
        json: async () => ({
          multiplayer: body.multiplayer ?? true,
          team_visible: true,
          participants: body.add ?? [],
          excluded: body.remove ?? [],
          roster: ["alice@reklaim.com", "bob@reklaim.com", ...(body.add ?? [])],
          owner_email: "alice@reklaim.com",
          is_owner: true,
        }),
      };
    });
    vi.stubGlobal("fetch", fetchMock);
    try {
      const onMultiplayerChange = vi.fn();
      renderDialog({
        conversation: conversation({ multiplayer: true, team_visible: true }),
        onMultiplayerChange,
      });
      const mpBlock = screen.getByTestId("share-multiplayer-block");
      expect(mpBlock).toBeInTheDocument();
      expect(await within(mpBlock).findByText("bob@reklaim.com")).toBeInTheDocument();

      // Remove bob@reklaim.com
      await act(async () => {
        fireEvent.click(within(mpBlock).getByRole("button", { name: "Remove" }));
      });
      expect(onMultiplayerChange).toHaveBeenCalledWith(
        "c1",
        expect.objectContaining({
          excluded: ["bob@reklaim.com"],
        }),
      );
    } finally {
      vi.unstubAllGlobals();
    }
  });
});

describe("ShareDialog — someone removed from a team-shared Multiplayer chat (QA #2101)", () => {
  const CAN_READ = "multiplayer-removed-can-read";
  const open = async (over: { team_visible: boolean; excluded: string[] }) => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => ({
        ok: true,
        json: async () => ({
          multiplayer: true,
          team_visible: over.team_visible,
          participants: [],
          excluded: over.excluded,
          roster: ["alice@reklaim.com", "carol@reklaim.com"],
          owner_email: "alice@reklaim.com",
          is_owner: true,
        }),
      })),
    );
    renderDialog({ conversation: conversation({ multiplayer: true, team_visible: over.team_visible }) });
    await within(screen.getByTestId("share-multiplayer-block")).findByText("carol@reklaim.com");
  };
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("tells the owner they can still read it, and what ends that", async () => {
    await open({ team_visible: true, excluded: ["bob@reklaim.com"] });
    expect(screen.getByTestId(CAN_READ)).toHaveTextContent(/can still read this chat.*choose Stop sharing/);
  });

  it("says nothing when nobody was removed, or the team cannot read it", async () => {
    await open({ team_visible: true, excluded: [] });
    expect(screen.queryByTestId(CAN_READ)).toBeNull();
    cleanup();
    await open({ team_visible: false, excluded: ["bob@reklaim.com"] });
    expect(screen.queryByTestId(CAN_READ)).toBeNull();
  });
});

describe("ShareDialog — Multiplayer mode on a Lockdown chat", () => {
  const mpGet = (multiplayer: boolean) =>
    vi.fn(async () => ({
      ok: true,
      json: async () => ({
        multiplayer,
        team_visible: false,
        participants: ["bob@reklaim.com"],
        excluded: ["carol@reklaim.com"],
        roster: ["alice@reklaim.com", "bob@reklaim.com"],
        owner_email: "alice@reklaim.com",
        is_owner: true,
      }),
    }));

  // A chat from before the server's Lockdown-only switch can already be in
  // Multiplayer mode: its owner must still be able to turn it off and remove
  // people, and is offered nothing that lets more people in.
  it("keeps Turn off and Remove on a Lockdown chat already in Multiplayer mode, and offers no way in", async () => {
    vi.stubGlobal("fetch", mpGet(true));
    try {
      renderDialog({ conversation: conversation({ multiplayer: true, lockdown: true }) });
      const mpBlock = screen.getByTestId("share-multiplayer-block");
      expect(within(mpBlock).getByTestId("multiplayer-toggle-btn").textContent).toBe("Turn off");
      expect(await within(mpBlock).findByRole("button", { name: "Remove" })).toBeInTheDocument();
      expect(within(mpBlock).queryByRole("textbox", { name: "Add person by email" })).toBeNull();
      expect(within(mpBlock).queryByRole("button", { name: "Add back" })).toBeNull();
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("offers no Multiplayer mode on a Lockdown chat that is not in it", async () => {
    vi.stubGlobal("fetch", mpGet(false));
    try {
      renderDialog({ conversation: conversation({ multiplayer: false, lockdown: true }) });
      expect(screen.queryByTestId("share-multiplayer-block")).toBeNull();
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
