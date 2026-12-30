import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { ChatExperience, MULTIPLAYER_POLL_MS, type ConversationSummary } from "./chat-experience";
import { clearChatSession } from "./chatSessionStore";
import { setEmailDraft } from "./emailEdit";
import { withoutHistoryWindow } from "./historyWindow.testing";

// jsdom has no layout, so the real virtualizer mounts no transcript rows.
vi.mock("@tanstack/react-virtual", () => ({
  useVirtualizer: (opts: { count: number; getItemKey: (i: number) => string | number }) => ({
    getVirtualItems: () =>
      Array.from({ length: opts.count }, (_, i) => ({
        index: i, key: opts.getItemKey(i), start: i * 180, size: 180, end: (i + 1) * 180, lane: 0,
      })),
    getTotalSize: () => opts.count * 180,
    measureElement: () => {},
    scrollToIndex: () => {},
    getOffsetForIndex: () => [0, "start"],
  }),
}));

// docs/SLACK-APPROVALS.md: a card on screen may be answered outside every
// browser once the reader has linked a chat app, so an open tab looks for that.
const BASH_CARD = { approval_id: "ap1", tool: "bash", summary: { command: "git push" }, tool_call_id: "" };
const EMAIL_CARD = {
  approval_id: "ap1", tool: "mcp_mail_send_email", tool_call_id: "",
  summary: { to: "alice@client.example", subject: "Q4 numbers", content: "Hello Alice", content_type: "text/plain" },
  frozen_args: { args: { to_email: "alice@client.example", subject: "Q4 numbers", content: "Hello Alice" }, complete: true },
  email_editable: { fields: ["to", "subject", "body"], to: ["alice@client.example"], subject: "Q4 numbers", body_format: "plain" },
};

function mockBackend(linked: boolean, card: typeof BASH_CARD | typeof EMAIL_CARD = BASH_CARD) {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  const conv: ConversationSummary = {
    id: "conv-a", title: "Mail", persona: "assistant", model: "vendor/one", pinned: false, updated_at: 1767225600,
  };
  const state = { answered: "", linked };
  const history = () => [
    { id: 1, type: "text", role: "user", content: { text: "Push it." } },
    { id: 2, type: "text", role: "assistant", content: { text: "Waiting for you." } },
  ];
  const cards = () => ({
    pending_approvals: state.answered ? [] : [card],
    resolved_approvals: state.answered
      ? [{ ...card, status: state.answered, decided_via: "slack", ...(state.answered === "approved" ? { is_err: false, result_text: "done" } : {}) }]
      : [],
  });
  const mark = { last_id: 2, rows: 2, id_sum: 3 };
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    if (init?.method && init.method !== "GET") return json({}, 500);
    if (url === "/api/server-config") return json({ approval_messengers: state.linked });
    if (url === "/api/client-config") return json({});
    if (url === "/api/conversations") return json({ conversations: [conv] });
    if (url === "/api/conversations?archived=true") return json({ conversations: [] });
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
    if (url === "/api/conversations/conv-a") {
      return json({ conversation: conv, history: history(), history_mark: mark, ...cards(), schedules: [] });
    }
    if (url === "/api/conversations/conv-a/inflight") {
      const open = state.answered ? [] : [card.approval_id];
      return json({ inflight: false, history_mark: mark, open_cards: { approvals: open, running: [], memories: [] } });
    }
    if (url.includes("/queue")) return json({ items: [] });
    return json({}, 404);
  });
  vi.stubGlobal("fetch", fetchMock);
  return state;
}

const advance = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  vi.stubGlobal("matchMedia", vi.fn(() => ({
    matches: false, addEventListener: () => {}, removeEventListener: () => {}, addListener: () => {}, removeListener: () => {},
  })));
  Element.prototype.scrollIntoView = vi.fn();
  vi.spyOn(console, "error").mockImplementation(() => {});
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  clearChatSession();
  setEmailDraft("ap1", undefined);
  window.history.replaceState(null, "", "/");
});

describe("a card answered in Slack while its chat is open", () => {
  async function openAndAnswer(linked: boolean, status: string) {
    const server = mockBackend(linked);
    render(<ChatExperience initialUserEmail="user@example.com" />);
    expect(await screen.findByRole("button", { name: "Approve & run" })).toBeInTheDocument();
    expect(screen.queryByTestId("approval-decided-via")).toBeNull();
    server.answered = status;
    await advance(MULTIPLAYER_POLL_MS * 2);
  }

  it.each([["approved", "Approved in Slack."], ["rejected", "Rejected in Slack."]])(
    "settles by itself and says where it was %s",
    async (status, text) => {
      await openAndAnswer(true, status);
      expect(await screen.findByTestId("approval-decided-via")).toHaveTextContent(text);
      expect(screen.queryByRole("button", { name: "Approve & run" })).toBeNull();
    },
  );

  it.each([
    ["approved", "Approved in Slack.", "This card was approved without your changes, so they were not sent."],
    ["rejected", "Rejected in Slack.", "This card closed before you sent your changes, so they were not sent."],
  ])("says that changes being made to the email here were not sent when it was %s there", async (status, where, unsent) => {
    const server = mockBackend(true, EMAIL_CARD);
    render(<ChatExperience initialUserEmail="user@example.com" />);
    fireEvent.click(await screen.findByRole("button", { name: "Edit…" }));
    fireEvent.change(screen.getByRole("textbox", { name: "Subject:" }), { target: { value: "Q4 figures" } });
    server.answered = status;
    await advance(MULTIPLAYER_POLL_MS * 2);
    expect(await screen.findByTestId("approval-decided-via")).toHaveTextContent(where);
    expect(screen.getByTestId("email-edit-unsent")).toHaveTextContent(unsent);
    expect(screen.getByTestId("email-edit-unsent")).toHaveTextContent("Q4 figures");
    expect(screen.queryByRole("button", { name: "Send edited email" })).toBeNull();
  });

  // Linking happens in Settings, often in another tab; coming back to this one
  // is a window focus.
  it("is looked for in a tab that was open before the reader linked", async () => {
    const server = mockBackend(false);
    render(<ChatExperience initialUserEmail="user@example.com" />);
    await screen.findByRole("button", { name: "Approve & run" });
    server.linked = true;
    window.dispatchEvent(new Event("focus"));
    await advance(100);
    server.answered = "approved";
    await advance(MULTIPLAYER_POLL_MS * 2);
    expect(await screen.findByTestId("approval-decided-via")).toHaveTextContent("Approved in Slack.");
  });

  it("is not looked for when the reader has linked no chat app", async () => {
    await openAndAnswer(false, "approved");
    expect(screen.queryByTestId("approval-decided-via")).toBeNull();
  });
});
