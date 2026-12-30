import { readFileSync } from "node:fs";
import path from "node:path";
import { cleanup, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ApprovalCard } from "./ApprovalCards";
import { emailSendRefused, parseEmailSendPayload, readEmailSendAnswer } from "./emailSendAnswer";
import { hydrateResolvedApproval } from "./history";
import { ToolChip } from "./ToolChips";

// What an email provider's answer says, and that every part of a card says the
// same. testdata/contracts/email-send-results.json is read by the server's test
// too (internal/httpapi TestEmailSendResultsContract), so the two agree.

type Case = { name: string; result: string; refused: boolean; status?: number; reason?: string };

const CASES: Case[] = JSON.parse(
  readFileSync(path.resolve(__dirname, "../../../../../testdata/contracts/email-send-results.json"), "utf8"),
);
const TOOL = "mcp_mailbux_send_email";

const settled = (result_text: string, over: object = {}) =>
  hydrateResolvedApproval({
    approval_id: "ap_1",
    tool: TOOL,
    summary: { subject: "Weekly report", content: "Hi", content_type: "text/plain" },
    status: "approved",
    is_err: false,
    result_text,
    ...over,
  });

const show = (approval: ReturnType<typeof settled>) =>
  render(<ApprovalCard approval={approval} conversationId="conv_1" onResolved={vi.fn()} />).container.firstElementChild as HTMLElement;

describe("an email provider's answer", () => {
  it("has cases on both sides", () => {
    expect(CASES.filter((c) => c.refused).length).toBeGreaterThan(15);
    expect(CASES.filter((c) => !c.refused).length).toBeGreaterThan(15);
  });

  it.each(CASES.map((c) => [c.name, c] as const))("%s", (_, c) => {
    expect(emailSendRefused(TOOL, c.result)).toBe(c.refused);
    expect(emailSendRefused("mcp_ses_send_template_email", c.result)).toBe(c.refused);
    expect(emailSendRefused("mcp_http_fetch", c.result)).toBe(false);
    if (!c.refused) return;
    const answer = readEmailSendAnswer(parseEmailSendPayload(c.result)!);
    expect(answer.status || null).toBe(c.status ?? null);
    expect(answer.reason).toBe(c.reason ?? "");
  });

  // The server flags a refusal (is_err). A card it did not flag must still not
  // say "sent" over a result that says it was not.
  it.each(CASES.filter((c) => c.result).map((c) => [c.name, c] as const))("the card's title, frame and result agree: %s", (_, c) => {
    for (const is_err of c.refused ? [true, false] : [false]) {
      const el = show(settled(c.result, { is_err }));
      expect(screen.queryByText("Email sent ✓") !== null).toBe(!c.refused);
      expect(screen.queryByText("Send failed") !== null).toBe(c.refused);
      expect(screen.queryByText("Not sent") !== null).toBe(c.refused);
      expect(el.getAttribute("style")).toContain(c.refused ? "--color-danger-border" : "--color-success-border");
      cleanup();
    }
  });

  it("says so on an email that was edited, and on a template email", () => {
    const answer = '{"status_code":400,"error":{"message":"no such recipient"}}';
    show(settled(answer, { email_edit: { subject: "Edited" } }));
    expect(screen.getByText("Send failed")).toBeTruthy();
    expect(screen.getByTestId("email-send-detail").textContent).toBe("no such recipient");
    cleanup();
    const el = show(settled(answer, { tool: "mcp_ses_send_template_email", summary: { args: [] } }));
    expect(screen.getByTestId("generic-action-title").textContent).not.toContain("✓");
    expect(el.getAttribute("style")).toContain("--color-danger-border");
  });

  it("marks the call in the transcript as failed", () => {
    const chip = (resultText: string) => {
      render(<ToolChip tc={{ id: "c", name: TOOL, input: "{}", resultText, state: "done" }} taskTrackerDisplay={null} />);
      const style = screen.getByRole("button").getAttribute("style");
      cleanup();
      return style;
    };
    expect(chip('{"status_code":400}')).toContain("--color-danger-border");
    expect(chip('{"status_code":202}')).not.toContain("--color-danger-border");
  });
});
