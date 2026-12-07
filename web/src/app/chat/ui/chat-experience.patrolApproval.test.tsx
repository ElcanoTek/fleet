import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ChatExperience, type ConversationSummary } from "./chat-experience";
import { clearChatSession } from "./chatSessionStore";
import type { ChatSchedule, HistoryEntry } from "./history";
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

// Approving a chat_patrol card runs its action on the server outside any
// turn (runStagedChatPatrol), so the patrol.updated it publishes reaches only
// a tab following a turn in flight. The approval's answer carries no
// schedules either, so the open chat showed no Patrol bar and no clock badge
// for a patrol it had just armed, or the old cadence for one it had just
// changed, until a reload. The page now re-reads the chat's schedules once
// an approved chat_patrol card settles; a declined or timed-out card changed
// nothing and is not followed by a re-read.

const CONV: ConversationSummary = {
  id: "conv-a",
  title: "Deal watch",
  persona: "assistant",
  model: "vendor/one",
  pinned: false,
  updated_at: 1767225600,
};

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

type Answer = { status: "approved" | "rejected"; is_err?: boolean; result_text: string };

// mockBackend holds the chat's schedules and one pending chat_patrol card.
// Approving it applies `after` and answers as the server does (no schedules
// in the answer); declining, or a card that timed out, leaves them as they
// were.
function mockBackend(opts: {
  action: "create" | "update";
  before: ChatSchedule[];
  after: ChatSchedule[];
  answer?: (approved: boolean) => Answer;
}) {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  let schedules = opts.before;
  let pending = true;
  const history: HistoryEntry[] = [
    { id: 1, type: "text", role: "user", content: { text: "Check the deals every two hours." } },
    { id: 2, type: "text", role: "assistant", content: { text: "Approve the card to set it up." } },
  ];
  const answer =
    opts.answer ??
    ((approved: boolean): Answer =>
      approved
        ? { status: "approved", is_err: false, result_text: "Scheduled patrol \"Deal patrol\"." }
        : { status: "rejected", result_text: "User declined the patrol schedule change." });
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    if (init?.method === "POST" && url === "/api/conversations/conv-a/approvals/ap-1") {
      const body = JSON.parse(String(init.body)) as { approved: boolean };
      const out = answer(body.approved);
      pending = false;
      if (out.status === "approved") schedules = opts.after;
      return json(out);
    }
    if (init?.method && init.method !== "GET") return json({}, 500);
    if (url === "/api/conversations") return json({ conversations: [CONV] });
    if (url === "/api/conversations?archived=true") return json({ conversations: [] });
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
    if (url === "/api/conversations/conv-a") {
      return json({
        conversation: CONV,
        history: [...history],
        schedules,
        pending_approvals: pending
          ? [
              {
                approval_id: "ap-1",
                tool: "chat_patrol",
                summary: {
                  tool: "chat_patrol",
                  args: [
                    { key: "action", value: opts.action },
                    { key: "cron", value: "0 */2 * * *" },
                  ],
                },
              },
            ]
          : [],
      });
    }
    if (url === "/api/conversations/conv-a/schedules") {
      return json({ schedules, auto_approve: false, approval_mode: "manual" });
    }
    if (url === "/api/conversations/conv-a/inflight") return json({ inflight: false });
    if (url.includes("/queue")) return json({ items: [] });
    return json({}, 404);
  });
  vi.stubGlobal("fetch", fetchMock);
  const calls = (path: string, method = "GET") =>
    fetchMock.mock.calls.filter(
      ([u, init]) => withoutHistoryWindow(String(u)) === path && (init?.method ?? "GET") === method,
    ).length;
  return { calls };
}

async function decide(label: "Approve & run" | "Cancel") {
  const card = await screen.findByTestId("generic-action-card");
  fireEvent.click(within(card).getByRole("button", { name: label }));
}

// The bar's line for a patrol: "Every 2h · in 59m · Run #0".
const barText = () => screen.getByTestId("patrol-banner").textContent ?? "";

const SCHEDULES = "/api/conversations/conv-a/schedules";
const APPROVAL = "/api/conversations/conv-a/approvals/ap-1";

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

describe("an approved chat_patrol card in the open chat", () => {
  it("shows the new patrol in the Patrol bar and on the clock without a reload", async () => {
    const { calls } = mockBackend({ action: "create", before: [], after: [patrol("0 */2 * * *")] });
    render(<ChatExperience initialUserEmail="user@example.com" />);
    expect(await screen.findByText("Approve the card to set it up.")).toBeInTheDocument();
    expect(screen.queryByTestId("patrol-banner")).not.toBeInTheDocument();
    expect(screen.queryByTestId("chat-patrol-badge")).not.toBeInTheDocument();
    const patrolReads = calls("/api/patrols");

    await decide("Approve & run");

    await screen.findByTestId("patrol-banner", {}, { timeout: 4000 });
    expect(barText()).toContain("Every 2h");
    expect(screen.getAllByTestId("chat-patrol-badge")[0].textContent).toBe("1");
    expect(calls(APPROVAL, "POST")).toBe(1);
    expect(calls(SCHEDULES)).toBe(1);
    // The rail's patrol marks (one shared read of the person's patrols) are
    // read again too, as after a change made from the Patrol bar.
    await waitFor(() => expect(calls("/api/patrols")).toBeGreaterThan(patrolReads));
  });

  it("shows the update's new cadence in the Patrol bar", async () => {
    mockBackend({ action: "update", before: [patrol("0 * * * *")], after: [patrol("0 */2 * * *")] });
    render(<ChatExperience initialUserEmail="user@example.com" />);
    await screen.findByTestId("patrol-banner");
    await waitFor(() => expect(barText()).toContain("Every hour"));

    await decide("Approve & run");

    await waitFor(() => expect(barText()).toContain("Every 2h"), { timeout: 4000 });
    expect(barText()).not.toContain("Every hour");
  });
});

describe("a stale copy of a card another tab already approved", () => {
  it("re-reads the schedules when its Cancel gets the recorded approval back", async () => {
    // The server answers a decision on a card already decided with what was
    // recorded (resolvedApprovalDecision): approved, whatever this tab sent.
    const { calls } = mockBackend({
      action: "create",
      before: [],
      after: [patrol("0 */2 * * *")],
      answer: () => ({ status: "approved", is_err: false, result_text: "Scheduled patrol \"Deal patrol\"." }),
    });
    render(<ChatExperience initialUserEmail="user@example.com" />);
    expect(await screen.findByText("Approve the card to set it up.")).toBeInTheDocument();
    expect(screen.queryByTestId("patrol-banner")).not.toBeInTheDocument();

    await decide("Cancel");

    await screen.findByTestId("patrol-banner", {}, { timeout: 4000 });
    expect(barText()).toContain("Every 2h");
    expect(calls(SCHEDULES)).toBe(1);
  });
});

describe("a chat_patrol card that ran nothing", () => {
  it("changes nothing when it is declined", async () => {
    const { calls } = mockBackend({ action: "create", before: [], after: [patrol("0 */2 * * *")] });
    render(<ChatExperience initialUserEmail="user@example.com" />);
    expect(await screen.findByText("Approve the card to set it up.")).toBeInTheDocument();

    await decide("Cancel");

    await waitFor(() => expect(calls(APPROVAL, "POST")).toBe(1));
    await new Promise((r) => setTimeout(r, 200));
    expect(calls(SCHEDULES)).toBe(0);
    expect(screen.queryByTestId("patrol-banner")).not.toBeInTheDocument();
    expect(screen.queryByTestId("chat-patrol-badge")).not.toBeInTheDocument();
  });

  it("changes nothing when the server says it had timed out", async () => {
    const { calls } = mockBackend({
      action: "update",
      before: [patrol("0 * * * *")],
      after: [patrol("0 */2 * * *")],
      answer: () => ({ status: "rejected", result_text: "Approval timed out after 24h0m0s." }),
    });
    render(<ChatExperience initialUserEmail="user@example.com" />);
    await screen.findByTestId("patrol-banner");
    await waitFor(() => expect(barText()).toContain("Every hour"));

    await decide("Approve & run");

    await waitFor(() => expect(calls(APPROVAL, "POST")).toBe(1));
    await new Promise((r) => setTimeout(r, 200));
    expect(calls(SCHEDULES)).toBe(0);
    expect(barText()).toContain("Every hour");
  });
});
