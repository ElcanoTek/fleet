import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import AdminApprovalAlertsPage from "./page";
import { jsonResponse } from "@/test/fetch";
import type { ApprovalAlertsPayload } from "./model";

vi.mock("@/app/lib/navigation", () => ({ useRouter: () => ({ replace: vi.fn() }) }));
vi.mock("../../useIsAdmin", () => ({ useIsAdmin: () => "admin" }));

const MANIFEST_PAYLOAD: ApprovalAlertsPayload = {
  source: "manifest",
  rules: [
    {
      name: "slack-channel",
      enabled: true,
      enabled_env: ["FLEET_APPROVAL_ALERT_SLACK_CHANNEL"],
      server: "slack",
      source: "remote",
      tool: "slack_send_message",
      audience: "once",
      cooldown_seconds: 60,
      stop_on_success: true,
      args: {
        channel_id: "",
        message: "Approval waiting in {{.ConversationTitle}}",
      },
    },
    {
      name: "email-owner",
      enabled: true,
      server: "ses_outbound",
      source: "bundle",
      tool: "send_email",
      audience: "participants",
      cooldown_seconds: 60,
      stop_on_success: false,
      args: {
        to_email: "{{.RecipientEmail}}",
        subject: "[{{.AppName}}] Action needed",
        content: "Waiting on {{.ToolLabel}}",
        content_type: "text/plain",
        private: true,
      },
    },
  ],
  manifest_rules: [],
  env_gates: {
    "slack-channel": false,
    "email-owner": true,
  },
  available_servers: [
    { name: "ses_outbound", display_name: "Outbound Email", source: "bundle", active: true, tools: ["send_email"] },
    { name: "slack", display_name: "Slack", source: "remote", active: true },
  ],
};

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("AdminApprovalAlertsPage", () => {
  it("loads bundle defaults, highlights blocked env gates, and clears env gate + saves", async () => {
    const savedPayload: ApprovalAlertsPayload = {
      ...MANIFEST_PAYLOAD,
      source: "admin",
      updated_by: "boss@x.com",
      updated_at: 1766000000,
      rules: [
        { ...MANIFEST_PAYLOAD.rules[0], enabled_env: undefined, args: { channel_id: "C012345", message: "Approval waiting in {{.ConversationTitle}}" } },
        MANIFEST_PAYLOAD.rules[1],
      ],
      env_gates: { "slack-channel": true, "email-owner": true },
    };

    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse(MANIFEST_PAYLOAD))
      .mockResolvedValueOnce(jsonResponse(savedPayload));
    vi.stubGlobal("fetch", fetchMock);

    render(<AdminApprovalAlertsPage />);

    expect(await screen.findByTestId("admin-alert-rule-0")).toHaveTextContent("slack-channel");
    expect(screen.getByTestId("admin-alerts-provenance")).toHaveTextContent("Using bundle defaults");
    expect(screen.getByTestId("admin-alert-clear-env-0")).toBeInTheDocument();

    // Clear env gate, expand, enter Slack channel ID, and save.
    fireEvent.click(screen.getByTestId("admin-alert-clear-env-0"));
    fireEvent.click(screen.getByTestId("admin-alert-expand-0"));
    const channelInput = screen.getByLabelText("Slack channel or user ID");
    fireEvent.change(channelInput, { target: { value: "C012345" } });

    const saveBtn = screen.getByTestId("admin-alerts-save");
    expect(saveBtn).not.toBeDisabled();
    fireEvent.click(saveBtn);

    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledTimes(2);
    });
    const [url, init] = fetchMock.mock.calls[1] as [string, RequestInit];
    expect(url).toBe("/api/admin/approval-alerts");
    expect(init.method).toBe("PUT");
    const sent = JSON.parse(String(init.body)) as { rules: ApprovalAlertsPayload["rules"] };
    expect(sent.rules[0].enabled_env).toBeUndefined();
    expect(sent.rules[0].args.channel_id).toBe("C012345");

    expect(await screen.findByText(/Saved\. New approval cards/)).toBeInTheDocument();
    expect(screen.getByTestId("admin-alerts-provenance")).toHaveTextContent("boss@x.com");
  });

  it("tests a rule live and displays delivery result", async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse(MANIFEST_PAYLOAD))
      .mockResolvedValueOnce(jsonResponse({ ok: true, latency_ms: 42, code: "delivered" }));
    vi.stubGlobal("fetch", fetchMock);

    render(<AdminApprovalAlertsPage />);
    await screen.findByTestId("admin-alert-rule-1");

    fireEvent.click(screen.getByTestId("admin-alert-test-1"));

    expect(await screen.findByTestId("admin-alert-test-result-1")).toHaveTextContent(
      "Test alert delivered in 42 ms.",
    );
    const [url, init] = fetchMock.mock.calls[1] as [string, RequestInit];
    expect(url).toBe("/api/admin/approval-alerts/test");
    expect(init.method).toBe("POST");
  });

  it("adds a custom rule and resets admin overrides back to bundle defaults", async () => {
    const adminPayload: ApprovalAlertsPayload = {
      ...MANIFEST_PAYLOAD,
      source: "admin",
      updated_by: "boss@x.com",
      updated_at: 1766000000,
    };
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse(adminPayload))
      .mockResolvedValueOnce(jsonResponse(MANIFEST_PAYLOAD));
    vi.stubGlobal("fetch", fetchMock);

    render(<AdminApprovalAlertsPage />);
    await screen.findByTestId("admin-alert-rule-0");

    fireEvent.click(screen.getByTestId("admin-alerts-add-custom"));
    expect(screen.getByTestId("admin-alert-rule-2")).toHaveTextContent("custom-alert");

    fireEvent.click(screen.getByTestId("admin-alerts-reset"));
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledTimes(2);
    });
    const [url, init] = fetchMock.mock.calls[1] as [string, RequestInit];
    expect(url).toBe("/api/admin/approval-alerts");
    expect(init.method).toBe("DELETE");
    expect(await screen.findByText("Reverted to the bundle manifest defaults.")).toBeInTheDocument();
  });
});
