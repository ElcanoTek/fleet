import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ApprovalCard } from "./ApprovalCards";
import { ApprovalGroupCard } from "./ApprovalGroupCard";
import { beginEmailDraft, emailDraft, emailDraftWasSent, parseEmailEdit, parseEmailEditable, setEmailDraft } from "./emailEdit";
import { type Approval, hydrateResolvedApproval } from "./history";
import { approvalFromPoll } from "./useApprovalProgressPoll";

// An outbound email card may be edited before it is sent (docs/APPROVAL-EMAIL-EDIT.md).
// The server decides what may be edited and checks what comes back; the card
// must send exactly what the person changed, never lose their text, and never
// let them believe a change went out when it did not.

const summary = {
  to: "alcie@client.example",
  cc: ["sam@client.example"],
  subject: "Wekly numbers",
  content: "Hi Alice",
  content_type: "text/plain",
};
const editable = parseEmailEditable(
  { fields: ["to", "cc", "subject", "body"], to: ["alcie@client.example"], cc: ["sam@client.example"], subject: "Wekly numbers", body_format: "plain" },
  { args: { content: "Hi Alice" }, complete: true },
);

function card(over: Partial<Approval> = {}): Approval {
  return { id: "ap_1", tool: "mcp_ses_outbound_send_email", status: "pending", summary, emailEditable: editable, ...over } as Approval;
}

function renderCard(over: Partial<Approval> = {}, onResolved = vi.fn()) {
  const view = render(<ApprovalCard approval={card(over)} conversationId="conv_1" onResolved={onResolved} />);
  return { ...view, onResolved };
}

function answer(body: unknown, status = 200) {
  const fetchMock = vi.fn().mockResolvedValue(new Response(typeof body === "string" ? body : JSON.stringify(body), { status }));
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

const posted = (fetchMock: ReturnType<typeof vi.fn>, call = 0) => JSON.parse(String(fetchMock.mock.calls[call][1]?.body));
const field = (name: string) => screen.getByRole("textbox", { name }) as HTMLInputElement;
const openEdit = () => fireEvent.click(screen.getByRole("button", { name: "Edit…" }));
const type = (name: string, value: string) => fireEvent.change(field(name), { target: { value } });
const send = () => fireEvent.click(screen.getByRole("button", { name: "Send edited email" }));

afterEach(() => {
  cleanup();
  for (const id of ["ap_1", "ap_2"]) setEmailDraft(id, undefined);
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("editing an email on its card", () => {
  it("starts from the staged email and sends only the changed fields, for this email only", async () => {
    const fetchMock = answer({ status: "approved", is_err: false, result_text: "sent", email_edit_applied: true, email_edit: { to: ["alice@client.example"] } });
    const { onResolved } = renderCard();
    // "Apply to every email" is chosen first: it must not go with an edit.
    fireEvent.click(screen.getByTestId("approval-apply-all"));
    openEdit();
    expect(field("To:").value).toBe("alcie@client.example");
    expect(field("To:")).toBe(document.activeElement);
    expect(field("Cc:").value).toBe("sam@client.example");
    expect(field("Body:").value).toBe("Hi Alice");
    expect(screen.queryByTestId("approval-apply-all")).toBeNull();
    type("To:", "alice@client.example");
    send();
    await waitFor(() => expect(onResolved).toHaveBeenCalled());
    expect(posted(fetchMock)).toEqual({ approved: true, scope: "once", email_edits: { to: "alice@client.example" } });
    expect(onResolved.mock.calls[0][0]).toMatchObject({ status: "approved", emailEdit: { to: ["alice@client.example"] } });
    expect(emailDraft("ap_1")).toBeUndefined();
  });

  it("sends the staged email when nothing was changed", async () => {
    const fetchMock = answer({ status: "approved", is_err: false });
    const { onResolved } = renderCard();
    openEdit();
    send();
    await waitFor(() => expect(onResolved).toHaveBeenCalled());
    expect(posted(fetchMock)).not.toHaveProperty("email_edits");
    expect(emailDraft("ap_1")).toBeUndefined();
  });

  it("keeps the card and the text when the server refuses, and says what to change", async () => {
    answer('"alice" is not an email address: correct it or remove it\n', 400);
    const { onResolved } = renderCard();
    openEdit();
    type("To:", "alice");
    type("Body:", "My own words");
    send();
    expect((await screen.findByTestId("email-edit-error")).textContent).toBe(
      'Not sent yet: "alice" is not an email address: correct it or remove it',
    );
    expect(field("To:").value).toBe("alice");
    expect(field("Body:").value).toBe("My own words");
    expect(onResolved).not.toHaveBeenCalled();
  });

  it("shows a long refusal from the connector's own check in full", async () => {
    const why = `email content validation failed: ${"the table is too wide. ".repeat(20)}`.trim();
    answer(why, 400);
    renderCard();
    openEdit();
    type("Body:", "wide");
    send();
    expect((await screen.findByTestId("email-edit-error")).textContent).toContain(why);
  });

  it("keeps the draft when the card unmounts, and when the chat is read again", () => {
    const { unmount } = renderCard();
    openEdit();
    type("Subject:", "Weekly numbers");
    unmount();
    const again = renderCard({ expiresAt: Math.floor(Date.now() / 1000) + 3600 });
    expect(field("Subject:").value).toBe("Weekly numbers");
    // Mounting again must not take the focus from where the person is.
    expect(document.activeElement).toBe(document.body);
    again.rerender(<ApprovalCard approval={card({ expiresAt: 4_000_000_000 })} conversationId="conv_1" onResolved={vi.fn()} />);
    expect(field("Subject:").value).toBe("Weekly numbers");
  });

  it("Cancel edit returns to the staged email", () => {
    renderCard();
    openEdit();
    type("Subject:", "Something else");
    fireEvent.click(screen.getByRole("button", { name: "Cancel edit" }));
    expect(screen.queryByTestId("email-edit-form")).toBeNull();
    expect(screen.getByText("Wekly numbers")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Edit…" })).toBe(document.activeElement);
    openEdit();
    expect(field("Subject:").value).toBe("Wekly numbers");
  });

  it("offers no editing where the server does not", () => {
    renderCard({ emailEditable: undefined });
    expect(screen.queryByRole("button", { name: "Edit…" })).toBeNull();
    cleanup();
    renderCard({ status: "approved" });
    expect(screen.queryByRole("button", { name: "Edit…" })).toBeNull();
    cleanup();
    renderCard({ executing: true });
    expect(screen.queryByRole("button", { name: "Edit…" })).toBeNull();
  });

  it("says why a designed body cannot be edited, and previews an HTML one as it is typed", () => {
    renderCard({ emailEditable: { fields: { subject: "Wekly numbers" }, bodyLocked: "formatted" } });
    openEdit();
    expect(screen.getByTestId("email-edit-body-locked").textContent).toContain("designed layout");
    expect(screen.queryByRole("textbox", { name: "Body:" })).toBeNull();
    // The email itself is still on the card.
    expect(screen.getByText("Hi Alice")).toBeTruthy();
    cleanup();
    setEmailDraft("ap_1", undefined);
    renderCard({ emailEditable: { fields: { body: "<p>Hi</p>" }, bodyFormat: "html" }, summary: { ...summary, content: "<p>Hi</p>", content_type: "text/html" } });
    openEdit();
    type("Body:", "<p>Hello</p>");
    expect(screen.getByTitle("Email preview").getAttribute("srcdoc")).toBe("<p>Hello</p>");
  });
});

describe("a draft that was not sent", () => {
  it("shows a field the call carries twice, both copies, and does not offer it", () => {
    renderCard({
      summary: { ...summary, copies: [{ name: "cc", text: "old@client.example" }, { name: "text_content", text: "Hi Alcie" }, { name: 1 }] },
      emailEditable: parseEmailEditable(
        { fields: ["to", "subject"], to: ["alcie@client.example"], subject: "Wekly numbers", body_locked: "copied", copied: ["cc", "from"] },
        { args: {} },
      ),
    });
    const copies = screen.getByTestId("email-copies");
    expect(copies.textContent).toContain("ccold@client.example");
    expect(copies.textContent).toContain("text_contentHi Alcie");
    openEdit();
    expect(screen.getByTestId("email-edit-cc-locked").textContent).toContain("Cc: This email names these recipients a second time");
    expect(screen.getByTestId("email-edit-body-locked").textContent).toContain("carries its text a second time");
    expect(screen.queryByRole("textbox", { name: "Cc:" })).toBeNull();
    expect(screen.queryByRole("textbox", { name: "Body:" })).toBeNull();
  });

  it("stays on the card when the email was decided elsewhere first", async () => {
    answer({ status: "rejected", email_edit_applied: false });
    const onResolved = vi.fn();
    const { rerender } = renderCard({}, onResolved);
    openEdit();
    type("Subject:", "Weekly numbers");
    send();
    await waitFor(() => expect(onResolved).toHaveBeenCalled());
    rerender(<ApprovalCard approval={onResolved.mock.calls[0][0] as Approval} conversationId="conv_1" onResolved={onResolved} />);
    const notice = screen.getByTestId("email-edit-unsent");
    expect(notice.textContent).toContain("closed before you sent your changes, so they were not sent");
    expect(notice.textContent).toContain("Weekly numbers");
    fireEvent.click(within(notice).getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByTestId("email-edit-unsent")).toBeNull();
  });

  it("says a card approved elsewhere went out without the changes", () => {
    const { rerender } = renderCard();
    openEdit();
    type("Subject:", "Weekly numbers");
    rerender(<ApprovalCard approval={card({ status: "approved", emailEditable: undefined })} conversationId="conv_1" onResolved={vi.fn()} />);
    expect(screen.getByTestId("email-edit-unsent").textContent).toContain("approved without your changes");
  });

  it("is finished, not unsent, when its Send won and only the answer was lost", () => {
    const { rerender } = renderCard();
    openEdit();
    type("To:", "alice@client.example; bob@client.example");
    rerender(
      <ApprovalCard
        approval={card({ status: "approved", emailEditable: undefined, emailEdit: { to: ["alice@client.example", "bob@client.example"] } })}
        conversationId="conv_1"
        onResolved={vi.fn()}
      />,
    );
    expect(screen.queryByTestId("email-edit-unsent")).toBeNull();
    expect(emailDraft("ap_1")).toBeUndefined();
  });

  it("cannot be sent once the card timed out, and stays readable", () => {
    vi.useFakeTimers();
    vi.setSystemTime(1_000_000);
    renderCard({ expiresAt: 1002 });
    openEdit();
    type("Body:", "My own words");
    act(() => {
      vi.advanceTimersByTime(4000);
    });
    expect((screen.getByRole("button", { name: "Send edited email" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByTestId("email-edit-expired").textContent).toContain("your changes were not sent");
    expect(field("Body:").value).toBe("My own words");
  });
});

describe("a settled email that was edited", () => {
  it("reads as it was sent, marked as edited, with the original kept", () => {
    const settled = hydrateResolvedApproval({
      approval_id: "ap_1",
      tool: "mcp_ses_outbound_send_email",
      summary,
      status: "approved",
      is_err: false,
      email_edit: { to: ["alice@client.example"], cc: [], body: "Hi Alice, attached." },
    });
    render(<ApprovalCard approval={settled} conversationId="conv_1" onResolved={vi.fn()} />);
    expect(screen.getByTestId("email-edited").textContent).toBe("Edited");
    expect(screen.getByTestId("email-to").textContent).toContain("alice@client.example");
    expect(screen.queryByTestId("email-cc")).toBeNull();
    expect(screen.getAllByText("Hi Alice, attached.")).toHaveLength(1);
    const original = screen.getByTestId("email-original");
    expect(original.textContent).toContain("alcie@client.example");
    expect(original.textContent).toContain("sam@client.example");
    expect(original.textContent).toContain("Hi Alice");
    // The subject was not changed, so the original does not repeat it.
    expect(original.textContent).not.toContain("Wekly numbers");
  });

  it("reads the provider's answer as an unedited one does", () => {
    const row = { approval_id: "ap_1", tool: "mcp_ses_outbound_send_email", summary, status: "approved" as const, is_err: false, email_edit: { subject: "S" } };
    const show = (result_text: string) =>
      render(<ApprovalCard approval={hydrateResolvedApproval({ ...row, result_text })} conversationId="conv_1" onResolved={vi.fn()} />);
    const rejected = show('{"status_code":401,"error":"sender not verified"}');
    expect(screen.getByText("Not sent")).toBeTruthy();
    expect(screen.getByTestId("email-send-detail").textContent).toBe("sender not verified");
    rejected.unmount();
    show('{"status_code":202,"message_id":"m-1"}');
    expect(screen.getByText("Queued for delivery")).toBeTruthy();
    expect(screen.getByText("m-1")).toBeTruthy();
  });

  it("says that Stop was pressed on it", () => {
    render(<ApprovalCard approval={card({ status: "approved", stopped: true, resultText: "{}" })} conversationId="conv_1" onResolved={vi.fn()} />);
    expect(screen.getByTestId("approval-stopped").textContent).toContain("You pressed Stop");
  });

  it("keeps its mark when a poll settles a send that was still running", () => {
    const row = { approval_id: "ap_1", status: "approved" as const, is_err: false };
    const running = card({ executing: true, emailEdit: { subject: "Weekly numbers" } });
    expect(approvalFromPoll(running, { resolved_approvals: [row] })?.emailEdit).toEqual({ subject: "Weekly numbers" });
    expect(approvalFromPoll(card(), { resolved_approvals: [{ ...row, email_edit: { subject: "S" } }] })?.emailEdit).toEqual({ subject: "S" });
  });

  it("shows no mark on an email sent as staged", () => {
    renderCard({ status: "approved" });
    expect(screen.queryByTestId("email-edited")).toBeNull();
    expect(screen.queryByTestId("email-original")).toBeNull();
  });
});

describe("a template email", () => {
  const template = { tool: "mcp_ses_outbound_send_template_email", summary: { args: [{ key: "to_email", value: "alcie@client.example" }] } };

  it("edits the fields the call has", async () => {
    const fetchMock = answer({ status: "approved", is_err: false, email_edit_applied: true });
    renderCard({ ...template, emailEditable: { fields: { to: "alcie@client.example" }, bodyLocked: "absent" } });
    openEdit();
    expect(screen.getByTestId("email-edit-body-locked").textContent).toContain("template");
    type("To:", "alice@client.example");
    send();
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    expect(posted(fetchMock)).toMatchObject({ scope: "once", email_edits: { to: "alice@client.example" } });
  });

  it("shows what was sent, and the original arguments", () => {
    renderCard({ ...template, status: "approved", emailEditable: undefined, emailEdit: { to: ["alice@client.example"] } });
    expect(screen.getByTestId("email-edited")).toBeTruthy();
    expect(screen.getByText("alice@client.example")).toBeTruthy();
    expect(screen.getByTestId("email-original").textContent).toContain("alcie@client.example");
  });
});

describe("grouped emails", () => {
  const group = (onOneAtATime = vi.fn(), onResolved = vi.fn()) => {
    const { unmount } = render(
      <ApprovalGroupCard
        groupId="11111111-1111-4111-8111-111111111111"
        approvals={[card(), card({ id: "ap_2" })]}
        conversationId="22222222-2222-4222-8222-222222222222"
        onResolved={onResolved}
        onOneAtATime={onOneAtATime}
      />,
    );
    return { onOneAtATime, onResolved, unmount };
  };

  it("Edit moves the focus to the first field of the card it opens, once", () => {
    const { unmount } = group();
    fireEvent.click(screen.getAllByTestId("approval-group-edit")[1]);
    unmount();
    const own = renderCard({ id: "ap_2" });
    expect(document.activeElement).toBe(field("To:"));
    // Scrolled away and back: the form is there, the focus stays where it is.
    own.unmount();
    renderCard({ id: "ap_2" });
    expect(field("To:")).toBeTruthy();
    expect(document.activeElement).toBe(document.body);
  });

  it("Edit opens that email's own card", () => {
    const { onOneAtATime } = group();
    fireEvent.click(screen.getAllByTestId("approval-group-edit")[1]);
    expect(onOneAtATime).toHaveBeenCalled();
    expect(emailDraft("ap_1")).toBeUndefined();
    expect(emailDraft("ap_2")).toBeDefined();
  });

  it("never sends a staged email in place of a draft", () => {
    if (editable) {
      beginEmailDraft("ap_2", editable);
      setEmailDraft("ap_2", { base: editable, values: { ...editable.fields, subject: "Weekly numbers" } });
    }
    group();
    const approve = screen.getByTestId("approval-group-approve") as HTMLButtonElement;
    expect(approve.disabled).toBe(true);
    expect(screen.getByTestId("approval-group-unsent-edits")).toBeTruthy();
    // Leaving that email out lets the others go.
    fireEvent.click(screen.getAllByTestId("approval-group-check")[1]);
    expect(approve.disabled).toBe(false);
  });
});

describe("the server's fields are checked again", () => {
  const ok = { fields: ["to", "body"], to: ["a@b.example"], body_format: "plain" };
  it("reads what may be edited, starting the body from the staged argument", () => {
    expect(parseEmailEditable(ok, { args: { content: "a\r\nb" } })).toEqual({
      fields: { to: "a@b.example", body: "a\nb" },
      bodyFormat: "plain",
      bodyLocked: undefined,
    });
    for (const bad of [undefined, null, [], {}, { fields: [] }, { fields: ["attachments"] }, { fields: ["to"], to: "a@b.example" }, { fields: ["subject"] }]) {
      expect(parseEmailEditable(bad, { args: { content: "x" } })).toBeUndefined();
    }
    expect(parseEmailEditable(ok, undefined)).toBeUndefined();
  });

  it("reads what was sent", () => {
    expect(parseEmailEdit({ cc: [], subject: "S" })).toEqual({ cc: [], subject: "S" });
    for (const bad of [undefined, {}, { to: "a@b.example" }, { subject: 3 }, { attachments: ["x"] }]) {
      expect(parseEmailEdit(bad)).toBeUndefined();
    }
  });

  it("does not take another person's edit for this draft", () => {
    const draft = { base: { fields: { subject: "A", to: "a@b.example" } }, values: { subject: "B", to: "a@b.example" } };
    expect(emailDraftWasSent(draft, { subject: "B" })).toBe(true);
    expect(emailDraftWasSent(draft, { subject: "C" })).toBe(false);
    expect(emailDraftWasSent(draft, undefined)).toBe(false);
  });
});
