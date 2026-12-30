import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { jsonResponse } from "@/test/fetch";
import { ApprovalMessengersRow, LINK_POLL_MS } from "./ApprovalMessengersRow";

const unlinked = { name: "slack", label: "Slack", available: true, linked: false, muted: false };
const linked = { ...unlinked, linked: true, member_name: "avery", workspace_name: "Acme", language: "en" };

// The server's side: what a GET says, what was sent, and what a write answers.
function backend(row: Record<string, unknown> | null) {
  const state = { row, writes: [] as Array<[string, string, unknown]>, fail: "" };
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      if (!init?.method) return jsonResponse({ messengers: state.row ? [state.row] : [] });
      const body = init.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : undefined;
      state.writes.push([init.method, url, body]);
      if (state.fail) return jsonResponse({ error: state.fail }, 503);
      if (url.endsWith("/code")) {
        return jsonResponse({ command: "/fleet link AAAAA-BBBBB", expires_at: Math.floor(Date.now() / 1000) + 600 });
      }
      state.row = init.method === "DELETE" ? unlinked : { ...state.row, ...body };
      return jsonResponse(state.row);
    }),
  );
  return state;
}

const advance = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("ApprovalMessengersRow", () => {
  it("shows nothing when no chat app is connected", async () => {
    backend(null);
    const { container } = render(<ApprovalMessengersRow />);
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
    expect(container).toBeEmptyDOMElement();
  });

  it("shows the command, and says so by itself once it was used", async () => {
    const server = backend(unlinked);
    render(<ApprovalMessengersRow />);
    fireEvent.click(await screen.findByTestId("messenger-link-slack"));
    expect(await screen.findByTestId("messenger-link-command")).toHaveTextContent("/fleet link AAAAA-BBBBB");
    expect(server.writes).toEqual([["POST", "/api/approval-messengers/slack/code", { language: "en" }]]);

    await advance(LINK_POLL_MS);
    expect(screen.getByTestId("messenger-link-command")).toBeInTheDocument();
    server.row = linked;
    await advance(LINK_POLL_MS);
    expect(screen.queryByTestId("messenger-link-command")).toBeNull();
    expect(screen.getByTestId("approval-messenger-slack")).toHaveTextContent("Linked as avery in Acme.");
  });

  it("tells where to send the message in Teams", async () => {
    backend({ ...unlinked, name: "teams", label: "Microsoft Teams" });
    render(<ApprovalMessengersRow />);
    fireEvent.click(await screen.findByTestId("messenger-link-teams"));
    await screen.findByTestId("messenger-link-command");
    const row = screen.getByTestId("approval-messenger-teams");
    expect(row).toHaveTextContent("In Microsoft Teams, open your chat with the app and send it this message:");
    expect(row).not.toHaveTextContent("Only you see it");
  });

  it("takes an expired command away", async () => {
    backend(unlinked);
    render(<ApprovalMessengersRow />);
    fireEvent.click(await screen.findByTestId("messenger-link-slack"));
    await screen.findByTestId("messenger-link-command");
    await advance(600_000 + LINK_POLL_MS);
    expect(screen.queryByTestId("messenger-link-command")).toBeNull();
    expect(screen.getByRole("alert")).toHaveTextContent("The code expired before it was used.");
  });

  it("mutes and unlinks", async () => {
    const server = backend(linked);
    render(<ApprovalMessengersRow />);
    fireEvent.click(await screen.findByTestId("messenger-toggle-slack"));
    await waitFor(() => expect(server.writes).toEqual([["PUT", "/api/approval-messengers/slack", { muted: true }]]));
    fireEvent.click(await screen.findByTestId("messenger-unlink-slack"));
    expect(server.writes).toHaveLength(1);
    fireEvent.click(screen.getByRole("button", { name: "Confirm unlink" }));
    expect(await screen.findByTestId("messenger-link-slack")).toBeInTheDocument();
  });

  it("keeps the switch where it was and says why when a save fails", async () => {
    const server = backend(linked);
    server.fail = "this chat app is not connected";
    render(<ApprovalMessengersRow />);
    fireEvent.click(await screen.findByTestId("messenger-toggle-slack"));
    expect(await screen.findByRole("alert")).toHaveTextContent(/not connected/i);
    expect(screen.getByTestId("messenger-toggle-slack")).toBeChecked();
  });

  it("offers no code while the app cannot be reached", async () => {
    backend({ ...unlinked, available: false });
    render(<ApprovalMessengersRow />);
    expect(await screen.findByTestId("messenger-link-slack")).toBeDisabled();
    expect(screen.getByText("Slack cannot be reached right now.")).toBeInTheDocument();
  });
});
