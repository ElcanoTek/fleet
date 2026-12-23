import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import type { MemoryProject } from "@/app/shared/memories/MemoryDestination";
import { MemoryProposalGroup } from "./MemoryProposalGroup";
import type { MemoryProposal } from "./history";

type Call = { url: string; method: string; body?: unknown };
type Reply = (call: Call) => Response | Promise<Response>;

let calls: Call[];
const saved = vi.fn();
const assign = vi.fn();

function backend(reply: Reply = () => Response.json({ memory: {}, supersede: "none" })) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const call = {
        url: String(input),
        method: init?.method ?? "GET",
        body: init?.body ? JSON.parse(String(init.body)) : undefined,
      };
      calls.push(call);
      return reply(call);
    }),
  );
}

beforeEach(() => {
  calls = [];
  vi.stubGlobal("location", { ...window.location, assign });
  backend();
});

afterEach(() => {
  cleanup();
  saved.mockReset();
  assign.mockReset();
  vi.unstubAllGlobals();
});

const proposal = (id: string, over: Partial<MemoryProposal> = {}): MemoryProposal => ({
  id,
  content: `memory ${id}`,
  kind: "preference",
  status: "pending",
  ...over,
});
const team: MemoryProject = { id: "p1", name: "Quant", teamShared: true };

// The group over a transcript that keeps the answers, as ChatTranscript does.
function Harness({ initial, ...props }: {
  initial: MemoryProposal[];
  project?: MemoryProject | null;
  teamProjects?: MemoryProject[];
  inTeam?: boolean;
  teamChatsByDefault?: boolean;
}) {
  const [proposals, setProposals] = useState(initial);
  return (
    <MemoryProposalGroup
      proposals={proposals}
      {...props}
      onResolved={(ids, outcome) =>
        setProposals((cur) => cur.map((p) => (ids.includes(p.id) ? { ...p, ...outcome } : p)))
      }
      onSaved={saved}
    />
  );
}

const press = (name: string) => fireEvent.click(screen.getByRole("button", { name }));
const row = (text: string) => screen.getByText(text).closest<HTMLElement>("[data-testid='memory-proposal-row']")!;
const accepted = () => calls.filter((c) => c.url.endsWith("/accept")).map((c) => c.url.split("/")[3]);

describe("one suggestion", () => {
  it("is a row with Save and Skip, no extra click and no bulk buttons", async () => {
    render(<Harness initial={[proposal("a")]} />);
    expect(screen.getByText("memory a")).toBeInTheDocument();
    expect(screen.getByText("preference")).toBeInTheDocument();
    for (const name of ["Review", "Save all", "Dismiss all"]) expect(screen.queryByRole("button", { name })).toBeNull();
    expect(screen.queryByRole("group", { name: "Where to save this memory" })).toBeNull();

    press("Save");
    expect(await screen.findByText("Saved to memories.")).toBeInTheDocument();
    expect(calls).toEqual([{ url: "/api/memories/a/accept", method: "POST", body: { team_chats: false } }]);
    expect(saved).toHaveBeenCalledTimes(1);
  });

  it("is dismissed by Skip", async () => {
    backend(() => new Response(null, { status: 204 }));
    render(<Harness initial={[proposal("a")]} />);
    press("Skip");
    expect(await screen.findByText("Dismissed.")).toBeInTheDocument();
    expect(calls).toEqual([{ url: "/api/memories/a", method: "DELETE", body: undefined }]);
  });

  it("is sent once by a double press", async () => {
    render(<Harness initial={[proposal("a")]} />);
    const save = screen.getByRole("button", { name: "Save" });
    fireEvent.click(save);
    fireEvent.click(save);
    await screen.findByText("Saved to memories.");
    expect(calls).toHaveLength(1);
  });

  it.each([
    ["retired", /Replaced the older fact/],
    ["target_pinned", /older fact is pinned/],
    ["target_changed", /edited since/],
  ])("shows what it replaces and, once saved, what became of it (%s)", async (supersede, note) => {
    backend(() => Response.json({ memory: {}, supersede }));
    render(<Harness initial={[proposal("a", { supersedesContent: "office is in Boston" })]} />);
    expect(screen.getByText(/Replaces:/)).toBeInTheDocument();
    expect(screen.getByText("office is in Boston")).toHaveClass("line-through");
    press("Save");
    expect(await screen.findByText(note)).toBeInTheDocument();
  });
});

describe("several suggestions", () => {
  const three = [proposal("a"), proposal("b", { supersedesContent: "older b" }), proposal("c")];

  it("start as a bar that opens into rows; Save all shows only then", () => {
    render(<Harness initial={three} />);
    expect(screen.getByText("3 memory suggestions")).toBeInTheDocument();
    expect(screen.queryByText("memory a")).toBeNull();
    expect(screen.queryByRole("button", { name: "Save all" })).toBeNull();
    expect(screen.getByRole("button", { name: "Review" })).toHaveAttribute("aria-expanded", "false");

    press("Review");
    expect(screen.getAllByTestId("memory-proposal-row")).toHaveLength(3);
    expect(screen.getByRole("button", { name: "Save all" })).toBeInTheDocument();
    press("Hide");
    expect(screen.queryByText("memory a")).toBeNull();
  });

  it("Save all leaves the one that replaces a memory for its own click", async () => {
    render(<Harness initial={three} />);
    press("Review");
    press("Save all");
    await waitFor(() => expect(saved).toHaveBeenCalledTimes(1));
    expect(accepted()).toEqual(["a", "c"]);
    expect(screen.getByText("1 memory suggestion")).toBeInTheDocument();
    expect(within(row("memory b")).getByText("older b")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Save all" })).toBeNull();

    fireEvent.click(within(row("memory b")).getByRole("button", { name: "Save" }));
    expect(await screen.findByText("3 saved")).toBeInTheDocument();
  });

  it("offers no Save all when only one could be saved with it", () => {
    render(<Harness initial={three.slice(0, 2)} />);
    press("Review");
    expect(screen.queryByRole("button", { name: "Save all" })).toBeNull();
  });

  it("keeps a failed save pending with its own error, beside those that were saved", async () => {
    backend((c) => (c.url.includes("/b/") ? new Response("", { status: 500 }) : Response.json({ supersede: "none" })));
    render(<Harness initial={[proposal("a"), proposal("b"), proposal("c")]} />);
    press("Review");
    press("Save all");
    await waitFor(() => expect(accepted()).toEqual(["a", "b", "c"]));
    expect(await within(row("memory b")).findByRole("alert")).toHaveTextContent("Couldn't save this memory (HTTP 500).");
    expect(screen.getByText("1 memory suggestion")).toBeInTheDocument();
    expect(screen.queryByTestId("memory-proposals-settled")).toBeNull();
    expect(within(row("memory b")).getByRole("button", { name: "Save" })).toBeEnabled();
  });

  it("folds to one line once all are answered", async () => {
    render(<Harness initial={[proposal("a"), proposal("b")]} />);
    press("Review");
    fireEvent.click(within(row("memory a")).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.getAllByTestId("memory-proposal-row")).toHaveLength(1));
    press("Skip");
    expect(await screen.findByTestId("memory-proposals-settled")).toHaveTextContent("1 saved, 1 dismissed");
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("Dismiss all sends the pending ones in one request", async () => {
    backend(() => Response.json({ dismissed: 2 }));
    render(<Harness initial={[proposal("a"), proposal("b"), proposal("c", { status: "saved" })]} />);
    press("Dismiss all");
    expect(await screen.findByTestId("memory-proposals-settled")).toHaveTextContent("1 saved, 2 dismissed");
    expect(calls).toEqual([{ url: "/api/memories/proposals/dismiss", method: "POST", body: { ids: ["a", "b"] } }]);
  });

  it("keeps them all when Dismiss all fails", async () => {
    backend(() => new Response("", { status: 503 }));
    render(<Harness initial={[proposal("a"), proposal("b")]} />);
    press("Dismiss all");
    expect(await screen.findByRole("alert")).toHaveTextContent("Couldn't dismiss these suggestions (HTTP 503).");
    expect(screen.getByText("2 memory suggestions")).toBeInTheDocument();
  });
});

describe("an expired session", () => {
  const expired = () => backend(() => Response.json({ error: "Unauthorized" }, { status: 401 }));

  it.each(["Save", "Skip"])("sends %s to sign-in and keeps the suggestion pending", async (button) => {
    expired();
    render(<Harness initial={[proposal("a")]} />);
    press(button);
    await waitFor(() => expect(assign).toHaveBeenCalledWith("/login"));
    expect(await screen.findByText(/sign-in expired/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: button })).toBeInTheDocument();
    expect(saved).not.toHaveBeenCalled();
  });

  it("stops Save all at the first refusal", async () => {
    expired();
    render(<Harness initial={[proposal("a"), proposal("b")]} />);
    press("Review");
    press("Save all");
    expect(await screen.findByText(/sign-in expired/)).toBeInTheDocument();
    expect(calls).toHaveLength(1);
    expect(screen.getByText("2 memory suggestions")).toBeInTheDocument();
  });

  it("sends Dismiss all to sign-in", async () => {
    expired();
    render(<Harness initial={[proposal("a"), proposal("b")]} />);
    press("Dismiss all");
    await waitFor(() => expect(assign).toHaveBeenCalledWith("/login"));
    expect(screen.getByText("2 memory suggestions")).toBeInTheDocument();
  });
});

it("says the server could not be reached, and stays pending", async () => {
  backend(() => Promise.reject(new TypeError("offline")));
  render(<Harness initial={[proposal("a")]} />);
  press("Save");
  expect(await screen.findByRole("alert")).toHaveTextContent(/nothing was saved or dismissed/);
});

// Item D1, docs/TEAM-SHARING.md "Capturing one": in a team-shared project Team
// learnings is preselected; in any other, My memory. One click flips it.
describe("the destination", () => {
  const pressed = (name: string) => expect(screen.getByRole("button", { name })).toHaveAttribute("aria-pressed", "true");

  it("is Team learnings in a team-shared project, and the project id goes with the save", async () => {
    render(<Harness initial={[proposal("a")]} project={team} />);
    pressed("Team learnings");
    expect(screen.getByText("everyone in Quant")).toBeInTheDocument();
    press("Save");
    expect(await screen.findByText("Saved to Quant’s team learnings.")).toBeInTheDocument();
    expect(calls[0].body).toEqual({ project_id: "p1" });
  });

  it("is chosen once for all of them", async () => {
    render(<Harness initial={[proposal("a"), proposal("b")]} project={team} />);
    expect(screen.queryByRole("group", { name: "Where to save this memory" })).toBeNull();
    press("Review");
    expect(screen.getAllByRole("group", { name: "Where to save this memory" })).toHaveLength(1);
    press("My memory");
    press("Save all");
    await screen.findByText("2 saved");
    expect(calls.map((c) => c.body)).toEqual([{ team_chats: false }, { team_chats: false }]);
  });

  it("is My memory in a personal project", () => {
    render(<Harness initial={[proposal("a")]} project={{ ...team, teamShared: false }} />);
    pressed("My memory");
  });

  it("follows a project that loads late, but never over a choice already made", () => {
    const { rerender } = render(<Harness initial={[proposal("a")]} />);
    rerender(<Harness initial={[proposal("a")]} project={team} />);
    pressed("Team learnings");
    press("My memory");
    rerender(<Harness initial={[proposal("a")]} project={{ ...team, teamShared: false }} />);
    rerender(<Harness initial={[proposal("a")]} project={team} />);
    pressed("My memory");
  });

  it("explains a 404 from the team, and keeps the suggestion", async () => {
    backend(() => new Response("not found", { status: 404 }));
    render(<Harness initial={[proposal("a")]} project={team} />);
    press("Save");
    expect(await screen.findByRole("alert")).toHaveTextContent(/no longer be a member/);
    expect(screen.getByRole("button", { name: "Save" })).toBeInTheDocument();
  });
});

describe("team chats", () => {
  const box = () => screen.queryByRole("checkbox", { name: "Use in team chats" });
  const bodies = () => calls.map((c) => c.body);

  it("are not offered to a user in no team", () => {
    render(<Harness initial={[proposal("a")]} />);
    expect(box()).toBeNull();
  });

  it("start unticked for a suggestion from a chat only the user can read", async () => {
    render(<Harness initial={[proposal("a")]} inTeam />);
    expect(box()).not.toBeChecked();
    press("Save");
    expect(await screen.findByText("Saved to memories.")).toBeInTheDocument();
    expect(bodies()).toEqual([{ team_chats: false }]);
  });

  it("start ticked for one from a team chat, and say so once saved", async () => {
    render(<Harness initial={[proposal("a", { teamChats: true })]} inTeam />);
    expect(box()).toBeChecked();
    press("Save");
    expect(await screen.findByText("Saved to memories, for team chats too.")).toBeInTheDocument();
    expect(bodies()).toEqual([{ team_chats: true }]);
  });

  it("can be unticked, and then the memory stays out of them", async () => {
    render(<Harness initial={[proposal("a", { teamChats: true })]} inTeam />);
    fireEvent.click(box()!);
    press("Save");
    expect(await screen.findByText("Saved to memories.")).toBeInTheDocument();
    expect(bodies()).toEqual([{ team_chats: false }]);
  });

  it("keep each suggestion's own tick when all are saved", async () => {
    render(<Harness initial={["a", "b"].map((id) => proposal(id, { teamChats: true }))} inTeam />);
    press("Review");
    fireEvent.click(within(row("memory b")).getByRole("checkbox"));
    press("Save all");
    expect(await screen.findByText("2 saved")).toBeInTheDocument();
    expect(bodies()).toEqual([{ team_chats: true }, { team_chats: false }]);
  });

  it("start ticked for every suggestion where chats start shared, until one is unticked", async () => {
    render(<Harness initial={["a", "b"].map((id) => proposal(id))} inTeam teamChatsByDefault />);
    press("Review");
    for (const each of screen.getAllByRole("checkbox")) expect(each).toBeChecked();
    fireEvent.click(within(row("memory b")).getByRole("checkbox"));
    press("Save all");
    expect(await screen.findByText("2 saved")).toBeInTheDocument();
    expect(bodies()).toEqual([{ team_chats: true }, { team_chats: false }]);
  });

  it("are not offered by that default to a user in no team", async () => {
    render(<Harness initial={[proposal("a")]} teamChatsByDefault />);
    expect(box()).toBeNull();
    press("Save");
    expect(await screen.findByText("Saved to memories.")).toBeInTheDocument();
    expect(bodies()).toEqual([{ team_chats: false }]);
  });

  it("do not apply to a team learning", async () => {
    render(<Harness initial={[proposal("a", { teamChats: true })]} inTeam project={team} />);
    expect(box()).toBeNull();
    press("Save");
    expect(await screen.findByText("Saved to Quant’s team learnings.")).toBeInTheDocument();
    expect(bodies()).toEqual([{ project_id: "p1" }]);
  });
});

describe("a shared chat in no project", () => {
  const ops: MemoryProject = { id: "p2", name: "Ops", teamShared: true };

  it("saves to the user's memory unless they choose a team project", async () => {
    render(<Harness initial={[proposal("a")]} teamProjects={[team, ops]} />);
    expect(screen.getByRole("button", { name: "My memory" })).toHaveAttribute("aria-pressed", "true");
    expect(screen.queryByRole("combobox", { name: "Project" })).toBeNull();
    press("Team learnings");
    fireEvent.change(screen.getByRole("combobox", { name: "Project" }), { target: { value: "p2" } });
    expect(screen.getByText("everyone in Ops")).toBeInTheDocument();
    press("Save");
    expect(await screen.findByText("Saved to Ops’s team learnings.")).toBeInTheDocument();
    expect(calls[0].body).toEqual({ project_id: "p2" });
  });

  it("needs no project choice when there is one", async () => {
    render(<Harness initial={[proposal("a")]} teamProjects={[ops]} />);
    press("Team learnings");
    expect(screen.queryByRole("combobox", { name: "Project" })).toBeNull();
    press("Save");
    expect(await screen.findByText("Saved to Ops’s team learnings.")).toBeInTheDocument();
  });
});
