import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import {
  decideMoveConfirm,
  MoveChatConfirmDialog,
  SharedChatLossConfirmDialog,
} from "./MoveChatConfirmDialog";

// The rail's re-filing confirmations (finding #13), and since the sharing
// decisions #25–#30 every way a SHARED chat loses its audience: move to a
// project its team can't see (B35), remove from project (B32), delete (B33),
// archive (B34). Each names the team and quotes the shared-file count from
// GET /conversations/{id}/outputs → shared_count. A private chat keeps
// today's confirm (or none).

const teamShared = { id: "p2", name: "test 2", teamShared: true, team: "Testing" };
const personal = { id: "p1", name: "test 1 - personal", teamShared: false };

function stubOutputs(shared_count: number | "fail") {
  const fetchMock = vi.fn(async () =>
    shared_count === "fail"
      ? new Response("nope", { status: 500 })
      : new Response(
          JSON.stringify({ outputs: [], total: shared_count, shared_count, team_visible: true }),
          { status: 200 },
        ),
  );
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("decideMoveConfirm", () => {
  const chat = { id: "c1", title: "Q3 CPA", team_visible: true, project_id: "p2" };

  it("confirms unsharing when a team-shared chat moves into a personal project (B35)", () => {
    expect(
      decideMoveConfirm({
        conversation: chat,
        projectID: "p1",
        target: personal,
        sourceTeam: "Testing",
        team: "Testing",
      }),
    ).toEqual({
      kind: "unshare-move",
      targetProjectName: "test 1 - personal",
      team: "Testing",
      conversationId: "c1",
      chatTitle: "Q3 CPA",
    });
  });

  it("confirms unsharing when a team-shared chat leaves its project altogether (B32)", () => {
    expect(
      decideMoveConfirm({ conversation: chat, projectID: "", target: null, team: "Testing" }),
    ).toEqual({
      kind: "unshare-unfile",
      team: "Testing",
      conversationId: "c1",
      chatTitle: "Q3 CPA",
    });
  });

  it("does not confirm a move between two projects shared with the same team", () => {
    expect(
      decideMoveConfirm({
        conversation: { ...chat, project_id: "p3" },
        projectID: "p2",
        target: teamShared,
        sourceTeam: "Testing",
      }),
    ).toBeNull();
  });

  it("confirms a move into a project shared with a DIFFERENT team — it unshares", () => {
    expect(
      decideMoveConfirm({
        conversation: { ...chat, project_id: "p3" },
        projectID: "p2",
        target: teamShared,
        sourceTeam: "Other",
        team: "Other",
      })?.kind,
    ).toBe("unshare-move");
  });

  it("confirms unfiling a chat that is not team-shared, with today's confirm", () => {
    expect(
      decideMoveConfirm({ conversation: { project_id: "p1" }, projectID: "", target: null }),
    ).toEqual({ kind: "unfile" });
  });

  it("does not confirm filing an unfiled chat, or a move into its own project", () => {
    expect(
      decideMoveConfirm({ conversation: {}, projectID: "p1", target: personal }),
    ).toBeNull();
    expect(
      decideMoveConfirm({ conversation: chat, projectID: "p2", target: teamShared }),
    ).toBeNull();
  });

  // A Multiplayer chat keeps Multiplayer through a move only into a project
  // shared with its team (store.setConversationProject); one not shared with
  // a team (its owner has none) loses it on every move, and its participants
  // lose access (QA #2102).
  it("confirms every move of a Multiplayer chat that is not shared with a team", () => {
    const room = { id: "c1", title: "Room", multiplayer: true, project_id: "p0" };
    expect(decideMoveConfirm({ conversation: room, projectID: "p1", target: personal })).toEqual({
      kind: "unshare-move",
      targetProjectName: "test 1 - personal",
      team: undefined,
      conversationId: "c1",
      chatTitle: "Room",
      multiplayerOnly: true,
    });
    expect(decideMoveConfirm({ conversation: room, projectID: "p2", target: teamShared })).toMatchObject({
      kind: "unshare-move",
      multiplayerOnly: true,
    });
    expect(decideMoveConfirm({ conversation: room, projectID: "" })).toMatchObject({
      kind: "unshare-unfile",
      multiplayerOnly: true,
    });
    // Filing an unfiled one ends it too.
    expect(decideMoveConfirm({ conversation: { ...room, project_id: undefined }, projectID: "p1", target: personal })).toMatchObject({
      kind: "unshare-move",
      multiplayerOnly: true,
    });
    // A team-shared Multiplayer chat follows the team rule: kept between two
    // projects of its team.
    expect(
      decideMoveConfirm({
        conversation: { ...room, team_visible: true },
        projectID: "p2",
        target: teamShared,
        sourceTeam: "Testing",
      }),
    ).toBeNull();
  });

  it("treats a destination the local list hasn't loaded as not team-shared", () => {
    expect(
      decideMoveConfirm({ conversation: { team_visible: true }, projectID: "p9", target: null }),
    ).toEqual({ kind: "unshare-move", targetProjectName: "another project", team: undefined });
  });
});

describe("MoveChatConfirmDialog", () => {
  const noop = () => {};

  it("B35: names the project, the team and the shared-file count", async () => {
    const fetchMock = stubOutputs(3);
    const onConfirm = vi.fn();
    render(
      <MoveChatConfirmDialog
        confirm={{
          kind: "unshare-move",
          targetProjectName: "Bento",
          team: "Elcano",
          conversationId: "c1",
          chatTitle: "Q3 CPA by domain",
        }}
        onCancel={noop}
        onConfirm={onConfirm}
        onPinAndConfirm={noop}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "Move to Bento?" });
    await waitFor(() =>
      expect(dialog).toHaveTextContent(
        "Bento isn’t shared with Elcano, so “Q3 CPA by domain” will stop being shared, along with 3 shared files. Teammates lose access, but their branches keep their copies.",
      ),
    );
    expect(fetchMock).toHaveBeenCalledWith("/api/conversations/c1/outputs", expect.anything());
    // Nothing promises expiry here, so there is nothing to pin.
    expect(screen.queryByRole("button", { name: /pin it/i })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Move and stop sharing" }));
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("says “1 shared file” in the singular and drops the clause for 0", async () => {
    stubOutputs(1);
    const { unmount } = render(
      <MoveChatConfirmDialog
        confirm={{ kind: "unshare-move", targetProjectName: "Bento", team: "Elcano", conversationId: "c1", chatTitle: "Q3" }}
        onCancel={noop}
        onConfirm={noop}
        onPinAndConfirm={noop}
      />,
    );
    await waitFor(() =>
      expect(screen.getByRole("dialog")).toHaveTextContent("along with 1 shared file."),
    );
    unmount();
    stubOutputs(0);
    render(
      <MoveChatConfirmDialog
        confirm={{ kind: "unshare-move", targetProjectName: "Bento", team: "Elcano", conversationId: "c2", chatTitle: "Q3" }}
        onCancel={noop}
        onConfirm={noop}
        onPinAndConfirm={noop}
      />,
    );
    await waitFor(() =>
      expect(screen.getByRole("dialog")).toHaveTextContent(
        "“Q3” will stop being shared. Teammates lose access",
      ),
    );
  });

  it("never quotes a count it couldn't read", async () => {
    stubOutputs("fail");
    render(
      <MoveChatConfirmDialog
        confirm={{ kind: "unshare-move", targetProjectName: "Bento", team: "Elcano", conversationId: "c1", chatTitle: "Q3" }}
        onCancel={noop}
        onConfirm={noop}
        onPinAndConfirm={noop}
      />,
    );
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Move and stop sharing" })).toBeEnabled(),
    );
    expect(screen.getByRole("dialog")).toHaveTextContent("along with shared files.");
    expect(screen.getByRole("dialog")).not.toHaveTextContent(/\d shared file/);
  });

  it("B32: today's remove copy plus the team and the count, with Remove and Pin it and remove", async () => {
    stubOutputs(3);
    const onConfirm = vi.fn();
    const onPinAndConfirm = vi.fn();
    render(
      <MoveChatConfirmDialog
        confirm={{ kind: "unshare-unfile", team: "Elcano", conversationId: "c1", chatTitle: "Q3 CPA by domain" }}
        onCancel={noop}
        onConfirm={onConfirm}
        onPinAndConfirm={onPinAndConfirm}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "Remove from project?" });
    await waitFor(() =>
      expect(dialog).toHaveTextContent(
        "“Q3 CPA by domain” will become temporary and expire unless pinned. It also stops being shared with Elcano, along with 3 shared files.",
      ),
    );
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Pin it and remove" })).toBeEnabled(),
    );
    fireEvent.click(screen.getByRole("button", { name: "Pin it and remove" }));
    expect(onPinAndConfirm).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("B32: holds BOTH Remove and Pin it and remove until the count settles", async () => {
    let release: (() => void) | undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => {
        await gate;
        return new Response("nope", { status: 500 });
      }),
    );
    const onConfirm = vi.fn();
    const onPinAndConfirm = vi.fn();
    render(
      <MoveChatConfirmDialog
        confirm={{ kind: "unshare-unfile", team: "Elcano", conversationId: "c1" }}
        onCancel={noop}
        onConfirm={onConfirm}
        onPinAndConfirm={onPinAndConfirm}
      />,
    );
    const remove = screen.getByRole("button", { name: "Remove" });
    // The same held server also holds the running-replies read, which the
    // primary button names while it waits.
    const pin = screen.getByRole("button", { name: "Checking…" });
    expect(remove).toBeDisabled();
    expect(pin).toBeDisabled();
    fireEvent.click(remove);
    fireEvent.click(pin);
    expect(onConfirm).not.toHaveBeenCalled();
    expect(onPinAndConfirm).not.toHaveBeenCalled();
    // A failed count settles too: unnumbered copy, both actions available.
    release?.();
    await waitFor(() => expect(screen.getByRole("button", { name: "Remove" })).toBeEnabled());
    expect(screen.getByRole("dialog")).toHaveTextContent("along with shared files.");
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("names the audience 'your team' when no team name is known", () => {
    stubOutputs(0);
    render(
      <MoveChatConfirmDialog
        confirm={{ kind: "unshare-unfile", conversationId: "c1" }}
        onCancel={noop}
        onConfirm={noop}
        onPinAndConfirm={noop}
      />,
    );
    expect(screen.getByRole("dialog")).toHaveTextContent(/stops being shared with your team/);
  });

  it("keeps the private remove-from-project copy and reads no counts", () => {
    const fetchMock = stubOutputs(3);
    const onConfirm = vi.fn();
    const onPinAndConfirm = vi.fn();
    render(
      <MoveChatConfirmDialog
        confirm={{ kind: "unfile" }}
        onCancel={noop}
        onConfirm={onConfirm}
        onPinAndConfirm={onPinAndConfirm}
      />,
    );
    expect(screen.getByRole("dialog")).toHaveTextContent(
      /This chat will become temporary and expire unless pinned\. Remove it from the project\?/,
    );
    expect(fetchMock).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Pin it and remove" }));
    expect(onPinAndConfirm).toHaveBeenCalledTimes(1);
    expect(onConfirm).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Remove from project" }));
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("cancels from the button and from the scrim", () => {
    const onCancel = vi.fn();
    render(
      <MoveChatConfirmDialog
        confirm={{ kind: "unfile" }}
        onCancel={onCancel}
        onConfirm={noop}
        onPinAndConfirm={noop}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(
      screen.getByRole("button", { name: "Cancel removing this chat from the project" }),
    );
    expect(onCancel).toHaveBeenCalledTimes(2);
  });
});

describe("MoveChatConfirmDialog for a Multiplayer chat not shared with a team", () => {
  const STOPS_ANA = "This chat is still replying to ana@example.com, and that reply stops when they lose access.";
  function stubRunning() {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) =>
      String(input) === "/api/conversations/inflight"
        ? new Response(JSON.stringify({ conversations: [{ id: "c1", started_by: "ana@example.com" }] }), { status: 200 })
        : new Response("unexpected", { status: 500 }),
    );
    vi.stubGlobal("fetch", fetchMock);
    return fetchMock;
  }
  const describedText = (dialog: HTMLElement) =>
    document.getElementById(dialog.getAttribute("aria-describedby") ?? "")?.textContent ?? "";

  for (const [lang, moveCopy, removeCopy] of [
    [
      "en",
      "Moving “Room” turns Multiplayer off, so the people taking part in it lose access to it.",
      "“Room” will become temporary and expire unless pinned. Removing it from the project turns Multiplayer off, so the people taking part in it lose access to it.",
    ],
    [
      "es",
      "Al mover «Room», se desactiva el modo colaborativo, así que las personas que participan en él pierden el acceso.",
      "«Room» pasará a ser temporal y caducará si no se fija. Al quitarlo del proyecto, se desactiva el modo colaborativo, así que las personas que participan en él pierden el acceso.",
    ],
    [
      "pt",
      "Mover «Room» desativa o modo colaborativo, por isso as pessoas que participam nele perdem o acesso.",
      "«Room» passará a ser temporário e expirará se não for fixado. Retirá-lo do projeto desativa o modo colaborativo, por isso as pessoas que participam nele perdem o acesso.",
    ],
  ] as const) {
    it(`says its participants lose access, in ${lang}, and counts no shared files`, async () => {
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      try {
        const { MoveChatConfirmDialog: Localized } = await import("./MoveChatConfirmDialog");
        const fetchMock = stubRunning();
        for (const [kind, copy] of [["unshare-move", moveCopy], ["unshare-unfile", removeCopy]] as const) {
          render(
            <Localized
              confirm={{ kind, targetProjectName: "Bento", conversationId: "c1", chatTitle: "Room", multiplayerOnly: true }}
              ownerEmail="owner@example.com"
              onCancel={() => {}}
              onConfirm={() => {}}
              onPinAndConfirm={() => {}}
            />,
          );
          const dialog = screen.getByRole("dialog");
          await waitFor(() => expect(screen.getByTestId("move-chat-replying")).not.toBeEmptyDOMElement());
          expect(describedText(dialog).startsWith(`${copy} `)).toBe(true);
          cleanup();
        }
        // Only the running-replies read: no team, so no shared files to count.
        expect(fetchMock.mock.calls.map(([input]) => String(input))).toEqual([
          "/api/conversations/inflight",
          "/api/conversations/inflight",
        ]);
      } finally {
        window.history.replaceState(null, "", "/");
        vi.resetModules();
      }
    });
  }

  it("names the participant whose reply stops", async () => {
    stubRunning();
    render(
      <MoveChatConfirmDialog
        confirm={{ kind: "unshare-move", targetProjectName: "Bento", conversationId: "c1", chatTitle: "Room", multiplayerOnly: true }}
        ownerEmail="owner@example.com"
        onCancel={() => {}}
        onConfirm={() => {}}
        onPinAndConfirm={() => {}}
      />,
    );
    expect(await screen.findByText(STOPS_ANA)).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: "Move and stop sharing" })).toBeEnabled();
  });
});

describe("SharedChatLossConfirmDialog", () => {
  it("B33: delete names the team and its shared files", async () => {
    stubOutputs(3);
    const onConfirm = vi.fn();
    render(
      <SharedChatLossConfirmDialog
        kind="delete"
        conversationId="c1"
        chatTitle="Q3 CPA by domain"
        team="Elcano"
        onCancel={() => {}}
        onConfirm={onConfirm}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "Delete “Q3 CPA by domain”?" });
    await waitFor(() =>
      expect(dialog).toHaveTextContent(
        "The chat and its files are deleted. Elcano will lose access to this chat and its 3 shared files. Teammates who branched it keep their copies.",
      ),
    );
    await waitFor(() => expect(screen.getByRole("button", { name: "Delete chat" })).toBeEnabled());
    fireEvent.click(screen.getByRole("button", { name: "Delete chat" }));
    expect(onConfirm).toHaveBeenCalledTimes(1);
    // No patrol or timer: nothing said about them.
    expect(screen.queryByTestId("delete-chat-schedules")).toBeNull();
    expect(screen.getByTestId("delete-chat-replying")).toBeEmptyDOMElement();
  });

  it("delete says the chat's patrols and timers stop (QA #2102)", async () => {
    stubOutputs(0);
    render(
      <SharedChatLossConfirmDialog
        kind="delete"
        conversationId="c1"
        chatTitle="Q3"
        team="Elcano"
        scheduleNote="This also stops its patrol."
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "Delete “Q3”?" });
    await waitFor(() => expect(dialog).toHaveTextContent("Teammates who branched it keep their copies. This also stops its patrol."));
  });

  it("delete says a reply still being written stops, before its patrols (QA #2102)", async () => {
    stubOutputs(0);
    render(
      <SharedChatLossConfirmDialog
        kind="delete"
        conversationId="c1"
        chatTitle="Q3"
        team="Elcano"
        replyNote="This chat is still replying; deleting it stops the reply."
        scheduleNote="This also stops its patrol."
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "Delete “Q3”?" });
    await waitFor(() =>
      expect(dialog).toHaveTextContent(
        "Teammates who branched it keep their copies. This chat is still replying; deleting it stops the reply. This also stops its patrol.",
      ),
    );
  });

  it("B34: archive says it stops sharing and comes back as Only you", async () => {
    stubOutputs(1);
    render(
      <SharedChatLossConfirmDialog
        kind="archive"
        conversationId="c1"
        chatTitle="Q3"
        team="Elcano"
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "Archive “Q3”?" });
    await waitFor(() =>
      expect(dialog).toHaveTextContent(
        "Archiving stops sharing this chat with Elcano, along with its 1 shared file. Teammates who branched it keep their copies. If you unarchive it, it comes back as Only you.",
      ),
    );
    expect(screen.getByRole("button", { name: "Archive chat" })).toBeInTheDocument();
  });

  it("drops the files clause when nothing is shared", async () => {
    stubOutputs(0);
    render(
      <SharedChatLossConfirmDialog
        kind="delete"
        conversationId="c1"
        chatTitle="Q3"
        team="Elcano"
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    await waitFor(() =>
      expect(screen.getByRole("dialog")).toHaveTextContent(
        "Elcano will lose access to this chat. Teammates who branched it",
      ),
    );
  });
});

// Every way the owner ends a Multiplayer chat's sharing also stops a reply a
// participant started (enforceMultiplayerRevocation). Each confirm names that
// participant, from GET /conversations/inflight → started_by, says nothing
// about the owner's own reply (it keeps running), and carries the line in a
// polite live region inside its description, so a screen reader reads it out
// when the answer lands (QA #2102).
describe("a participant's running reply", () => {
  const STOPS_ANA = "This chat is still replying to ana@example.com, and that reply stops when they lose access.";

  function stubServer(startedBy: string, held?: Promise<void>) {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === "/api/conversations/inflight") {
        await held;
        return new Response(JSON.stringify({ conversations: [{ id: "c1", started_by: startedBy }] }), { status: 200 });
      }
      return new Response(JSON.stringify({ outputs: [], total: 0, shared_count: 0, team_visible: true }), { status: 200 });
    });
    vi.stubGlobal("fetch", fetchMock);
    return fetchMock;
  }

  const describedText = (dialog: HTMLElement) =>
    document.getElementById(dialog.getAttribute("aria-describedby") ?? "")?.textContent ?? "";

  for (const kind of ["unshare-move", "unshare-unfile"] as const) {
    it(`${kind}: names the participant whose reply stops, and reads it out`, async () => {
      stubServer("ana@example.com");
      render(
        <MoveChatConfirmDialog
          confirm={{ kind, targetProjectName: "Bento", team: "Elcano", conversationId: "c1", chatTitle: "Q3" }}
          ownerEmail="owner@example.com"
          onCancel={() => {}}
          onConfirm={() => {}}
          onPinAndConfirm={() => {}}
        />,
      );
      const dialog = screen.getByRole("dialog");
      expect(await screen.findByTestId("move-chat-replying")).toHaveTextContent(STOPS_ANA);
      expect(describedText(dialog)).toContain(STOPS_ANA);
      expect(describedText(dialog)).toContain("Elcano");
    });
  }

  it("says nothing about the owner's own reply, which keeps running", async () => {
    const fetchMock = stubServer("owner@example.com");
    render(
      <MoveChatConfirmDialog
        confirm={{ kind: "unshare-move", targetProjectName: "Bento", team: "Elcano", conversationId: "c1", chatTitle: "Q3" }}
        ownerEmail="owner@example.com"
        onCancel={() => {}}
        onConfirm={() => {}}
        onPinAndConfirm={() => {}}
      />,
    );
    await waitFor(() => expect(screen.getByRole("button", { name: "Move and stop sharing" })).toBeEnabled());
    expect(fetchMock).toHaveBeenCalledWith("/api/conversations/inflight", expect.anything());
    expect(screen.getByTestId("move-chat-replying")).toBeEmptyDOMElement();
  });

  it("has the line's live region from the start, says Checking… meanwhile, and fills it when the answer lands", async () => {
    let release: () => void = () => {};
    stubServer("ana@example.com", new Promise<void>((resolve) => {
      release = resolve;
    }));
    render(
      <MoveChatConfirmDialog
        confirm={{ kind: "unshare-move", targetProjectName: "Bento", team: "Elcano", conversationId: "c1", chatTitle: "Q3" }}
        ownerEmail="owner@example.com"
        onCancel={() => {}}
        onConfirm={() => {}}
        onPinAndConfirm={() => {}}
      />,
    );
    const line = screen.getByTestId("move-chat-replying");
    expect(line).toHaveAttribute("aria-live", "polite");
    expect(line).toBeEmptyDOMElement();
    // Long enough for the file count to land: only the reply check holds it.
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(screen.getByRole("button", { name: "Checking…" })).toBeDisabled();
    release();
    await waitFor(() => expect(line).toHaveTextContent(STOPS_ANA));
    expect(screen.getByTestId("move-chat-replying")).toBe(line);
    expect(screen.getByRole("button", { name: "Move and stop sharing" })).toBeEnabled();
  });

  it("archive names the participant whose reply stops, and reads it out", async () => {
    stubServer("ana@example.com");
    render(
      <SharedChatLossConfirmDialog
        kind="archive"
        conversationId="c1"
        chatTitle="Q3"
        team="Elcano"
        replyNote={STOPS_ANA}
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "Archive “Q3”?" });
    expect(screen.getByTestId("archive-chat-replying")).toHaveTextContent(STOPS_ANA);
    await waitFor(() => expect(describedText(dialog)).toContain(`If you unarchive it, it comes back as Only you. ${STOPS_ANA}`));
  });

  it("holds the confirm while the server is asked whether a reply is running", async () => {
    stubServer("ana@example.com");
    const { rerender } = render(
      <SharedChatLossConfirmDialog
        kind="delete"
        conversationId="c1"
        chatTitle="Q3"
        team="Elcano"
        checking
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    // Long enough for the file count to land: only the reply check holds
    // it, and the button says so.
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(screen.getByRole("button", { name: "Checking…" })).toBeDisabled();
    expect(screen.getByTestId("delete-chat-replying")).toHaveAttribute("aria-live", "polite");
    rerender(
      <SharedChatLossConfirmDialog
        kind="delete"
        conversationId="c1"
        chatTitle="Q3"
        team="Elcano"
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    await waitFor(() => expect(screen.getByRole("button", { name: "Delete chat" })).toBeEnabled());
  });

  // A Multiplayer chat whose owner has no team is not shared with one:
  // archiving it turns Multiplayer off, so its participants lose access.
  for (const [lang, copy, line] of [
    [
      "en",
      "Archiving turns Multiplayer off, so the people taking part in this chat lose access to it. If you unarchive it, it comes back as Only you.",
      STOPS_ANA,
    ],
    [
      "es",
      "Al archivar, se desactiva el modo colaborativo, así que las personas que participan en este chat pierden el acceso. Si lo desarchivas, volverá a ser Solo tú.",
      "Este chat aún está respondiendo a ana@example.com; esa respuesta se detiene cuando esa persona pierda el acceso.",
    ],
    [
      "pt",
      "Arquivar desativa o modo colaborativo, por isso as pessoas que participam neste chat perdem o acesso. Se o desarquivar, volta a ser Apenas para si.",
      "Este chat ainda está a responder a ana@example.com; essa resposta é interrompida quando essa pessoa perder o acesso.",
    ],
  ] as const) {
    it(`archive of a Multiplayer chat with no team names its participants, in ${lang}`, async () => {
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      try {
        const { SharedChatLossConfirmDialog: Localized } = await import("./MoveChatConfirmDialog");
        const { participantReplyStopsText } = await import("./runningReplies");
        const fetchMock = stubServer("ana@example.com");
        render(
          <Localized
            kind="archive"
            conversationId="c1"
            chatTitle="Q3"
            multiplayerOnly
            replyNote={participantReplyStopsText("ana@example.com")}
            onCancel={() => {}}
            onConfirm={() => {}}
          />,
        );
        const dialog = screen.getByRole("dialog");
        expect(describedText(dialog)).toBe(`${copy} ${line}`);
        // No team, so no team-shared files to count.
        expect(fetchMock).not.toHaveBeenCalled();
      } finally {
        window.history.replaceState(null, "", "/");
        vi.resetModules();
      }
    });
  }
});
