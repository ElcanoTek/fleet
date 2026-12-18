import { describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { ApprovalCard } from "./ApprovalCards";
import type { Approval } from "./history";

// Non-email critical tools (bundle-declared suffixes like a pages deploy) used
// to fall through to the email-shaped card: pending said "Send this email?",
// resolved said "Email sent ✓" — for a page publish. These tests pin the
// generic action card that replaced the fallthrough, and that email tools
// still get the email card.

function renderCard(
  approval: Partial<Approval> & Pick<Approval, "tool">,
  onAskAgain?: (a: Approval) => void,
) {
  const full: Approval = {
    id: "ap_1",
    status: "pending",
    summary: {},
    ...approval,
  } as Approval;
  render(
    <ApprovalCard
      approval={full}
      conversationId="conv_1"
      onResolved={() => {}}
      onAskAgain={onAskAgain}
    />,
  );
}

describe("the generic critical-action card", () => {
  it("renders a pending pages deploy with honest copy and its arguments", () => {
    renderCard({
      tool: "mcp_pages_deploy_page",
      summary: {
        tool: "mcp_pages_deploy_page",
        args: [
          { key: "publish", value: "true" },
          { key: "slug", value: "q3-report" },
        ],
      },
    });
    expect(screen.getByTestId("generic-action-card")).toBeTruthy();
    expect(screen.getByText(/ACTION REQUIRED · Run "Deploy page"\?/)).toBeTruthy();
    // Never the email card's copy.
    expect(screen.queryByText(/send this email/i)).toBeNull();
    // The server half of the header names the tool and its server.
    expect(screen.getByText("pages")).toBeTruthy();
    expect(screen.getByText("mcp_pages_deploy_page")).toBeTruthy();
    // Arguments verbatim.
    expect(screen.getByText("slug:")).toBeTruthy();
    expect(screen.getByText("q3-report")).toBeTruthy();
    // Honest verbs on the buttons.
    expect(screen.getByRole("button", { name: "Approve & run" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Cancel" })).toBeTruthy();
    // Batch approval stays available (#300), labeled with the bare tool name.
    expect(screen.getByTestId("approval-apply-all")).toBeTruthy();
  });

  it("renders a notify-mode record as information, not a past approval", () => {
    renderCard({
      tool: "mcp_pages_deploy_page",
      status: "approved",
      recorded: true,
      resultText:
        "Ran without asking: this tool is declared notify-mode in the client bundle. Undo with mcp_pages_rollback_page(slug, version_id).",
      summary: { tool: "mcp_pages_deploy_page", args: [{ key: "slug", value: "q3-report" }] },
    });
    expect(screen.getByText(/Deploy page · ran without asking/)).toBeTruthy();
    expect(screen.queryByText(/email sent/i)).toBeNull();
    // The undo hint — the whole case for running without asking — is on the card.
    expect(screen.getByTestId("approval-result").textContent).toContain("mcp_pages_rollback_page");
    // A record has no decision to make.
    expect(screen.queryByRole("button", { name: "Approve & run" })).toBeNull();
  });

  it("renders a record whose call was not run, or failed, as such, and still as a record", () => {
    renderCard({
      tool: "mcp_pages_deploy_page",
      status: "failed",
      recorded: true,
      notRun: true,
      resultText: "Approved without asking. Not run: the run ended before this call started, so it did nothing.",
      summary: { tool: "mcp_pages_deploy_page" },
    });
    expect(screen.getByText(/Deploy page · not run/)).toBeTruthy();
    expect(screen.queryByText(/ran without asking|failed/)).toBeNull();
    expect(screen.getByText("📓")).toBeTruthy();
    expect(screen.getByTestId("generic-action-card").style.borderColor).toBe("var(--color-border-strong)");
    cleanup();
    renderCard({
      tool: "mcp_pages_deploy_page",
      status: "failed",
      recorded: true,
      resultText: "Ran without asking: this chat is in Autonomous mode.",
      summary: { tool: "mcp_pages_deploy_page" },
    });
    expect(screen.getByText(/Deploy page · failed/)).toBeTruthy();
    // Still a record (📓), and the failure is seen: the danger border.
    expect(screen.getByText("📓")).toBeTruthy();
    expect(screen.getByTestId("generic-action-card").style.borderColor).toBe("var(--color-danger-border)");
    cleanup();
    renderCard({
      tool: "mcp_pages_deploy_page",
      status: "execution_unknown",
      recorded: true,
      resultText: "Ran without asking, outcome unknown: this chat is in Autonomous mode.",
      summary: { tool: "mcp_pages_deploy_page" },
    });
    // Neither a success nor a failure: a retry could do it twice.
    expect(screen.getByText(/Deploy page · ran without asking, outcome unknown/)).toBeTruthy();
    expect(screen.queryByText(/✓|failed/)).toBeNull();
    expect(screen.getByText("📓")).toBeTruthy();
    expect(screen.getByTestId("generic-action-card").style.borderColor).toBe("var(--color-border-strong)");
    cleanup();
    // A record row fleet declined because the record could not be written:
    // not run, not a person's decline.
    renderCard({
      tool: "mcp_pages_deploy_page",
      status: "rejected",
      recorded: true,
      notRun: true,
      resultText: "Not run without asking: its record could not be written.",
      summary: { tool: "mcp_pages_deploy_page" },
    });
    expect(screen.getByText(/Deploy page · not run/)).toBeTruthy();
    expect(screen.queryByText(/cancelled/)).toBeNull();
    expect(screen.getByText("📓")).toBeTruthy();
    cleanup();
    renderCard({
      tool: "mcp_pages_deploy_page",
      status: "failed",
      resultText: "upstream 500",
      summary: { tool: "mcp_pages_deploy_page" },
    });
    expect(screen.getByText(/Deploy page · failed/)).toBeTruthy();
    expect(screen.getByText("🛠️")).toBeTruthy();
    expect(screen.getByTestId("generic-action-card").style.borderColor).toBe("var(--color-danger-border)");
  });

  it("says a recorded command that was not run was not run, not declined or failed", () => {
    for (const status of ["failed", "rejected"] as const) {
      renderCard({
        tool: "bash",
        status,
        recorded: true,
        notRun: true,
        resultText: "Not run without asking: its record could not be written.",
        summary: { tool: "bash", args: [{ key: "command", value: "git push origin main" }] },
      });
      // A record, as on every card (approvalRecord.ts): 📓, muted.
      expect(screen.getByText("Command · not run")).toBeTruthy();
      expect(screen.getByText("📓")).toBeTruthy();
      expect(screen.queryByText(/declined|failed/)).toBeNull();
      cleanup();
    }
  });

  it("renders resolved outcomes with action verbs", () => {
    renderCard({
      tool: "mcp_pages_deploy_page",
      status: "approved",
      resultText: `{"version":{"id":"143"}}`,
      summary: { tool: "mcp_pages_deploy_page" },
    });
    expect(screen.getByText(/Deploy page · completed ✓/)).toBeTruthy();
  });

  it("offers Ask again on a timed-out card and submits the re-stage prompt", () => {
    const onAskAgain = vi.fn();
    renderCard(
      {
        tool: "mcp_pages_deploy_page",
        status: "rejected",
        resultText: "Approval timed out — auto-denied. The action was not taken.",
        summary: { tool: "mcp_pages_deploy_page" },
      },
      onAskAgain,
    );
    expect(screen.getByText(/Deploy page · timed out/)).toBeTruthy();
    fireEvent.click(screen.getByTestId("approval-ask-again"));
    expect(onAskAgain).toHaveBeenCalledTimes(1);
    expect(onAskAgain.mock.calls[0][0].tool).toBe("mcp_pages_deploy_page");
  });

  it("does not offer Ask again on a user-declined card", () => {
    renderCard({
      tool: "mcp_pages_deploy_page",
      status: "rejected",
      resultText: "User declined this action.",
      summary: { tool: "mcp_pages_deploy_page" },
    });
    expect(screen.getByText(/Deploy page · cancelled/)).toBeTruthy();
    expect(screen.queryByTestId("approval-ask-again")).toBeNull();
  });

  it("keeps email tools on the email card", () => {
    renderCard({
      tool: "mcp_sendgrid_send_email",
      summary: { subject: "Weekly report", content: "<p>hi</p>", content_type: "text/html" },
    });
    expect(screen.getByText(/Send this email\?/)).toBeTruthy();
    expect(screen.queryByTestId("generic-action-card")).toBeNull();
  });

  it("keeps a described call's own arguments under Details", () => {
    renderCard({
      tool: "connector_studio",
      summary: {
        tool: "connector_studio",
        args: [
          { key: "What", value: "Run these steps in your live browser session" },
          { key: "Step 1", value: "Type the password into #pw" },
        ],
        raw_args: [
          { key: "action", value: "probe_browser" },
          { key: "password_ref", value: "$secret:password" },
          { key: "steps[1]", value: '{"action":"fill","selector":"#pw","value":"{{PASSWORD}}"}' },
        ],
      },
    });
    expect(screen.getByText("Type the password into #pw")).toBeTruthy();
    const details = screen.getByTestId("approval-card-details");
    expect(details.tagName).toBe("DETAILS");
    expect((details as HTMLDetailsElement).open).toBe(false);
    const raw = screen.getByTestId("approval-raw-args");
    expect(details.contains(raw)).toBe(true);
    expect(raw.textContent).toContain("password_ref: $secret:password");
    expect(raw.textContent).toContain("action: probe_browser");
    expect(raw.textContent).toContain('steps[1]: {"action":"fill","selector":"#pw"');
  });

  it("keeps Details on a settled and on a running described card", () => {
    const summary = {
      tool: "playwright_browser",
      args: [{ key: "What", value: "Run these steps in a new headless browser" }],
      raw_args: [{ key: "action", value: "run" }],
    };
    renderCard({ tool: "playwright_browser", status: "approved", resultText: "ok", summary });
    expect(screen.getByTestId("approval-raw-args").textContent).toContain("action: run");
    document.body.innerHTML = "";
    renderCard({ tool: "playwright_browser", status: "pending", executing: true, summary });
    expect(screen.getByTestId("approval-raw-args").textContent).toContain("action: run");
  });

  it("has no Details for a card without raw arguments", () => {
    renderCard({
      tool: "mcp_pages_deploy_page",
      summary: { tool: "mcp_pages_deploy_page", args: [{ key: "slug", value: "q3-report" }] },
    });
    expect(screen.queryByTestId("approval-card-details")).toBeNull();
  });

  it("falls back to raw args when the input was unparseable", () => {
    renderCard({
      tool: "mcp_pages_deploy_page",
      summary: { tool: "mcp_pages_deploy_page", raw: "{not json" },
    });
    expect(screen.getByText("{not json")).toBeTruthy();
  });
});

// QA #2102 follow-up: the connectors a card asks to switch on were glued with
// commas alone; they are written as each interface language writes a list.
describe("the connectors card's list, in each language", () => {
  for (const [lang, list] of [
    ["en", "Gmail, Google Drive, and Slack"],
    ["es", "Gmail, Google Drive y Slack"],
    ["pt", "Gmail, Google Drive e Slack"],
  ] as const) {
    it(lang, async () => {
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      try {
        const { ApprovalCard: Localized } = await import("./ApprovalCards");
        const approval = {
          id: "ap_2",
          status: "pending",
          tool: "enable_mcp_connectors",
          summary: { labels: ["Gmail", "Google Drive", "Slack"], reason: "To read the brief" },
        } as Approval;
        render(<Localized approval={approval} conversationId="conv_1" onResolved={() => {}} />);
        expect(screen.getByText(list)).toBeTruthy();
      } finally {
        window.history.replaceState(null, "", "/");
        vi.resetModules();
      }
    });
  }
});

// QA #2102 follow-up: the connector card read "MCP connector(s) enabled ✓"
// whether it named one connector or three, and Spanish and Portuguese always
// said "Conectores". Its words agree with how many connectors it names, its
// record's too (a connector turned on without asking, approvalRecord.ts).
describe("the connectors card's words agree with how many it names", () => {
  const cases = {
    en: {
      1: ["Enabling the connector…", "Enabling the connector and continuing the turn…", "Enable MCP connector · ran without asking", "MCP connector enabled ✓"],
      2: ["Enabling the connectors…", "Enabling the connectors and continuing the turn…", "Enable MCP connectors · ran without asking", "MCP connectors enabled ✓"],
    },
    es: {
      1: ["Activando el conector…", "Activando el conector y continuando el turno…", "Activar conector MCP · ejecutado sin preguntar", "Conector MCP activado ✓"],
      2: ["Activando los conectores…", "Activando los conectores y continuando el turno…", "Activar conectores MCP · ejecutado sin preguntar", "Conectores MCP activados ✓"],
    },
    pt: {
      1: ["Ativando o conector…", "Ativando o conector e a continuar o turno…", "Ativar conector MCP · executado sem perguntar", "Conector MCP ativado ✓"],
      2: ["Ativando os conectores…", "Ativando os conectores e a continuar o turno…", "Ativar conectores MCP · executado sem perguntar", "Conectores MCP ativados ✓"],
    },
  } as const;
  for (const lang of ["en", "es", "pt"] as const) {
    for (const count of [1, 2] as const) {
      it(`${lang}, ${count}`, async () => {
        const [enabling, continuing, ranWithoutAsking, enabled] = cases[lang][count];
        window.history.replaceState(null, "", `/?lang=${lang}`);
        vi.resetModules();
        try {
          const { ApprovalCard: Localized } = await import("./ApprovalCards");
          const labels = ["Gmail", "Slack"].slice(0, count);
          const show = (approval: Partial<Approval>) =>
            render(
              <Localized
                approval={{ id: "ap_3", tool: "enable_mcp_connectors", summary: { labels }, ...approval } as Approval}
                conversationId="conv_1"
                onResolved={() => {}}
              />,
            );
          const running = show({ status: "pending", executing: true });
          expect(screen.getByText(enabling)).toBeTruthy();
          expect(screen.getByText(continuing)).toBeTruthy();
          running.unmount();
          const recorded = show({ status: "approved", recorded: true });
          expect(screen.getByText(ranWithoutAsking)).toBeTruthy();
          recorded.unmount();
          show({ status: "approved" });
          expect(screen.getByText(enabled)).toBeTruthy();
        } finally {
          window.history.replaceState(null, "", "/");
          vi.resetModules();
        }
      });
    }
  }
});
