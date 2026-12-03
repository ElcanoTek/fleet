import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ChatExperience, type ConversationSummary } from "./chat-experience";
import { clearChatSession } from "./chatSessionStore";
import { withoutHistoryWindow } from "./historyWindow.testing";

// Starting a patrol from a chat not yet created sends no schedule request:
// the first /api/chat turn creates the chat in the approval mode picked in
// the patrol form, and asks the assistant to set the patrol up. Whatever the
// composer held before, that form choice is the mode the chat starts in,
// Manual included.

const CONVS: ConversationSummary[] = [];

function mockBackend() {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  const chatBodies: Record<string, unknown>[] = [];
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = withoutHistoryWindow(String(input));
    if (url === "/api/chat/autonomous-accept" && init?.method === "POST") {
      return json({ autonomous_accepted: true, autonomous_policy_version: 1 });
    }
    if (url === "/api/chat" && init?.method === "POST") {
      chatBodies.push(JSON.parse(String(init.body ?? "{}")) as Record<string, unknown>);
      // The body is all this test reads; a refused turn keeps it short.
      return json({ error: "stub" }, 500);
    }
    if (init?.method && init.method !== "GET") return json({}, 500);
    if (url === "/api/conversations") return json({ conversations: CONVS });
    if (url === "/api/conversations?archived=true") return json({ conversations: [] });
    if (url === "/api/personas") return json({ personas: ["assistant"], default: "assistant" });
    return json({}, 404);
  });
  vi.stubGlobal("fetch", fetchMock);
  return chatBodies;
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

function pickComposerMode(name: RegExp) {
  fireEvent.click(screen.getByTestId("composer-more-button"));
  fireEvent.click(screen.getByRole("menuitemradio", { name }));
}

async function openPatrolForm() {
  // Picking Manual or Auto-approve leaves the More menu open; Autonomous
  // closes it for the risk prompt.
  if (!screen.queryByTestId("composer-more-popover")) {
    fireEvent.click(screen.getByTestId("composer-more-button"));
  }
  fireEvent.click(screen.getByTestId("chat-patrol-button"));
  const dialog = await screen.findByRole("dialog", { name: "Patrols & timers" });
  return within(dialog).getByTestId("patrol-form-new");
}

describe("starting a patrol from a new chat", () => {
  it("starts the chat in Manual when Manual is picked over the composer's Auto-approve", async () => {
    window.history.replaceState(null, "", "/chat");
    const chatBodies = mockBackend();
    render(<ChatExperience initialUserEmail="user@example.com" />);
    await screen.findByTestId("composer-more-button");

    pickComposerMode(/Auto-approve routine workspace actions/);
    const form = await openPatrolForm();
    // The form opens on the composer's mode.
    expect(within(form).getByRole("radio", { name: "Auto-approve" })).toHaveAttribute("aria-checked", "true");
    fireEvent.click(within(form).getByRole("radio", { name: "Manual" }));
    fireEvent.click(within(form).getByRole("button", { name: "Start patrol" }));

    await waitFor(() => expect(chatBodies).toHaveLength(1));
    expect(chatBodies[0]).not.toHaveProperty("auto_approve");
    expect(chatBodies[0]).not.toHaveProperty("approval_mode");
  });

  it("starts the chat in Manual when Manual is picked over the composer's Autonomous", async () => {
    window.history.replaceState(null, "", "/chat");
    const chatBodies = mockBackend();
    render(<ChatExperience initialUserEmail="user@example.com" />);
    await screen.findByTestId("composer-more-button");

    pickComposerMode(/Autonomous mode: run live platform actions without asking/);
    const risk = await screen.findByTestId("autonomous-risk-modal");
    fireEvent.click(within(risk).getByTestId("autonomous-risk-accept"));
    await waitFor(() => expect(screen.queryByTestId("autonomous-risk-modal")).not.toBeInTheDocument());

    const form = await openPatrolForm();
    expect(within(form).getByRole("radio", { name: "Autonomous" })).toHaveAttribute("aria-checked", "true");
    fireEvent.click(within(form).getByRole("radio", { name: "Manual" }));
    fireEvent.click(within(form).getByRole("button", { name: "Start patrol" }));

    await waitFor(() => expect(chatBodies).toHaveLength(1));
    expect(chatBodies[0]).not.toHaveProperty("auto_approve");
    expect(chatBodies[0]).not.toHaveProperty("approval_mode");
  });

  it("still starts the chat in the mode the form picks when it is not Manual", async () => {
    window.history.replaceState(null, "", "/chat");
    const chatBodies = mockBackend();
    render(<ChatExperience initialUserEmail="user@example.com" />);
    await screen.findByTestId("composer-more-button");

    // A Manual composer opens the form on Auto-approve.
    const form = await openPatrolForm();
    expect(within(form).getByRole("radio", { name: "Auto-approve" })).toHaveAttribute("aria-checked", "true");
    fireEvent.click(within(form).getByRole("button", { name: "Start patrol" }));

    await waitFor(() => expect(chatBodies).toHaveLength(1));
    expect(chatBodies[0]).toMatchObject({ auto_approve: true });
    expect(chatBodies[0]).not.toHaveProperty("approval_mode");
  });
});
