import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import { ApprovalCard } from "./ApprovalCards";
import { boardStatus } from "./dashboard/board";
import { awaitsDecision, type Approval, type Message } from "./history";

afterEach(cleanup);

function show(approval: Partial<Approval>) {
  return render(
    <ApprovalCard
      approval={{ id: "ap_1", status: "pending", summary: {}, ...approval } as Approval}
      conversationId="conv_1"
      onResolved={() => {}}
    />,
  );
}

describe("a preview_email card is a preview, not an approval", () => {
  const preview = { tool: "preview_email", summary: { subject: "Hi", content: "body" } };

  it("says available, dismissed or replaced", () => {
    const { unmount } = show(preview);
    expect(screen.getByText("DRAFT · Preview available (not sent)")).toBeTruthy();
    unmount();
    const dismissed = show({ ...preview, status: "rejected", resultText: "User declined this action." });
    expect(screen.getByText("Draft dismissed")).toBeTruthy();
    dismissed.unmount();
    // As the server stores it (a reload), and as this tab wrote it live.
    for (const resultText of ["Superseded by a newer call to this tool.", "Superseded by a newer call."]) {
      const replaced = show({ ...preview, status: "rejected", resultText });
      expect(screen.getByText("Replaced by a newer draft")).toBeTruthy();
      expect(screen.queryByText(/superseded/i)).toBeNull();
      replaced.unmount();
    }
  });

  it("a send that was replaced still reads as cancelled", () => {
    show({ tool: "send_email", status: "rejected", resultText: "Superseded by a newer call to this tool.", summary: preview.summary });
    expect(screen.getByText("Send cancelled")).toBeTruthy();
  });

  it("is never counted as waiting; a send is", () => {
    expect(awaitsDecision({ tool: "preview_email", status: "pending" })).toBe(false);
    expect(awaitsDecision({ tool: "send_email", status: "pending" })).toBe(true);
    const message = (tool: string) =>
      ({ id: tool, role: "assistant", content: "", approvals: [{ id: tool, tool, status: "pending", summary: {} }] }) as unknown as Message;
    expect(boardStatus([message("preview_email")], false)).toEqual({ kind: "standby" });
    expect(boardStatus([message("preview_email"), message("send_email")], false)).toEqual({ kind: "approval", count: 1 });
  });
});

describe("the connectors card says what is granted", () => {
  it("each connector's access, the scope, and what was on already", () => {
    show({
      tool: "enable_mcp_connectors",
      summary: {
        labels: ["Lens", "Index Exchange", "Pacer", "Gmail"],
        access: ["read_only", "mixed", "write", "undeclared"],
        scope: "conversation",
        already_enabled_labels: ["Explorer"],
      },
    });
    const rows = within(screen.getByTestId("connector-access")).getAllByRole("listitem");
    expect(rows.map((r) => r.textContent)).toEqual([
      "LensRead-only",
      "Index ExchangeRead and write",
      "PacerWrite-capable",
      "GmailAccess not declared",
    ]);
    expect(screen.getByTestId("connector-scope").textContent).toContain("This conversation only");
    expect(screen.getByTestId("connector-already-on").textContent).toContain("Explorer");
    expect(screen.getByRole("button", { name: "Approve & continue" })).toBeTruthy();
  });

  it("claims nothing for a card staged before the server said", () => {
    show({ tool: "enable_mcp_connectors", summary: { labels: ["Lens"] } });
    expect(screen.getByText("Lens")).toBeTruthy();
    for (const id of ["connector-access", "connector-scope", "connector-already-on"]) expect(screen.queryByTestId(id)).toBeNull();
  });
});
