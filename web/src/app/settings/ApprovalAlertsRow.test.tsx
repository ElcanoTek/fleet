import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ApprovalAlertsRow } from "./ApprovalAlertsRow";
import { jsonResponse } from "@/test/fetch";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("ApprovalAlertsRow", () => {
  it("renders active workspace rules and saves per-rule and master mute toggles", async () => {
    const initial = {
      muted: false,
      muted_rules: [],
      rules: [
        { name: "slack-channel", server: "slack", source: "remote", audience: "once" },
        { name: "email-owner", server: "ses_outbound", source: "bundle", audience: "participants" },
      ],
    };
    const afterRuleMute = { ...initial, muted_rules: ["slack-channel"] };
    const afterMasterMute = { ...afterRuleMute, muted: true };

    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse(initial))
      .mockResolvedValueOnce(jsonResponse(afterRuleMute))
      .mockResolvedValueOnce(jsonResponse(afterMasterMute));
    vi.stubGlobal("fetch", fetchMock);

    render(<ApprovalAlertsRow />);

    expect(await screen.findByTestId("user-alert-rules-list")).toHaveTextContent("slack-channel");
    expect(screen.getByTestId("user-alert-rules-list")).toHaveTextContent("email-owner");

    // Mute just slack-channel.
    fireEvent.click(screen.getByTestId("user-alert-rule-toggle-slack-channel"));
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledTimes(2);
    });
    const [, firstPut] = fetchMock.mock.calls[1] as [string, RequestInit];
    expect(JSON.parse(String(firstPut.body))).toEqual({
      muted: false,
      muted_rules: ["slack-channel"],
    });

    // Mute all approval alerts.
    fireEvent.click(screen.getByTestId("user-approval-alerts-toggle"));
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledTimes(3);
    });
    const [, secondPut] = fetchMock.mock.calls[2] as [string, RequestInit];
    expect(JSON.parse(String(secondPut.body))).toEqual({
      muted: true,
      muted_rules: ["slack-channel"],
    });
  });

  it("stays hidden when no workspace approval alert rules are active", async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse({ muted: false, muted_rules: [], rules: [] }));
    vi.stubGlobal("fetch", fetchMock);

    const { container } = render(<ApprovalAlertsRow />);
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledTimes(1);
    });
    expect(container.firstChild).toBeNull();
  });

  it("ignores empty or non-matching JSON responses without crashing", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(jsonResponse({}));
    vi.stubGlobal("fetch", fetchMock);

    const { container } = render(<ApprovalAlertsRow />);
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledTimes(1);
    });
    expect(container.firstChild).toBeNull();
  });
});
