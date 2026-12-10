import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ChatExperience, type ConversationSummary } from "./chat-experience";
import { clearChatSession } from "./chatSessionStore";
import type { ChatSchedule } from "./history";
import { withoutHistoryWindow } from "./historyWindow.testing";

// jsdom has no layout, so the real virtualizer mounts no transcript rows.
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

// What a chat's patrols and timers look like where a person decides about
// them (QA #2102): the chat_patrol approval card says in words what it sets
// up or changes (it was "Run "Chat patrol"?" over `cron: 0 9 * * *`), and
// deleting a chat says that its patrols and timers stop with it.

const conv = (id: string, title: string, extra: Partial<ConversationSummary> = {}): ConversationSummary => ({
  id,
  title,
  persona: "assistant",
  model: "vendor/one",
  pinned: false,
  updated_at: 1767225600,
  ...extra,
});

function patrol(cron: string): ChatSchedule {
  return {
    id: "sched-1",
    conversation_id: "conv-a",
    kind: "patrol",
    title: "Deal patrol",
    prompt: "check the deals",
    cron,
    timezone: "UTC",
    status: "active",
    run_count: 0,
    next_run_at: Math.floor(Date.now() / 1000) + 3600,
  };
}

// mockBackend opens conv-a with `schedules` and, when given, one pending
// chat_patrol card whose summary carries `patrol` as the server sends it.
function mockBackend(opts: {
  conversations: ConversationSummary[];
  schedules: ChatSchedule[];
  patrol?: Record<string, unknown>;
  args?: { key: string; value: string }[];
}) {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    if (init?.method && init.method !== "GET") return json({ status: "approved", result_text: "ok" });
    if (url === "/api/conversations") return json({ conversations: opts.conversations });
    if (url === "/api/conversations?archived=true") return json({ conversations: [] });
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
    if (url === "/api/conversations/conv-a") {
      return json({
        conversation: opts.conversations[0],
        history: [{ id: 1, type: "text", role: "assistant", content: { text: "Approve the card to set it up." } }],
        schedules: opts.schedules,
        pending_approvals: opts.patrol
          ? [
              {
                approval_id: "ap-1",
                tool: "chat_patrol",
                summary: { tool: "chat_patrol", args: opts.args ?? [], patrol: opts.patrol },
              },
            ]
          : [],
      });
    }
    if (url === "/api/conversations/conv-a/schedules") {
      return json({ schedules: opts.schedules, auto_approve: false, approval_mode: "manual" });
    }
    if (url === "/api/conversations/conv-a/inflight") return json({ inflight: false });
    if (url.includes("/queue")) return json({ items: [] });
    return json({}, 404);
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

async function pickRowAction(title: string, item: string) {
  fireEvent.click(screen.getByRole("button", { name: `Conversation options for ${title}` }));
  fireEvent.click(await screen.findByRole("menuitem", { name: item }));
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
  window.history.replaceState(null, "", "/");
});

describe("a chat_patrol approval card", () => {
  it("says what the patrol will be, in words, with its zone and instructions", async () => {
    const fetchMock = mockBackend({
      conversations: [conv("conv-a", "Deal watch")],
      schedules: [],
      args: [
        { key: "action", value: "create" },
        { key: "cron", value: "0 */2 * * *" },
      ],
      patrol: {
        action: "create",
        kind: "patrol",
        title: "Deal patrol",
        prompt: "Check the deals.\nFlag any that slipped.",
        cron: "0 */2 * * *",
        timezone: "Europe/Prague",
        max_runs: 10,
      },
    });
    render(<ChatExperience initialUserEmail="user@example.com" />);
    const card = await screen.findByTestId("generic-action-card");

    expect(card).toHaveAttribute("data-layout", "readable");
    expect(within(card).getByTestId("generic-action-title")).toHaveTextContent("Start the patrol “Deal patrol”");
    expect(card).not.toHaveTextContent("Run \"Chat patrol\"?");
    const settings = within(card)
      .getAllByTestId("approval-card-setting")
      .map((r) => r.textContent);
    expect(settings).toEqual([
      expect.stringContaining("Every 2h"),
      expect.stringContaining("Europe/Prague"),
      expect.stringContaining("Stops after 10 runs"),
    ]);
    const instructions = within(card).getByTestId("approval-card-instructions");
    expect(instructions).toHaveTextContent("Each run");
    expect(instructions.textContent).toContain("Check the deals.\nFlag any that slipped.");
    // The call itself is still there, under Details.
    expect(within(card).getByTestId("approval-card-details")).toHaveTextContent("0 */2 * * *");

    fireEvent.click(within(card).getByRole("button", { name: "Approve" }));
    await waitFor(() =>
      expect(
        fetchMock.mock.calls.filter(
          ([u, init]) => String(u) === "/api/conversations/conv-a/approvals/ap-1" && init?.method === "POST",
        ),
      ).toHaveLength(1),
    );
  });

  it("names the patrol an update changes and shows what each setting was", async () => {
    mockBackend({
      conversations: [conv("conv-a", "Deal watch")],
      schedules: [patrol("0 * * * *")],
      patrol: { action: "update", kind: "patrol", cron: "0 */2 * * *", timezone: "UTC" },
    });
    render(<ChatExperience initialUserEmail="user@example.com" />);
    const card = await screen.findByTestId("generic-action-card");

    expect(within(card).getByTestId("generic-action-title")).toHaveTextContent("Change the patrol “Deal patrol”");
    const changes = within(card)
      .getAllByTestId("approval-card-change")
      .map((r) => r.textContent ?? "");
    // The zone is unchanged, so only the cadence is a change.
    expect(changes).toHaveLength(1);
    expect(changes[0]).toContain("Every hour");
    expect(changes[0]).toContain("Every 2h");
  });
});

describe("a chat_patrol update that gives the patrol's instructions again", () => {
  // Applied or settled, the card has no schedules to compare with (they may
  // already show the change): it gives the plain label, so approving an
  // unchanged card does not make it read "New instructions".
  it("says they are unchanged while it waits, and keeps a plain label once approved", async () => {
    const fetchMock = mockBackend({
      conversations: [conv("conv-a", "Deal watch")],
      schedules: [patrol("0 * * * *")],
      patrol: { action: "update", kind: "patrol", schedule_id: "sched-1", cron: "0 */2 * * *", prompt: "check the deals" },
    });
    render(<ChatExperience initialUserEmail="user@example.com" />);
    const card = await screen.findByTestId("generic-action-card");
    expect(within(card).getByTestId("approval-card-instructions")).toHaveTextContent("Each run (unchanged)");

    fireEvent.click(within(card).getByRole("button", { name: "Approve" }));
    await waitFor(() =>
      expect(
        fetchMock.mock.calls.filter(
          ([u, init]) => String(u) === "/api/conversations/conv-a/approvals/ap-1" && init?.method === "POST",
        ),
      ).toHaveLength(1),
    );
    await waitFor(() => expect(within(screen.getByTestId("generic-action-card")).queryByRole("button", { name: "Approve" })).toBeNull());
    const instructions = within(screen.getByTestId("generic-action-card")).getByTestId("approval-card-instructions");
    expect(instructions).toHaveTextContent("Each run");
    expect(instructions).not.toHaveTextContent("unchanged");
    expect(instructions).not.toHaveTextContent("New instructions");
  });
});

describe("a chat_patrol create in a chat that already has the person's patrol", () => {
  it("reads as a change of that patrol, since approving changes it in place", async () => {
    mockBackend({
      conversations: [conv("conv-a", "Deal watch")],
      schedules: [{ ...patrol("0 * * * *"), status: "paused", created_at: 100 }],
      patrol: { action: "create", kind: "patrol", title: "Deal patrol", prompt: "check the deals", cron: "0 */2 * * *", timezone: "UTC" },
    });
    render(<ChatExperience initialUserEmail="user@example.com" />);
    const card = await screen.findByTestId("generic-action-card");
    expect(within(card).getByTestId("generic-action-title")).toHaveTextContent("Change the patrol “Deal patrol”");
    const changes = within(card)
      .getAllByTestId("approval-card-change")
      .map((r) => r.textContent ?? "");
    expect(changes).toHaveLength(1);
    expect(changes[0]).toContain("Every hour");
    expect(changes[0]).toContain("Every 2h");
    expect(card).toHaveTextContent("Approving changes your patrol “Deal patrol” instead of adding a second one. It is paused, and approving resumes it.");
    expect(within(card).getByTestId("approval-card-instructions")).toHaveTextContent("Each run (unchanged)");
  });

  // QA #2102 follow-up: the server cuts instructions longer than 6000
  // characters on the card, so the card's copy never equals the patrol's whole
  // text, and the same long instructions read as "New instructions". The
  // server's digests of the whole values decide.
  const whole = "Check every deal's pacing and flag the ones that slipped. ".repeat(150).trim();
  const cut = whole.slice(0, 6000) + "… [shortened on this card]";
  const longPatrol = (promptSha: string) => {
    mockBackend({
      conversations: [conv("conv-a", "Deal watch")],
      schedules: [{ ...patrol("0 * * * *"), prompt: whole, prompt_sha256: "a".repeat(64), title_sha256: "c".repeat(64), created_at: 100 }],
      patrol: {
        action: "create",
        kind: "patrol",
        title: "Deal patrol",
        title_sha256: "c".repeat(64),
        prompt: cut,
        prompt_sha256: promptSha,
        cron: "0 */2 * * *",
        timezone: "UTC",
      },
    });
    render(<ChatExperience initialUserEmail="user@example.com" />);
  };

  it("says long instructions are unchanged when their whole text is, and shows them cut", async () => {
    longPatrol("a".repeat(64));
    const card = await screen.findByTestId("generic-action-card");
    const instructions = within(card).getByTestId("approval-card-instructions");
    expect(instructions).toHaveTextContent("Each run (unchanged)");
    expect(instructions).not.toHaveTextContent("New instructions");
    // The person still sees that the card shows only the start of them.
    expect(instructions).toHaveTextContent("… [shortened on this card]");
  });

  it("says long instructions are new when they differ past the cut", async () => {
    longPatrol("b".repeat(64));
    const card = await screen.findByTestId("generic-action-card");
    expect(within(card).getByTestId("approval-card-instructions")).toHaveTextContent("New instructions");
  });
});

describe("deleting a chat with patrols or timers", () => {
  it("says they stop, from the chat's schedules or the listing, and nothing for a chat without any", async () => {
    mockBackend({
      conversations: [
        conv("conv-a", "Alpha chat"),
        conv("conv-b", "Beta chat", { has_schedule: true }),
        conv("conv-c", "Gamma chat"),
      ],
      schedules: [patrol("0 9 * * *")],
    });
    render(<ChatExperience initialUserEmail="user@example.com" />);
    await screen.findByTestId("patrol-banner");

    // The open chat: its schedules are read.
    await pickRowAction("Alpha chat", "Delete…");
    let dialog = await screen.findByRole("dialog", { name: "Delete chat?" });
    expect(within(dialog).getByTestId("delete-chat-schedules")).toHaveTextContent("This also stops its patrol.");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Delete chat?" })).not.toBeInTheDocument());

    // A chat the page knows only from the listing.
    await pickRowAction("Beta chat", "Delete…");
    dialog = await screen.findByRole("dialog", { name: "Delete chat?" });
    expect(within(dialog).getByTestId("delete-chat-schedules")).toHaveTextContent(
      "This also stops any patrol or timer in it.",
    );
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Delete chat?" })).not.toBeInTheDocument());

    // A chat with none says nothing about them.
    await pickRowAction("Gamma chat", "Delete…");
    dialog = await screen.findByRole("dialog", { name: "Delete chat?" });
    expect(within(dialog).queryByTestId("delete-chat-schedules")).toBeNull();
  });
});

describe("deleting a Multiplayer chat", () => {
  // The page reads only the person's own schedules, but deleting the chat
  // stops every member's: it does not claim to know how many.
  it("says any patrol or timer in it stops, not an exact count", async () => {
    mockBackend({
      conversations: [conv("conv-a", "Alpha chat", { multiplayer: true, has_schedule: true })],
      schedules: [patrol("0 9 * * *")],
    });
    render(<ChatExperience initialUserEmail="user@example.com" />);
    await screen.findByTestId("patrol-banner");
    await pickRowAction("Alpha chat", "Delete…");
    const dialog = await screen.findByRole("dialog", { name: "Delete chat?" });
    expect(within(dialog).getByTestId("delete-chat-schedules")).toHaveTextContent("This also stops any patrol or timer in it.");
  });
});
