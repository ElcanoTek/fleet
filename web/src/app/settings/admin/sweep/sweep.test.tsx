import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import AdminSweepPage from "./page";
import { jsonResponse } from "@/test/fetch";

vi.mock("@/app/lib/navigation", () => ({
  useRouter: () => ({ replace: vi.fn(), push: vi.fn() }),
}));

vi.mock("../../useIsAdmin", () => ({
  useIsAdmin: () => "admin",
  retryAdminProbe: () => Promise.resolve("admin"),
}));

const REPORT = {
  generated_at: Math.floor(Date.now() / 1000),
  lookback_days: 14,
  total_active_patrols: 8,
  total_active_tasks: 13,
  flagged_count: 1,
  flagged_spend_usd: 407.71,
  candidates: [
    {
      kind: "patrol",
      id: "e961e499-ed33-4b0c-8d83-ebca475bdefd",
      conversation_id: "3b36a673-d391-47f8-bb9c-9164ec642f80",
      title: "Recurring Patrol",
      owner_email: "kartik@client.example",
      schedule: "0 */2 * * * America/Toronto",
      status: "active",
      runs_window: 168,
      bad_runs_window: 0,
      pending_approvals: 0,
      spend_usd: 407.71,
      last_run_at: Math.floor(Date.now() / 1000) - 1800,
      last_human_at: 0,
      severity: "high",
      signals: [
        {
          code: "high_burn_unattended",
          severity: "high",
          detail: "$407.71 across 168 runs in 14d with no human follow-up",
        },
      ],
      suggested_reason: "Paused during dead-task sweep: $407.71 across 168 runs in 14d",
      suggested_note: "We politely paused this patrol to protect your credits and usage limits.",
    },
  ],
};

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Settings → Admin → Task sweep", () => {
  it("loads flagged patrols and pauses selected items with a credits/overages note", async () => {
    const fetchMock = vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
      if (String(url).startsWith("/api/admin/sweep/pause") && init?.method === "POST") {
        return jsonResponse({
          paused_count: 1,
          failed_count: 0,
          results: [
            {
              kind: "patrol",
              id: "e961e499-ed33-4b0c-8d83-ebca475bdefd",
              title: "Recurring Patrol",
              paused: true,
              note_pinned: true,
            },
          ],
        });
      }
      if (String(url).startsWith("/api/admin/sweep")) {
        return jsonResponse(REPORT);
      }
      return jsonResponse({}, 404);
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<AdminSweepPage />);

    await waitFor(() => {
      expect(screen.getByTestId("admin-sweep-table")).toBeTruthy();
    });
    const table = screen.getByTestId("admin-sweep-table");
    expect(within(table).getByText("Recurring Patrol")).toBeTruthy();
    expect(within(table).getByText("kartik@client.example")).toBeTruthy();
    // Guard against TableCell's default whitespace-nowrap causing signal text to overflow onto buttons.
    const signalsCell = within(table).getByTestId("admin-sweep-signals-cell");
    expect(signalsCell.className).toContain("whitespace-normal");
    expect(signalsCell.className).toContain("break-words");

    const cards = screen.getByTestId("admin-sweep-cards");
    expect(within(cards).getByText("Recurring Patrol")).toBeTruthy();
    expect(within(cards).getByText("kartik@client.example")).toBeTruthy();

    fireEvent.click(screen.getByText("Select all flagged"));
    await waitFor(() => {
      expect(screen.getByTestId("admin-sweep-note")).toBeTruthy();
    });

    const noteBox = screen.getByTestId("admin-sweep-note") as HTMLTextAreaElement;
    expect(noteBox.value).toContain("overage");

    fireEvent.click(screen.getByTestId("admin-sweep-pause-selected"));
    await waitFor(() => {
      expect(screen.getByText(/Paused 1 item\. Pinned 1 note\./)).toBeTruthy();
    });

    const pauseCall = fetchMock.mock.calls.find(
      (c) => String(c[0]).startsWith("/api/admin/sweep/pause") && c[1]?.method === "POST",
    );
    expect(pauseCall).toBeTruthy();
  });

  it("says nothing about notes when none was pinned", async () => {
    vi.stubGlobal("fetch", vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
      if (String(url).startsWith("/api/admin/sweep/pause") && init?.method === "POST") {
        return jsonResponse({
          paused_count: 1,
          failed_count: 0,
          results: [{ kind: "patrol", id: REPORT.candidates[0].id, title: "Recurring Patrol", paused: true, note_pinned: false }],
        });
      }
      if (String(url).startsWith("/api/admin/sweep")) return jsonResponse(REPORT);
      return jsonResponse({}, 404);
    }));

    render(<AdminSweepPage />);
    await waitFor(() => expect(screen.getByTestId("admin-sweep-table")).toBeTruthy());
    fireEvent.click(screen.getByText("Select all flagged"));
    await waitFor(() => expect(screen.getByTestId("admin-sweep-note")).toBeTruthy());
    fireEvent.click(screen.getByTestId("admin-sweep-pause-selected"));

    const feedback = await screen.findByText(/^Paused 1 item\.$/);
    expect(feedback.textContent).not.toMatch(/Pinned/);
  });
});
